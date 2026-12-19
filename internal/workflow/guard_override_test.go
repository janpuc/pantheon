package workflow

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
)

func TestGuardRefusalAndSingleUseOverrideAudit(t *testing.T) {
	dummy := httptest.NewServer(http.NotFoundHandler())
	defer dummy.Close()
	m := buildTestManager(t, dummy)
	ctx := context.Background()
	in := RunInput{RunID: "agent-guard", ProjectID: "test-space"}
	cmd := "kubectl delete pvc data-0"
	if _, err := m.authorizeAgentCommand(ctx, in, cmd); err == nil || !strings.HasPrefix(err.Error(), agenttools.PolicyRefusalPrefix) || !strings.Contains(err.Error(), "hard-deny") {
		t.Fatalf("ungranted command was not refused with the shared policy prefix: %v", err)
	}
	items, err := m.Brain.Store.ListOpenBlockedItems(ctx, "test-space")
	if err != nil || len(items) != 1 {
		t.Fatalf("blocked items = %+v, %v", items, err)
	}
	blocked := items[0]
	if blocked.Kind != "irreversible" || blocked.Command != cmd || blocked.Rule != "kubectl-delete-persistent" || blocked.Body == "" || blocked.Resume == "" {
		t.Fatalf("unexpected guard blocked item: %+v", blocked)
	}
	events, _ := m.Brain.Store.ListEventsAfterSeq(ctx, 0, "test-space", in.RunID, 100)
	requireEventKind(t, events, brain.EventGuardRefused)
	if err := m.Brain.Store.GrantGuardOverride(ctx, "test-space", in.RunID, blocked.ID, cmd, blocked.Rule, "Jan approved one-off cleanup"); err != nil {
		t.Fatal(err)
	}
	events, _ = m.Brain.Store.ListEventsAfterSeq(ctx, 0, "test-space", in.RunID, 100)
	requireEventKind(t, events, brain.EventGuardOverridden)

	other := "kubectl delete pvc other-0"
	if _, err := m.authorizeAgentCommand(ctx, in, other); err == nil {
		t.Fatal("different command used the override")
	}
	override, err := m.Brain.Store.GetGuardOverride(ctx, in.RunID, cmd)
	if err != nil || override.Consumed {
		t.Fatalf("different command consumed original override: %+v, %v", override, err)
	}
	approvedCtx, err := m.authorizeAgentCommand(ctx, in, cmd)
	if err != nil {
		t.Fatalf("granted exact command was refused: %v", err)
	}
	if router.GuardApprovalHash(approvedCtx) != router.CommandHash(cmd) {
		t.Fatalf("authorized context missing approval hash")
	}
	if _, err := m.authorizeAgentCommand(ctx, in, cmd); err == nil {
		t.Fatal("second execution of same command was allowed")
	}
	refusals := 0
	events, _ = m.Brain.Store.ListEventsAfterSeq(ctx, 0, "test-space", in.RunID, 100)
	for _, ev := range events {
		if ev.Kind == brain.EventGuardRefused {
			refusals++
		}
	}
	if refusals != 3 {
		t.Fatalf("guard.refused count = %d, want 3", refusals)
	}
}

func TestAgentToolShellUsesSingleUseGuardOverride(t *testing.T) {
	dummy := httptest.NewServer(http.NotFoundHandler())
	defer dummy.Close()
	m := buildTestManager(t, dummy)
	m.Runtime = &runtime.LocalRuntime{BaseDir: t.TempDir()}
	ctx := context.Background()
	in := RunInput{RunID: "agent-shell-guard", ProjectID: "test-space"}
	h, err := m.Runtime.Create(ctx, runtime.SandboxSpec{RunID: in.RunID, ProjectID: in.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	tools, err := agenttools.NewToolset(m.Runtime, h, m.agentToolOptions(in, h, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	cmd := "kubectl delete pvc data-0"
	args := `{"command":` + `"` + cmd + `"` + `}`
	out, failed, _ := tools.Dispatch(ctx, "run", args)
	if !failed || !strings.Contains(out, "hard-deny") {
		t.Fatalf("first shell run was not hard-denied: %s failed=%v", out, failed)
	}
	items, _ := m.Brain.Store.ListOpenBlockedItems(ctx, "test-space")
	if len(items) != 1 {
		t.Fatalf("expected one irreversible blocked item: %+v", items)
	}
	if err := m.Brain.Store.GrantGuardOverride(ctx, "test-space", in.RunID, items[0].ID, cmd, items[0].Rule, "Jan approved one-off cleanup"); err != nil {
		t.Fatal(err)
	}
	out, failed, _ = tools.Dispatch(ctx, "run", args)
	if strings.Contains(out, "hard-deny") {
		t.Fatalf("granted shell command was still hard-denied: %s", out)
	}
	if !failed && !strings.Contains(out, "Exit code:") {
		t.Fatalf("unexpected shell output: %s", out)
	}
	out, failed, _ = tools.Dispatch(ctx, "run", args)
	if !failed || !strings.Contains(out, "hard-deny") {
		t.Fatalf("replayed shell command was not hard-denied: %s failed=%v", out, failed)
	}
}

func requireEventKind(t *testing.T, events []brain.OrderedEvent, kind string) {
	t.Helper()
	for _, ev := range events {
		if ev.Kind == kind {
			return
		}
	}
	t.Fatalf("expected event %q in %+v", kind, events)
}
