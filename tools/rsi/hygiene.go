package main

import (
	"bytes"
	"context"
	goscanner "go/scanner"
	"go/token"
	"io/fs"
	"math"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The public hygiene rules. A line opts out of one with an inline comment of
// the form rsi:allow <rule-id>.
const (
	ruleSecrets        = "secrets"
	rulePrivateNetwork = "private-network"
	ruleProse          = "prose"
	ruleModelSlug      = "model-slug"
	ruleForbiddenFile  = "forbidden-file"

	maxScanBytes = 2 << 20
	snippetRunes = 100
)

var ruleInfo = map[string]struct{ severity, message, hint string }{
	ruleSecrets:        {SeverityCritical, "possible secret", "Remove it, rotate it, and build test fixtures from parts"},
	rulePrivateNetwork: {SeverityHigh, "private network address or host", "Use a documentation address or an example domain"},
	ruleProse:          {SeverityMedium, "forbidden punctuation in prose or UI copy", "Use a comma, a period, a hyphen or the clip marker"},
	ruleModelSlug:      {SeverityHigh, "hardcoded vendor model ID", "Move the model ID into declarative config"},
	ruleForbiddenFile:  {SeverityHigh, "temporary report file is tracked", "Delete the file from the repository"},
}

var (
	allowRE      = regexp.MustCompile(`rsi:allow[ \t]+([a-z-]+(?:[ \t,]+[a-z-]+)*)`)
	privateKeyRE = regexp.MustCompile(`-{5}BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-{5}`)
	tokenRE      = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{22,}|sk-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|xox[abposr]-[A-Za-z0-9-]{10,})`)
	assignRE     = regexp.MustCompile("(?i)(?:[a-z0-9_.-]*(?:_token|_secret)|[a-z0-9_.-]*password)[\"'`\\]]?\\s*(?::=|=|:)\\s*([\"'`]?)([^\\s\"'`,;<>]{12,})")
	identPathRE  = regexp.MustCompile(`^[A-Za-z_]\w{0,30}(?:\.[A-Za-z_]\w{0,30})+$`)
	constNameRE  = regexp.MustCompile(`^[A-Z0-9_]+$`)
	ipv4RE       = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	hostRE       = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+(?:home\.arpa|localdomain|internal|home|lan)\b`)
	modelRE      = regexp.MustCompile(`(?i)\b(?:gpt-\d[\w.-]*|claude-(?:\d|opus|sonnet|haiku|fable|instant|v\d)[\w.-]*|gemini-\d[\w.-]*|llama-?\d[\w.:-]*|(?:mistral|codestral)-(?:\d|large|small|medium|nemo|tiny|latest)[\w.:-]*|mixtral-\d[\w.:-]*|qwen(?:-?\d|-(?:max|plus|turbo|coder))[\w.:-]*)`)
)

var placeholderWords = []string{"example", "changeme", "change-me", "your", "dummy", "placeholder", "redacted", "xxxx", "****"}

type span struct{ start, end int }

// secretSpans returns the byte ranges of s that must never be quoted.
func secretSpans(s string, codeFile bool) []span {
	var spans []span
	for _, m := range privateKeyRE.FindAllStringIndex(s, -1) {
		spans = append(spans, span{m[0], m[1]})
	}
	for _, m := range tokenRE.FindAllStringIndex(s, -1) {
		if looksRandom(s[m[0]:m[1]]) {
			spans = append(spans, span{m[0], m[1]})
		}
	}
	for _, m := range assignRE.FindAllStringSubmatchIndex(s, -1) {
		quoted := m[3] > m[2]
		value := s[m[4]:m[5]]
		// Judge the fallback of a shell expansion by itself.
		if strings.HasPrefix(value, "-") && strings.Contains(s[:m[4]], "${") {
			value, _, _ = strings.Cut(value[1:], "}")
			if len(value) < 12 {
				continue
			}
		}
		// In source code an unquoted right hand side is an expression.
		if (quoted || !codeFile) && secretValue(value) {
			spans = append(spans, span{m[4], m[5]})
		}
	}
	return spans
}

// looksRandom rejects placeholders and long kebab case words that only share a
// prefix with a token.
func looksRandom(t string) bool {
	body := t
	if len(body) > 4 {
		body = body[4:]
	}
	seen := map[rune]bool{}
	for _, r := range body {
		seen[r] = true
	}
	if len(seen) < 6 {
		return false
	}
	return !strings.HasPrefix(t, "sk-") || strings.ContainsAny(body, "0123456789")
}

func secretValue(v string) bool {
	lower := strings.ToLower(v)
	for _, word := range placeholderWords {
		if strings.Contains(lower, word) {
			return false
		}
	}
	if strings.HasPrefix(v, "$") || strings.HasPrefix(v, "{") || strings.HasPrefix(v, "/") ||
		strings.HasPrefix(lower, "http") || strings.ContainsAny(v, "([") ||
		identPathRE.MatchString(v) || constNameRE.MatchString(v) {
		return false
	}
	mixed := strings.ContainsFunc(v, unicode.IsDigit) && strings.ContainsFunc(v, unicode.IsLetter)
	e := entropy(v)
	return (mixed && e >= 3.0) || (len(v) >= 20 && e >= 4.0)
}

// entropy is the Shannon entropy of s in bits per character.
func entropy(s string) float64 {
	counts := map[rune]int{}
	total := 0
	for _, r := range s {
		counts[r]++
		total++
	}
	var e float64
	for _, c := range counts {
		p := float64(c) / float64(total)
		e -= p * math.Log2(p)
	}
	return e
}

// maskSecrets cuts every secret in s down to a short prefix and the clip marker.
func maskSecrets(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = maskLine(line)
	}
	return strings.Join(lines, "\n")
}

func maskLine(line string) string {
	spans := secretSpans(line, false)
	if len(spans) == 0 {
		return line
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	var b strings.Builder
	done := 0
	for _, sp := range spans {
		if sp.start < done {
			done = max(done, sp.end)
			continue
		}
		b.WriteString(line[done:sp.start])
		if privateKeyRE.MatchString(line[sp.start:sp.end]) {
			// The header is harmless, anything after it may be key material.
			b.WriteString(line[sp.start:sp.end] + clipMarker)
			return b.String()
		}
		b.WriteString(line[sp.start:sp.start+4] + clipMarker)
		done = sp.end
	}
	b.WriteString(line[done:])
	return b.String()
}

// snippet masks secrets, then clips the line around byte offset at.
func snippet(line string, at int) string {
	masked := maskLine(line)
	at = min(at, len(masked))
	runes := []rune(masked)
	center := utf8.RuneCountInString(masked[:at])
	start := max(0, center-snippetRunes/3)
	end := min(len(runes), start+snippetRunes)
	out := strings.TrimSpace(string(runes[start:end]))
	if start > 0 {
		out = clipMarker + out
	}
	if end < len(runes) {
		out += clipMarker
	}
	return cleanProse(out)
}

func finding(rule, file string, line int, text string) Shortcoming {
	info := ruleInfo[rule]
	return Shortcoming{Rule: rule, Severity: info.severity, File: file, Line: line, Message: info.message, Snippet: text, Hint: info.hint}
}

func allowed(line, rule string) bool {
	for _, m := range allowRE.FindAllStringSubmatch(line, -1) {
		if slices.Contains(strings.FieldsFunc(m[1], func(r rune) bool { return r == ' ' || r == ',' || r == '\t' }), rule) {
			return true
		}
	}
	return false
}

// scanFile applies every rule that covers the slash separated path name.
func scanFile(name string, data []byte) []Shortcoming {
	var found []Shortcoming
	text := !bytes.Contains(data[:min(len(data), 8000)], []byte{0})
	var lines []string
	if text {
		lines = strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	}

	base := path.Base(name)
	if base == "FORGE_CHANGE.md" || base == "RSI_REPORT.md" {
		if len(lines) == 0 || !allowed(lines[0], ruleForbiddenFile) {
			found = append(found, finding(ruleForbiddenFile, name, 1, ""))
		}
	}
	if !text {
		return found
	}

	seen := map[string]bool{}
	add := func(rule string, line, at int) {
		if line < 1 || line > len(lines) || allowed(lines[line-1], rule) {
			return
		}
		key := rule + ":" + strconv.Itoa(line)
		if seen[key] {
			return
		}
		seen[key] = true
		found = append(found, finding(rule, name, line, snippet(lines[line-1], at)))
	}

	ext := strings.ToLower(path.Ext(name))
	codeFile := slices.Contains([]string{".go", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"}, ext)
	for i, line := range lines {
		if spans := secretSpans(line, codeFile); len(spans) > 0 {
			add(ruleSecrets, i+1, spans[0].start)
		}
		if at := privateNetworkAt(line, codeFile); at >= 0 {
			add(rulePrivateNetwork, i+1, at)
		}
	}

	switch ext {
	case ".md", ".mdx":
		for _, n := range markdownProse(lines) {
			add(ruleProse, n, proseAt(lines[n-1]))
		}
	case ".go", ".ts", ".tsx":
		ui := isUICopy(name)
		models := modelScope(name)
		if !ui && !models {
			break
		}
		var literals []literal
		var code []string
		if ext == ".go" {
			literals = goLiterals(data)
		} else {
			literals, code = lexTS(string(data))
		}
		for _, lit := range literals {
			if ui && hasProse(lit.text) {
				add(ruleProse, lit.line, max(0, proseAt(lineAt(lines, lit.line))))
			}
			if m := modelRE.FindString(lit.text); models && m != "" {
				add(ruleModelSlug, lit.line, max(0, strings.Index(lineAt(lines, lit.line), m)))
			}
		}
		for i, c := range code {
			if ui && codeHasProse(c) {
				add(ruleProse, i+1, max(0, proseAt(lineAt(lines, i+1))))
			}
		}
	}
	return found
}

func lineAt(lines []string, n int) string {
	if n < 1 || n > len(lines) {
		return ""
	}
	return lines[n-1]
}

// privateNetworkAt returns the offset of the first private address or host in
// line, or -1.
func privateNetworkAt(line string, codeFile bool) int {
	for _, m := range ipv4RE.FindAllStringIndex(line, -1) {
		rest := line[m[1]:]
		if m[0] > 0 && line[m[0]-1] == '.' || len(rest) > 1 && rest[0] == '.' && isDigit(rest[1]) {
			continue
		}
		addr, err := netip.ParseAddr(line[m[0]:m[1]])
		if err != nil || !addr.Is4() || !addr.IsPrivate() || isWholeRange(line[m[0]:m[1]], rest) {
			continue
		}
		return m[0]
	}
	for _, m := range hostRE.FindAllStringIndex(line, -1) {
		// A TOML table header such as a named profile is not a host.
		if strings.TrimSpace(line) == "["+line[m[0]:m[1]]+"]" {
			continue
		}
		rest := line[m[1]:]
		if rest != "" && (rest[0] == '(' || rest[0] == '-' || rest[0] == '_') {
			continue
		}
		if len(rest) > 1 && rest[0] == '.' && isWordByte(rest[1]) {
			continue
		}
		// In source code a bare dotted name is usually a field access.
		if codeFile && !quotedOrComment(line[:m[0]]) {
			continue
		}
		return m[0]
	}
	return -1
}

// isWholeRange reports a CIDR that names an entire private block, which is a
// definition and not a leak.
func isWholeRange(addr, rest string) bool {
	for _, p := range []netip.Prefix{
		netip.PrefixFrom(netip.AddrFrom4([4]byte{10}), 8),
		netip.PrefixFrom(netip.AddrFrom4([4]byte{172, 16}), 12),
		netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 168}), 16),
	} {
		if addr == p.Addr().String() && strings.HasPrefix(rest, "/"+strconv.Itoa(p.Bits())) {
			return true
		}
	}
	return false
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func isWordByte(b byte) bool {
	return isDigit(b) || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_'
}

func quotedOrComment(prefix string) bool {
	return strings.Contains(prefix, "//") ||
		strings.Count(prefix, `"`)%2 == 1 || strings.Count(prefix, "'")%2 == 1 || strings.Count(prefix, "`")%2 == 1
}

