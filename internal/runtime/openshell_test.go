package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenShellValidationAndTLSConfig(t *testing.T) {
	if _, err := NewOpenShellRuntime("", "", "ai", "img"); err == nil {
		t.Fatalf("expected error on empty openshell address")
	}
	// Verify TLS cert dir discovery does not panic and validates missing certs gracefully.
	tmp := t.TempDir()
	rt, err := NewOpenShellRuntimeWithTLS("127.0.0.1:8080", "tok", tmp, "ai", "ghcr.io/janpuc/pantheon-worker:v0.2.1")
	if err != nil {
		t.Fatalf("NewOpenShellRuntimeWithTLS: %v", err)
	}
	if rt.Driver() != "openshell" {
		t.Fatalf("expected driver openshell, got %q", rt.Driver())
	}
	_ = os.WriteFile(filepath.Join(tmp, "ca.crt"), []byte("dummy"), 0o600)
}
