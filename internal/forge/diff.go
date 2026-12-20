package forge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	maxDiffOutputBytes = 64 * 1024
	difftGraphLimit    = "100000"
	difftByteLimit     = "262144"
	difftTimeout       = 15 * time.Second
)

// difftMu serializes difftastic subprocesses so concurrent finalizations cannot
// stack tree-sitter graph allocations inside a 1 GiB server container.
var difftMu sync.Mutex

func difftCommand(ctx context.Context, difftBin string, extraArgs ...string) *exec.Cmd {
	args := make([]string, 0, 4+len(extraArgs))
	args = append(args, "--color=never", "--display=inline", "--graph-limit="+difftGraphLimit, "--byte-limit="+difftByteLimit)
	args = append(args, extraArgs...)
	cmd := exec.CommandContext(ctx, difftBin, args...)
	cmd.Env = append(os.Environ(), "RAYON_NUM_THREADS=1")
	return cmd
}

// StructuralDiffResult holds both syntactic AST diff output and line-level unified diff stats.
type StructuralDiffResult struct {
	BehaviorChanged bool   `json:"behavior_changed"`
	DiffAST         string `json:"diff_ast"`
	DiffText        string `json:"diff_text"`
	Additions       int    `json:"additions"`
	Deletions       int    `json:"deletions"`
}

// ComputeStructuralDiff computes accurate line additions/deletions, unified diff text,
// and AST-level structural behavior change detection using difftastic when available
// or a pure-Go structural token/comment-normalizing fallback otherwise.
func ComputeStructuralDiff(ctx context.Context, beforeFiles, afterFiles map[string]string) StructuralDiffResult {
	paths := sortedUnionPaths(beforeFiles, afterFiles)
	if len(paths) == 0 {
		return StructuralDiffResult{}
	}

	diffText, additions, deletions := computeUnifiedDiff(paths, beforeFiles, afterFiles)
	res := StructuralDiffResult{
		DiffText:  truncateUTF8(diffText, maxDiffOutputBytes),
		Additions: additions,
		Deletions: deletions,
	}

	if additions == 0 && deletions == 0 {
		res.BehaviorChanged = false
		res.DiffAST = "No changes."
		return res
	}

	if difftBin, err := exec.LookPath("difft"); err == nil {
		if behaviorChanged, astOut, ok := runDifftastic(ctx, difftBin, paths, beforeFiles, afterFiles); ok {
			res.BehaviorChanged = behaviorChanged
			res.DiffAST = truncateUTF8(astOut, maxDiffOutputBytes)
			return res
		}
	}

	behaviorChanged, astSummary := computePureGoStructuralDiff(paths, beforeFiles, afterFiles)
	res.BehaviorChanged = behaviorChanged
	res.DiffAST = truncateUTF8(astSummary, maxDiffOutputBytes)
	return res
}

func runDifftastic(ctx context.Context, difftBin string, paths []string, beforeFiles, afterFiles map[string]string) (bool, string, bool) {
	beforeDir, err := os.MkdirTemp("", "pantheon-diff-before-*")
	if err != nil {
		return false, "", false
	}
	defer os.RemoveAll(beforeDir)

	afterDir, err := os.MkdirTemp("", "pantheon-diff-after-*")
	if err != nil {
		return false, "", false
	}
	defer os.RemoveAll(afterDir)

	wroteAny := false
	for _, p := range paths {
		rel, ok := sanitizeRelPath(p)
		if !ok {
			continue
		}
		if content, exists := beforeFiles[p]; exists {
			dst := filepath.Join(beforeDir, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
				return false, "", false
			}
			if err := os.WriteFile(dst, []byte(content), 0o600); err != nil {
				return false, "", false
			}
			wroteAny = true
		}
		if content, exists := afterFiles[p]; exists {
			dst := filepath.Join(afterDir, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
				return false, "", false
			}
			if err := os.WriteFile(dst, []byte(content), 0o600); err != nil {
				return false, "", false
			}
			wroteAny = true
		}
	}
	if !wroteAny {
		return false, "No changes.", true
	}

	difftMu.Lock()
	defer difftMu.Unlock()

	diffCtx, cancel := context.WithTimeout(ctx, difftTimeout)
	defer cancel()

	checkCmd := difftCommand(diffCtx, difftBin, "--check-only", "--exit-code", beforeDir, afterDir)
	checkErr := checkCmd.Run()
	behaviorChanged := false
	if checkErr != nil {
		var exitErr *exec.ExitError
		if errors.As(checkErr, &exitErr) && exitErr.ExitCode() == 1 {
			behaviorChanged = true
		} else {
			return false, "", false
		}
	}

	inlineCmd := difftCommand(diffCtx, difftBin, beforeDir, afterDir)
	var stdout bytes.Buffer
	inlineCmd.Stdout = &stdout
	if err := inlineCmd.Run(); err != nil {
		// difft without --exit-code returns 0 on normal diffs.
		return false, "", false
	}
	return behaviorChanged, strings.TrimSpace(stdout.String()), true
}

