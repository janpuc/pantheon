package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/fabric"
	"github.com/janpuc/pantheon/internal/runtime"
)

func newPreviewWorkflow(t *testing.T) (*Manager, *brain.Store, *fabric.BlobStore, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := brain.OpenStore(context.Background(), brain.DriverSQLite, filepath.Join(dir, "preview.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	blobs, err := fabric.NewBlobStore(filepath.Join(dir, "blobs"), fabric.IrohConfig{})
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}
	workDir := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(filepath.Join(workDir, "site"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"site/index.html": "<!doctype html><html><body><h1>Tool Preview</h1></body></html>",
		"site/app.js":     "console.log('tool');",
		"site/style.css":  "body { color: #22d3ee; }",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(workDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := NewManager(Manager{Brain: brain.NewEngine(store, "", ""), Runtime: &runtime.LocalRuntime{}, Blobs: blobs})
	return m, store, blobs, workDir
}

func fakeChromeScript(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-chrome")
	script := `#!/bin/sh
for arg in "$@"; do
  case "$arg" in
    --screenshot=*) out="${arg#--screenshot=}"; printf 'PNG' > "$out" ;;
  esac
done
exit 0
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPreviewToolStaticBlobScreenshotAndUpdatedEvent(t *testing.T) {
	m, store, blobs, workDir := newPreviewWorkflow(t)
	ctx := context.Background()
	in := RunInput{RunID: "agent-static", ProjectID: "space-a"}
	handle := runtime.SandboxHandle{ID: "sb-static", Driver: "local", WorkDir: workDir}
	opts := m.agentToolOptions(in, handle, "", nil)
	if opts.PublishPreview == nil {
		t.Fatal("agent tool options did not wire PublishPreview")
	}
	tools, err := agenttools.NewToolset(m.Runtime, handle, opts)
	if err != nil {
		t.Fatal(err)
	}
	out, failed, _ := tools.Dispatch(ctx, "preview", `{"kind":"static","path":"site","capture_screenshot":false}`)
	if failed || !strings.Contains(out, "/preview/agent-static/") {
		t.Fatalf("preview tool output=%q failed=%v", out, failed)
	}
	preview, err := store.GetPreview(ctx, "agent-static")
	if err != nil {
		t.Fatalf("GetPreview: %v", err)
	}
	if preview.Kind != "static" || preview.BlobHash == "" || preview.URL != "/preview/agent-static/" {
		t.Fatalf("unexpected static preview: %+v", preview)
	}
	f, _, err := blobs.Open(preview.BlobHash)
	if err != nil {
		t.Fatalf("open preview blob: %v", err)
	}
	var bundle struct {
		Files map[string]string `json:"files"`
	}
	if err := json.NewDecoder(f).Decode(&bundle); err != nil {
		t.Fatalf("decode preview blob: %v", err)
	}
	_ = f.Close()
	if bundle.Files["index.html"] != "<!doctype html><html><body><h1>Tool Preview</h1></body></html>" || bundle.Files["style.css"] == "" {
		t.Fatalf("unexpected preview bundle files: %+v", bundle.Files)
	}

	chrome := fakeChromeScript(t)
	t.Setenv("CHROME_BIN", chrome)
	out, failed, _ = tools.Dispatch(ctx, "preview", `{"kind":"static","path":"site"}`)
	if failed || !strings.Contains(out, `"screenshot_artifact_id":"artifact://`) {
		t.Fatalf("screenshot preview output=%q failed=%v", out, failed)
	}
	preview, err = store.GetPreview(ctx, "agent-static")
	if err != nil || preview.ArtifactID == "" {
		t.Fatalf("preview screenshot artifact = %+v, %v", preview, err)
	}
	art, data, err := store.ReadArtifact(ctx, preview.ArtifactID, 0, 0)
	if err != nil || art.MimeType != "image/png" || string(data) != "PNG" {
		t.Fatalf("screenshot artifact = %+v data=%q err=%v", art, data, err)
	}
	events, err := store.ListEventsAfterSeq(ctx, 0, "space-a", "agent-static", 0)
	if err != nil || len(events) != 2 || events[0].Kind != brain.EventPreviewReady || events[1].Kind != brain.EventPreviewUpdated {
		t.Fatalf("preview events = %+v, %v", events, err)
	}
}

func TestPreviewToolSkipsScreenshotWhenChromeUnavailable(t *testing.T) {
	m, store, _, workDir := newPreviewWorkflow(t)
	ctx := context.Background()
	in := RunInput{RunID: "agent-nochrome", ProjectID: "space-a"}
	handle := runtime.SandboxHandle{ID: "sb-nochrome", Driver: "local", WorkDir: workDir}
	t.Setenv("CHROME_BIN", "/bin/false")
	tools, err := agenttools.NewToolset(m.Runtime, handle, m.agentToolOptions(in, handle, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	out, failed, _ := tools.Dispatch(ctx, "preview", `{"kind":"static","path":"site"}`)
	if failed || !strings.Contains(out, "/preview/agent-nochrome/") {
		t.Fatalf("preview without chromium output=%q failed=%v", out, failed)
	}
	preview, err := store.GetPreview(ctx, "agent-nochrome")
	if err != nil || preview.BlobHash == "" || preview.ArtifactID != "" {
		t.Fatalf("preview should succeed without screenshot: %+v, %v", preview, err)
	}
}

func TestPreviewToolDynamicHoldsSandboxWithTTL(t *testing.T) {
	m, store, _, workDir := newPreviewWorkflow(t)
	ctx := context.Background()
	in := RunInput{RunID: "agent-dyn", ProjectID: "space-a"}
	handle := runtime.SandboxHandle{ID: "sb-dyn", Driver: "local", WorkDir: workDir}
	tools, err := agenttools.NewToolset(m.Runtime, handle, m.agentToolOptions(in, handle, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	out, failed, _ := tools.Dispatch(ctx, "preview", `{"kind":"dynamic","port":8123,"capture_screenshot":false}`)
	if failed || !strings.Contains(out, "/preview/agent-dyn/") {
		t.Fatalf("dynamic preview output=%q failed=%v", out, failed)
	}
	preview, err := store.GetPreview(ctx, "agent-dyn")
	if err != nil {
		t.Fatalf("GetPreview: %v", err)
	}
	if preview.Kind != "dynamic" || preview.TargetURL != "http://localhost:8123" || preview.ExpiresAt == nil {
		t.Fatalf("unexpected dynamic preview: %+v", preview)
	}
	remaining := time.Until(*preview.ExpiresAt)
	if remaining < brain.DefaultPreviewTTL-time.Minute || remaining > brain.DefaultPreviewTTL+time.Minute {
		t.Fatalf("dynamic preview TTL = %s, want about %s", remaining, brain.DefaultPreviewTTL)
	}
	var held runtime.SandboxHandle
	if err := json.Unmarshal(preview.SandboxJSON, &held); err != nil || !held.HoldForPreview || held.ID != "sb-dyn" {
		t.Fatalf("stored sandbox handle = %s, %v", preview.SandboxJSON, err)
	}
	if _, ok := m.previewHolds.Load("agent-dyn"); !ok {
		t.Fatal("dynamic preview did not record the held sandbox for run cleanup")
	}
	if _, failed, _ := tools.Dispatch(ctx, "preview", `{"kind":"dynamic","port":0}`); !failed {
		t.Fatal("dynamic preview accepted a missing port")
	}
}
