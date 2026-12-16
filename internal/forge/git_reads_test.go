package forge

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestGitReadToolsBoundOutputAndLeaveRefsUnchanged(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "state.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	m := NewManager(store, filepath.Join(dir, "repos"), "", nil)
	if _, err := m.GitLog(ctx, "missing", 1); err == nil {
		t.Fatal("read from a repository that does not exist")
	}
	repo, _ := m.RepoPath("missing")
	if _, err := os.Stat(repo); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read created a repository: %v", err)
	}
	fakeSecret := "sk-" + strings.Repeat("q", 30)
	ch := &brain.ForgeChange{ID: "big", SpaceID: "demo", Status: brain.ForgeStatusReady, Title: "Add the large sample text file", Files: map[string]string{
		"large.txt": fakeSecret + "\n" + strings.Repeat("Sample text\n", 5000),
	}}
	if err := store.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	landed, err := m.LandChange(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func() (string, error){
		"read": func() (string, error) { return m.GitRead(ctx, "demo", "large.txt", "") },
		"show": func() (string, error) { return m.GitShow(ctx, "demo", "main") },
	} {
		t.Run(name, func(t *testing.T) {
			text, err := read()
			if err != nil || len(text) > gitReadOutputLimit || !strings.Contains(text, "[REDACTED_TOKEN]") || strings.Contains(text, fakeSecret) || !strings.Contains(text, "Git output truncated") {
				t.Fatalf("bad read: bytes=%d error=%v", len(text), err)
			}
		})
	}
	if _, err := m.GitRead(ctx, "demo", "../README.md", ""); err == nil {
		t.Fatal("accepted a path outside the Space repository")
	}
	if _, err := m.GitShow(ctx, "demo", "--quiet"); err == nil {
		t.Fatal("treated a Git option as a ref")
	}
	if head, err := m.HeadCommit(ctx, "demo"); err != nil || head != landed.Change.CommitID {
		t.Fatalf("read changed the head: %s %v", head, err)
	}
}
