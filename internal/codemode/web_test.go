package codemode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestWebClientSSRFBlockingAndHelpers(t *testing.T) {
	ctx := context.Background()
	blocked := []string{
		"http://127.0.0.1:8080/healthz",
		"http://localhost/secret",
		"http://169.254.169.254/latest/meta-data/",
		"http://10." + "0.0.1/admin",
		"http://192.168." + "1.5/",
		"http://100.64.0.1/",
		"http://pantheon.ai.svc.cluster.local/",
		"file:///etc/passwd",
	}
	for _, u := range blocked {
		if err := ValidatePublicURL(ctx, u); err == nil {
			t.Fatalf("expected SSRF guard to block %q", u)
		}
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/search") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]string{
					{"title": "Pantheon Docs", "url": "https://example.org/pantheon", "content": "Kubernetes AI OS"},
				},
			})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Demo Page</title><script>var x=1;</script></head><body><h1>Hello</h1><p>Clean body text.</p></body></html>`))
	}))
	defer ts.Close()

	wc := &WebClient{SearchURL: ts.URL + "/search", AllowPrivateForT: true}
	wc.HTTPClient = wc.buildClient()

	res, err := wc.Fetch(ctx, ts.URL+"/page", 2000)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if res.Title != "Demo Page" || !strings.Contains(res.Text, "Clean body text.") || strings.Contains(res.Text, "var x=1") {
		t.Fatalf("unexpected fetched content: %+v", res)
	}

	hits, err := wc.Search(ctx, "pantheon", 3)
	if err != nil || len(hits) != 1 || hits[0].Title != "Pantheon Docs" {
		t.Fatalf("unexpected search hits: %+v err=%v", hits, err)
	}
}

func TestCrossProjectAndWebCodeModeHelpers(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	b := brain.NewEngine(store, "", "")
	_ = store.UpsertProject(ctx, &brain.Project{ID: "alpha", Name: "Alpha", Stage: brain.StageBuilding})
	_ = store.UpdateProjectResume(ctx, "alpha", brain.ProjectResume{
		CurrentState:        "Alpha API verified",
		NextSuggestedAction: "Open PR",
	})
	_ = store.UpsertProject(ctx, &brain.Project{ID: "beta", Name: "Beta", Stage: brain.StageSpark})
	_ = b.Retain(ctx, &brain.Claim{Scope: "project:alpha", Layer: brain.LayerDecision, Statement: "Alpha uses PostgreSQL 17", Confidence: 0.9})
	_ = b.Retain(ctx, &brain.Claim{Scope: "project:beta", Layer: brain.LayerDecision, Statement: "Beta connects to Alpha PostgreSQL service", Confidence: 0.9})

	_ = store.SetMeta(ctx, "skill:alpha:deploy", "Always run helm lint before pushing.")

	eng := NewEngine(b, nil, nil)
	execRes, err := eng.ExecuteCode(ctx, ExecRequest{
		ProjectID: "alpha",
		Code: `
			const projs = pantheon.listProjects();
			const resume = pantheon.readProjectResume("alpha");
			const hits = pantheon.recallAcrossProjects("PostgreSQL", 5);
			const sk = pantheon.readSkill("deploy");
			return {
				projectCount: projs.length,
				alphaState: resume.current_state,
				claimCount: hits.length,
				skillBody: sk ? sk.content : ""
			};
		`,
	})
	if err != nil {
		t.Fatalf("ExecuteCode cross-project helpers failed: %v", err)
	}
	m, ok := execRes.Result.(map[string]any)
	if !ok {
		t.Fatalf("expected object result, got %#v", execRes.Result)
	}
	if m["projectCount"] != float64(2) || m["alphaState"] != "Alpha API verified" || m["claimCount"].(float64) < 2 || m["skillBody"] != "Always run helm lint before pushing." {
		t.Fatalf("unexpected cross-project result: %#v", m)
	}
}
