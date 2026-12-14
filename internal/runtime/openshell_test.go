package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenShellValidationAndTLSConfig(t *testing.T) {
	if _, err := NewOpenShellRuntime("", "", "default", "img"); err == nil {
		t.Fatalf("expected error on empty openshell address")
	}
	// Verify TLS cert dir discovery does not panic and validates missing certs gracefully.
	tmp := t.TempDir()
	rt, err := NewOpenShellRuntimeWithTLS("127.0.0.1:8080", "tok", tmp, "default", "ghcr.io/janpuc/pantheon-worker:v0.3.1")
	if err != nil {
		t.Fatalf("NewOpenShellRuntimeWithTLS: %v", err)
	}
	if rt.Driver() != "openshell" {
		t.Fatalf("expected driver openshell, got %q", rt.Driver())
	}
	_ = os.WriteFile(filepath.Join(tmp, "ca.crt"), []byte("dummy"), 0o600)
}

func TestOpenShellLiveSmoke(t *testing.T) {
	addr := os.Getenv("PANTHEON_OPENSHELL_LIVE_ADDR")
	tlsDir := os.Getenv("PANTHEON_OPENSHELL_LIVE_TLS_DIR")
	if addr == "" {
		t.Skip("set PANTHEON_OPENSHELL_LIVE_ADDR to run live OpenShell gateway smoke test")
	}
	img := os.Getenv("PANTHEON_OPENSHELL_LIVE_IMAGE")
	if img == "" {
		img = "ghcr.io/janpuc/pantheon-worker:v0.3.1"
	}
	rt, err := NewOpenShellRuntimeWithTLS(addr, "", tlsDir, "default", img)
	if err != nil {
		t.Fatalf("NewOpenShellRuntimeWithTLS: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	h, err := rt.Create(ctx, SandboxSpec{
		RunID:     "live-smoke-01",
		ProjectID: "openshell-verify",
		Namespace: "ai",
		Image:     img,
	})
	if err != nil {
		t.Fatalf("Create sandbox failed: %v", err)
	}
	defer func() {
		dctx, dcancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer dcancel()
		if derr := rt.Destroy(dctx, h); derr != nil {
			t.Errorf("Destroy sandbox %s failed: %v", h.ID, derr)
		}
	}()
	t.Logf("Created OpenShell sandbox %s (workdir=%s)", h.ID, h.WorkDir)

	res, err := rt.Exec(ctx, h, []string{"sh", "-c", "id && go version && mise --version && which code-intel gopls rg fd jq"}, ExecOpts{Timeout: 30 * time.Second})
	t.Logf("Exec exit=%d dur=%dms err=%v\nSTDOUT:\n%s\nSTDERR:\n%s", res.ExitCode, res.DurationMs, err, res.Stdout, res.Stderr)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec failed: err=%v exit=%d stderr=%s", err, res.ExitCode, res.Stderr)
	}
}
