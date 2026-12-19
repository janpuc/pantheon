//go:build e2e

package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/janpuc/pantheon/internal/engine"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestAgentWallBudgetKeepsModelUsage(t *testing.T) {
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":20}}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer model.Close()
	m := buildTestManager(t, model)
	m.Forge = nil
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	in := testBuildInput(t, m, "Create a package")
	in.JournalVersion, in.Mode, in.Budget.MaxWallSec = agentJournalVersion, "agent", 2
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	verdict, err := m.executeRunSteps(ctx, in, nil)
	if err != nil || verdict == nil || verdict.Success || !strings.Contains(verdict.Summary, "wall clock budget") {
		t.Fatalf("expected timed-out agent verdict: %+v %v", verdict, err)
	}
	run, err := m.Brain.Store.GetRun(ctx, in.RunID)
	if err != nil || run.Status != "timed_out" || run.InputTokens != 4 || run.OutputTokens != 20 {
		t.Fatalf("timed-out turn usage was lost: %+v %v", run, err)
	}
}

func TestAgentWallBudgetVerifiesPartialChange(t *testing.T) {
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []engine.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if slices.ContainsFunc(req.Messages, func(m engine.Message) bool { return m.Role == "tool" }) {
			<-r.Context().Done()
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": engine.Message{
				Role: "assistant",
				ToolCalls: []engine.ToolCall{{ID: "write", Type: "function", Function: engine.ToolFunction{
					Name: "write_file", Arguments: `{"path":"main.go","content":"package main\n"}`,
				}}},
			}, "finish_reason": "tool_calls"}},
		})
	}))
	defer model.Close()
	m := buildTestManager(t, model)
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	in := testBuildInput(t, m, "Create main.go")
	in.JournalVersion, in.Mode, in.Budget.MaxWallSec = agentRecoveryJournalVersion, "agent", 8
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	verdict, err := m.executeRunSteps(ctx, in, nil)
	if err != nil || verdict == nil || verdict.Success || verdict.BudgetHit != "wall_clock" ||
		len(verdict.Sensors) != 1 || !verdict.Sensors[0].Passed {
		t.Fatalf("wall stop did not verify partial work: %+v %v", verdict, err)
	}
	run, err := m.Brain.Store.GetRun(ctx, in.RunID)
	if err != nil || run.Status != "timed_out" || run.Error == "" || run.Error != verdict.Summary {
		t.Fatalf("wall stop did not record its error: %+v %v", run, err)
	}
	change, err := m.Brain.Store.GetForgeChangeByRun(ctx, in.RunID)
	if err != nil || change.Status != brain.ForgeStatusFailed || change.StatusReason != run.Error ||
		change.Files["main.go"] != "package main\n" || !strings.Contains(change.DiffText, "+package main") {
		t.Fatalf("wall stop did not publish the saved diff: %+v %v", change, err)
	}
}