// threeDotsAt finds a literal ellipsis, ignoring Go package patterns.
func threeDotsAt(s string) int {
	dots := strings.Repeat(".", 3)
	for from := 0; ; {
		i := strings.Index(s[from:], dots)
		if i < 0 {
			return -1
		}
		i += from
		if i == 0 || s[i-1] != '/' {
			return i
		}
		from = i + len(dots)
	}
}

const forbiddenGlyphs = "\u2014\u2013\u2026"

func hasProse(s string) bool {
	return strings.ContainsAny(s, forbiddenGlyphs) || threeDotsAt(s) >= 0
}

func proseAt(line string) int {
	if i := strings.IndexAny(line, forbiddenGlyphs); i >= 0 {
		return i
	}
	return max(0, threeDotsAt(line))
}

// codeHasProse checks TSX outside of strings and comments, where JSX text lives.
// Three dots count only when they cannot be a spread or rest operator.
func codeHasProse(code string) bool {
	if strings.ContainsAny(code, forbiddenGlyphs) {
		return true
	}
	dots := strings.Repeat(".", 3)
	for from := 0; ; {
		i := strings.Index(code[from:], dots)
		if i < 0 {
			return false
		}
		i += from
		before, _ := utf8.DecodeLastRuneInString(code[:i])
		after := code[i+len(dots):]
		if unicode.IsLetter(before) || unicode.IsDigit(before) ||
			after == "" && strings.TrimSpace(code[:i]) != "" || after != "" && strings.ContainsRune(" <", rune(after[0])) {
			return true
		}
		from = i + len(dots)
	}
}

