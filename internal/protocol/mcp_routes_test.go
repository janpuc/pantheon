package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/router"
)

func TestProjectMCPRoutesPutAndPatch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "mcp-routes.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.UpsertProject(ctx, &brain.Project{ID: "kubernetes", Name: "Kubernetes", Stage: brain.StageLive}); err != nil {
		t.Fatal(err)
	}
	authN, err := auth.New(ctx, auth.Config{Mode: "none"})
	if err != nil {
		t.Fatal(err)
	}
	b := brain.NewEngine(store, "", "")
	srv := &Server{
		Brain: b, Router: router.New(store, ""), CodeMode: codemode.NewEngine(b, nil, nil),
		Auth: authN, Broker: NewBroker(), Version: "v2-r5-test",
	}
	h := srv.Handler()
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	rec := call(http.MethodPut, "/api/v1/projects/kubernetes/mcp-routes", `{"allowed_mcp_routes":["kubectl","flux"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT mcp-routes status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		AllowedMCPRoutes    []string      `json:"allowed_mcp_routes"`
		MCPRoutesConfigured bool          `json:"mcp_routes_configured"`
		Project             brain.Project `json:"project"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.MCPRoutesConfigured || !out.Project.Manifest.MCPRoutesConfigured || len(out.Project.Manifest.AllowedMCPRoutes) != 2 {
		t.Fatalf("PUT mcp-routes response = %+v", out)
	}

	rec = call(http.MethodPatch, "/api/v1/projects/kubernetes", `{"allowed_mcp_routes":[],"mcp_routes_configured":true,"stage":"live"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH project status=%d body=%s", rec.Code, rec.Body.String())
	}
	var patched struct {
		AllowedMCPRoutes    []string      `json:"allowed_mcp_routes"`
		MCPRoutesConfigured bool          `json:"mcp_routes_configured"`
		Project             brain.Project `json:"project"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &patched); err != nil {
		t.Fatal(err)
	}
	if !patched.MCPRoutesConfigured || len(patched.Project.Manifest.AllowedMCPRoutes) != 0 {
		t.Fatalf("PATCH empty allowlist not enforced: %+v", patched)
	}
	project, err := store.GetProject(ctx, "kubernetes")
	if err != nil {
		t.Fatal(err)
	}
	if !project.Manifest.MCPRoutesConfigured || project.Manifest.AllowsMCPRoute("kubectl") {
		t.Fatalf("stored manifest did not deny routes: %+v", project.Manifest)
	}
	if rec := call(http.MethodPut, "/api/v1/projects/missing/mcp-routes", `{"allowed_mcp_routes":["kubectl"]}`); rec.Code != http.StatusNotFound {
		t.Fatalf("PUT missing project status=%d body=%s", rec.Code, rec.Body.String())
	}
}
