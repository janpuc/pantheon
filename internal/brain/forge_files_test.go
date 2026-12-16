package brain

import (
	"strings"
	"testing"
)

func TestForgeListCountsFilesWithANULCharacterInTheBody(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	body := "package main\n\nvar marker = \"a\x00b\"\n"
	ch := &ForgeChange{ID: "nul-change", SpaceID: "test-space", Status: ForgeStatusReady, Files: map[string]string{"main.go": body}}
	if err := s.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListForgeChangeSummaries(ctx, "test-space", ForgeStatusReady, 80)
	if err != nil {
		t.Fatalf("the list query failed on a file body with a NUL character: %v", err)
	}
	if len(rows) != 1 || rows[0].FileCount != 1 {
		t.Fatalf("unexpected file count: %+v", rows)
	}
	stored, err := s.GetForgeChange(ctx, ch.ID)
	if err != nil || stored.Files["main.go"] != body {
		t.Fatalf("the file body did not survive the round trip: %q %v", stored.Files["main.go"], err)
	}
}

func TestForgeFileCountBackfillFillsTheOlderRows(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	withFiles := &ForgeChange{ID: "count-files", SpaceID: "test-space", Status: ForgeStatusReady, Files: map[string]string{"a.go": "package a\n", "b.go": "package b\n"}}
	withDiff := &ForgeChange{ID: "count-diff", SpaceID: "test-space", Status: ForgeStatusReady, DiffText: "diff --git a/a b/a\n+a\ndiff --git a/b b/b\n+b\n"}
	for _, ch := range []*ForgeChange{withFiles, withDiff} {
		if err := s.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
	}
	// A row written by an older replica has no file count.
	if err := s.execErr(ctx, `UPDATE forge_changes SET file_count=0`); err != nil {
		t.Fatal(err)
	}
	if err := s.BackfillForgeFileCounts(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListForgeChangeSummaries(ctx, "test-space", ForgeStatusReady, 80)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, row := range rows {
		counts[row.ID] = row.FileCount
	}
	if counts["count-files"] != 2 || counts["count-diff"] != 2 {
		t.Fatalf("the backfill did not fill the file counts: %+v", counts)
	}
}

func TestForgeFileCountOfADiffWithoutFileHeaders(t *testing.T) {
	if got := diffFileCount("diff --git a/a b/a\n+a\n"); got != 1 {
		t.Fatalf("diff file count = %d", got)
	}
	if got := diffFileCount("no headers here\n"); got != 0 {
		t.Fatalf("diff file count = %d", got)
	}
	if got := countJSONKeys(`{"a.go":"x","b.go":"y"}`); got != 2 {
		t.Fatalf("json key count = %d", got)
	}
	if got := countJSONKeys(`{"a.go":"x\u0000y"}`); got != 1 {
		t.Fatalf("json key count = %d", got)
	}
	if got := countJSONKeys(`not json`); got != 0 {
		t.Fatalf("json key count = %d", got)
	}
	if !strings.Contains(string(marshalJSON(map[string]string{"a.go": "x\x00y"})), `\u0000`) {
		t.Fatal("the NUL character is not stored as an escape")
	}
}

func TestForgeListQueryNeverParsesTheStoredFileBodies(t *testing.T) {
	q := forgeChangeSummaryQuery()
	for _, forbidden := range []string{"jsonb", "json_each", "CAST(files_json", "files_json::"} {
		if strings.Contains(q, forbidden) {
			t.Fatalf("the list query parses the file bodies with %q: %s", forbidden, q)
		}
	}
	if !strings.Contains(q, "file_count") {
		t.Fatalf("the list query does not read the stored file count: %s", q)
	}
}
