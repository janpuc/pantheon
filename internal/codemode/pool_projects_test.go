package codemode

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

type mockBatchBridge struct {
	lastMethod string
	lastArgs   map[string]any
}

func (m *mockBatchBridge) Call(_ context.Context, req LocalToolRequest) (LocalToolResponse, error) {
	m.lastMethod = req.Method
	m.lastArgs = req.Args
	switch req.Method {
	case "batchWrite":
		files, _ := req.Args["files"].([]any)
		return LocalToolResponse{
			CallID: req.CallID,
			OK:     true,
			Result: map[string]any{
				"count":         len(files),
				"total_added":   42,
				"total_removed": 0,
			},
		}, nil
	case "batchRead":
		paths, _ := req.Args["paths"].([]any)
		return LocalToolResponse{
			CallID: req.CallID,
			OK:     true,
			Result: map[string]any{
				"read_count":  len(paths),
				"error_count": 0,
				"files":       []map[string]any{{"path": "a.go", "content": "package a"}},
			},
		}, nil
	default:
		return LocalToolResponse{CallID: req.CallID, OK: false, Error: "unknown method"}, nil
	}
}

func TestPreWarmedIsolatePoolAndIsolation(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(nil, nil, nil)
	defer eng.Close()

	eng.WarmPool()
	deadline := time.Now().Add(10 * time.Second)
	for eng.PoolReadyCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if eng.PoolReadyCount() < 2 {
		t.Fatalf("expected at least 2 pre-warmed isolates ready, got %d", eng.PoolReadyCount())
	}

	// Execute script 1 setting a global variable; verify pooled execution is fast.
	t1 := time.Now()
	res1, err := eng.ExecuteCode(ctx, ExecRequest{
		Code: `globalThis.__leaked = "secret"; return 21 * 2;`,
	})
	d1 := time.Since(t1)
	if err != nil {
		t.Fatalf("ExecuteCode #1: %v", err)
	}
	if res1.Result != float64(42) {
		t.Fatalf("expected 42, got %#v", res1.Result)
	}

	// Execute script 2 on another fresh pooled isolate: verify zero global state leakage!
	t2 := time.Now()
	res2, err := eng.ExecuteCode(ctx, ExecRequest{
		Code: `return { leaked: typeof globalThis.__leaked };`,
	})
	d2 := time.Since(t2)
	if err != nil {
		t.Fatalf("ExecuteCode #2: %v", err)
	}
	m, ok := res2.Result.(map[string]any)
	if !ok || m["leaked"] != "undefined" {
		t.Fatalf("expected complete isolate isolation (leaked=undefined), got %#v", res2.Result)
	}
	t.Logf("pooled ExecuteCode wall times: #1=%s #2=%s", d1, d2)
}

func TestNativePantheonProjectsAndLocalBatchBindings(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "cm.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	eng := NewEngine(brain.NewEngine(store, "", ""), nil, nil)
	defer eng.Close()

	bridge := &mockBatchBridge{}
	ctxWithBridge := WithLocalBridge(ctx, bridge)

	// Verify DiscoverAPIs advertises createProject, getProject, deleteProject, retain, batchWrite, and batchRead.
	dts, err := eng.DiscoverAPIs(ctxWithBridge, "", nil)
	if err != nil {
		t.Fatalf("DiscoverAPIs: %v", err)
	}
	for _, want := range []string{"createProject(", "getProject(", "deleteProject(", "retain(", "batchWrite(", "batchRead("} {
		if !strings.Contains(dts, want) {
			t.Fatalf("DiscoverAPIs missing %q:\n%s", want, dts)
		}
	}

	// Execute one batched Code Mode script exercising project CRUD, retain, batchWrite, and batchRead.
	res, err := eng.ExecuteCode(ctxWithBridge, ExecRequest{
		Code: `
			const created = pantheon.createProject({
				id: "todo-go",
				name: "Todo Go",
				repo_url: "https://github.com/example/todo-go",
				default_branch: "main",
				stage: "building"
			});
			const fetched = pantheon.getProject("todo-go");
			const listed = pantheon.listProjects();
			const claim = pantheon.retain("Todo Go uses Go 1.24", "project:todo-go", "world_fact", 0.9);
			const bw = local.batchWrite([
				{ path: "go.mod", content: "module todo" },
				{ path: "main.go", content: "package main" }
			]);
			const br = local.batchRead(["go.mod", "main.go"]);
			const del = pantheon.deleteProject("todo-go");
			const afterDel = pantheon.getProject("todo-go");
			return {
				created_id: created.id,
				fetched_stage: fetched ? fetched.stage : "",
				listed_len: listed.length,
				claim_id: claim.id,
				bw_count: bw.count,
				br_count: br.read_count,
				deleted: del.deleted,
				after_del: afterDel
			};
		`,
	})
	if err != nil {
		t.Fatalf("ExecuteCode batch: %v", err)
	}
	out, ok := res.Result.(map[string]any)
	if !ok {
		t.Fatalf("expected object result, got %#v", res.Result)
	}
	if out["created_id"] != "todo-go" || out["fetched_stage"] != "building" || out["listed_len"] != float64(1) || out["claim_id"] == "" {
		t.Fatalf("unexpected project/retain output: %+v", out)
	}
	if out["bw_count"] != float64(2) || out["br_count"] != float64(2) || out["deleted"] != true || out["after_del"] != nil {
		t.Fatalf("unexpected batch/delete output: %+v", out)
	}
}
