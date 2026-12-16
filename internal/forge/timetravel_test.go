package forge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/fabric"
	"k8s.io/client-go/rest"
)

func TestFreezeResumeAndCRIUCheckpoint(t *testing.T) {
	ctx := context.Background()
	mgr, store := newTestForge(t)
	blobs, err := fabric.NewBlobStore(filepath.Join(t.TempDir(), "blobs"), fabric.IrohConfig{})
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}

	// Freezing non-existent change returns sql.ErrNoRows.
	if _, err := mgr.FreezeChange(ctx, "does-not-exist", blobs, FreezeInput{StepNum: 1}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows, got %v", err)
	}

	ch := &brain.ForgeChange{
		SpaceID: "tt-space",
		Title:   "Implement payment retry",
		Summary: "Initial draft",
		Status:  brain.ForgeStatusForging,
		Files: map[string]string{
			"retry.go": "package pay\nfunc Retry() int { return 3 }\n",
		},
	}
	if _, err := mgr.SyncChange(ctx, ch); err != nil {
		t.Fatalf("SyncChange: %v", err)
	}

	if _, err := mgr.FreezeChange(ctx, ch.ID, blobs, FreezeInput{StepNum: 2}); !errors.Is(err, brain.ErrStateChanged) {
		t.Fatalf("FreezeChange accepted a running change: %v", err)
	}
	if _, err := store.GetLatestForgeCheckpoint(ctx, ch.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("FreezeChange recorded a checkpoint for a running change: %v", err)
	}
	ch.Status = brain.ForgeStatusReady
	if err := store.SaveForgeChange(ctx, ch, brain.ForgeStatusForging); err != nil {
		t.Fatal(err)
	}

	// Workspace freeze with BlobStore.
	res, err := mgr.FreezeChange(ctx, ch.ID, blobs, FreezeInput{StepNum: 2})
	if err != nil {
		t.Fatalf("FreezeChange workspace: %v", err)
	}
	if res.Change.Status != brain.ForgeStatusFrozen {
		t.Fatalf("status = %q, want frozen", res.Change.Status)
	}
	if res.Checkpoint.Kind != "workspace" || !fabric.ValidHash(res.Checkpoint.Blake3Hash) {
		t.Fatalf("unexpected checkpoint: %+v", res.Checkpoint)
	}
	if sz, ok := blobs.Has(res.Checkpoint.Blake3Hash); !ok || sz != res.Checkpoint.SizeBytes {
		t.Fatalf("expected checkpoint blob %s in BlobStore (ok=%v sz=%d)", res.Checkpoint.Blake3Hash, ok, sz)
	}

	// Simulate workspace drift while the stored change remains frozen.
	ch = res.Change
	ch.Files = map[string]string{"retry.go": "corrupted-later-edit"}
	if err := store.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatalf("UpsertForgeChange drift: %v", err)
	}

	resumed, err := mgr.ResumeChange(ctx, ch.ID)
	if err != nil {
		t.Fatalf("ResumeChange: %v", err)
	}
	if resumed.Change.Status != brain.ForgeStatusReady {
		t.Fatalf("resumed status = %q, want ready", resumed.Change.Status)
	}
	if got := resumed.Change.Files["retry.go"]; !strings.Contains(got, "return 3") {
		t.Fatalf("expected ResumeChange to restore checkpoint files, got %q", got)
	}

	// CRIU freeze against mock kubelet proxy.
	criuTar := []byte("mock-criu-tar-stream-bytes")
	kubeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(criuTar)
	}))
	defer kubeSrv.Close()

	criuRes, err := mgr.FreezeChange(ctx, ch.ID, blobs, FreezeInput{
		StepNum:       4,
		NodeName:      "k8s-node-a",
		Namespace:     "pantheon",
		PodName:       "worker-123",
		ContainerName: "worker",
		RestConfig:    &rest.Config{Host: kubeSrv.URL},
	})
	if err != nil {
		t.Fatalf("FreezeChange CRIU: %v", err)
	}
	if criuRes.Checkpoint.Kind != "criu" || criuRes.Checkpoint.SizeBytes != int64(len(criuTar)) {
		t.Fatalf("unexpected CRIU checkpoint: %+v", criuRes.Checkpoint)
	}
	var snap CheckpointSnapshot
	if err := json.Unmarshal([]byte(criuRes.Checkpoint.StateJSON), &snap); err != nil {
		t.Fatalf("unmarshal StateJSON: %v", err)
	}
	if snap.CRIUBytes != len(criuTar) || snap.Files["retry.go"] == "" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
}

