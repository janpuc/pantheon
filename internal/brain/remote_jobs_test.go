package brain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRemoteJobEnqueueClaimHeartbeatCompleteStreamsAgentEvents(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	agent := &Agent{ID: "remote-agent-1", SpaceID: "space-mac", Name: "build-xcode", Purpose: "remote", Intent: "Build on hermes", Status: "running"}
	if err := s.CreateAgent(ctx, agent); err != nil {
		t.Fatal(err)
	}
	job := &RemoteJob{
		AgentID: "remote-agent-1", SpaceID: "space-mac", WorkerName: "hermes", Repo: "notes",
		CommitRev: "abc1234", ScriptPath: "scripts/build.sh", Args: []string{"--release", "fast"},
	}
	if err := s.EnqueueRemoteJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if job.ID == "" || job.Status != RemoteJobQueued || job.CreatedAt.IsZero() {
		t.Fatalf("enqueued job = %+v", job)
	}
	if got, err := s.GetRemoteJob(ctx, job.ID); err != nil || got.WorkerName != "hermes" || len(got.Args) != 2 || got.ArgsJSON == nil {
		t.Fatalf("GetRemoteJob = %+v, %v", got, err)
	}
	if got, err := s.ClaimRemoteJob(ctx, "other-worker"); err != nil || got != nil {
		t.Fatalf("claim for other worker = %+v, %v", got, err)
	}
	claimed, err := s.ClaimRemoteJob(ctx, "hermes")
	if err != nil || claimed == nil || claimed.ID != job.ID || claimed.Status != RemoteJobRunning {
		t.Fatalf("ClaimRemoteJob = %+v, %v", claimed, err)
	}
	if again, err := s.ClaimRemoteJob(ctx, "hermes"); err != nil || again != nil {
		t.Fatalf("second claim = %+v, %v", again, err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := s.UpdateRemoteJobHeartbeat(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	heartbeat, err := s.GetRemoteJob(ctx, job.ID)
	if err != nil || !heartbeat.UpdatedAt.After(claimed.UpdatedAt) {
		t.Fatalf("heartbeat did not advance updated_at: %+v before %+v %v", heartbeat, claimed, err)
	}
	if err := s.CompleteRemoteJob(ctx, job.ID, 0, "built Xcode archive"); err != nil {
		t.Fatal(err)
	}
	completed, err := s.GetRemoteJob(ctx, job.ID)
	if err != nil || completed.Status != RemoteJobSucceeded || completed.ExitCode != 0 || completed.Output != "built Xcode archive" {
		t.Fatalf("completed job = %+v, %v", completed, err)
	}
	updatedAgent, err := s.GetAgent(ctx, agent.ID)
	if err != nil || updatedAgent.Status != "succeeded" || updatedAgent.ResultID != job.ID || updatedAgent.FinishedAt == nil {
		t.Fatalf("updated agent = %+v, %v", updatedAgent, err)
	}
	events, err := s.ListEventsAfterSeq(ctx, 0, "space-mac", agent.ID, 100)
	if err != nil || len(events) != 2 || events[0].Kind != EventAgentStep || events[1].Kind != EventAgentFinished {
		t.Fatalf("remote job events = %+v, %v", events, err)
	}
	var step map[string]any
	if err := json.Unmarshal(events[0].Data, &step); err != nil {
		t.Fatal(err)
	}
	if step["tool"] != "remote_worker" || step["worker_name"] != "hermes" || step["exit_code"] != float64(0) || !strings.Contains(step["output"].(string), "built Xcode archive") {
		t.Fatalf("agent.step data = %+v", step)
	}

	fail := &RemoteJob{AgentID: "remote-agent-2", SpaceID: "space-mac", WorkerName: "hermes", ScriptPath: "scripts/fail.sh"}
	if err := s.EnqueueRemoteJob(ctx, fail); err != nil {
		t.Fatal(err)
	}
	claimedFail, err := s.ClaimRemoteJob(ctx, "hermes")
	if err != nil || claimedFail == nil || claimedFail.ID != fail.ID {
		t.Fatalf("claim failed job = %+v, %v", claimedFail, err)
	}
	if err := s.CompleteRemoteJob(ctx, fail.ID, 2, "compile error"); err != nil {
		t.Fatal(err)
	}
	failedJob, err := s.GetRemoteJob(ctx, fail.ID)
	if err != nil || failedJob.Status != RemoteJobFailed || failedJob.ExitCode != 2 {
		t.Fatalf("failed job = %+v, %v", failedJob, err)
	}
	listed, err := s.ListRemoteJobs(ctx, "hermes", RemoteJobFailed, 10)
	if err != nil || len(listed) != 1 || listed[0].ID != fail.ID {
		t.Fatalf("ListRemoteJobs failed = %+v, %v", listed, err)
	}
}

func TestRemoteJobRejectsUnsafeScriptPathsAndBadArgs(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	for _, path := range []string{"", "../escape.sh", "/etc/passwd", "scripts/ok.sh;rm -rf /", "scripts/$(id).sh", "scripts/..hidden", "scripts/run two.sh"} {
		job := &RemoteJob{WorkerName: "hermes", ScriptPath: path}
		if err := s.EnqueueRemoteJob(ctx, job); err == nil {
			t.Fatalf("unsafe path %q was accepted", path)
		}
	}
	if err := s.EnqueueRemoteJob(ctx, &RemoteJob{WorkerName: "hermes", ScriptPath: "scripts/build.sh", ArgsJSON: json.RawMessage(`{"bad":true}`)}); err == nil {
		t.Fatal("non-array args_json was accepted")
	}
	if err := s.EnqueueRemoteJob(ctx, &RemoteJob{WorkerName: "hermes", ScriptPath: "scripts/build.sh", ArgsJSON: json.RawMessage(`["ok"]`)}); err != nil {
		t.Fatalf("valid remote job rejected: %v", err)
	}
}
