package brain

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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
	if strings.TrimSpace(claimed.ClaimToken) == "" || claimed.LeaseUntil == nil || !claimed.LeaseUntil.After(claimed.UpdatedAt) {
		t.Fatalf("claimed job missing claim token or lease: %+v", claimed)
	}
	if err := s.CompleteRemoteJob(ctx, job.ID, "hermes", "wrong-claim-token", 0, "bad completion"); !errors.Is(err, ErrRemoteJobConflict) {
		t.Fatalf("wrong claim token completion error = %v", err)
	}
	if err := s.CompleteRemoteJob(ctx, job.ID, "other-worker", claimed.ClaimToken, 0, "bad completion"); !errors.Is(err, ErrRemoteJobConflict) {
		t.Fatalf("wrong worker completion error = %v", err)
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
	if err := s.CompleteRemoteJob(ctx, job.ID, claimed.WorkerName, claimed.ClaimToken, 0, "built Xcode archive"); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteRemoteJob(ctx, job.ID, claimed.WorkerName, claimed.ClaimToken, 0, "duplicate"); !errors.Is(err, ErrRemoteJobConflict) {
		t.Fatalf("already completed job completion error = %v", err)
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

	if err := s.CreateAgent(ctx, &Agent{ID: "remote-agent-2", SpaceID: "space-mac", Name: "build-y", Purpose: "remote", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	fail := &RemoteJob{AgentID: "remote-agent-2", SpaceID: "space-mac", WorkerName: "hermes", ScriptPath: "scripts/fail.sh"}
	if err := s.EnqueueRemoteJob(ctx, fail); err != nil {
		t.Fatal(err)
	}
	claimedFail, err := s.ClaimRemoteJob(ctx, "hermes")
	if err != nil || claimedFail == nil || claimedFail.ID != fail.ID {
		t.Fatalf("claim failed job = %+v, %v", claimedFail, err)
	}
	if err := s.CompleteRemoteJob(ctx, fail.ID, claimedFail.WorkerName, claimedFail.ClaimToken, 2, "compile error"); err != nil {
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

func TestRemoteJobRejectsMismatchedAgentSpaceAndReclaimsExpiredLease(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	if err := s.CreateAgent(ctx, &Agent{ID: "agent-a", SpaceID: "space-a", Name: "agent-a", Purpose: "remote", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueRemoteJob(ctx, &RemoteJob{AgentID: "missing-agent", SpaceID: "space-a", WorkerName: "hermes", ScriptPath: "scripts/build.sh"}); err == nil {
		t.Fatal("missing agent was accepted")
	}
	if err := s.EnqueueRemoteJob(ctx, &RemoteJob{AgentID: "agent-a", SpaceID: "space-b", WorkerName: "hermes", ScriptPath: "scripts/build.sh"}); err == nil || !strings.Contains(err.Error(), "does not belong") {
		t.Fatalf("mismatched agent Space error = %v", err)
	}
	queued := &RemoteJob{AgentID: "agent-a", SpaceID: "space-a", WorkerName: "hermes", ScriptPath: "scripts/build.sh"}
	if err := s.EnqueueRemoteJob(ctx, queued); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteRemoteJob(ctx, queued.ID, "hermes", "anything", 0, "not claimed"); !errors.Is(err, ErrRemoteJobConflict) {
		t.Fatalf("queued job completion error = %v", err)
	}
	first, err := s.ClaimRemoteJob(ctx, "hermes")
	if err != nil || first == nil || first.ID != queued.ID {
		t.Fatalf("first claim = %+v, %v", first, err)
	}
	if err := s.execErr(ctx, `UPDATE remote_jobs SET lease_until = ? WHERE id = ?`, time.Now().UTC().Add(-time.Minute), queued.ID); err != nil {
		t.Fatal(err)
	}
	second, err := s.ClaimRemoteJob(ctx, "hermes")
	if err != nil || second == nil || second.ID != queued.ID {
		t.Fatalf("reclaim expired lease = %+v, %v", second, err)
	}
	if second.ClaimToken == first.ClaimToken {
		t.Fatal("reclaimed job reused the previous claim token")
	}
	if err := s.CompleteRemoteJob(ctx, queued.ID, "hermes", first.ClaimToken, 0, "stale worker"); !errors.Is(err, ErrRemoteJobConflict) {
		t.Fatalf("stale worker completion error = %v", err)
	}
	if err := s.CompleteRemoteJob(ctx, queued.ID, "hermes", second.ClaimToken, 0, "fresh worker"); err != nil {
		t.Fatalf("fresh worker completion error = %v", err)
	}
}

func TestRemoteJobCompletionSanitizesAndBoundsOutput(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	if err := s.CreateAgent(ctx, &Agent{ID: "agent-output", SpaceID: "space-out", Name: "agent-output", Purpose: "remote", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	job := &RemoteJob{AgentID: "agent-output", SpaceID: "space-out", WorkerName: "hermes", ScriptPath: "scripts/build.sh"}
	if err := s.EnqueueRemoteJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimRemoteJob(ctx, "hermes")
	if err != nil || claimed == nil {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	token := "ghp_" + "0123456789abcdefghij"
	payload := strings.Repeat("A", MaxRemoteJobOutputBytes+4096) + "\x00\xff" + token + " suffix-sentinel"
	if err := s.CompleteRemoteJob(ctx, job.ID, claimed.WorkerName, claimed.ClaimToken, 0, payload); err != nil {
		t.Fatalf("complete with NUL and oversized output: %v", err)
	}
	stored, err := s.GetRemoteJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(stored.Output, 0) || !utf8.ValidString(stored.Output) {
		t.Fatalf("stored output still has NUL or invalid UTF-8: bytes=%d", len(stored.Output))
	}
	if len(stored.Output) > MaxRemoteJobOutputBytes {
		t.Fatalf("stored output was not bounded: %d > %d", len(stored.Output), MaxRemoteJobOutputBytes)
	}
	if !strings.Contains(stored.Output, "suffix-sentinel") || strings.Contains(stored.Output, token) || !strings.Contains(stored.Output, "[REDACTED_TOKEN]") {
		t.Fatalf("stored output was not sanitized as expected: %q", stored.Output[len(stored.Output)-160:])
	}
}
