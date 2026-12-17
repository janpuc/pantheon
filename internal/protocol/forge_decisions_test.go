package protocol

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/sandboxsec"
	"github.com/janpuc/pantheon/internal/workflow"
)

func forgeRequest(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestGetForgeChangeByNumber(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ch := &brain.ForgeChange{ID: "chg-demo", SpaceID: "demo", Title: "A change"}
	if err := srv.Brain.Store.UpsertForgeChange(t.Context(), ch); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"demo%231", "%231?space_id=demo", "1?space_id=demo", ch.ID, ch.ShortID} {
		w := forgeRequest(h, http.MethodGet, "/api/v1/forge/changes/"+ref, "")
		var out brain.ForgeChange
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.ID != ch.ID ||
			out.Number != 1 || out.DisplayID != "#1" || out.ShortID != ch.ShortID {
			t.Errorf("%s: unexpected response %d %s", ref, w.Code, w.Body)
		}
	}
	for _, ref := range []string{"%231", "1", "other%231", "1?space_id=other"} {
		w := forgeRequest(h, http.MethodGet, "/api/v1/forge/changes/"+ref, "")
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: expected not found, got %d %s", ref, w.Code, w.Body)
		}
	}
}

func TestForgeGateDecisionsRetryRestoreAndLandConflicts(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx, store := t.Context(), srv.Brain.Store
	if err := store.UpsertProject(ctx, &brain.Project{ID: "decision-space"}); err != nil {
		t.Fatal(err)
	}
	dispatched := make(chan workflow.RunInput, 4)
	killed := make(chan string, 1)
	var failDispatch atomic.Bool
	ingress := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			killed <- r.URL.RequestURI()
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var in workflow.RunInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		dispatched <- in
		if failDispatch.Swap(false) {
			http.Error(w, "injected dispatch failure", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"invocationId":"inv-test","status":"Accepted"}`)
	}))
	defer ingress.Close()
	const worker, frontier = "test/worker", "test/frontier"
	srv.Router.SetRolesConfig(router.RolesConfig{Code: router.RoleConfig{Primary: worker}, Deep: router.RoleConfig{Primary: frontier}})
	if err := srv.Router.SeedConfiguredModels(ctx, ingress.URL, "", []router.ModelConfig{
		{ID: worker, Tier: router.TierWorkhorse}, {ID: frontier, Tier: router.TierFrontier},
	}); err != nil {
		t.Fatal(err)
	}
	srv.Workflows = workflow.NewManager(workflow.Manager{Brain: srv.Brain, Router: srv.Router, Forge: srv.Forge, RestateIngress: ingress.URL, RestateAdmin: ingress.URL})

	gate := func(id string) *brain.ForgeChange {
		t.Helper()
		run := &brain.Run{ID: "run-" + id, ProjectID: "decision-space", Status: "failed", Brief: "Build a working solution with regression tests."}
		if err := store.UpsertRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		ch := &brain.ForgeChange{ID: "change-" + id, SpaceID: run.ProjectID, RunID: run.ID, Brief: run.Brief, Status: brain.ForgeStatusGate, Title: "Build a working solution with tests", Gate: &brain.ForgeGate{
			Question: "Should this work continue on the configured Frontier model?", TaskID: "gate-" + id,
			Options: []brain.ForgeGateOption{{Key: "approve", Model: frontier}, {Key: "retry", Model: worker}, {Key: "decline"}},
		}}
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateTask(ctx, &brain.Task{ID: ch.Gate.TaskID, ProjectID: ch.SpaceID, Kind: brain.TaskKindHumanGate, Status: brain.TaskStatusWaitingHuman, Card: &brain.InboxCard{RunID: run.ID}}); err != nil {
			t.Fatal(err)
		}
		return ch
	}
	path := func(ch *brain.ForgeChange, action string) string {
		return "/api/v1/forge/changes/" + url.PathEscape(ch.SpaceID+ch.DisplayID) + "/" + action
	}
	for _, c := range []struct{ choice, model, role string }{{"approve", frontier, "deep"}, {"retry", worker, "code"}} {
		ch := gate(c.choice)
		w := forgeRequest(h, http.MethodPost, path(ch, "decide"), `{"choice":"`+c.choice+`"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("decide %s: %d %s", c.choice, w.Code, w.Body)
		}
		select {
		case in := <-dispatched:
			if in.Model != c.model || in.Role != c.role || in.Brief != ch.Brief || in.RetryOf != ch.ID {
				t.Fatalf("wrong model or provenance for %s: %+v", c.choice, in)
			}
		case <-time.After(time.Second):
			t.Fatal("No retry dispatched")
		}
	}
	legacy := &brain.ForgeChange{ID: "legacy-gate", SpaceID: "decision-space", RunID: "legacy-run", Status: brain.ForgeStatusGate}
	if err := store.UpsertForgeChange(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	w := forgeRequest(h, http.MethodPost, path(legacy, "decide"), `{"choice":"retry","brief":"Build from the recovered legacy instructions."}`)
	if w.Code != http.StatusOK {
		t.Fatalf("legacy gate decision: %d %s", w.Code, w.Body)
	}
	select {
	case in := <-dispatched:
		if in.Model != worker || in.Brief != "Build from the recovered legacy instructions." || in.RetryOf != legacy.ID {
			t.Fatalf("wrong legacy retry: %+v", in)
		}
	case <-time.After(time.Second):
		t.Fatal("No legacy retry dispatched")
	}
	pending := gate("pending")
	failDispatch.Store(true)
	w = forgeRequest(h, http.MethodPost, path(pending, "decide"), `{"choice":"retry"}`)
	if w.Code == http.StatusOK {
		t.Fatalf("expected dispatch failure: %s", w.Body)
	}
	first := <-dispatched
	stillOpen, err := store.GetForgeChange(ctx, pending.ID)
	if err != nil || stillOpen.Status != brain.ForgeStatusGate {
		t.Fatalf("dispatch failure consumed the gate: %+v %v", stillOpen, err)
	}
	openCard, err := store.GetTask(ctx, pending.Gate.TaskID)
	if err != nil || openCard.Status != brain.TaskStatusWaitingHuman {
		t.Fatalf("dispatch failure consumed the card: %+v %v", openCard, err)
	}
	w = forgeRequest(h, http.MethodPost, path(pending, "decide"), `{"choice":"decline"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("a pending retry must not be declined: %d %s", w.Code, w.Body)
	}
	w = forgeRequest(h, http.MethodPost, path(pending, "decide"), `{"choice":"retry"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("pending retry did not resume: %d %s", w.Code, w.Body)
	}
	second := <-dispatched
	if first.RunID == "" || first.RunID != second.RunID || first.Brief != second.Brief {
		t.Fatalf("pending retry did not preserve input: %+v vs %+v", first, second)
	}
	ch := gate("decline")
	w = forgeRequest(h, http.MethodGet, strings.TrimSuffix(path(ch, "land"), "/land"), "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), ch.Gate.Question) || !strings.Contains(w.Body.String(), ch.Gate.TaskID) {
		t.Fatalf("gate detail omitted the decision: %d %s", w.Code, w.Body)
	}
	w = forgeRequest(h, http.MethodPost, path(ch, "land"), "")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Only ready changes can land") {
		t.Fatalf("landing a gate: %d %s", w.Code, w.Body)
	}
	w = forgeRequest(h, http.MethodPost, path(ch, "decide"), `{"choice":"decline"}`)
	status, _ := store.GetForgeChange(ctx, ch.ID)
	card, _ := store.GetTask(ctx, ch.Gate.TaskID)
	if w.Code != http.StatusOK || status.Status != brain.ForgeStatusDeclined || status.Gate != nil || status.StatusActor != "user" || card.Status != brain.TaskStatusDone {
		t.Fatalf("decline did not close the gate: %d %+v %+v", w.Code, status, card)
	}
	w = forgeRequest(h, http.MethodPost, path(ch, "retry"), `{"model":`)
	if w.Code != http.StatusBadRequest || len(dispatched) != 0 {
		t.Fatalf("malformed retry should not dispatch: %d %s", w.Code, w.Body)
	}
	w = forgeRequest(h, http.MethodPost, path(ch, "retry"), `{"model":"`+worker+`"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("retry declined: %d %s", w.Code, w.Body)
	}
	in := <-dispatched
	linked, _ := store.GetForgeChangeByRun(ctx, in.RunID)
	if linked.RetryOf != ch.ID || linked.Brief != ch.Brief || linked.Number <= ch.Number {
		t.Fatalf("invalid retry change: %+v", linked)
	}
	w = forgeRequest(h, http.MethodPost, path(linked, "land"), "")
	if w.Code != http.StatusConflict {
		t.Fatalf("land accepted active change: %d %s", w.Code, w.Body)
	}
	w = forgeRequest(h, http.MethodPost, "/api/v1/runs/"+in.RunID+"/cancel", `{"reason":"Cancelled by you"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status_reason":"Cancelled by you."`) {
		t.Fatalf("cancel did not persist: %d %s", w.Code, w.Body)
	}
	select {
	case uri := <-killed:
		if uri != "/invocations/inv-test?mode=kill" {
			t.Fatalf("unexpected cancellation request: %s", uri)
		}
	default:
		t.Fatal("cancel did not stop the durable invocation")
	}
	w = forgeRequest(h, http.MethodPost, path(linked, "land"), "")
	if w.Code != http.StatusConflict {
		t.Fatalf("land accepted abandoned change: %d %s", w.Code, w.Body)
	}
	conflict := &brain.ForgeChange{ID: "conflicting-change", SpaceID: ch.SpaceID, Status: brain.ForgeStatusConflict}
	if err := store.UpsertForgeChange(ctx, conflict); err != nil {
		t.Fatal(err)
	}
	w = forgeRequest(h, http.MethodPost, path(conflict, "land"), "")
	if w.Code != http.StatusConflict {
		t.Fatalf("land accepted conflicting change: %d %s", w.Code, w.Body)
	}
	w = forgeRequest(h, http.MethodPost, path(linked, "restore"), "")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Retry the build") {
		t.Fatalf("restore cancelled build: %d %s", w.Code, w.Body)
	}
	ch = gate("restore")
	w = forgeRequest(h, http.MethodPost, path(ch, "abandon"), "")
	if w.Code != http.StatusOK {
		t.Fatalf("abandon gate: %d %s", w.Code, w.Body)
	}
	w = forgeRequest(h, http.MethodPost, path(ch, "restore"), "")
	status, _ = store.GetForgeChange(ctx, ch.ID)
	card, _ = store.GetTask(ctx, ch.Gate.TaskID)
	if w.Code != http.StatusOK || status.Status != brain.ForgeStatusGate || status.Gate == nil || card.Status != brain.TaskStatusWaitingHuman || card.Card.ChosenOption != "" {
		t.Fatalf("restoring gate did not reopen card: %d %+v %+v", w.Code, status, card)
	}
}

func TestForgeListSnapshotRunPlanAndXRaySummary(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx, store := t.Context(), srv.Brain.Store
	run := &brain.Run{ID: "list-run", ProjectID: "list-space", Status: "running", Model: "test/model", RouteReason: "Configured primary", TraceID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	if err := store.UpsertRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	large := strings.Repeat("sample source data\n", 3000)
	ch := &brain.ForgeChange{ID: "list-change", SpaceID: run.ProjectID, RunID: run.ID, Title: "Add a compact list view", Status: brain.ForgeStatusForging, Brief: "This is the full brief.", Files: map[string]string{"main.go": large}, DiffAST: large, DiffText: large}
	if err := store.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	for i, phase := range []string{"sandbox", "generate"} {
		st := &brain.RunStep{RunID: run.ID, Seq: i + 1, Phase: phase, StepName: phase, Status: "running", Model: run.Model, RouteReason: run.RouteReason}
		if i == 0 {
			now := time.Now()
			st.FinishedAt, st.Status = &now, "done"
		}
		if err := store.UpsertRunStep(ctx, st); err != nil {
			t.Fatal(err)
		}
	}
	for path, field := range map[string]string{"/api/v1/forge/changes": "changes", "/api/v1/sync/snapshot": "forge_changes"} {
		w := forgeRequest(h, http.MethodGet, path, "")
		var payload map[string]json.RawMessage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &payload) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		if w.Body.Len() > 6000 {
			t.Fatalf("%s exceeded the snapshot budget: %d bytes", path, w.Body.Len())
		}
		var rows []map[string]any
		if err := json.Unmarshal(payload[field], &rows); err != nil || len(rows) != 1 || len(payload[field]) > 2000 {
			t.Fatalf("%s is not slim: %d bytes %v", path, len(payload[field]), err)
		}
		row := rows[0]
		for _, k := range []string{"files", "diff_ast", "diff_text", "brief"} {
			if _, found := row[k]; found {
				t.Fatalf("%s exposed full %s", path, k)
			}
		}
		if row["file_count"] != float64(1) || row["model"] != run.Model || row["current_step"] != "generate" || row["step_done"] != float64(1) || row["step_total"] != float64(4) || row["elapsed_ms"] == nil {
			t.Fatalf("missing row facts: %+v", row)
		}
	}
	now := time.Now().UTC()
	finished := &brain.Run{ID: "diff-run", ProjectID: "diff-space", Status: "succeeded", StartedAt: now.Add(-time.Second), FinishedAt: &now}
	if err := store.UpsertRun(ctx, finished); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertForgeChange(ctx, &brain.ForgeChange{ID: "diff-only", SpaceID: finished.ProjectID, RunID: finished.ID, Status: brain.ForgeStatusReady, DiffText: "diff --git a/a b/a\n+a\ndiff --git a/b b/b\n+b\n"}); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ListForgeChangeSummaries(ctx, finished.ProjectID, brain.ForgeStatusReady, 80)
	if err != nil || len(rows) != 1 || rows[0].FileCount != 2 || rows[0].DiffText != "" || rows[0].RunFinished == nil {
		t.Fatalf("diff-only summary returned incorrect metadata: %+v %v", rows, err)
	}
	w := forgeRequest(h, http.MethodGet, "/api/v1/forge/changes/"+ch.SpaceID+":"+ch.ShortID, "")
	if w.Code != http.StatusOK || w.Body.Len() < 100000 || !strings.Contains(w.Body.String(), ch.Brief) {
		t.Fatalf("detail lost files or brief: %d, %d bytes", w.Code, w.Body.Len())
	}
	w = forgeRequest(h, http.MethodGet, "/api/v1/runs/"+run.ID+"/steps", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"step_plan":[{"phase":"sandbox"`) {
		t.Fatalf("missing planned steps: %d %s", w.Code, w.Body)
	}
	untouched, err := store.SummarizeForgeXRay(ctx, ch.ID, run.ID)
	if err != nil || untouched.ObservedBy != "none" || untouched.Landlock != "unknown" || len(untouched.Counts) != 0 {
		t.Fatalf("empty X-Ray implied observations: %+v %v", untouched, err)
	}
	oldClaimTime := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	if err := store.InsertXRayEvent(ctx, &brain.ForgeXRayEvent{
		ChangeID: ch.ID, RunID: run.ID, Kind: "exec", Source: "worker", Binary: "agent-sandbox", Target: "pod-test",
		Detail: "driver=agent-sandbox claim_ms=10 landlock=false", CreatedAt: oldClaimTime,
	}); err != nil {
		t.Fatal(err)
	}
	x := sandboxsec.NewXRayRecorder(store)
	if err := x.RecordSandbox(ctx, ch.ID, run.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := x.RecordBlocked(ctx, ch.ID, run.ID, "kernel", "test", "file", "denied"); err != nil {
		t.Fatal(err)
	}
	w = forgeRequest(h, http.MethodGet, "/api/v1/forge/changes/"+url.PathEscape(ch.DisplayID)+"/xray?limit=1&space_id="+url.QueryEscape(ch.SpaceID), "")
	var ray struct {
		Events  []brain.ForgeXRayEvent
		Summary brain.ForgeXRaySummary
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &ray) != nil || len(ray.Events) != 1 || ray.Summary.Blocked != 1 || ray.Summary.Counts["sandbox"] != 2 || ray.Summary.Counts["exec"] != 0 || ray.Summary.ObservedBy != "kernel" || ray.Summary.Landlock != "on" {
		t.Fatalf("missing unpaged X-Ray summary: %d %s", w.Code, w.Body)
	}
	if event := ray.Events[0]; event.Kind != "sandbox" || event.Source != "worker" || event.Binary != "" || !event.CreatedAt.Equal(oldClaimTime) {
		t.Fatalf("historical sandbox claim was misrepresented: %+v", event)
	}
	for i, op := range []string{"worker.run", "worker.step"} {
		if err := store.InsertTraceSpan(ctx, &brain.TraceSpan{TraceID: run.TraceID, RunID: run.ID, SpanID: op, Op: op, StartedAt: run.StartedAt.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	w = forgeRequest(h, http.MethodGet, "/api/v1/runs/"+run.ID+"/trace", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"start_offset_ms":1000`) {
		t.Fatalf("missing waterfall offsets: %d %s", w.Code, w.Body)
	}
}
