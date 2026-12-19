package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/runtime"
)

// The page check opens the exact page a preview advertises in a real browser and reads what
// the user would see. Passing tests prove the server. This proves the page.

const (
	pageCheckSensor = "page"
	noBrowser       = "no browser to check with"
)

// pageCheckResult is the verdict of opening an agent's published preview in a browser.
type pageCheckResult struct {
	Passed bool
	Reason string
	URL    string
	Took   time.Duration
}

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

// runPageCheck opens pageURL with the browser of the worker image. Missing Chromium (exit 127)
// skips the check cleanly, while a timeout or browser crash fails verification.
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
case "$1" in http*) code=$(curl -sL -o /dev/null -m 10 -w '%{http_code}' "$1" || echo 0) ;; esac
echo "$code"
"$bin" --headless --no-sandbox --disable-gpu --disable-dev-shm-usage --allow-file-access-from-files --virtual-time-budget=5000 --dump-dom "$1" 2>/dev/null
`
	out, err := m.Runtime.Exec(ctx, h, []string{"sh", "-c", script, "_", pageURL}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 45 * time.Second})
	res.Took = time.Since(start)
	if out.ExitCode == 127 {
		// A worker without a browser cannot judge the page, so it neither passes nor fails it.
		res.Passed, res.Reason = true, noBrowser
		return res
	}
	if err != nil {
		res.Passed, res.Reason = false, "the browser check failed: "+clipPage(err.Error(), 120)
		return res
	}
	first, dom, _ := strings.Cut(out.Stdout, "\n")
	status := 0
	fmt.Sscanf(strings.TrimSpace(first), "%d", &status)
	if out.ExitCode != 0 && strings.TrimSpace(dom) == "" {
		res.Passed, res.Reason = false, fmt.Sprintf("the browser exited with status %d", out.ExitCode)
		return res
	}
	res.Passed, res.Reason = evaluatePage(dom, status)
	return res
}

// pageVerdict resolves the agent's persisted preview from the database (so it survives restarts
// and holds no leaking in-memory state), verifies the exact published entry, and runs the browser.
func (m *Manager) pageVerdict(ctx context.Context, h runtime.SandboxHandle, agentID string) (brain.SensorVerdict, bool) {
	if m.Brain == nil || m.Brain.Store == nil || strings.TrimSpace(agentID) == "" {
		return brain.SensorVerdict{}, false
	}
	p, err := m.Brain.Store.GetActivePreviewForAgent(ctx, agentID, "")
	if err != nil || p == nil {
		return brain.SensorVerdict{}, false
	}
	var checkURL string
	var cleanup func()
	switch strings.ToLower(strings.TrimSpace(p.Kind)) {
	case "dynamic":
		checkURL = strings.TrimSpace(p.TargetURL)
	case "static":
		urlStr, clean, failReason := m.materializeStaticPreviewForCheck(ctx, h, p)
		if failReason != "" {
			return brain.SensorVerdict{
				Name: pageCheckSensor, Passed: false, Status: "failed", ExitCode: 1,
				Reason: failReason, Output: failReason, StartedAt: time.Now().UTC(),
			}, true
		}
		checkURL, cleanup = urlStr, clean
	}
	if cleanup != nil {
		defer cleanup()
	}
	if checkURL == "" {
		return brain.SensorVerdict{}, false
	}
	r := m.runPageCheck(ctx, h, checkURL)
	if r.Reason == noBrowser {
		return brain.SensorVerdict{}, false
	}
	displayURL := firstNonEmpty(p.URL, r.URL)
	v := brain.SensorVerdict{Name: pageCheckSensor, Passed: r.Passed, Status: "passed", DurationMs: r.Took.Milliseconds(), Output: "Opened " + displayURL + " in a browser.", StartedAt: time.Now().UTC()}
	if !r.Passed {
		v.Status, v.ExitCode, v.Reason = "failed", 1, r.Reason
		v.Output = "Opened " + displayURL + " in a browser: " + r.Reason + "."
	}
	return v, true
}

// materializeStaticPreviewForCheck unpacks the exact published static preview bundle inside the
// sandbox and requires index.html (matching /preview/{agentID}/), so a bundle missing index.html
// cannot pass verification.
func (m *Manager) materializeStaticPreviewForCheck(ctx context.Context, h runtime.SandboxHandle, p *brain.Preview) (string, func(), string) {
	if strings.TrimSpace(p.BlobHash) == "" {
		return "", nil, "the static preview has no published bundle"
	}
	blobs, err := m.previewBlobStore()
	if err != nil {
		return "", nil, ""
	}
	f, _, err := blobs.Open(p.BlobHash)
	if err != nil {
		return "", nil, "the static preview bundle could not be read"
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxStaticPreviewBytes+1))
	_ = f.Close()
	if err != nil {
		return "", nil, "the static preview bundle could not be read"
	}
	var bundle struct {
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return "", nil, "the static preview bundle is invalid"
	}
	if _, ok := bundle.Files["index.html"]; !ok {
		return "", nil, "the static preview has no index.html, so " + firstNonEmpty(p.URL, "/preview/") + " will answer 404"
	}
	if m.Runtime == nil {
		return "", nil, ""
	}
	tmpDir := path.Join("/tmp", "pantheon-pagecheck-"+brain.NewID())
	for rel, content := range bundle.Files {
		clean := path.Clean(rel)
		if clean == "." || strings.HasPrefix(clean, "..") || strings.HasPrefix(clean, "/") {
			continue
		}
		dest := path.Join(tmpDir, clean)
		cmd := []string{"sh", "-c", `mkdir -p "$(dirname "$1")" && cat > "$1"`, "_", dest}
		if res, err := m.Runtime.Exec(ctx, h, cmd, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 10 * time.Second, Stdin: strings.NewReader(content)}); err != nil || res.ExitCode != 0 {
			return "", nil, ""
		}
	}
	cleanup := func() {
		_, _ = m.Runtime.Exec(context.WithoutCancel(ctx), h, []string{"rm", "-rf", tmpDir}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 5 * time.Second})
	}
	return (&url.URL{Scheme: "file", Path: path.Join(tmpDir, "index.html")}).String(), cleanup, ""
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