var inlineCodeRE = regexp.MustCompile("``[^`]*``|`[^`]*`")

// markdownProse returns the lines that break the copy law outside of fenced
// blocks and inline code.
func markdownProse(lines []string) []int {
	var found []int
	fence := ""
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " \t>")
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]+" \t") == "" {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:len(trimmed)-len(strings.TrimLeft(trimmed, trimmed[:1]))]
			continue
		}
		if hasProse(inlineCodeRE.ReplaceAllString(line, "")) {
			found = append(found, i+1)
		}
	}
	return found
}

// isUICopy reports whether string literals of the file are user facing.
func isUICopy(name string) bool {
	if isTestFile(name) {
		return false
	}
	if strings.HasSuffix(name, ".go") {
		return strings.HasPrefix(name, "internal/tui/") || strings.HasPrefix(name, "cmd/pantheon/")
	}
	return strings.HasPrefix(name, "web/src/")
}

func isTestFile(name string) bool {
	return strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, ".test.ts") ||
		strings.HasSuffix(name, ".test.tsx") || slices.Contains(strings.Split(name, "/"), "testdata")
}

// modelScope reports whether the model ID rule covers the file. Config packages
// and chart values are where model IDs belong.
func modelScope(name string) bool {
	if isTestFile(name) {
		return false
	}
	for _, prefix := range []string{"internal/config/", "internal/serverconfig/", "charts/"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return !strings.HasSuffix(name, ".config.ts")
}

type literal struct {
	line int
	text string
}

// goLiterals returns the string literals of Go source, one entry per line.
func goLiterals(src []byte) []literal {
	var out []literal
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s goscanner.Scanner
	s.Init(file, src, nil, 0)
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok != token.STRING {
			continue
		}
		value, err := strconv.Unquote(lit)
		if err != nil {
			continue
		}
		line := file.Line(pos)
		if !strings.HasPrefix(lit, "`") {
			out = append(out, literal{line, value})
			continue
		}
		for i, part := range strings.Split(value, "\n") {
			out = append(out, literal{line + i, part})
		}
	}
}

