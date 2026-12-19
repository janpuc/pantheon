//go:build e2e

package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/runtime"
)

type fakeTelemetryMCP struct {
	servers []string
}

func (f *fakeTelemetryMCP) Servers() []string                    { return f.servers }
func (f *fakeTelemetryMCP) RefreshCatalog(context.Context) error { return nil }
func (f *fakeTelemetryMCP) ListTools(context.Context, []string) ([]codemode.MCPToolMeta, error) {
	return nil, nil
}
func (f *fakeTelemetryMCP) CallTool(context.Context, string, string, map[string]any) (any, error) {
	return map[string]any{}, nil
}

func TestAgentTelemetryRespectsSpaceMCPRouteAllowlist(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "acl.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.UpsertProject(ctx, &brain.Project{
		ID: "metrics-only", Name: "Metrics", Stage: brain.StageLive,
		Manifest: brain.ProjectManifest{AllowedMCPRoutes: []string{"prometheus"}, MCPRoutesConfigured: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertProject(ctx, &brain.Project{
		ID: "logs-only", Name: "Logs", Stage: brain.StageLive,
		Manifest: brain.ProjectManifest{AllowedMCPRoutes: []string{"victoria-logs"}, MCPRoutesConfigured: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertProject(ctx, &brain.Project{
		ID: "open-space", Name: "Open", Stage: brain.StageLive,
	}); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Manager{
		Brain:          brain.NewEngine(store, "", ""),
		AgentTelemetry: &fakeTelemetryMCP{servers: []string{"prometheus", "victoria-logs"}},
	})
	handle := runtime.SandboxHandle{WorkDir: "/workspace"}
	metricsOnly := m.agentToolOptions(RunInput{RunID: "run-a", ProjectID: "metrics-only"}, handle, "", nil)
	if metricsOnly.QueryMetrics == nil || metricsOnly.QueryLogs != nil {
		t.Fatalf("metrics-only Space telemetry = metrics %v logs %v", metricsOnly.QueryMetrics != nil, metricsOnly.QueryLogs != nil)
	}
	logsOnly := m.agentToolOptions(RunInput{RunID: "run-b", ProjectID: "logs-only"}, handle, "", nil)
	if logsOnly.QueryMetrics != nil || logsOnly.QueryLogs == nil {
		t.Fatalf("logs-only Space telemetry = metrics %v logs %v", logsOnly.QueryMetrics != nil, logsOnly.QueryLogs != nil)
	}
	open := m.agentToolOptions(RunInput{RunID: "run-c", ProjectID: "open-space"}, handle, "", nil)
	if open.QueryMetrics == nil || open.QueryLogs == nil {
		t.Fatalf("unconfigured Space did not expose both telemetry routes")
	}
}

func TestForkToolSpawnsChildInTargetSpaceWithParentAndScope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondBundle(w, "Inspected cluster pods in the target Space.", map[string]string{"pods.txt": "default/web-0 Running\n"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	ctx := context.Background()
	if err := m.Brain.Store.UpsertProject(ctx, &brain.Project{
		ID: "space-a", Name: "Space A", Stage: brain.StageLive,
		Manifest: brain.ProjectManifest{AllowedMCPRoutes: []string{"flux"}, MCPRoutesConfigured: true, AllowedForkTargets: []string{"kubernetes"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Brain.Store.UpsertProject(ctx, &brain.Project{
		ID: "kubernetes", Name: "Kubernetes", Stage: brain.StageLive,
		Manifest: brain.ProjectManifest{AllowedMCPRoutes: []string{"kubectl"}, MCPRoutesConfigured: true},
	}); err != nil {
		t.Fatal(err)
	}
	parent := &brain.Agent{ID: "parent-run", SpaceID: "space-a", Name: "parent-agent", Purpose: "build", Intent: "Investigate cluster", Status: "running"}
	if err := m.Brain.Store.CreateAgent(ctx, parent); err != nil {
		t.Fatal(err)
	}
	parentInput := RunInput{RunID: parent.ID, ProjectID: "space-a", Role: "code"}
	handle := runtime.SandboxHandle{WorkDir: "/workspace"}
	opts := m.agentToolOptions(parentInput, handle, "", nil)
	if opts.ForkAgent == nil {
		t.Fatal("agentToolOptions did not wire ForkAgent")
	}
	out, err := opts.ForkAgent(ctx, "kubernetes", "Inspect cluster pods", "")
	if err == nil {
		ag, agErr := m.Brain.Store.ListAgents(ctx, "kubernetes")
		if agErr != nil {
			t.Fatal(agErr)
		}
		// The child may be cleaned up only if creation failed. Check the latest Agent row.
		if len(ag) == 0 {
			t.Fatalf("fork produced no child Agent in target Space: %s", out)
		}
		child := ag[len(ag)-1]
		if child.ID == parent.ID || child.ParentID != parent.ID {
			t.Fatalf("child Agent parent = %+v, want parent %s", child, parent.ID)
		}
		if strings.Contains(child.Name, child.ID) || strings.TrimSpace(child.Name) == "" {
			t.Fatalf("child Agent name was not readable: %q", child.Name)
		}
		project, perr := m.Brain.Store.GetProject(ctx, child.SpaceID)
		if perr != nil {
			t.Fatal(perr)
		}
		if !project.Manifest.AllowsMCPRoute("kubectl") || project.Manifest.AllowsMCPRoute("flux") {
			t.Fatalf("child Space MCP scope was not bound to target Space: %+v", project.Manifest)
		}
		if strings.TrimSpace(out) == "" {
			t.Fatal("fork returned an empty result")
		}
		return
	}
	// If the child run fails because the test runtime lacks a toolchain, the Agent and
	// ParentID must still exist and be bound to the target Space.
	ag, agErr := m.Brain.Store.ListAgents(ctx, "kubernetes")
	if agErr != nil || len(ag) == 0 {
		t.Fatalf("fork failed before creating child Agent: %v (%v)", err, agErr)
	}
	child := ag[len(ag)-1]
	if child.ParentID != parent.ID || child.SpaceID != "kubernetes" {
		t.Fatalf("child Agent = %+v, want ParentID %s in kubernetes", child, parent.ID)
	}
	project, perr := m.Brain.Store.GetProject(ctx, child.SpaceID)
	if perr != nil {
		t.Fatal(perr)
	}
	if !project.Manifest.AllowsMCPRoute("kubectl") || project.Manifest.AllowsMCPRoute("flux") {
		t.Fatalf("child Space MCP scope was not bound to target Space: %+v", project.Manifest)
	}
	raw, _ := json.Marshal(map[string]any{"child": child.Name, "error": err.Error()})
	t.Logf("child run result: %s", raw)
}

func TestAgentTelemetryRechecksRouteACLMidSession(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "acl.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	project := &brain.Project{
		ID: "metrics-only", Name: "Metrics", Stage: brain.StageLive,
		Manifest: brain.ProjectManifest{AllowedMCPRoutes: []string{"prometheus"}, MCPRoutesConfigured: true},
	}
	if err := store.UpsertProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Manager{
		Brain:          brain.NewEngine(store, "", ""),
		AgentTelemetry: &fakeTelemetryMCP{servers: []string{"prometheus", "victoria-logs"}},
	})
	handle := runtime.SandboxHandle{WorkDir: "/workspace"}
	opts := m.agentToolOptions(RunInput{RunID: "run-acl", ProjectID: "metrics-only"}, handle, "", nil)
	if opts.QueryMetrics == nil {
		t.Fatal("expected QueryMetrics before revocation")
	}
	if _, err := opts.QueryMetrics(ctx, "up"); err != nil && strings.Contains(err.Error(), "not allowed in Space") {
		t.Fatalf("allowed telemetry route rejected: %v", err)
	}
	project.Manifest.AllowedMCPRoutes = []string{"victoria-logs"}
	if err := store.UpsertProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	if _, err := opts.QueryMetrics(ctx, "up"); err == nil || !strings.HasPrefix(err.Error(), agenttools.PolicyRefusalPrefix) || !strings.Contains(err.Error(), "not allowed in Space metrics-only") {
		t.Fatalf("revoked metrics route was not blocked with the shared policy prefix: %v", err)
	}
	if err := store.DeleteProject(ctx, "metrics-only"); err != nil {
		t.Fatal(err)
	}
	if _, err := opts.QueryMetrics(ctx, "up"); err == nil || !strings.HasPrefix(err.Error(), agenttools.PolicyRefusalPrefix) || !strings.Contains(err.Error(), "not allowed in Space") {
		t.Fatalf("missing Space lookup did not fail closed with the shared policy prefix: %v", err)
	}
}

func TestForkToolRefusesDenyAllParentEscalationIntoKubernetes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondBundle(w, "Should never run", map[string]string{"pods.txt": "default/web-0 Running\n"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	ctx := context.Background()
	if err := m.Brain.Store.UpsertProject(ctx, &brain.Project{
		ID: "deny-all", Name: "Deny All", Stage: brain.StageLive,
		Manifest: brain.ProjectManifest{AllowedMCPRoutes: []string{}, MCPRoutesConfigured: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Brain.Store.UpsertProject(ctx, &brain.Project{
		ID: "kubernetes", Name: "Kubernetes", Stage: brain.StageLive,
		Manifest: brain.ProjectManifest{AllowedMCPRoutes: []string{"kubectl"}, MCPRoutesConfigured: true},
	}); err != nil {
		t.Fatal(err)
	}
	parent := &brain.Agent{ID: "deny-parent", SpaceID: "deny-all", Name: "deny-parent", Purpose: "build", Status: "running"}
	if err := m.Brain.Store.CreateAgent(ctx, parent); err != nil {
		t.Fatal(err)
	}
	_, err := m.forkAgent(ctx, RunInput{RunID: parent.ID, ProjectID: "deny-all", Role: "code"}, "kubernetes", "Run kubectl", "")
	if err == nil || !strings.HasPrefix(err.Error(), agenttools.PolicyRefusalPrefix) || !strings.Contains(err.Error(), "share no allowed MCP routes") {
		t.Fatalf("deny-all parent escalated into kubernetes: %v", err)
	}
	agents, listErr := m.Brain.Store.ListAgents(ctx, "kubernetes")
	if listErr != nil || len(agents) != 0 {
		t.Fatalf("refused fork still created child agents: %+v, %v", agents, listErr)
	}
}

func TestCrossSpaceForkPolicyIntersectsRoutesWithoutGrant(t *testing.T) {
	parent := brain.ProjectManifest{AllowedMCPRoutes: []string{"flux", "prometheus"}, MCPRoutesConfigured: true}
	target := brain.ProjectManifest{AllowedMCPRoutes: []string{"prometheus", "kubectl"}, MCPRoutesConfigured: true}
	policy, err := crossSpaceForkPolicy(parent, target, "space-a", "space-b")
	if err != nil {
		t.Fatalf("intersection fork policy: %v", err)
	}
	if policy == nil || !policy.MCPRoutesConfigured || len(policy.AllowedMCPRoutes) != 1 || policy.AllowedMCPRoutes[0] != "prometheus" {
		t.Fatalf("fork intersection policy = %+v", policy)
	}
	explicit := parent
	explicit.AllowedForkTargets = []string{"space-b"}
	policy, err = crossSpaceForkPolicy(explicit, target, "space-a", "space-b")
	if err != nil || policy != nil {
		t.Fatalf("explicit AllowedForkTargets did not preserve target routes: policy=%+v err=%v", policy, err)
	}
}

func TestForkToolPreservesSelfProvenanceForChild(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondBundle(w, "Child inspected the repository.", map[string]string{"notes.txt": "child result\n"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	ctx := context.Background()
	if err := m.Brain.Store.UpsertProject(ctx, &brain.Project{ID: "pantheon", Name: "Pantheon", Stage: brain.StageLive, Delivery: brain.DeliveryManual}); err != nil {
		t.Fatal(err)
	}
	parent := &brain.Agent{ID: "self-parent", SpaceID: "pantheon", Name: "self-parent", Purpose: "self", Status: "running"}
	if err := m.Brain.Store.CreateAgent(ctx, parent); err != nil {
		t.Fatal(err)
	}
	_, _ = m.forkAgent(ctx, RunInput{RunID: parent.ID, ProjectID: "pantheon", Role: "code", Purpose: "self"}, "pantheon", "Inspect self evolution", "")
	agents, err := m.Brain.Store.ListAgents(ctx, "pantheon")
	if err != nil {
		t.Fatal(err)
	}
	var child *brain.Agent
	for i := range agents {
		if agents[i].ID != parent.ID && agents[i].ParentID == parent.ID {
			child = &agents[i]
			break
		}
	}
	if child == nil {
		t.Fatalf("self parent fork created no child: %+v", agents)
	}
	if !strings.EqualFold(child.Purpose, "self") {
		t.Fatalf("self parent fork child lost self provenance: %+v", child)
	}
}
