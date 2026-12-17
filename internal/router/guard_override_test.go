package router

import "testing"

func TestGuardOverrideRequiresExactUnconsumedCommandHash(t *testing.T) {
	const cmd = "kubectl delete pvc data-0"
	violation := CheckCommandWithOverride(cmd, nil)
	if violation == nil || violation.Rule != "kubectl-delete-persistent" || violation.Reason == "" {
		t.Fatalf("expected hard-deny violation, got %+v", violation)
	}
	if err := CheckCommand(cmd); err == nil {
		t.Fatal("CheckCommand allowed a hard-denied command")
	}
	if CommandHash("  "+cmd+"  \n") != CommandHash(cmd) || CommandHash(cmd) == CommandHash(cmd+" --wait") {
		t.Fatalf("CommandHash did not normalize trimmed command")
	}
	valid := &GuardOverride{Reason: "Jan approved one-off volume cleanup", CommandHash: CommandHash(cmd)}
	if got := CheckCommandWithOverride(cmd, valid); got != nil {
		t.Fatalf("matching override was refused: %+v", got)
	}
	if got := CheckCommandWithOverride(cmd+" --wait", valid); got == nil {
		t.Fatal("override allowed a different command")
	}
	consumed := &GuardOverride{Reason: valid.Reason, CommandHash: valid.CommandHash, Consumed: true}
	if got := CheckCommandWithOverride(cmd, consumed); got == nil {
		t.Fatal("consumed override allowed a replay")
	}
	noReason := &GuardOverride{CommandHash: valid.CommandHash}
	if got := CheckCommandWithOverride(cmd, noReason); got == nil {
		t.Fatal("override without a reason allowed a command")
	}
	if got := CheckCommandWithOverride("go test -race ./...", valid); got != nil {
		t.Fatalf("non-denied command was blocked: %+v", got)
	}
}
