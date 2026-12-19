package codemode

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/brain"
)

type fakeMCP struct {
	tools []MCPToolMeta
}

func (f *fakeMCP) Servers() []string                    { return []string{"flux", "prometheus"} }
func (f *fakeMCP) RefreshCatalog(context.Context) error { return nil }
func (f *fakeMCP) ListTools(_ context.Context, namespaces []string) ([]MCPToolMeta, error) {
	if len(namespaces) == 0 {
		return f.tools, nil
	}
	var out []MCPToolMeta
	for _, t := range f.tools {
		for _, ns := range namespaces {
			if t.Server == ns {
				out = append(out, t)
			}
		}
	}
	return out, nil
}
func (f *fakeMCP) CallTool(_ context.Context, server, tool string, args map[string]any) (any, error) {
	return map[string]any{
		"server": server,
		"tool":   tool,
		"args":   args,
		"items":  []string{"kustomization/ai", "kustomization/network"},
	}, nil
}

type fakeLLM struct{}

func (f *fakeLLM) Query(_ context.Context, role, prompt, text string) (string, error) {
	return fmt.Sprintf("[%s] %s -> %s", role, prompt, text), nil
}

func (f *fakeLLM) Ask(_ context.Context, model, prompt, text string) (string, error) {
	return fmt.Sprintf("<%s> %s -> %s", model, prompt, text), nil
}

func TestCodeModeSandboxMCPAndRLMAndOverflow(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "cm.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	cm := NewEngine(brain.NewEngine(store, "", ""), &fakeMCP{
		tools: []MCPToolMeta{
			{Server: "flux", Name: "list_kustomizations", Description: "List Flux kustomizations"},
			{Server: "prometheus", Name: "query_instant", Description: "Execute PromQL instant query"},
		},
	}, &fakeLLM{})

	dts, err := cm.DiscoverAPIs(ctx, "flux prometheus", nil)
	if err != nil {
		t.Fatalf("DiscoverAPIs: %v", err)
	}
	if !strings.Contains(dts, "list_kustomizations") || !strings.Contains(dts, "query_instant") {
		t.Fatalf("unexpected declarations:\n%s", dts)
	}

	// Execute TypeScript combining mcp.* calls + parallel llm.map RLM fan-out.
	code := `
		const fluxData: any = mcp.flux.list_kustomizations({ namespace: "flux-system" });
		const promData: any = mcp.prometheus.query_instant({ query: "up" });
		const summaries = llm.map(fluxData.items, "summarize", { role: "local-instant", concurrency: 2 });
		console.log("fanout count:", summaries.length);
		return {
			fluxServer: fluxData.server,
			promServer: promData.server,
			summaries: summaries
		};
	`
	res, err := cm.ExecuteCode(ctx, ExecRequest{Code: code})
	if err != nil {
		t.Fatalf("ExecuteCode: %v", err)
	}
	if res.Truncated {
		t.Fatalf("unexpected truncation on small output")
	}
	if !strings.Contains(res.Stdout, "fanout count: 2") {
		t.Fatalf("unexpected stdout: %q", res.Stdout)
	}
	m, ok := res.Result.(map[string]any)
	if !ok || m["fluxServer"] != "flux" || m["promServer"] != "prometheus" {
		t.Fatalf("unexpected result: %#v", res.Result)
	}

	// Verify 24 KiB cap overflows to artifact://.
	bigRes, err := cm.ExecuteCode(ctx, ExecRequest{
		Code: `return "X".repeat(30000);`,
	})
	if err != nil {
		t.Fatalf("ExecuteCode overflow: %v", err)
	}
	if !bigRes.Truncated || !strings.HasPrefix(bigRes.ArtifactID, "artifact://") || !strings.Contains(bigRes.Stdout, "narrow the query") {
		t.Fatalf("expected artifact overflow with narrowing guidance, got %+v", bigRes)
	}
}

func TestDiscoverAPIsCapsLargeCatalogResult(t *testing.T) {
	props := make(map[string]any)
	for n := range 300 {
		props[fmt.Sprintf("field_%03d_%s", n, strings.Repeat("界", 32))] = map[string]any{"type": "string"}
	}
	m := NewEngine(nil, &fakeMCP{tools: []MCPToolMeta{{Server: "test", Name: "large_schema", InputSchema: map[string]any{"properties": props}}}}, nil)
	got, err := m.DiscoverAPIs(t.Context(), "", nil)
	if err != nil || len(got) > MaxModelToolResultBytes || !utf8.ValidString(got) || !strings.Contains(got, "Narrow the query") {
		t.Fatalf("catalog result was not bounded: bytes=%d valid=%v err=%v", len(got), utf8.ValidString(got), err)
	}
}

