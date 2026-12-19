package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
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
	// SkillPaths maps a skill name to its SKILL.md path inside the sandbox.
	SkillPaths map[string]string `json:"skill_paths,omitempty"`
}

// SkillGuide lists discovered skills with their descriptions and the path to read, for
// agents that can run commands in the sandbox. Empty when no skill was found.
func (w WorkspaceContext) SkillGuide() string {
	if len(w.Skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Skills in the sandbox. Before work a skill covers, read its SKILL.md with run (cat <path>) and follow it. Skip skills that do not fit the brief.")
	for _, name := range slices.Sorted(maps.Keys(w.Skills)) {
		path := w.SkillPaths[name]
		if path == "" {
			continue
		}
		line := "\n- " + name
		if desc := skillDescription(w.Skills[name]); desc != "" {
			line += ": " + desc
		}
		b.WriteString(line + " (" + path + ")")
	}
	return b.String()
}

// skillDescription reads the description field of SKILL.md front matter, including folded values.
func skillDescription(body string) string {
	lines := strings.Split(body, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for i := 1; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "---" {
			return ""
		}
		value, ok := strings.CutPrefix(line, "description:")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if value != "" && value != ">" && value != ">-" && value != "|" && value != "|-" {
			return truncateSkillDescription(strings.Trim(value, `"'`))
		}
		var parts []string
		for _, next := range lines[i+1:] {
			if next == "" || (next[0] != ' ' && next[0] != '\t') {
				break
			}
			parts = append(parts, strings.TrimSpace(next))
		}
		return truncateSkillDescription(strings.Join(parts, " "))
	}
	return ""
}

func truncateSkillDescription(s string) string {
	runes := []rune(s)
	if len(runes) <= 320 {
		return s
	}
	return string(runes[:320])
}

// SkillIndex returns a compact 1-line index of discovered skill names for zero-bloat prompt injection.
func (w WorkspaceContext) SkillIndex() string {
	if len(w.Skills) == 0 {
		return ""
	}
	return "Available skills (call pantheon.readSkill(name) on demand): " + strings.Join(slices.Sorted(maps.Keys(w.Skills)), ", ")
}

const extractScript = `
for f in AGENTS.md CLAUDE.md .github/AGENTS.md; do
  [ -f "$f" ] && { echo "===RULE:$f==="; head -c 2500 "$f"; echo ""; }
done
for dir in .agents/skills skills /data/skills /opt/pantheon/skills; do
  [ -d "$dir" ] || continue
  for f in "$dir"/*/SKILL.md; do
    [ -f "$f" ] && { echo "===SKILL:$(dirname "$f")==="; head -c 4096 "$f"; echo ""; }
  done
done
`

// ExtractWorkspaceContext detects AGENTS.md, CLAUDE.md, .github/AGENTS.md, and SKILL.md files
// under skills/*, .agents/skills/*, /data/skills/* and /opt/pantheon/skills/* inside a worker sandbox.
func ExtractWorkspaceContext(ctx context.Context, rt runtime.WorkerRuntime, h runtime.SandboxHandle) WorkspaceContext {
	if rt == nil {
		return WorkspaceContext{}
	}
	res, err := rt.Exec(ctx, h, []string{"sh", "-c", extractScript}, runtime.ExecOpts{
		WorkDir: h.WorkDir,
		Timeout: 10 * time.Second,
	})
	if err != nil {
		return WorkspaceContext{}
	}
	return ParseWorkspaceExtract(res.Stdout)
}

// ParseWorkspaceExtract parses delimited ===RULE:...=== and ===SKILL:...=== output into WorkspaceContext.
func ParseWorkspaceExtract(raw string) WorkspaceContext {
	var ruleBuf, curBody strings.Builder
	skills := make(map[string]string)
	paths := make(map[string]string)
	var mode, curName string

	flush := func() {
		body := strings.TrimSpace(curBody.String())
		curBody.Reset()
		if body == "" {
			return
		}
		if mode == "rule" {
			if ruleBuf.Len() > 0 {
				ruleBuf.WriteString("\n\n")
			}
			ruleBuf.WriteString("===FILE:" + curName + "===\n" + body)
		} else if mode == "skill" {
			dir := strings.TrimSpace(curName)
			if name := filepath.Base(dir); name != "" && name != "." && name != "/" {
				if _, seen := skills[name]; seen {
					// The first directory in search order wins, so a repository skill shadows a baked one.
					return
				}
				skills[name] = body
				if strings.Contains(dir, "/") {
					paths[name] = dir + "/SKILL.md"
				}
			}
		}
	}

	for line := range strings.SplitSeq(raw, "\n") {
		trim := strings.TrimSpace(line)
		if inner, ok := strings.CutSuffix(trim, "==="); ok {
			if name, ok := strings.CutPrefix(inner, "===RULE:"); ok {
				flush()
				mode, curName = "rule", name
				continue
			}
			if name, ok := strings.CutPrefix(inner, "===SKILL:"); ok {
				flush()
				mode, curName = "skill", name
				continue
			}
		}
		if mode != "" {
			curBody.WriteString(line)
			curBody.WriteByte('\n')
		}
	}
	flush()

	rules := FormatInstructions(ruleBuf.String(), maxSyncedBytes)
	var hash string
	if rules != "" {
		sum := sha256.Sum256([]byte(rules))
		hash = hex.EncodeToString(sum[:8])
	}
	if len(paths) == 0 {
		paths = nil
	}
	return WorkspaceContext{Rules: rules, RulesHash: hash, Skills: skills, SkillPaths: paths}
}

// SyncToBrain stores a hashed reference for AGENTS.md/CLAUDE.md in the project Brain when changed,
// and caches discovered SKILL.md bodies in pantheon_meta for lazy pantheon.readSkill(name) loading.
func SyncToBrain(ctx context.Context, eng *brain.Engine, projectID string, wc WorkspaceContext) {
	if eng == nil || eng.Store == nil || strings.TrimSpace(projectID) == "" {
		return
	}
	if wc.Rules != "" && wc.RulesHash != "" {
		hashKey := "repo_rules_hash:" + projectID
		if prev, _ := eng.Store.GetMeta(ctx, hashKey); prev != wc.RulesHash {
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
		for name, body := range wc.Skills {
			_ = eng.Store.SetMeta(ctx, "skill:"+projectID+":"+name, body)
		}
		_ = eng.Store.SetMeta(ctx, "skill_index:"+projectID, strings.Join(slices.Sorted(maps.Keys(wc.Skills)), ","))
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