func computePureGoStructuralDiff(paths []string, beforeFiles, afterFiles map[string]string) (bool, string) {
	behaviorChanged := false
	var sb strings.Builder

	for _, p := range paths {
		before, hadBefore := beforeFiles[p]
		after, hadAfter := afterFiles[p]
		if hadBefore && hadAfter && before == after {
			continue
		}
		normBefore := normalizeStructuralTokens(before)
		normAfter := normalizeStructuralTokens(after)

		fileChanged := !hadBefore || !hadAfter || normBefore != normAfter
		if !hadBefore && normAfter == "" {
			fileChanged = false
		}
		if !hadAfter && normBefore == "" {
			fileChanged = false
		}
		if fileChanged {
			behaviorChanged = true
		}

		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		if fileChanged {
			sb.WriteString(p + " [behavioral change]\n")
			fileDiff, _, _ := diffSingleFile(p, before, after, hadBefore, hadAfter)
			sb.WriteString(fileDiff)
		} else {
			sb.WriteString(p + " [formatting or comment only]\n")
		}
	}

	if sb.Len() == 0 {
		return false, "No changes."
	}
	return behaviorChanged, strings.TrimSpace(sb.String())
}

// normalizeStructuralTokens strips line and block comments (preserving string literals)
// and collapses whitespace so indentation/formatting-only edits compare equal.
func normalizeStructuralTokens(src string) string {
	out := make([]byte, 0, len(src))

	n := len(src)
	inSpace := false
	emitSpace := func() {
		if len(out) > 0 && !inSpace {
			out = append(out, ' ')
			inSpace = true
		}
	}

	for i := 0; i < n; {
		ch := src[i]

		// String literals: double-quoted, single-quoted, backtick raw strings.
		if ch == '"' || ch == '\'' || ch == '`' {
			quote := ch
			inSpace = false
			out = append(out, ch)
			i++
			for i < n {
				c := src[i]
				out = append(out, c)
				i++
				if c == '\\' && quote != '`' && i < n {
					out = append(out, src[i])
					i++
					continue
				}
				if c == quote {
					break
				}
			}
			continue
		}

		// C/Go/JS/Rust line comment: // ...
		if ch == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			emitSpace()
			continue
		}

		// C/Go/JS/Rust block comment: /* ... */
		if ch == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			emitSpace()
			continue
		}

		// Python/shell/YAML line comment: # ...
		if ch == '#' {
			i++
			for i < n && src[i] != '\n' {
				i++
			}
			emitSpace()
			continue
		}

		if unicode.IsSpace(rune(ch)) {
			emitSpace()
			i++
			continue
		}

		// Keep punctuation tightly attached to avoid false diffs between "a+b" and "a + b"
		// while separating identifier/number tokens with spaces.
		if isIdentByte(ch) {
			inSpace = false
			out = append(out, ch)
			i++
			continue
		}

		// Punctuation: trim preceding space if any and emit punctuation cleanly.
		if len(out) > 0 && out[len(out)-1] == ' ' {
			out = out[:len(out)-1]
		}
		out = append(out, ch)
		inSpace = true // suppress space directly after punctuation too
		i++
	}

	return strings.TrimSpace(string(out))
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b >= 0x80
}

func sortedUnionPaths(a, b map[string]string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	for k := range a {
		seen[k] = struct{}{}
	}
	for k := range b {
		seen[k] = struct{}{}
	}
	paths := make([]string, 0, len(seen))
	for k := range seen {
		paths = append(paths, k)
	}
	sort.Strings(paths)
	return paths
}

