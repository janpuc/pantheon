package forge

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"modernc.org/sqlite"
)

var forgeWriteCancels sync.Map

var registerCancelForgeWrite = sync.OnceValue(func() error {
	return sqlite.RegisterScalarFunction("cancel_forge_write", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if cancel, ok := forgeWriteCancels.Load(args[0]); ok {
			cancel.(context.CancelFunc)()
		}
		return nil, errors.New("injected Forge write failure")
	})
})

func TestLandAndUndoCompensateWhenRequestIsCancelled(t *testing.T) {
	if err := registerCancelForgeWrite(); err != nil {
		t.Fatal(err)
	}
	for _, undo := range []bool{false, true} {
		ctx := t.Context()
		dir := t.TempDir()
		path := filepath.Join(dir, "forge.db")
		store, err := brain.OpenStore(ctx, brain.DriverSQLite, path, filepath.Join(dir, "art"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		m := NewManager(store, filepath.Join(dir, "repos"), "", nil)
		ch := &brain.ForgeChange{ID: brain.NewID(), SpaceID: "compensation", Status: brain.ForgeStatusReady, Files: map[string]string{"sample.txt": "new content"}}
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
		if _, err := m.EnsureRepo(ctx, ch.SpaceID); err != nil {
			t.Fatal(err)
		}
		if undo {
			if _, err := m.LandChange(ctx, ch.ID); err != nil {
				t.Fatal(err)
			}
		}
		before, err := m.HeadCommit(ctx, ch.SpaceID)
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if _, err := db.ExecContext(ctx, `CREATE TRIGGER reject_forge_state BEFORE UPDATE OF status ON forge_changes BEGIN SELECT cancel_forge_write(NEW.id); END`); err != nil {
			t.Fatal(err)
		}
		request, cancel := context.WithCancel(ctx)
		forgeWriteCancels.Store(ch.ID, cancel)
		if undo {
			_, err = m.UndoChange(request, ch.ID)
		} else {
			_, err = m.LandChange(request, ch.ID)
		}
		forgeWriteCancels.Delete(ch.ID)
		if err == nil || request.Err() == nil {
			t.Errorf("undo=%v: requested compensation was not triggered: %v", undo, err)
		}
		cancel()
		after, err := m.HeadCommit(ctx, ch.SpaceID)
		if err != nil || after != before {
			t.Errorf("undo=%v: main was not restored: before=%q after=%q err=%v", undo, before, after, err)
		}
	}
}
