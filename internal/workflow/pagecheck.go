package workflow

import (
	"context"
	"fmt"
	"html"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/runtime"
)

// The page check opens the page a preview advertises in a real browser and reads what the
// user would see. Passing tests prove the server. This proves the page.

const (
	pageCheckSensor = "page"
	noBrowser       = "no browser to check with"
)

// pageCheckResult is the last check of the page an agent advertised.
type pageCheckResult struct {
	Passed bool
	Reason string
	URL    string
	Took   time.Duration
}

// pageChecks remembers the page each agent advertised, the URL a browser can open.
type pageChecks struct{ byAgent sync.Map }

var (
	pageTags     = regexp.MustCompile(`(?s)<(script|style|head)\b.*?</(script|style|head)>|<[^>]+>`)
	pageSpace    = regexp.MustCompile(`\s+`)
	pageTemplate = regexp.MustCompile(`\{\{.*?\}\}|\{%.*?%\}|<%.*?%>`)
)

// evaluatePage judges the DOM a browser produced and the HTTP status of the page, 0 when the
// page is a file. It returns a reason only when the page is broken.
func evaluatePage(dom string, status int) (ok bool, reason string) {
	if status != 0 && (status < 200 || status > 299) {
		return false, fmt.Sprintf("the page answers HTTP %d", status)
	}
	text := strings.TrimSpace(pageSpace.ReplaceAllString(html.UnescapeString(pageTags.ReplaceAllString(dom, " ")), " "))
	if text == "" {
		return false, "the page is blank"
	}
	if loc := pageTemplate.FindString(text); loc != "" {
		return false, "the page shows template text such as " + clipPage(loc, 40) + ". Publish a dynamic preview of the running server instead of the template file"
	}
	low := strings.ToLower(text)
	for _, marker := range []string{"cannot get /", "404 page not found", "internal server error", "this site can't be reached", "err_connection_refused"} {
		if strings.Contains(low, marker) {
			return false, "the page shows an error: " + marker
		}
	}
	return true, ""
}

func clipPage(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// runPageCheck opens pageURL with the browser of the worker image. The first line of its
// output is the HTTP status for a served page and 0 for a file.
func (m *Manager) runPageCheck(ctx context.Context, h runtime.SandboxHandle, pageURL string) pageCheckResult {
	start := time.Now()
	res := pageCheckResult{URL: pageURL}
	if m.Runtime == nil || strings.TrimSpace(pageURL) == "" {
		res.Passed, res.Reason = true, noBrowser
		return res
	}
	script := `set -u
bin="${CHROME_BIN:-}"
if [ -z "$bin" ]; then
  for candidate in chromium-browser chromium google-chrome; do
    if command -v "$candidate" >/dev/null 2>&1; then bin=$(command -v "$candidate"); break; fi
  done
fi
[ -n "$bin" ] || exit 127
code=0
case "$1" in http*) code=$(curl -s -o /dev/null -m 10 -w '%{http_code}' "$1" || echo 0) ;; esac
echo "$code"
"$bin" --headless --no-sandbox --disable-gpu --disable-dev-shm-usage --allow-file-access-from-files --virtual-time-budget=5000 --dump-dom "$1" 2>/dev/null
`
	out, err := m.Runtime.Exec(ctx, h, []string{"sh", "-c", script, "_", pageURL}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 45 * time.Second})
	res.Took = time.Since(start)
	if err != nil || out.ExitCode == 127 {
		// A worker without a browser cannot judge the page, so it neither passes nor fails it.
		res.Passed, res.Reason = true, noBrowser
		return res
	}
	first, dom, _ := strings.Cut(out.Stdout, "\n")
	status := 0
	fmt.Sscanf(strings.TrimSpace(first), "%d", &status)
	res.Passed, res.Reason = evaluatePage(dom, status)
	return res
}

// pageVerdict opens the page the agent advertised, now, and returns what a browser saw. It
// exists only for an agent that advertised a page.
func (m *Manager) pageVerdict(ctx context.Context, h runtime.SandboxHandle, agentID string) (brain.SensorVerdict, bool) {
	raw, ok := m.ensurePreviewState().pages.byAgent.Load(agentID)
	if !ok {
		return brain.SensorVerdict{}, false
	}
	r := m.runPageCheck(ctx, h, raw.(string))
	if r.Reason == noBrowser {
		return brain.SensorVerdict{}, false
	}
	v := brain.SensorVerdict{Name: pageCheckSensor, Passed: r.Passed, Status: "passed", DurationMs: r.Took.Milliseconds(), Output: "Opened " + r.URL + " in a browser.", StartedAt: time.Now().UTC()}
	if !r.Passed {
		v.Status, v.ExitCode, v.Reason = "failed", 1, r.Reason
		v.Output = "Opened " + r.URL + " in a browser: " + r.Reason + "."
	}
	return v, true
}

// extraVerdicts adds the checks that are not commands: the Space's checked rules over the
// changed files, and the page check. It is the one place both verification paths call.
func (m *Manager) extraVerdicts(ctx context.Context, in RunInput, h runtime.SandboxHandle, files []string, verdicts []brain.SensorVerdict, ok bool) ([]brain.SensorVerdict, bool) {
	if rv, ran := m.checkedRulesVerdict(ctx, in.ProjectID, h, files); ran {
		verdicts, ok = append(verdicts, rv), ok && rv.Passed
	}
	if pv, ran := m.pageVerdict(ctx, h, firstNonEmpty(in.RunID, h.ID)); ran {
		verdicts, ok = append(verdicts, pv), ok && pv.Passed
	}
	return verdicts, ok
}
