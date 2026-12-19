package workflow

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/runtime"
)

// checkedRuleSensor names the verdict for Brain checked rules run inside the build loop.
const checkedRuleSensor = "checked_rules"

const (
	maxRuleFiles     = 200
	maxRuleFileBytes = 256 << 10
)

// checkedRulesVerdict runs the Space's enabled checked rules over the changed files in the
// sandbox. Delivery runs the same evaluation later. Running it here makes a violation a
// work mistake the model repairs in the loop instead of a blocked delivery. ran is false
// when the Space has no enabled rule or nothing changed.
func (m *Manager) checkedRulesVerdict(ctx context.Context, spaceID string, h runtime.SandboxHandle, paths []string) (brain.SensorVerdict, bool) {
	if m.Brain == nil || m.Brain.Store == nil || m.Runtime == nil || len(paths) == 0 {
		return brain.SensorVerdict{}, false
	}
	rules, err := m.Brain.Store.ListCheckedRules(ctx, spaceID)
	if err != nil || !slices.ContainsFunc(rules, func(r brain.CheckedRule) bool { return r.Enabled }) {
		return brain.SensorVerdict{}, false
	}
	start := time.Now()
	files, err := m.readRuleFiles(ctx, h, paths)
	v := brain.SensorVerdict{Name: checkedRuleSensor, Passed: true, Status: "passed", StartedAt: start.UTC()}
	if err != nil {
		v.Passed, v.Status, v.ExitCode = false, "failed", 1
		v.Output = "Could not read the changed files for the checked rules: " + err.Error()
		v.DurationMs = time.Since(start).Milliseconds()
		return v, true
	}
	results := brain.EvaluateCheckedRules(rules, files, func(cctx context.Context, command string) (int, string, error) {
		return runCheckedRuleCommand(cctx, command, files)
	})
	var lines []string
	passed := 0
	for _, r := range results {
		if r.Passed {
			passed++
			lines = append(lines, "[PASS] "+r.Title)
			continue
		}
		v.Passed = false
		line := "[FAIL] " + r.Title
		if r.Detail != "" {
			line += ": " + r.Detail
		}
		lines = append(lines, line)
	}
	if !v.Passed {
		v.Status, v.ExitCode = "failed", 1
	}
	total := len(results)
	v.PassCount, v.TotalCount = &passed, &total
	v.Output = strings.Join(lines, "\n")
	v.DurationMs = time.Since(start).Milliseconds()
	return v, true
}

// readRuleFiles reads changed files from the sandbox. A missing path maps to an empty
// string, the same shape delivery uses for deleted files.
func (m *Manager) readRuleFiles(ctx context.Context, h runtime.SandboxHandle, paths []string) (map[string]string, error) {
	var clean []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "..") || forge.IsProcessFile(p) || slices.Contains(clean, p) {
			continue
		}
		clean = append(clean, p)
		if len(clean) == maxRuleFiles {
			break
		}
	}
	files := make(map[string]string, len(clean))
	if len(clean) == 0 {
		return files, nil
	}
	var script strings.Builder
	for i, p := range clean {
		fmt.Fprintf(&script, "f=%s; if [ -f \"$f\" ] && [ $(wc -c <\"$f\") -le %d ]; then printf '%d:'; base64 <\"$f\" | tr -d '\\n'; echo; else echo '%d:-'; fi\n", shellSingleQuote(p), maxRuleFileBytes, i, i)
	}
	res, err := m.execSh(ctx, h, 30*time.Second, script.String())
	if err != nil {
		return nil, err
	}
	for line := range strings.SplitSeq(res.Stdout, "\n") {
		idx, body, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		var i int
		if _, err := fmt.Sscanf(idx, "%d", &i); err != nil || i < 0 || i >= len(clean) {
			continue
		}
		if body == "-" {
			files[clean[i]] = ""
			continue
		}
		data, err := base64.StdEncoding.DecodeString(body)
		if err != nil {
			return nil, fmt.Errorf("decode %s: %w", clean[i], err)
		}
		files[clean[i]] = string(data)
	}
	return files, nil
}

// sandboxChangedPaths lists files changed against base plus untracked files in the checkout.
func (m *Manager) sandboxChangedPaths(ctx context.Context, h runtime.SandboxHandle, base string) []string {
	ref := strings.TrimSpace(base)
	if ref == "" {
		ref = "HEAD"
	}
	res, err := m.execSh(ctx, h, 20*time.Second, "git -c safe.directory='*' diff --name-only "+shellSingleQuote(ref)+" -- 2>/dev/null; git -c safe.directory='*' ls-files --others --exclude-standard 2>/dev/null")
	if err != nil {
		return nil
	}
	var out []string
	for line := range strings.SplitSeq(res.Stdout, "\n") {
		if line = strings.TrimSpace(line); line != "" && !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	return out
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
