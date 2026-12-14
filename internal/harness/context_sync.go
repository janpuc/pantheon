package harness

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/runtime"
)

const maxSyncedBytes = 6144

// ExtractWorkspaceInstructions detects AGENTS.md, CLAUDE.md, and skills/*/SKILL.md
// inside a cloned worker sandbox, returning a bounded instruction block for prompt injection.
func ExtractWorkspaceInstructions(ctx context.Context, rt runtime.WorkerRuntime, h runtime.SandboxHandle) string {
	if rt == nil {
		return ""
	}
	script := `
for f in AGENTS.md CLAUDE.md .github/AGENTS.md; do
  if [ -f "$f" ]; then
    echo "===FILE:$f==="
    head -c 2500 "$f"
    echo ""
  fi
done
if [ -d skills ]; then
  for f in skills/*/SKILL.md; do
    if [ -f "$f" ]; then
      echo "===FILE:$f==="
      head -c 1200 "$f"
      echo ""
    fi
  done
fi
`
	res, err := rt.Exec(ctx, h, []string{"sh", "-c", script}, runtime.ExecOpts{
		WorkDir: h.WorkDir,
		Timeout: 10 * time.Second,
	})
	if err != nil {
		return ""
	}
	return FormatInstructions(res.Stdout, maxSyncedBytes)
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
