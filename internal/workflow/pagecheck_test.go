//go:build e2e

package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/runtime"
)

func TestEvaluatePageJudgesWhatAUserWouldSee(t *testing.T) {
	cases := []struct {
		name, dom string
		status    int
		ok        bool
		want      string
	}{
		{"real page", "<html><head><title>x</title></head><body><h1>World clock</h1><p>Kraków 12:04</p></body></html>", 200, true, ""},
		{"template text", "<html><body><h1>World clock</h1>{{range .Cities}}{{.Name}}{{end}}</body></html>", 200, false, "template text"},
		{"blank", "<html><head><script>x()</script></head><body> </body></html>", 0, false, "blank"},
		{"not found", "<html><body>404 page not found</body></html>", 200, false, "error"},
		{"bad status", "<html><body>hello</body></html>", 502, false, "HTTP 502"},
		{"script text is not content", "<html><body><script>var a = '{{x}}'</script><p>fine</p></body></html>", 200, true, ""},
	}
	for _, tc := range cases {
		ok, reason := evaluatePage(tc.dom, tc.status)
		if ok != tc.ok || !strings.Contains(reason, tc.want) {
			t.Errorf("%s: ok=%v reason=%q, want ok=%v containing %q", tc.name, ok, reason, tc.ok, tc.want)
		}
	}
}

// A static preview of a server rendered template fails the page check, and a fixed page passes.
func TestPageVerdictOpensTheAdvertisedPageInABrowser(t *testing.T) {
	m, _, _, workDir := newPreviewWorkflow(t)
	ctx := context.Background()
	in := RunInput{RunID: "agent-page", ProjectID: "space-a"}
	handle := runtime.SandboxHandle{ID: "sb-page", Driver: "local", WorkDir: workDir}
	chrome := filepath.Join(t.TempDir(), "fake-chrome")
	script := "#!/bin/sh\nfor arg in \"$@\"; do case \"$arg\" in --dump-dom) cat \"$FAKE_DOM\"; exit 0;; esac; done\nexit 0\n"
	if err := os.WriteFile(chrome, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CHROME_BIN", chrome)
	dom := filepath.Join(t.TempDir(), "dom.html")
	t.Setenv("FAKE_DOM", dom)

	if _, ran := m.pageVerdict(ctx, handle, "agent-page"); ran {
		t.Fatal("no page was advertised, so there is no page check")
	}
	tools, err := agenttools.NewToolset(m.Runtime, handle, m.agentToolOptions(in, handle, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	if out, failed, _ := tools.Dispatch(ctx, "preview", `{"kind":"static","path":"site"}`); failed {
		t.Fatalf("preview: %s", out)
	}
	_ = os.WriteFile(dom, []byte("<html><body><h1>World clock</h1>{{range .Cities}}{{.Name}}{{end}}</body></html>"), 0o644)
	v, ran := m.pageVerdict(ctx, handle, "agent-page")
	if !ran || v.Passed || v.Name != "page" || !strings.Contains(v.Reason, "template text") {
		t.Fatalf("expected a failed page check naming the template text, got %+v ran=%v", v, ran)
	}
	_ = os.WriteFile(dom, []byte("<html><body><h1>World clock</h1><p>Tokyo 20:04</p></body></html>"), 0o644)
	if v, ran = m.pageVerdict(ctx, handle, "agent-page"); !ran || !v.Passed {
		t.Fatalf("expected the fixed page to pass, got %+v", v)
	}
	verdicts, ok := m.extraVerdicts(ctx, in, handle, nil, nil, true)
	if !ok || len(verdicts) != 1 || verdicts[0].Name != "page" {
		t.Fatalf("both verification paths must carry the page check, got %+v ok=%v", verdicts, ok)
	}
}

func TestPageVerdictRejectsMissingIndexAndBrowserCrash(t *testing.T) {
	m, _, _, workDir := newPreviewWorkflow(t)
	ctx := context.Background()
	// Remove index.html leaving only about.html so /preview/<id>/ would 404.
	_ = os.Remove(filepath.Join(workDir, "site", "index.html"))
	_ = os.WriteFile(filepath.Join(workDir, "site", "about.html"), []byte("<html><body>About</body></html>"), 0o644)
	in := RunInput{RunID: "agent-noindex", ProjectID: "space-a"}
	handle := runtime.SandboxHandle{ID: "sb-noindex", Driver: "local", WorkDir: workDir}
	tools, err := agenttools.NewToolset(m.Runtime, handle, m.agentToolOptions(in, handle, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	if out, failed, _ := tools.Dispatch(ctx, "preview", `{"kind":"static","path":"site"}`); failed {
		t.Fatalf("preview: %s", out)
	}
	v, ran := m.pageVerdict(ctx, handle, "agent-noindex")
	if !ran || v.Passed || !strings.Contains(v.Reason, "no index.html") {
		t.Fatalf("expected missing index.html failure, got %+v ran=%v", v, ran)
	}
	// Restore index.html and point CHROME_BIN at a crashing binary (exit 2, not 127).
	_ = os.WriteFile(filepath.Join(workDir, "site", "index.html"), []byte("<html><body>Hello</body></html>"), 0o644)
	if out, failed, _ := tools.Dispatch(ctx, "preview", `{"kind":"static","path":"site"}`); failed {
		t.Fatalf("preview: %s", out)
	}
	crashChrome := filepath.Join(t.TempDir(), "crash-chrome")
	_ = os.WriteFile(crashChrome, []byte("#!/bin/sh\nexit 2\n"), 0o755)
	t.Setenv("CHROME_BIN", crashChrome)
	v, ran = m.pageVerdict(ctx, handle, "agent-noindex")
	if !ran || v.Passed {
		t.Fatalf("crashing browser must fail verification rather than silently omit it: %+v ran=%v", v, ran)
	}
}
