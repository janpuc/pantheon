package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/runtime"
)

const maxSyncedBytes = 6144

// WorkspaceContext holds auto-detected repo rules (AGENTS.md / CLAUDE.md) and lazy-loadable skills.
type WorkspaceContext struct {
	Rules     string            `json:"rules,omitempty"`
	RulesHash string            `json:"rules_hash,omitempty"`
	Skills    map[string]string `json:"skills,omitempty"`
}

// SkillIndex returns a compact 1-line index of discovered skill names for zero-bloat prompt injection.
func (w WorkspaceContext) SkillIndex() string {
	if len(w.Skills) == 0 {
		return ""
	}
	names := make([]string, 0, len(w.Skills))
	for k := range w.Skills {
		names = append(names, k)
	}
	sort.Strings(names)
	return "Available skills (call pantheon.readSkill(name) on demand): " + strings.Join(names, ", ")
}

// ExtractWorkspaceContext detects AGENTS.md, CLAUDE.md, .github/AGENTS.md, and SKILL.md files
// under skills/*, .agents/skills/*, and /data/skills/* inside a worker sandbox.
func ExtractWorkspaceContext(ctx context.Context, rt runtime.WorkerRuntime, h runtime.SandboxHandle) WorkspaceContext {
	if rt == nil {
		return WorkspaceContext{}
	}
	script := `
for f in AGENTS.md CLAUDE.md .github/AGENTS.md; do
  if [ -f "$f" ]; then
    echo "===RULE:$f==="
    head -c 2500 "$f"
    echo ""
  fi
done
for dir in .agents/skills skills /data/skills; do
  if [ -d "$dir" ]; then
    for f in "$dir"/*/SKILL.md; do
      if [ -f "$f" ]; then
        sname="$(basename "$(dirname "$f")")"
        echo "===SKILL:$sname==="
        head -c 4096 "$f"
        echo ""
      fi
    done
  fi
done
`
	res, err := rt.Exec(ctx, h, []string{"sh", "-c", script}, runtime.ExecOpts{
		WorkDir: h.WorkDir,
		Timeout: 10 * time.Second,
	})
	if err != nil {
		return WorkspaceContext{}
	}
	return ParseWorkspaceExtract(res.Stdout)
}

// ExtractWorkspaceInstructions preserves backward-compatible string output combining rules and 1-line skill index.
func ExtractWorkspaceInstructions(ctx context.Context, rt runtime.WorkerRuntime, h runtime.SandboxHandle) string {
	wc := ExtractWorkspaceContext(ctx, rt, h)
	var parts []string
	if wc.Rules != "" {
		parts = append(parts, wc.Rules)
	}
	if idx := wc.SkillIndex(); idx != "" {
		parts = append(parts, idx)
	}
	return FormatInstructions(strings.Join(parts, "\n\n"), maxSyncedBytes)
}

// ParseWorkspaceExtract parses delimited ===RULE:...=== and ===SKILL:...=== output into WorkspaceContext.
func ParseWorkspaceExtract(raw string) WorkspaceContext {
	var ruleBuf strings.Builder
	skills := make(map[string]string)

	var mode string // "rule" or "skill"
	var curName string
	var curBody strings.Builder

	flush := func() {
		body := strings.TrimSpace(curBody.String())
		if body == "" {
			return
		}
		switch mode {
		case "rule":
			if ruleBuf.Len() > 0 {
				ruleBuf.WriteString("\n\n")
			}
			ruleBuf.WriteString("===FILE:" + curName + "===\n")
			ruleBuf.WriteString(body)
		case "skill":
			cleanName := filepath.Base(strings.TrimSpace(curName))
			if cleanName != "" && cleanName != "." && cleanName != "/" {
				skills[cleanName] = body
			}
		}
		curBody.Reset()
	}

	for _, line := range strings.Split(raw, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "===RULE:") && strings.HasSuffix(trim, "===") {
			flush()
			mode = "rule"
			curName = strings.TrimSuffix(strings.TrimPrefix(trim, "===RULE:"), "===")
			continue
		}
		if strings.HasPrefix(trim, "===SKILL:") && strings.HasSuffix(trim, "===") {
			flush()
			mode = "skill"
			curName = strings.TrimSuffix(strings.TrimPrefix(trim, "===SKILL:"), "===")
			continue
		}
		if mode != "" {
			curBody.WriteString(line)
			curBody.WriteByte('\n')
		}
	}
	flush()

	rules := FormatInstructions(ruleBuf.String(), maxSyncedBytes)
	hash := ""
	if rules != "" {
		sum := sha256.Sum256([]byte(rules))
		hash = hex.EncodeToString(sum[:8])
	}
	return WorkspaceContext{
		Rules:     rules,
		RulesHash: hash,
		Skills:    skills,
	}
}

// SyncToBrain stores a hashed reference for AGENTS.md/CLAUDE.md in the project Brain when changed,
// and caches discovered SKILL.md bodies in pantheon_meta for lazy pantheon.readSkill(name) loading.
func SyncToBrain(ctx context.Context, eng *brain.Engine, projectID string, wc WorkspaceContext) {
	if eng == nil || eng.Store == nil || strings.TrimSpace(projectID) == "" {
		return
	}
	if wc.Rules != "" && wc.RulesHash != "" {
		hashKey := "repo_rules_hash:" + projectID
		prev, _ := eng.Store.GetMeta(ctx, hashKey)
		if prev != wc.RulesHash {
			_ = eng.Store.SetMeta(ctx, hashKey, wc.RulesHash)
			_ = eng.Store.SetMeta(ctx, "repo_rules_body:"+projectID, wc.Rules)
			stmt := fmt.Sprintf("Synced repository instructions for %s (hash %s).", projectID, wc.RulesHash)
			if idx := wc.SkillIndex(); idx != "" {
				stmt += " " + idx
			}
			_ = eng.Retain(ctx, &brain.Claim{
				Scope:      "project:" + projectID,
				Layer:      brain.LayerConstraint,
				Statement:  stmt,
				Confidence: 0.95,
			})
		}
	}
	if len(wc.Skills) > 0 {
		names := make([]string, 0, len(wc.Skills))
		for name, body := range wc.Skills {
			names = append(names, name)
			_ = eng.Store.SetMeta(ctx, "skill:"+projectID+":"+name, body)
		}
		sort.Strings(names)
		_ = eng.Store.SetMeta(ctx, "skill_index:"+projectID, strings.Join(names, ","))
	}
}

// FormatInstructions trims and bounds extracted workspace instruction text.
func FormatInstructions(raw string, limit int) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if limit <= 0 {
		limit = maxSyncedBytes
	}
	if len(raw) > limit {
		raw = strings.TrimSpace(raw[:limit]) + fmt.Sprintf("\n[truncated to %d bytes]", limit)
	}
	return raw
}
