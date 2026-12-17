package brain

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSaveForgeChangeNumbers(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	save := func(id, space string, want int64) *ForgeChange {
		t.Helper()
		ch := &ForgeChange{ID: id, SpaceID: space, Number: 99, DisplayID: "ignored"}
		if err := s.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
		if ch.Number != want || ch.DisplayID != fmt.Sprintf("#%d", want) {
			t.Fatalf("%s: number=%d display_id=%q, want %d", id, ch.Number, ch.DisplayID, want)
		}
		return ch
	}
	a := save("chg-a", "demo", 1)
	save("chg-b", "other", 1)
	save("chg-c", "demo", 2)
	save(a.ID, a.SpaceID, 1)
	for _, ref := range []string{"demo#1", "chg-a", a.ShortID} {
		got, err := s.GetForgeChange(ctx, ref)
		if err != nil || got.ID != a.ID || got.QualifiedDisplayID() != "demo #1" {
			t.Fatalf("%q: %+v, %v", ref, got, err)
		}
	}
	for _, ref := range []string{"#1", "1", "missing#1", "other#2"} {
		if _, err := s.GetForgeChange(ctx, ref); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("%q: expected no match, got %v", ref, err)
		}
	}
	if err := s.DeleteForgeChange(ctx, "demo#2"); err != nil {
		t.Fatal(err)
	}
	save("chg-d", "demo", 3)
}

func TestSaveForgeChangeNumbersConcurrent(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	open := func() *Store {
		t.Helper()
		s, err := OpenStore(ctx, DriverSQLite, filepath.Join(dir, "state.db"), filepath.Join(dir, "art"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	stores := []*Store{open(), open()}
	const count = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			<-start
			s, ch := stores[i%len(stores)], &ForgeChange{ID: fmt.Sprintf("chg-%d", i), SpaceID: "demo"}
			if err := s.UpsertForgeChange(ctx, ch); err != nil {
				t.Errorf("insert %q: %v", ch.ID, err)
				return
			}
			number := ch.Number
			if err := s.UpsertForgeChange(ctx, ch); err != nil || ch.Number != number {
				t.Errorf("upsert %q: number=%d, want %d, err=%v", ch.ID, ch.Number, number, err)
			}
		})
	}
	close(start)
	wg.Wait()
	for n := 1; n <= count; n++ {
		if _, err := stores[0].GetForgeChange(ctx, fmt.Sprintf("demo#%d", n)); err != nil {
			t.Errorf("missing number %d: %v", n, err)
		}
	}
}

func TestMigrateForgeNumbersBackfillsByCreation(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	for _, stmt := range []string{
		`DROP INDEX idx_forge_changes_space_number`,
		`ALTER TABLE forge_changes DROP COLUMN number`,
		`DROP TABLE forge_change_numbers`,
	} {
		if err := s.execErr(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	for _, row := range []struct {
		id, space string
		age       time.Duration
	}{
		{"chg-late", "demo", 0},
		{"chg-b", "demo", time.Minute},
		{"chg-a", "demo", time.Minute},
		{"chg-other", "other", 0},
	} {
		if err := s.execErr(ctx, `INSERT INTO forge_changes (id, space_id, title, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			row.id, row.space, row.id, now.Add(-row.age), now); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := s.migrate(ctx); err != nil {
			t.Fatal(err)
		}
		for ref, id := range map[string]string{"demo#1": "chg-a", "demo#2": "chg-b", "demo#3": "chg-late", "other#1": "chg-other"} {
			got, err := s.GetForgeChange(ctx, ref)
			if err != nil || got.ID != id {
				t.Fatalf("%s: %+v, %v, want %s", ref, got, err, id)
			}
		}
	}
	ch := &ForgeChange{ID: "chg-new", SpaceID: "demo"}
	if err := s.UpsertForgeChange(ctx, ch); err != nil || ch.Number != 4 {
		t.Fatalf("insert after migration: %+v, %v", ch, err)
	}
}