// lexTS splits TypeScript source into string literal contents and, per line,
// the remaining code with comments removed. It is a heuristic lexer that knows
// enough about comments, quotes, templates and regular expressions.
func lexTS(src string) (literals []literal, code []string) {
	var cur, str strings.Builder
	line := 1
	inTemplate := false
	var braces []int // open brace depth of each template expression
	var last byte    // last significant code byte

	flush := func() {
		if str.Len() > 0 {
			literals = append(literals, literal{line, str.String()})
			str.Reset()
		}
	}
	newline := func() {
		flush()
		code = append(code, cur.String())
		cur.Reset()
		line++
	}
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '\n' {
			newline()
			continue
		}
		if inTemplate {
			switch {
			case c == '\\' && i+1 < len(src) && src[i+1] != '\n':
				str.WriteString(src[i : i+2])
				i++
			case c == '`':
				flush()
				inTemplate, last = false, '"'
			case c == '$' && i+1 < len(src) && src[i+1] == '{':
				flush()
				inTemplate, last = false, '{'
				braces = append(braces, 0)
				i++
			default:
				str.WriteByte(c)
			}
			continue
		}
		next := byte(0)
		if i+1 < len(src) {
			next = src[i+1]
		}
		switch {
		case c == '/' && next == '/':
			for i+1 < len(src) && src[i+1] != '\n' {
				i++
			}
			continue
		case c == '/' && next == '*':
			for i += 2; i < len(src) && !(src[i] == '*' && i+1 < len(src) && src[i+1] == '/'); i++ {
				if src[i] == '\n' {
					newline()
				}
			}
			i++
			continue
		case c == '/' && (last == 0 || strings.IndexByte("(,=:[!&|?{;", last) >= 0):
			if end := closing(src, i, '/'); end > 0 {
				i, last = end, '"'
				continue
			}
		case c == '\'' || c == '"':
			// A quote without a partner on its line is an apostrophe in JSX text.
			if end := closing(src, i, c); end > 0 {
				str.WriteString(src[i+1 : end])
				flush()
				cur.WriteString(`""`)
				i, last = end, '"'
				continue
			}
		case c == '`':
			inTemplate = true
			cur.WriteString(`""`)
			continue
		case c == '{' && len(braces) > 0:
			braces[len(braces)-1]++
		case c == '}' && len(braces) > 0:
			if braces[len(braces)-1] == 0 {
				braces = braces[:len(braces)-1]
				inTemplate = true
				continue
			}
			braces[len(braces)-1]--
		}
		cur.WriteByte(c)
		if c != ' ' && c != '\t' && c != '\r' {
			last = c
		}
	}
	newline()
	return literals, code
}

