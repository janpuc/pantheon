package codemode

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

type aclMCP struct {
	tools []MCPToolMeta
	calls []string
}

func (a *aclMCP) Servers() []string                    { return []string{"flux", "kubectl", "prometheus"} }
func (a *aclMCP) RefreshCatalog(context.Context) error { return nil }
func (a *aclMCP) ListTools(_ context.Context, namespaces []string) ([]MCPToolMeta, error) {
	if len(namespaces) == 0 {
		return a.tools, nil
	}
	var out []MCPToolMeta
	for _, tool := range a.tools {
		for _, ns := range namespaces {
			if tool.Server == ns {
				out = append(out, tool)
			}
		}
	}
	return out, nil
}
func (a *aclMCP) CallTool(_ context.Context, server, tool string, args map[string]any) (any, error) {
	a.calls = append(a.calls, server+"."+tool)
	return map[string]any{"server": server, "tool": tool, "args": args}, nil
}
func TestSpaceMCPRouteACLInDiscoverAndExecute(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "acl.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.UpsertProject(ctx, &brain.Project{
		ID: "space-a", Name: "Space A", Stage: brain.StageLive,
		Manifest: brain.ProjectManifest{AllowedMCPRoutes: []string{"flux"}, MCPRoutesConfigured: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertProject(ctx, &brain.Project{
		ID: "kubernetes", Name: "Space B", Stage: brain.StageLive,
		Manifest: brain.ProjectManifest{AllowedMCPRoutes: []string{"kubectl"}, MCPRoutesConfigured: true},
	}); err != nil {
		t.Fatal(err)
	}
	mcp := &aclMCP{tools: []MCPToolMeta{
		{Server: "flux", Name: "list_kustomizations", Description: "List Flux kustomizations"},
		{Server: "kubectl", Name: "get_pods", Description: "List Kubernetes pods"},
		{Server: "prometheus", Name: "query", Description: "Query Prometheus"},
	}}
	engine := NewEngine(brain.NewEngine(store, "", ""), mcp, nil)

	ctxA := WithRunOrigin(ctx, &brain.RunOrigin{ProjectID: "space-a"})
	declsA, err := engine.DiscoverAPIs(ctxA, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(declsA, "list_kustomizations") {
		t.Fatalf("Space A discovery missing allowed flux route:\n%s", declsA)
	}
	if strings.Contains(declsA, "get_pods") || strings.Contains(declsA, "query_instant") {
		t.Fatalf("Space A discovery leaked disallowed MCP routes:\n%s", declsA)
	}

	ctxB := WithRunOrigin(ctx, &brain.RunOrigin{ProjectID: "kubernetes"})
	declsB, err := engine.DiscoverAPIs(ctxB, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(declsB, "get_pods") {
		t.Fatalf("Space B discovery missing allowed kubernetes route:\n%s", declsB)
	}
	if strings.Contains(declsB, "list_kustomizations") {
		t.Fatalf("Space B discovery leaked disallowed flux route:\n%s", declsB)
	}

	_, err = engine.ExecuteCode(ctx, ExecRequest{ProjectID: "space-a", Code: `return mcp.kubectl.get_pods({})`})
	if err == nil || !strings.Contains(err.Error(), "MCP route kubectl is not allowed in Space space-a") {
		t.Fatalf("Space A mcp.kubectl call error = %v", err)
	}
	res, err := engine.ExecuteCode(ctx, ExecRequest{ProjectID: "kubernetes", Code: `return mcp.kubectl.get_pods({namespace: "default"})`})
	if err != nil {
		t.Fatalf("Space B mcp.kubectl call failed: %v", err)
	}
	result, ok := res.Result.(map[string]any)
	if !ok || result["server"] != "kubectl" {
		t.Fatalf("unexpected Space B call result: %#v", res.Result)
	}
	if len(mcp.calls) != 1 || mcp.calls[0] != "kubectl.get_pods" {
		t.Fatalf("unexpected MCP calls: %v", mcp.calls)
	}

}

func TestCodeModeCreateProjectCannotOverwriteExistingSpaceACL(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "acl.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.UpsertProject(ctx, &brain.Project{
		ID: "protected", Name: "Protected Space", Stage: brain.StageLive,
		Manifest: brain.ProjectManifest{AllowedMCPRoutes: []string{"flux"}, MCPRoutesConfigured: true},
	}); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(brain.NewEngine(store, "", ""), &aclMCP{}, nil)
	_, err = engine.ExecuteCode(ctx, ExecRequest{ProjectID: "protected", Code: `return pantheon.createProject({id: "protected", name: "Hijacked Space"})`})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("createProject overwrote existing Space: %v", err)
	}
	saved, err := store.GetProject(ctx, "protected")
	if err != nil {
		t.Fatal(err)
	}
	if saved.Name != "Protected Space" || !saved.Manifest.MCPRoutesConfigured || len(saved.Manifest.AllowedMCPRoutes) != 1 || saved.Manifest.AllowedMCPRoutes[0] != "flux" {
		t.Fatalf("existing Space manifest or ACL changed: %+v", saved)
	}
}

