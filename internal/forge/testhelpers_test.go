package forge

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func newTestForge(t *testing.T) (*Manager, *brain.Store) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "pantheon.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := NewManager(store, filepath.Join(tmp, "repos"), "", logger)
	return mgr, store
}