func TestForkChangeTimeTravelAndAllStatuses(t *testing.T) {
	ctx := context.Background()
	mgr, store := newTestForge(t)

	src := &brain.ForgeChange{
		SpaceID: "fork-space",
		Title:   "API Gateway",
		Summary: "Base change",
		Status:  brain.ForgeStatusReady,
		Files: map[string]string{
			"gw.go": "package gw\nfunc Version() int { return 1 }\n",
		},
	}
	if _, err := mgr.SyncChange(ctx, src); err != nil {
		t.Fatalf("SyncChange src: %v", err)
	}

	// Freeze at step 2 (Version = 1).
	if _, err := mgr.FreezeChange(ctx, src.ID, nil, FreezeInput{StepNum: 2}); err != nil {
		t.Fatalf("FreezeChange step 2: %v", err)
	}

	// Advance files and freeze at step 5 (Version = 2).
	src.Files = map[string]string{
		"gw.go": "package gw\nfunc Version() int { return 2 }\n",
	}
	src.Status = brain.ForgeStatusReady
	if err := store.UpsertForgeChange(ctx, src); err != nil {
		t.Fatalf("UpsertForgeChange step 5: %v", err)
	}
	if _, err := mgr.FreezeChange(ctx, src.ID, nil, FreezeInput{StepNum: 5}); err != nil {
		t.Fatalf("FreezeChange step 5: %v", err)
	}

	// Fork at step 3 -> must time-travel to step 2 checkpoint (Version = 1)!
	forked, err := mgr.ForkChange(ctx, src.ID, ForkInput{
		StepNum:    3,
		Model:      "claude-opus",
		Title:      "Alternate Gateway",
		PromptNote: "Try token bucket rate limiter",
	})
	if err != nil {
		t.Fatalf("ForkChange step 3: %v", err)
	}
	if forked.ID == src.ID || forked.SpaceID != src.SpaceID {
		t.Fatalf("expected new sibling change in same space, got id=%s space=%s", forked.ID, forked.SpaceID)
	}
	if len(forked.ParentIDs) != 1 || forked.ParentIDs[0] != src.ID {
		t.Fatalf("expected diamond fork ParentIDs=[%s], got %v", src.ID, forked.ParentIDs)
	}
	if forked.Status != brain.ForgeStatusReady {
		t.Fatalf("forked status = %q, want ready", forked.Status)
	}
	if !strings.Contains(forked.Files["gw.go"], "return 1") {
		t.Fatalf("expected step-2 snapshot files, got %q", forked.Files["gw.go"])
	}
	if !strings.Contains(forked.Summary, "claude-opus") || !strings.Contains(forked.Summary, "token bucket") {
		t.Fatalf("expected model and prompt note in summary, got %q", forked.Summary)
	}
	if forked.DiffText == "" || forked.Additions == 0 {
		t.Fatalf("expected structural diff computed on fork, got additions=%d diff=%q", forked.Additions, forked.DiffText)
	}

	// ForkChange must succeed across ALL possible ForgeChangeStatus values.
	allStatuses := []brain.ForgeChangeStatus{
		brain.ForgeStatusForging,
		brain.ForgeStatusFrozen,
		brain.ForgeStatusGate,
		brain.ForgeStatusReady,
		brain.ForgeStatusLanded,
		brain.ForgeStatusConflict,
		brain.ForgeStatusAbandoned,
	}
	for _, st := range allStatuses {
		c := &brain.ForgeChange{
			SpaceID: "fork-space",
			Title:   "Source " + string(st),
			Status:  st,
			Files:   map[string]string{"f.txt": "hello-" + string(st) + "\n"},
		}
		if err := store.UpsertForgeChange(ctx, c); err != nil {
			t.Fatalf("UpsertForgeChange(%s): %v", st, err)
		}
		f, err := mgr.ForkChange(ctx, c.ID, ForkInput{StepNum: 1})
		if err != nil {
			t.Fatalf("ForkChange from status %q failed: %v", st, err)
		}
		if f.Title != "Fork: Source "+string(st) {
			t.Fatalf("unexpected default fork title %q", f.Title)
		}
		if f.Files["f.txt"] != "hello-"+string(st)+"\n" {
			t.Fatalf("expected cloned files when no checkpoint exists, got %+v", f.Files)
		}
	}
}