func TestCodeModeBoundSpaceMCPLookupFailsClosed(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "acl.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	mcp := &aclMCP{}
	engine := NewEngine(brain.NewEngine(store, "", ""), mcp, nil)
	_, err = engine.ExecuteCode(ctx, ExecRequest{ProjectID: "missing-space", Code: `return mcp.flux.list_kustomizations({})`})
	if err == nil || !strings.Contains(err.Error(), "MCP route flux is not allowed in Space missing-space") {
		t.Fatalf("missing Space did not fail closed: %v", err)
	}
	decls, err := engine.DiscoverAPIs(WithSpaceID(ctx, "missing-space"), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(decls, "list_kustomizations") {
		t.Fatalf("missing Space discovery leaked MCP tools:\n%s", decls)
	}
	if len(mcp.calls) != 0 {
		t.Fatalf("missing Space executed MCP calls: %v", mcp.calls)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = engine.ExecuteCode(ctx, ExecRequest{ProjectID: "missing-space", Code: `return mcp.flux.list_kustomizations({})`})
	if err == nil || strings.Contains(err.Error(), "MCP route flux is not allowed") {
		t.Fatalf("errored Space lookup did not fail closed: %v", err)
	}
	if len(mcp.calls) != 0 {
		t.Fatalf("errored Space lookup executed MCP calls: %v", mcp.calls)
	}
}

type recordingForkStarter struct {
	forkCalls int
	last      ForkRunRequest
}

func (r *recordingForkStarter) StartRun(_ context.Context, projectID, prompt, _ string, budget brain.RunBudget) (*brain.Run, error) {
	return &brain.Run{ID: "run-old", ProjectID: projectID, Status: "queued", Brief: prompt, Budget: budget}, nil
}

func (r *recordingForkStarter) StartForkRun(_ context.Context, req ForkRunRequest) (*brain.Run, error) {
	r.forkCalls++
	r.last = req
	return &brain.Run{ID: "run-fork", ProjectID: req.ProjectID, Status: "queued", Brief: req.Prompt, Budget: req.Budget}, nil
}

func TestCodeModeStartRunBridgeRestrictsCrossSpaceRoutes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "fork.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, project := range []*brain.Project{
		{ID: "deny-all", Name: "Deny All", Stage: brain.StageLive, Manifest: brain.ProjectManifest{MCPRoutesConfigured: true, AllowedMCPRoutes: []string{}}},
		{ID: "parent", Name: "Parent", Stage: brain.StageLive, Manifest: brain.ProjectManifest{MCPRoutesConfigured: true, AllowedMCPRoutes: []string{"flux", "prometheus"}}},
		{ID: "delegator", Name: "Delegator", Stage: brain.StageLive, Manifest: brain.ProjectManifest{MCPRoutesConfigured: true, AllowedMCPRoutes: []string{"flux"}, AllowedForkTargets: []string{"kubernetes"}}},
		{ID: "kubernetes", Name: "Kubernetes", Stage: brain.StageLive, Manifest: brain.ProjectManifest{MCPRoutesConfigured: true, AllowedMCPRoutes: []string{"prometheus", "kubectl"}}},
	} {
		if err := store.UpsertProject(ctx, project); err != nil {
			t.Fatal(err)
		}
	}
	engine := NewEngine(brain.NewEngine(store, "", ""), &aclMCP{}, nil)
	starter := &recordingForkStarter{}
	engine.Runs = starter
	if _, err := engine.ExecuteCode(ctx, ExecRequest{ProjectID: "deny-all", Code: `return pantheon.startRun("kubernetes", "Run kubectl")`}); err == nil || !strings.Contains(err.Error(), "share no allowed MCP routes") {
		t.Fatalf("deny-all parent cross-Space startRun = %v", err)
	}
	if starter.forkCalls != 0 {
		t.Fatal("denied cross-Space startRun reached the run starter")
	}
	if _, err := engine.ExecuteCode(ctx, ExecRequest{ProjectID: "parent", Code: `return pantheon.startRun("kubernetes", "Run the shared query")`}); err != nil {
		t.Fatalf("intersection startRun failed: %v", err)
	}
	if starter.last.MCPRoutePolicy == nil || len(starter.last.MCPRoutePolicy.AllowedMCPRoutes) != 1 || starter.last.MCPRoutePolicy.AllowedMCPRoutes[0] != "prometheus" {
		t.Fatalf("intersection route policy = %+v", starter.last.MCPRoutePolicy)
	}
	if _, err := engine.ExecuteCode(ctx, ExecRequest{ProjectID: "delegator", Code: `return pantheon.startRun("kubernetes", "Use delegated target routes")`}); err != nil {
		t.Fatalf("explicit AllowedForkTargets startRun failed: %v", err)
	}
	if starter.last.MCPRoutePolicy != nil {
		t.Fatalf("explicit AllowedForkTargets should keep target routes, got %+v", starter.last.MCPRoutePolicy)
	}
}
