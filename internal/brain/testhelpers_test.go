package brain

import (
	"context"
	"path/filepath"
	"testing"
)

func forgeStateTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := OpenStore(t.Context(), DriverSQLite, filepath.Join(dir, "state.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.UpsertProject(t.Context(), &Project{ID: "test-space"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func newSpineTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := OpenStore(context.Background(), DriverSQLite, filepath.Join(dir, "spine.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
