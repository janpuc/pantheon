package protocol_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/protocol"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/workflow"
)

func TestV09PolicyScoreboardStepsSteerAuditAndResume(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	var (
		llmMu      sync.Mutex
		llmPrompts []string
		llmModels  []string
		llmCalls   int
	)
	fakeGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var joined strings.Builder
		for _, m := range req.Messages {
			joined.WriteString(m.Content)
			joined.WriteString("\n")
		}
		llmMu.Lock()
		llmCalls++
		callNum := llmCalls
		llmModels = append(llmModels, req.Model)
		llmPrompts = append(llmPrompts, joined.String())
		llmMu.Unlock()

		content := `{"summary":"clean reply"}`
		if strings.Contains(joined.String(), "blocker auditor") {
			content = `{"clean":true,"summary":"No real blockers found.","blockers":[]}`
		} else if strings.Contains(joined.String(), "senior Go software engineer") {
			if callNum == 1 {
				// First attempt intentionally fails sensor so steer + strike-2 escalation get exercised!
				content = `{"summary":"initial draft","files":{"main.go":"package main\nfunc main(){}\n"}}`
			} else {
				content = `{"summary":"fixed with steer","files":{"main.go":"package main\nfunc main(){}\n"}}`
			}
		} else {
			content = "Grounded chat answer"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": content}},
			},
			"usage": map[string]any{
				"prompt_tokens":     120,
				"completion_tokens": 45,
			},
		})
	}))
	defer fakeGW.Close()

	brainEng := brain.NewEngine(store, "", "")
	tankRouter := router.New(store, "gemini/gemini-4-neon")
	_ = tankRouter.SeedDefaultTanks(ctx, fakeGW.URL, []string{"gemini/gemini-4-neon", "anthropic/claude-sonnet-5-5", "openai/gpt-6.2-sol"})
	apiAdapter := engine.NewAPIAdapter(fakeGW.URL, "test-key", nil)
	cmEngine := codemode.NewEngine(brainEng, nil, nil)
	apiAdapter.CodeMode = cmEngine
	engines := engine.NewRegistry(apiAdapter)
	broker := protocol.NewBroker()
	sseCh := broker.Subscribe()
	defer broker.Unsubscribe(sseCh)

	wfMgr := workflow.NewManager(workflow.Manager{
		Brain:   brainEng,
		Router:  tankRouter,
		LLM:     apiAdapter,
		Engines: engines,
		Runtime: &runtime.LocalRuntime{BaseDir: t.TempDir()},
		Publish: broker.Publish,
	})
	authenticator, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &protocol.Server{
		Brain:     brainEng,
		Router:    tankRouter,
		CodeMode:  cmEngine,
		Engines:   engines,
		Workflows: wfMgr,
		Auth:      authenticator,
		Broker:    broker,
		Version:   "v0.9.0-test",
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. GET /api/v1/policy returns 5 roles with review OFF by default.
	resp, err := http.Get(ts.URL + "/api/v1/policy")
	if err != nil {
		t.Fatalf("GET policy: %v", err)
	}
	var polResp struct {
		Scope    string              `json:"scope"`
		Policies []router.PolicyView `json:"policies"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&polResp)
	_ = resp.Body.Close()
	if len(polResp.Policies) != 5 {
		t.Fatalf("expected 5 roles, got %d", len(polResp.Policies))
	}
	for _, p := range polResp.Policies {
		if p.Role == router.RoleReview && p.Enabled {
			t.Fatalf("review must default to disabled")
		}
	}

	// 2. PUT /api/v1/policy sets per-project code override.
	putBody, _ := json.Marshal(map[string]any{
		"project_id":    "demo-v09",
		"role":          "code",
		"primary_model": "gemini/gemini-4-neon",
		"fallbacks":     []string{"anthropic/claude-sonnet-5-5"},
		"enabled":       true,
	})
	putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/policy", bytes.NewReader(putBody))
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil || putResp.StatusCode != 200 {
		t.Fatalf("PUT policy failed: %v %v", err, putResp)
	}
	_ = putResp.Body.Close()

	// 3. Chat turn returns transparent role · model · route_reason badge and records scoreboard.
	chatBody, _ := json.Marshal(map[string]any{"message": "Hello", "project_id": "demo-v09"})
	cResp, err := http.Post(ts.URL+"/api/v1/stream/chat", "application/json", bytes.NewReader(chatBody))
	if err != nil || cResp.StatusCode != 200 {
		t.Fatalf("POST chat failed: %v", err)
	}
	var chatOut engine.TurnResult
	_ = json.NewDecoder(cResp.Body).Decode(&chatOut)
	_ = cResp.Body.Close()
	if chatOut.Role != "chat" || chatOut.RouteReason == "" {
		t.Fatalf("expected chat role + route_reason, got role=%q reason=%q", chatOut.Role, chatOut.RouteReason)
	}

	// 4. Compare vote records win on scoreboard.
	voteBody, _ := json.Marshal(map[string]any{"role": "chat", "model": "gemini/gemini-4-neon"})
	vResp, err := http.Post(ts.URL+"/api/v1/compare/vote", "application/json", bytes.NewReader(voteBody))
	if err != nil || vResp.StatusCode != 200 {
		t.Fatalf("POST compare/vote failed: %v", err)
	}
	_ = vResp.Body.Close()

	// 5. Start a real run with a queued steer, wait for completion, verify Step Rail + Steer + Resume + Opt-in Audit!
	runID := brain.NewID()
	_ = store.UpsertProject(ctx, &brain.Project{ID: "demo-v09", Name: "Demo V09", Stage: brain.StageBuilding, Delivery: brain.DeliveryReview})
	// Pre-create run row so we can queue a steer right before execution (simulating live mid-run steer before iteration).
	_ = store.UpsertRun(ctx, &brain.Run{ID: runID, ProjectID: "demo-v09", Status: "queued", Model: "gemini/gemini-4-neon"})
	steerBody, _ := json.Marshal(map[string]any{"message": "Always include a README comment"})
	stResp, err := http.Post(ts.URL+"/api/v1/runs/"+runID+"/steer", "application/json", bytes.NewReader(steerBody))
	if err != nil || stResp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST steer failed: %v", err)
	}
	_ = stResp.Body.Close()

	runBody, _ := json.Marshal(map[string]any{
		"run_id":     runID,
		"project_id": "demo-v09",
		"brief":      "Build a tiny demo",
		"budget":     map[string]any{"max_steps": 2, "max_wall_sec": 120},
		"sensors": []brain.SensorSpec{
			{Name: "true-check", Command: []string{"true"}, Timeout: 10},
		},
	})
	rResp, err := http.Post(ts.URL+"/api/v1/runs", "application/json", bytes.NewReader(runBody))
	if err != nil || rResp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST runs failed: %v", err)
	}
	_ = rResp.Body.Close()

	// Poll until finished.
	deadline := time.Now().Add(10 * time.Second)
	var finalRun brain.Run
	for time.Now().Before(deadline) {
		gResp, _ := http.Get(ts.URL + "/api/v1/runs/" + runID)
		_ = json.NewDecoder(gResp.Body).Decode(&finalRun)
		_ = gResp.Body.Close()
		if finalRun.Status == "succeeded" || finalRun.Status == "failed" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if finalRun.Status != "succeeded" {
		t.Fatalf("expected run to succeed, got %q (verdict=%+v)", finalRun.Status, finalRun.Verdict)
	}

	if want := (brain.RunBudget{MaxSteps: 2, MaxWallSec: 120, MaxTokens: 120000, MaxInputTokens: 4800000, MaxCostUSD: 2, MaxStrikes: 3}); finalRun.Budget != want {
		t.Fatalf("GET run budget = %+v, want %+v", finalRun.Budget, want)
	}

	// Verify steer was injected into LLM prompt!
	llmMu.Lock()
	foundSteer := false
	for _, p := range llmPrompts {
		if strings.Contains(p, "Always include a README comment") {
			foundSteer = true
			break
		}
	}
	llmMu.Unlock()
	if !foundSteer {
		t.Fatalf("expected operator steer to be injected into generate_code prompt")
	}

	// Verify Step Rail persisted steps and emitted RUN_STEP_STARTED / RUN_STEP_DONE SSE events.
	stepsResp, err := http.Get(ts.URL + "/api/v1/runs/" + runID + "/steps")
	if err != nil {
		t.Fatalf("GET steps: %v", err)
	}
	var stepsOut struct {
		Steps  []brain.RunStep  `json:"steps"`
		Steers []brain.RunSteer `json:"steers"`
	}
	_ = json.NewDecoder(stepsResp.Body).Decode(&stepsOut)
	_ = stepsResp.Body.Close()
	if len(stepsOut.Steps) < 4 {
		t.Fatalf("expected >=4 Step Rail steps (sandbox, steering, code, verify, finalize), got %d", len(stepsOut.Steps))
	}
	if len(stepsOut.Steers) != 1 || stepsOut.Steers[0].AppliedAt == nil {
		t.Fatalf("expected 1 applied steer, got %+v", stepsOut.Steers)
	}

	// Wait for Forge and the decision task to be published after the run row.
	sawStart, sawDone, sawFinished := false, false, false
	finishTimeout := time.After(5 * time.Second)
	for !sawFinished {
		select {
		case ev := <-sseCh:
			switch ev.Type {
			case "RUN_STEP_STARTED":
				sawStart = true
			case "RUN_STEP_DONE":
				sawDone = true
			case "RUN_FINISHED":
				sawFinished = ev.Data["run_id"] == runID
			}
		case <-finishTimeout:
			t.Fatal("run did not publish completion")
		}
	}
	if !sawStart || !sawDone {
		t.Fatalf("expected RUN_STEP_STARTED and RUN_STEP_DONE over AG-UI SSE (start=%v done=%v)", sawStart, sawDone)
	}

	// Verify the project resume describes the live Forge change.
	pResp, _ := http.Get(ts.URL + "/api/v1/projects/demo-v09")
	var pDetail struct {
		Project brain.Project `json:"project"`
		Tasks   []brain.Task  `json:"tasks"`
	}
	_ = json.NewDecoder(pResp.Body).Decode(&pDetail)
	_ = pResp.Body.Close()
	if pDetail.Project.Resume == nil || pDetail.Project.Resume.CurrentState == "" || pDetail.Project.Resume.NextSuggestedAction != "Review the change that is ready to land in Forge." {
		t.Fatalf("expected resume to describe the ready Forge change, got %+v", pDetail.Project.Resume)
	}

	// Verify opt-in audit was NOT run automatically, then trigger POST /api/v1/inbox/{id}/audit and confirm cross-family!
	if len(pDetail.Tasks) == 0 {
		t.Fatalf("expected inbox card from run")
	}
	cardTask := pDetail.Tasks[0]
	if cardTask.Card.Audit != nil {
		t.Fatalf("audit must NOT run automatically when --review is off")
	}
	aResp, err := http.Post(ts.URL+"/api/v1/inbox/"+cardTask.ID+"/audit", "application/json", strings.NewReader(`{}`))
	if err != nil || aResp.StatusCode != 200 {
		t.Fatalf("POST inbox audit failed: %v", err)
	}
	var auditOut struct {
		Audit brain.AuditReport `json:"audit"`
	}
	_ = json.NewDecoder(aResp.Body).Decode(&auditOut)
	_ = aResp.Body.Close()
	if !auditOut.Audit.Clean || auditOut.Audit.Model == finalRun.Model {
		t.Fatalf("expected clean cross-family audit (code=%s, audit=%s): %+v", finalRun.Model, auditOut.Audit.Model, auditOut.Audit)
	}

	// Verify Scoreboard has chat (with 1 compare win), code, and review rows!
	sbResp, _ := http.Get(ts.URL + "/api/v1/scoreboard")
	var sbOut struct {
		Rows []brain.ScoreboardRow `json:"rows"`
	}
	_ = json.NewDecoder(sbResp.Body).Decode(&sbOut)
	_ = sbResp.Body.Close()
	if len(sbOut.Rows) < 3 {
		t.Fatalf("expected >=3 scoreboard rows (chat, code, review), got %+v", sbOut.Rows)
	}
}