func computeUnifiedDiff(paths []string, beforeFiles, afterFiles map[string]string) (string, int, int) {
	var sb strings.Builder
	totalAdd, totalDel := 0, 0
	for _, p := range paths {
		before, hadBefore := beforeFiles[p]
		after, hadAfter := afterFiles[p]
		if hadBefore && hadAfter && before == after {
			continue
		}
		fileDiff, adds, dels := diffSingleFile(p, before, after, hadBefore, hadAfter)
		totalAdd += adds
		totalDel += dels
		sb.WriteString(fileDiff)
	}
	return strings.TrimSpace(sb.String()), totalAdd, totalDel
}

type diffOpKind int

const (
	opEqual diffOpKind = iota
	opDelete
	opInsert
)

type diffOp struct {
	kind diffOpKind
	line string
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func diffSingleFile(path, before, after string, hadBefore, hadAfter bool) (string, int, int) {
	a := splitLines(before)
	b := splitLines(after)

	ops := computeLineDiffOps(a, b)
	additions, deletions := 0, 0
	for _, op := range ops {
		switch op.kind {
		case opInsert:
			additions++
		case opDelete:
			deletions++
		}
	}
	if additions == 0 && deletions == 0 {
		return "", 0, 0
	}

	var sb strings.Builder
	oldHeader := "a/" + path
	if !hadBefore {
		oldHeader = "/dev/null"
	}
	newHeader := "b/" + path
	if !hadAfter {
		newHeader = "/dev/null"
	}
	fmt.Fprintf(&sb, "--- %s\n+++ %s\n@@ -1,%d +1,%d @@\n", oldHeader, newHeader, len(a), len(b))
	for _, op := range ops {
		switch op.kind {
		case opEqual:
			sb.WriteString(" " + op.line + "\n")
		case opDelete:
			sb.WriteString("-" + op.line + "\n")
		case opInsert:
			sb.WriteString("+" + op.line + "\n")
		}
	}
	return sb.String(), additions, deletions
}

func computeLineDiffOps(a, b []string) []diffOp {
	// Trim common prefix and suffix to keep DP matrix tiny on typical edits.
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}

	midA := a[prefix : len(a)-suffix]
	midB := b[prefix : len(b)-suffix]

	var ops []diffOp
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{kind: opEqual, line: a[i]})
	}

	// Guard against quadratic blowup on huge files (>1500 changed lines).
	if len(midA)*len(midB) > 2_250_000 {
		for _, line := range midA {
			ops = append(ops, diffOp{kind: opDelete, line: line})
		}
		for _, line := range midB {
			ops = append(ops, diffOp{kind: opInsert, line: line})
		}
	} else {
		ops = append(ops, lcsDiff(midA, midB)...)
	}

	for i := len(a) - suffix; i < len(a); i++ {
		ops = append(ops, diffOp{kind: opEqual, line: a[i]})
	}
	return ops
}

func lcsDiff(a, b []string) []diffOp {
	m, n := len(a), len(b)
	if m == 0 && n == 0 {
		return nil
	}
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	ops := make([]diffOp, 0, m+n)
	i, j := 0, 0
	for i < m && j < n {
		if a[i] == b[j] {
			ops = append(ops, diffOp{kind: opEqual, line: a[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			ops = append(ops, diffOp{kind: opDelete, line: a[i]})
			i++
		} else {
			ops = append(ops, diffOp{kind: opInsert, line: b[j]})
			j++
		}
	}
	for ; i < m; i++ {
		ops = append(ops, diffOp{kind: opDelete, line: a[i]})
	}
	for ; j < n; j++ {
		ops = append(ops, diffOp{kind: opInsert, line: b[j]})
	}
	return ops
}

func sanitizeRelPath(p string) (string, bool) {
	cleaned := filepath.Clean(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"))
	if cleaned == "" || cleaned == "." || cleaned == ".." || filepath.IsAbs(cleaned) {
		return "", false
	}
	if strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", false
	}
	if cleaned == ".git" || strings.HasPrefix(cleaned, ".git/") {
		return "", false
	}
	return cleaned, true
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	// Back up to a valid UTF-8 boundary.
	cut := maxBytes
	for cut > 0 && (s[cut]&0xc0) == 0x80 {
		cut--
	}
	return s[:cut]
}