func TestCodeModeMCPKeysFiveRolesAndPantheonHelpers(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "cm2.db"), filepath.Join(tmp, "art2"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	_ = store.UpsertProject(ctx, &brain.Project{ID: "demo", Name: "Demo", Stage: brain.StageBuilding})
	bEng := brain.NewEngine(store, "", "")
	_ = bEng.Retain(ctx, &brain.Claim{Scope: "project:demo", Layer: brain.LayerDecision, Statement: "Use PostgreSQL for state."})
	_ = store.CreateTask(ctx, &brain.Task{
		ProjectID: "demo",
		Kind:      brain.TaskKindHumanGate,
		Title:     "Approve schema migration",
		Status:    brain.TaskStatusWaitingHuman,
		Card:      &brain.InboxCard{Summary: "Review migration"},
	})

	cm := NewEngine(bEng, &fakeMCP{
		tools: []MCPToolMeta{
			{Server: "flux", Name: "list_kustomizations", Description: "List Flux kustomizations"},
		},
	}, &fakeLLM{})

	dts, err := cm.DiscoverAPIs(ctx, "flux", nil)
	if err != nil {
		t.Fatalf("DiscoverAPIs: %v", err)
	}
	for _, want := range []string{
		"'fast' | 'code' | 'deep' | 'chat'",
		"recall(query: string, scope?: string, limit?: number)",
		"startRun(projectId: string, prompt: string, repoUrl?: string, opts?:",
		"getRun(runId: string)",
		"listDecisions()",
		"cancelRun(runId: string, reason?: string)",
		"gitLog(spaceId: string, limit?: number)",
		"gitShow(spaceId: string, ref: string)",
		"gitRead(spaceId: string, path: string, ref?: string)",
	} {
		if !strings.Contains(dts, want) {
			t.Fatalf("expected DiscoverAPIs to declare %q, got:\n%s", want, dts)
		}
	}

	_, err = cm.ExecuteCode(ctx, ExecRequest{
		ProjectID: "demo",
		Code:      `return pantheon.startRun("demo", "How does the migration work?")`,
	})
	if err == nil || !strings.Contains(err.Error(), "Answer it directly in the conversation") {
		t.Fatalf("question was not refused by startRun: %v", err)
	}
	if runs, err := store.ListRuns(ctx, "demo", 10); err != nil || len(runs) != 0 {
		t.Fatalf("question started a worker: %+v %v", runs, err)
	}

	res, err := cm.ExecuteCode(ctx, ExecRequest{
		ProjectID: "demo",
		Code: `
			const keys = Object.keys(mcp);
			const recalled = pantheon.recall("PostgreSQL", "project:demo", 5);
			const decisions = pantheon.listDecisions();
			const run = pantheon.startRun("demo", "Verify migrations", undefined, {max_wall_sec: 900});
			const fetched = pantheon.getRun(run.id);
			const q = llm.query("classify", "ok");
			return { keys, recalledLen: recalled.length, decisionCount: decisions.length, runStatus: fetched.run.status, maxWallSec: fetched.run.budget.max_wall_sec, q };
		`,
	})
	if err != nil {
		t.Fatalf("ExecuteCode: %v", err)
	}
	m := res.Result.(map[string]any)
	keysRaw := m["keys"].([]any)
	gotKeys := make([]string, 0, len(keysRaw))
	for _, k := range keysRaw {
		gotKeys = append(gotKeys, k.(string))
	}
	joined := strings.Join(gotKeys, ",")
	if !strings.Contains(joined, "call") || !strings.Contains(joined, "flux") || !strings.Contains(joined, "prometheus") {
		t.Fatalf("expected Object.keys(mcp) to include call, flux, prometheus, got %v", gotKeys)
	}
	if int(m["recalledLen"].(float64)) != 1 || int(m["decisionCount"].(float64)) != 1 || m["runStatus"] != "queued" || m["maxWallSec"] != float64(900) {
		t.Fatalf("unexpected pantheon helper results: %+v", m)
	}
	if !strings.HasPrefix(m["q"].(string), "[fast]") {
		t.Fatalf("expected default llm.query role 'fast', got %q", m["q"])
	}

	starter := &recordingForkStarter{}
	cm.Runs = starter
	if _, err := cm.ExecuteCode(ctx, ExecRequest{Code: `return pantheon.startRun("demo", "Build the page", undefined, { live: true, max_steps: 20 })`}); err != nil {
		t.Fatal(err)
	}
	if !starter.last.Live || starter.last.Budget.MaxSteps != 20 {
		t.Fatalf("startRun options = %+v", starter.last)
	}
}
