package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/janpuc/pantheon/internal/brain"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func osCall(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var buf *bytes.Buffer
	if body == "" {
		buf = bytes.NewBuffer(nil)
	} else {
		buf = bytes.NewBufferString(body)
	}
	req := httptest.NewRequest(method, path, buf)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestOSRemoteWorkerJobRoutes(t *testing.T) {
	_, store, handler := newFlowTestServer(t)
	ctx := context.Background()
	agent := &brain.Agent{ID: "remote-agent", SpaceID: "space-mac", Name: "set-up-xcode", Purpose: "remote", Status: "running"}
	if err := store.CreateAgent(ctx, agent); err != nil {
		t.Fatal(err)
	}
	if rec := osCall(t, handler, http.MethodPost, "/api/v1/remote-workers/jobs", `{"worker_name":"hermes","script_path":"../escape.sh"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid enqueue status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := osCall(t, handler, http.MethodPost, "/api/v1/remote-workers/jobs", `{"worker_name":"hermes","agent_id":"remote-agent","space_id":"other-space","script_path":"scripts/build.sh"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("mismatched agent Space enqueue status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec := osCall(t, handler, http.MethodPost, "/api/v1/remote-workers/jobs", `{"worker_name":"hermes","agent_id":"remote-agent","space_id":"space-mac","repo":"notes","commit_rev":"abc123","script_path":"scripts/build.sh","args":["--release"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST remote job status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Job brain.RemoteJob `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Job.ID == "" || created.Job.Status != brain.RemoteJobQueued || created.Job.WorkerName != "hermes" {
		t.Fatalf("created job = %+v", created.Job)
	}
	rec = osCall(t, handler, http.MethodGet, "/api/v1/remote-workers/jobs?worker_name=hermes&status=queued", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET jobs status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listed struct {
		Jobs  []brain.RemoteJob `json:"jobs"`
		Count int               `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || listed.Count != 1 || len(listed.Jobs) != 1 || listed.Jobs[0].ID != created.Job.ID {
		t.Fatalf("listed jobs = %+v body=%s err=%v", listed, rec.Body.String(), err)
	}
	rec = osCall(t, handler, http.MethodPost, "/api/v1/remote-workers/hermes/claim", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST claim status=%d body=%s", rec.Code, rec.Body.String())
	}
	var claimed struct {
		Job     *brain.RemoteJob `json:"job"`
		Claimed bool             `json:"claimed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &claimed); err != nil || !claimed.Claimed || claimed.Job == nil || claimed.Job.Status != brain.RemoteJobRunning || strings.TrimSpace(claimed.Job.ClaimToken) == "" {
		t.Fatalf("claimed = %+v body=%s err=%v", claimed, rec.Body.String(), err)
	}
	rec = osCall(t, handler, http.MethodPost, "/api/v1/remote-workers/hermes/claim", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("second claim status=%d body=%s", rec.Code, rec.Body.String())
	}
	var empty struct {
		Job     *brain.RemoteJob `json:"job"`
		Claimed bool             `json:"claimed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil || empty.Claimed || empty.Job != nil {
		t.Fatalf("empty claim = %+v body=%s err=%v", empty, rec.Body.String(), err)
	}
	rec = osCall(t, handler, http.MethodPost, "/api/v1/remote-workers/jobs/"+created.Job.ID+"/complete", `{"exit_code":0,"output":"wrong","worker_name":"hermes","claim_token":"wrong-token"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST complete wrong claim status=%d body=%s", rec.Code, rec.Body.String())
	}
	completeBody, _ := json.Marshal(map[string]any{"exit_code": 0, "output": "built archive", "worker_name": claimed.Job.WorkerName, "claim_token": claimed.Job.ClaimToken})
	rec = osCall(t, handler, http.MethodPost, "/api/v1/remote-workers/jobs/"+created.Job.ID+"/complete", string(completeBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST complete status=%d body=%s", rec.Code, rec.Body.String())
	}
	var completed struct {
		Completed bool            `json:"completed"`
		Job       brain.RemoteJob `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &completed); err != nil || !completed.Completed || completed.Job.Status != brain.RemoteJobSucceeded || completed.Job.Output != "built archive" {
		t.Fatalf("completed = %+v body=%s err=%v", completed, rec.Body.String(), err)
	}
	events, err := store.ListEventsAfterSeq(ctx, 0, "space-mac", "remote-agent", 100)
	if err != nil || len(events) != 2 || events[0].Kind != brain.EventAgentStep || events[1].Kind != brain.EventAgentFinished {
		t.Fatalf("remote ordered events = %+v, %v", events, err)
	}
	storedAgent, err := store.GetAgent(ctx, "remote-agent")
	if err != nil || storedAgent.Status != "succeeded" || storedAgent.ResultID != created.Job.ID {
		t.Fatalf("agent after complete = %+v, %v", storedAgent, err)
	}
}

func TestOSRemoteWorkerRoutesRequireScopedWorkerTokens(t *testing.T) {
	srv, _, handler := newFlowTestServer(t)
	workerToken := "worker-" + "token-" + "hermes"
	srv.RemoteWorkersEnabled = true
	srv.RemoteWorkerTokens = map[string]string{"hermes": workerToken}
	call := func(method, path, body, token string) *httptest.ResponseRecorder {
		t.Helper()
		var reader *bytes.Buffer
		if body == "" {
			reader = bytes.NewBuffer(nil)
		} else {
			reader = bytes.NewBufferString(body)
		}
		req := httptest.NewRequest(method, path, reader)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := call(http.MethodGet, "/api/v1/remote-workers/jobs", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing worker token status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/v1/remote-workers/jobs", "", "wrong-worker-token"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong worker token status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec := call(http.MethodPost, "/api/v1/remote-workers/jobs", `{"worker_name":"hermes","script_path":"scripts/build.sh"}`, workerToken)
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid worker token enqueue status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/v1/remote-workers/other/claim", "", workerToken); rec.Code != http.StatusForbidden {
		t.Fatalf("worker token crossed worker scope status=%d body=%s", rec.Code, rec.Body.String())
	}
}