// closing finds the unescaped partner of the delimiter at src[i] on the same
// line, or returns -1.
func closing(src string, i int, delim byte) int {
	class := false
	for j := i + 1; j < len(src) && src[j] != '\n'; j++ {
		switch {
		case src[j] == '\\':
			j++
		case delim == '/' && src[j] == '[':
			class = true
		case delim == '/' && src[j] == ']':
			class = false
		case src[j] == delim && !class:
			return j
		}
	}
	return -1
}

var skipDirs = []string{".git", "node_modules", "dist", "vendor", "testdata"}

// listFiles returns the tracked files of repo, or walks the tree without git.
func listFiles(ctx context.Context, repo string) ([]string, error) {
	out, err := runCommand(ctx, gitTimeout, repo, "git", "ls-files", "-z")
	if err == nil {
		return strings.FieldsFunc(out, func(r rune) bool { return r == 0 }), nil
	}
	var files []string
	err = filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != repo && slices.Contains(skipDirs, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(repo, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	return files, err
}

// scanRepo runs the hygiene rules and returns the findings and file count.
func scanRepo(ctx context.Context, repo string) ([]Shortcoming, int, error) {
	files, err := listFiles(ctx, repo)
	if err != nil {
		return nil, 0, err
	}
	var found []Shortcoming
	scanned := 0
	for _, name := range files {
		if err := ctx.Err(); err != nil {
			return found, scanned, err
		}
		full := filepath.Join(repo, filepath.FromSlash(name))
		info, err := os.Lstat(full)
		if os.IsNotExist(err) {
			continue // deleted but not yet staged
		}
		if err != nil {
			return found, scanned, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		var data []byte
		if info.Size() <= maxScanBytes {
			if data, err = os.ReadFile(full); err != nil {
				return found, scanned, err
			}
			scanned++
		}
		found = append(found, scanFile(name, data)...)
	}
	return found, scanned, nil
}
