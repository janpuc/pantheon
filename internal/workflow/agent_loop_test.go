package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/serverconfig"
	"github.com/janpuc/pantheon/internal/telemetry"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func TestAgentWorkflowEditsRepairsAndReplays(t *testing.T) {
	type modelRequest struct {
		Model    string
		Messages []engine.Message
		Tools    []map[string]any
	}
	const primary = "openai/primary-test"
	var mu sync.Mutex
	var requests []modelRequest
	var replay bool
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req modelRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		i := len(requests)
		if replay {
			i = 5
			if !reflect.DeepEqual(req, requests[i]) {
				t.Errorf("replay reconstructed different model messages: %+v", req.Messages)
			}
		} else {
			requests = append(requests, req)
		}
		mu.Unlock()
		if len(req.Tools) == 0 || !strings.Contains(req.Messages[0].Content, "Pantheon agent") || !strings.Contains(req.Messages[0].Content, "Repository rule for test") || !strings.Contains(req.Messages[1].Content, "Space Brain rule for test") {
			t.Errorf("missing tool schema or prompt context: %+v", req.Messages)
		}
		if req.Model != primary {
			t.Errorf("model for request %d = %q, want %q", i, req.Model, primary)
		}
		tool := func(name, args string) engine.ToolCall {
			return engine.ToolCall{ID: fmt.Sprintf("call-%d-%s", i, name), Type: "function", Function: engine.ToolFunction{Name: name, Arguments: args}}
		}
		finishReason := "tool_calls"
		var calls []engine.ToolCall
		switch i {
		case 0:
			calls = []engine.ToolCall{tool("read_file", `{"path":"source.txt"}`)}
		case 1:
			finishReason = "length"
		case 2:
			if !slices.ContainsFunc(req.Messages, func(msg engine.Message) bool {
				return msg.Role == "tool" && strings.Contains(msg.Content, "1 | original")
			}) {
				t.Error("repair lost the prior tool result")
			}
			calls = []engine.ToolCall{tool("edit_file", `{"path":"source.txt","old_text":"original","new_text":"first change"}`), tool("write_file", `{"path":"empty.txt","content":""}`)}
		case 3:
			calls = []engine.ToolCall{tool("run", `{"command":"test -f empty.txt && rm obsolete.txt"}`)}
		case 4, 6:
			calls = []engine.ToolCall{tool("finish", `{"summary":"Updated source and retired obsolete file"}`)}
		case 5:
			last := req.Messages[len(req.Messages)-1]
			if last.Role != "user" || !strings.Contains(last.Content, "sensor repair marker") || !slices.ContainsFunc(req.Messages, func(msg engine.Message) bool {
				return msg.Role == "tool" && msg.Name == "run" && strings.Contains(msg.Content, "Exit code: 0")
			}) {
				t.Error("repair did not receive sensor feedback and prior tool history")
			}
			calls = []engine.ToolCall{tool("edit_file", `{"path":"source.txt","old_text":"first change","new_text":"verified change"}`)}
		default:
			t.Errorf("unexpected request %d", i)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": engine.Message{Role: "assistant", ToolCalls: calls}, "finish_reason": finishReason}},
			"usage":   map[string]int{"prompt_tokens": 30, "completion_tokens": 10},
		})
	}))
	defer model.Close()
	m := buildTestManager(t, model)
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	in := testBuildInput(t, m, "Update source.txt and remove obsolete.txt")
	in.JournalVersion, in.Mode = agentJournalVersion, serverconfig.WorkerModeAuto
	in.Budget.MaxSteps = 3
	in.Sensors = []brain.SensorSpec{{Name: "source sensor", Command: []string{"sh", "-c", `grep -qx 'verified change' source.txt || { echo sensor repair marker; exit 1; }`}}}
	base := &brain.ForgeChange{ID: "agent-base", SpaceID: in.ProjectID, Status: brain.ForgeStatusReady, Files: map[string]string{
		"AGENTS.md": "Repository rule for test\n", "source.txt": "original\n", "obsolete.txt": "old\n",
	}}
	if err := m.Brain.Store.UpsertForgeChange(t.Context(), base); err != nil {
		t.Fatal(err)
	}
	landed, err := m.Forge.LandChange(t.Context(), base.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Brain.Store.UpsertCompiledContext(t.Context(), &brain.CompiledContext{Scope: "project:" + in.ProjectID, PacketMarkdown: "Space Brain rule for test"}); err != nil {
		t.Fatal(err)
	}
	type entry struct {
		name string
		data []byte
	}
	var journal []entry
	verdict, err := m.executeRunSteps(t.Context(), in, func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		data, err := fn(t.Context())
		if err == nil {
			journal = append(journal, entry{name, data})
		}
		return data, err
	})
	if err != nil || verdict == nil || !verdict.Success {
		t.Fatalf("expected successful agent repair: %+v %v", verdict, err)
	}
	change, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
	wantFiles := map[string]string{"source.txt": "verified change\n", "empty.txt": ""}
	if err != nil || !reflect.DeepEqual(change.Files, wantFiles) || !slices.Equal(change.DeletedFiles, []string{"obsolete.txt"}) || !slices.Equal(change.ParentIDs, []string{landed.Change.CommitID}) || change.Deletions != 2 {
		t.Fatalf("unexpected pinned Forge change: %+v %v", change, err)
	}
	run, err := m.Brain.Store.GetRun(t.Context(), in.RunID)
	if err != nil || run.Mode != "agent" || run.InputTokens != 210 || run.OutputTokens != 70 {
		t.Fatalf("unexpected run mode or usage: %+v %v", run, err)
	}
	steps, err := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"read_file source.txt", "edit_file source.txt", "run test -f empty.txt && rm obsolete.txt"} {
		if !slices.ContainsFunc(steps, func(st brain.RunStep) bool { return st.Phase == "tool" && st.Summary == label && st.OutputTokens > 0 }) {
			t.Errorf("Step Rail omitted %q", label)
		}
	}

	mu.Lock()
	if len(requests) != 7 {
		mu.Unlock()
		t.Fatalf("got %d model requests, want 7", len(requests))
	}
	replay = true
	mu.Unlock()
	var replayedTurn bool
	got, err := m.executeRunSteps(t.Context(), in, func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		if len(journal) == 0 || journal[0].name != name {
			t.Fatalf("agent journal diverged at %q", name)
		}
		data := journal[0].data
		journal = journal[1:]
		if name == "agent_turn_3_1" {
			replayedTurn = true
			if _, err := fn(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		return data, nil
	})
	if err != nil || !replayedTurn || len(journal) != 0 || !reflect.DeepEqual(verdict, got) {
		t.Fatalf("agent replay did not reproduce verdict: %+v %+v %v", verdict, got, err)
	}
	if _, err := m.Forge.LandChange(t.Context(), change.ID); err != nil {
		t.Fatal(err)
	}
	head, err := m.Forge.ReadHeadFiles(t.Context(), in.ProjectID)
	empty, exists := head["empty.txt"]
	if _, deleted := head["obsolete.txt"]; err != nil || deleted || !exists || empty != "" || head["source.txt"] != wantFiles["source.txt"] {
		t.Fatalf("land did not preserve the agent changes and deletions: %v %v", head, err)
	}
}

func TestAgentTokenBudgetVerifiesPartialChange(t *testing.T) {
	for _, tc := range []struct {
		name, finish, hit string
		cached, output    int
	}{
		{name: "cached input is free", finish: "stop", cached: 990, output: 5},
		{name: "output limit", finish: "length", hit: "output_tokens", cached: 990, output: 6},
		{name: "uncached input limit", finish: "stop", hit: "input_tokens", cached: 950, output: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Max int `json:"max_tokens"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				message := engine.Message{Role: "assistant", Content: "Created main.go"}
				finish, cached, output := tc.finish, tc.cached, tc.output
				switch req.Max {
				case 10:
					message.ToolCalls = []engine.ToolCall{{ID: "write", Type: "function", Function: engine.ToolFunction{
						Name: "write_file", Arguments: `{"path":"main.go","content":"package main\n"}`,
					}}}
					finish, cached, output = "tool_calls", 990, 4
				case 6:
				default:
					t.Errorf("unexpected output allowance %d", req.Max)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"message": message, "finish_reason": finish}},
					"usage":   map[string]any{"prompt_tokens": 1000, "completion_tokens": output, "prompt_tokens_details": map[string]int{"cached_tokens": cached}},
				})
			}))
			defer model.Close()
			m := buildTestManager(t, model)
			m.Runtime = &freshLocalRuntime{root: t.TempDir()}
			in := testBuildInput(t, m, "Create main.go")
			m.LLM.ModelOptions = map[string]engine.APIModelOptions{in.Model: {MaxOutputTokens: 32}}
			in.JournalVersion, in.Mode = agentRecoveryJournalVersion, serverconfig.WorkerModeAgent
			in.Budget.MaxTokens, in.Budget.MaxInputTokens = 10, 30
			verdict, err := m.executeRunSteps(t.Context(), in, nil)
			if err != nil || verdict == nil || verdict.BudgetHit != tc.hit || !verdict.Success ||
				len(verdict.Sensors) != 1 || !verdict.Sensors[0].Passed {
				t.Fatalf("unexpected budget or sensor verdict: %+v %v", verdict, err)
			}
			run, err := m.Brain.Store.GetRun(t.Context(), in.RunID)
			if err != nil || run.InputTokens != 2000 || run.CachedTokens != 990+tc.cached || run.OutputTokens != 4+tc.output ||
				run.Status != "succeeded" || run.Error != "" {
				t.Fatalf("unexpected usage or run status: %+v %v", run, err)
			}
			change, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
			if err != nil || change.Files["main.go"] != "package main\n" || !strings.Contains(change.DiffText, "+package main") ||
				change.Status != brain.ForgeStatusReady || change.Summary != verdict.Summary ||
				(tc.hit != "" && !strings.HasPrefix(change.Summary, "Stopped at the ")) {
				t.Fatalf("missing saved diff or stop note: %+v %v", change, err)
			}
		})
	}
}

func TestAgentProviderFailurePreservesLastTurn(t *testing.T) {
	models := make(chan string, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		select {
		case models <- req.Model:
		default:
			t.Error("unexpected extra model call")
		}
		if req.Model == "openai/primary-test" {
			_, _ = fmt.Fprint(w, `{"choices":[{"finish_reason":"content_filter","message":{}}],"usage":{"completion_tokens":7}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"function":{"name":"write_file","arguments":"{\"path\":\"main.go\",\"content\":\"package main\\n\"}"}}]}}],"usage":{"completion_tokens":3}}`)
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	in := testBuildInput(t, m, "Create main.go")
	in.JournalVersion, in.Mode = agentBudgetJournalVersion, serverconfig.WorkerModeAgent
	in.Budget.MaxSteps = 1
	verdict, err := m.executeRunSteps(t.Context(), in, nil)
	if err != nil || verdict == nil || !verdict.Success || verdict.BudgetHit != "turns" {
		t.Fatalf("fallback did not get the remaining turn: %+v %v", verdict, err)
	}
	if len(models) != 2 || <-models != in.Model || <-models != "openai/fallback-test" {
		t.Fatal("expected one primary call and one fallback call")
	}
	run, err := m.Brain.Store.GetRun(t.Context(), in.RunID)
	if err != nil || run.OutputTokens != 10 {
		t.Fatalf("provider usage was not preserved: %+v %v", run, err)
	}
	steps, err := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
	if err != nil || !slices.ContainsFunc(steps, func(st brain.RunStep) bool {
		return st.StepName == "agent_turn_1_1" && strings.Contains(st.Summary, "switched to the next model")
	}) {
		t.Fatalf("agent failure step did not report the switch: %+v %v", steps, err)
	}
}

func TestAgentTurnLimitOutcomeFollowsVerification(t *testing.T) {
	const stopped = "Pantheon reached the agent's 1-turn limit."
	for _, tc := range []struct {
		name, check, summary, run string
		change                    brain.ForgeChangeStatus
		success                   bool
	}{
		{"passing sensors", "test -f main.go", "Stopped at the 1-turn limit. Verification passed.", "succeeded", brain.ForgeStatusReady, true},
		{"failing sensors", "echo broken check && exit 1", stopped, "failed", brain.ForgeStatusFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				message := engine.Message{Role: "assistant", ToolCalls: []engine.ToolCall{{ID: "write", Type: "function", Function: engine.ToolFunction{
					Name: "write_file", Arguments: `{"path":"main.go","content":"package main\n"}`,
				}}}}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"message": message, "finish_reason": "tool_calls"}},
					"usage":   map[string]int{"prompt_tokens": 30, "completion_tokens": 10},
				})
			}))
			defer model.Close()
			m := buildTestManager(t, model)
			m.Runtime = &freshLocalRuntime{root: t.TempDir()}
			in := testBuildInput(t, m, "Create main.go")
			in.JournalVersion, in.Mode, in.Budget.MaxSteps = agentBudgetJournalVersion, serverconfig.WorkerModeAgent, 1
			in.Sensors = []brain.SensorSpec{{Name: "check", Command: []string{"sh", "-c", tc.check}}}
			verdict, err := m.executeRunSteps(t.Context(), in, nil)
			if err != nil || verdict == nil || verdict.Success != tc.success || verdict.BudgetHit != "turns" || verdict.Summary != tc.summary {
				t.Fatalf("unexpected verdict: %+v %v", verdict, err)
			}
			if !tc.success && (verdict.Error != stopped || !strings.Contains(verdict.Detail, "broken check")) {
				t.Fatalf("lost the stop reason or sensor failure: %+v", verdict)
			}
			run, err := m.Brain.Store.GetRun(t.Context(), in.RunID)
			if err != nil || run.Status != tc.run {
				t.Fatalf("unexpected run: %+v %v", run, err)
			}
			change, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
			if err != nil || change.Status != tc.change || change.Files["main.go"] != "package main\n" ||
				!strings.Contains(change.Summary, tc.summary) || change.Gate != nil {
				t.Fatalf("unexpected change: %+v %v", change, err)
			}
			card, err := m.Brain.Store.GetTask(t.Context(), "review-"+in.RunID)
			if tc.success && (err != nil || card.Status != brain.TaskStatusWaitingHuman || card.Card.Summary != tc.summary) {
				t.Fatalf("missing review card: %+v %v", card, err)
			}
			if !tc.success && (err == nil || card != nil) {
				t.Fatalf("failure opened a decision card: %+v %v", card, err)
			}
			steps, err := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
			if err != nil || !slices.ContainsFunc(steps, func(st brain.RunStep) bool {
				return st.Phase == "finish" && st.Summary == tc.summary && (st.Status == "failed") != tc.success
			}) {
				t.Fatalf("step rail does not match the outcome: %+v %v", steps, err)
			}
		})
	}
}

func TestAgentToolStepStoresRedactedArgumentsAndOutput(t *testing.T) {
	model := httptest.NewServer(http.NotFoundHandler())
	defer model.Close()
	m := buildTestManager(t, model)
	in := testBuildInput(t, m, "Inspect a tool")
	secret := "sk-" + strings.Repeat("x", 30)
	_, finish := m.beginAgentTool(t.Context(), in, 1, 1, "agent_tools_1_1_1", "run", `{"command":"echo `+secret+`"}`)
	finish("first "+secret+"\n"+strings.Repeat("界", 1800)+"\nlast "+secret, false, false)
	steps, err := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
	if err != nil || len(steps) != 1 {
		t.Fatalf("missing tool step: %+v %v", steps, err)
	}
	detail := steps[0].Detail
	for _, want := range []string{`{"command":"echo [REDACTED_TOKEN]"}`, "first [REDACTED_TOKEN]", "[truncated]", "last [REDACTED_TOKEN]"} {
		if !strings.Contains(detail, want) {
			t.Errorf("missing %q in tool detail", want)
		}
	}
	if len(detail) > 4100 || strings.Contains(detail, secret) || strings.Contains(steps[0].StdoutTail, secret) {
		t.Fatal("tool detail was not capped or redacted")
	}
}

func TestResolveRunBudget(t *testing.T) {
	m := &Manager{}
	want := brain.RunBudget{MaxSteps: 60, MaxWallSec: 2700, MaxTokens: 200000, MaxInputTokens: 8000000, MaxCostUSD: 2, MaxStrikes: 3}
	if got := m.resolveRunBudget(serverconfig.WorkerModeAgent, brain.RunBudget{}); got != want {
		t.Fatalf("agent budget = %+v, want %+v", got, want)
	}
	m.WorkerBudget = serverconfig.WorkerBudget{MaxWallSec: 800, MaxCostUSD: 1.5}
	m.AgentBudget = serverconfig.WorkerBudget{MaxWallSec: 1800, MaxTokens: 180000}
	in := brain.RunBudget{MaxSteps: 42, MaxTokens: 10}
	want = brain.RunBudget{MaxSteps: 42, MaxWallSec: 1800, MaxTokens: 10, MaxInputTokens: 400, MaxCostUSD: 1.5, MaxStrikes: 3}
	if got := m.resolveRunBudget(serverconfig.WorkerModeAgent, in); got != want {
		t.Fatalf("agent override = %+v, want %+v", got, want)
	}
	m.MaxAgentInputTokens = 500
	if got := m.resolveRunBudget(serverconfig.WorkerModeAgent, in); got.MaxInputTokens != 500 {
		t.Fatalf("legacy input default did not override the scaled default: %+v", got)
	}
	m.AgentBudget.MaxInputTokens = 600
	if got := m.resolveRunBudget(serverconfig.WorkerModeAgent, in); got.MaxInputTokens != 600 {
		t.Fatalf("agent budget did not override the legacy default: %+v", got)
	}
	in.MaxInputTokens = 700
	if got := m.resolveRunBudget(serverconfig.WorkerModeAgent, in); got.MaxInputTokens != 700 {
		t.Fatalf("run budget did not override the agent budget: %+v", got)
	}
	if got := m.resolveRunBudget(serverconfig.WorkerModeBundle, in); got.MaxWallSec != 800 {
		t.Fatalf("bundle budget inherited the agent wall clock limit: %+v", got)
	}
}

func TestAgentProgressNudgesReplay(t *testing.T) {
	const noEdit = "You have explored for 12 turns without editing. Write a first complete draft now and iterate with tests."
	const wrapUp = "Wrap up. Write what is missing, run the relevant tests, and call finish."
	wrapAt := time.Now().Add(time.Hour)
	journal := map[string][]byte{}
	check := func(step stepRunner) *agentConversation {
		t.Helper()
		a := &agentConversation{}
		for a.turns = 0; a.turns <= 15; a.turns++ {
			if err := a.nudgeProgress(step, 60, wrapAt, 1, a.turns+1, true); err != nil {
				t.Fatal(err)
			}
			var want []engine.Message
			if a.turns >= 12 {
				want = append(want, engine.Message{Role: "user", Content: noEdit})
			}
			if a.turns >= 13 {
				want = append(want, engine.Message{Role: "user", Content: wrapUp})
			}
			if !reflect.DeepEqual(a.history, want) {
				t.Fatalf("after %d turns got messages %+v, want %+v", a.turns, a.history, want)
			}
		}
		return a
	}
	live := check(func(name string, _ func(context.Context) ([]byte, error)) ([]byte, error) {
		now := wrapAt.Add(-time.Second)
		if name == "agent_clock_1_14" {
			now = wrapAt
		}
		data, err := json.Marshal(now)
		journal[name] = data
		return data, err
	})
	replay := check(func(name string, _ func(context.Context) ([]byte, error)) ([]byte, error) {
		data, ok := journal[name]
		if !ok {
			t.Fatalf("missing journal entry %s", name)
		}
		return data, nil
	})
	if !reflect.DeepEqual(live, replay) {
		t.Fatalf("replayed progress differs: %+v vs %+v", replay, live)
	}
}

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

func TestAgentRequestShortensOldOutputInStableSteps(t *testing.T) {
	long := strings.Repeat("x", 4500)
	shortened := func(n int) int {
		a := agentConversation{}
		for range n {
			a.history = append(a.history, engine.Message{Role: "tool", Content: long})
		}
		req := a.request(RunInput{})
		count := 0
		for i, msg := range req.History {
			if msg.Content != long {
				if !strings.Contains(msg.Content, "[older tool output truncated]") || i >= count+1 && count != i {
					t.Fatalf("%d outputs: output %d shortened out of order", n, i)
				}
				count++
			}
		}
		if a.history[0].Content != long {
			t.Fatal("request mutated the journaled conversation")
		}
		return count
	}
	// The cached prefix may change only when a whole step of outputs is shortened.
	for n, want := range map[int]int{10: 0, 47: 0, 48: 24, 71: 24, 72: 48} {
		if got := shortened(n); got != want {
			t.Fatalf("%d outputs: %d shortened, want %d", n, got, want)
		}
	}
}

func repeatGuardCount(t *testing.T, m *Manager, kind string) float64 {
	t.Helper()
	var metric dto.Metric
	if err := m.Metrics.AgentRepeatGuardTotal.WithLabelValues(kind).Write(&metric); err != nil {
		t.Fatal(err)
	}
	return metric.GetCounter().GetValue()
}

func newRepeatGuardTestContext(t *testing.T) (*Manager, RunInput, runtime.SandboxHandle, context.Context) {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	m := buildTestManager(t, srv)
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	reg := prometheus.NewRegistry()
	m.Metrics = telemetry.NewMetrics(reg)
	ctx := t.Context()
	in := testBuildInput(t, m, "Test repeat guard")
	h, err := m.Runtime.Create(ctx, runtime.SandboxSpec{RunID: in.RunID, ProjectID: in.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	return m, in, h, ctx
}

func TestAgentRepeatGuardBlocksThirdIdenticalFailure(t *testing.T) {
	m, in, h, ctx := newRepeatGuardTestContext(t)
	if err := os.WriteFile(filepath.Join(h.WorkDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &agentConversation{}
	opts := agenttools.Options{WorkDir: h.WorkDir, Gate: a.toolGate(m.Metrics), Record: a.recordRepeatOutcome}
	tools, err := agenttools.NewToolset(m.Runtime, h, opts)
	if err != nil {
		t.Fatal(err)
	}
	call := engine.ToolCall{ID: "call-fail", Type: "function", Function: engine.ToolFunction{
		Name: "edit_file", Arguments: `{"path":"main.go","old_text":"missing text","new_text":"x"}`,
	}}
	for i := range 3 {
		results, err := m.runAgentToolBatch(ctx, in, tools, []engine.ToolCall{call}, i+1, 1, fmt.Sprintf("agent_tools_1_%d", i+1), a)
		if err != nil {
			t.Fatal(err)
		}
		out := results[0].Message.Content
		if i < 2 {
			if strings.Contains(out, "Pantheon repeat guard") {
				t.Fatalf("attempt %d was blocked too early: %q", i+1, out)
			}
			continue
		}
		if !strings.Contains(out, "Pantheon repeat guard") || !strings.Contains(out, "failed 2 times") || !strings.Contains(out, "Change approach") {
			t.Fatalf("third attempt was not blocked by the repeat guard: %q", out)
		}
	}
	if got := repeatGuardCount(t, m, "fail"); got != 1 {
		t.Fatalf("repeat guard fail counter = %v, want 1", got)
	}
	steps, err := m.Brain.Store.ListRunSteps(ctx, in.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(steps, func(st brain.RunStep) bool {
		return st.Phase == "tool" && strings.Contains(st.Detail, "Pantheon repeat guard")
	}) {
		t.Fatalf("repeat guard output was not recorded on a tool step: %+v", steps)
	}
}

func TestAgentRepeatGuardAllowsRetryAfterTreeChange(t *testing.T) {
	a := &agentConversation{}
	test := `{"command":"go test ./internal/usage/"}`
	a.recordRepeatOutcome("run", test, "FAIL", true)
	a.recordRepeatOutcome("run", test, "FAIL", true)
	if _, _, blocked := a.repeatGuardHit("run", test); !blocked {
		t.Fatal("a third identical failing check on an unchanged tree must be blocked")
	}
	a.recordRepeatOutcome("edit_file", `{"path":"internal/usage/types.go"}`, "Edited", false)
	if _, _, blocked := a.repeatGuardHit("run", test); blocked {
		t.Fatal("a failing check must be allowed again after an edit")
	}
	a.recordRepeatOutcome("run", test, "FAIL", true)
	if _, _, blocked := a.repeatGuardHit("run", test); blocked {
		t.Fatal("one failure after the edit must not reuse the old streak")
	}
	edit := `{"path":"x.go","old_text":"a","new_text":"b"}`
	a.recordRepeatOutcome("edit_file", edit, "not found", true)
	a.recordRepeatOutcome("edit_file", edit, "not found", true)
	if _, _, blocked := a.repeatGuardHit("edit_file", edit); !blocked {
		t.Fatal("a failed edit must not count as a tree change that resets its own streak")
	}
}

func TestAgentRepeatGuardBlocksRepeatedFailingShellCommand(t *testing.T) {
	a := &agentConversation{}
	cmd := `{"command":"false"}`
	a.recordRepeatOutcome("run", cmd, "Exit code: 1", true)
	a.recordRepeatOutcome("run", cmd, "Exit code: 1", true)
	if _, kind, blocked := a.repeatGuardHit("run", cmd); !blocked || kind != "fail" {
		t.Fatal("an identical failing shell command must trip the guard on its third attempt")
	}
}

func TestAgentRepeatGuardTreatsMutatingCommandsAsChange(t *testing.T) {
	vet := `{"command":"go vet ./..."}`
	for _, mutating := range []string{
		`{"command":"sed -i s/a/b/ internal/x.go"}`,
		`{"command":"gofmt -w ."}`,
		`{"command":"go generate ./... && false"}`,
	} {
		a := &agentConversation{}
		a.recordRepeatOutcome("run", vet, "ok", false)
		if _, kind, blocked := a.repeatGuardHit("run", vet); !blocked || kind != "verify" {
			t.Fatal("an identical passing check on an unchanged tree must be replayed")
		}
		a.recordRepeatOutcome("run", mutating, "", true)
		if _, _, blocked := a.repeatGuardHit("run", vet); blocked {
			t.Fatalf("%s must invalidate the passing check even when it fails", mutating)
		}
	}
}

func TestAgentToolGateEnforcesFinishReserveAtDispatch(t *testing.T) {
	m, _, h, _ := newRepeatGuardTestContext(t)
	a := &agentConversation{}
	tools, err := agenttools.NewToolset(m.Runtime, h, agenttools.Options{WorkDir: h.WorkDir, Gate: a.toolGate(m.Metrics), Record: a.recordRepeatOutcome})
	if err != nil {
		t.Fatal(err)
	}
	a.setFinishReserve(true)
	out, failed, _ := tools.Dispatch(t.Context(), "write_file", `{"path":"late.go","content":"package main\n"}`)
	if !failed || !strings.HasPrefix(out, agenttools.PolicyRefusalPrefix) || !strings.Contains(out, "turn limit reserve") {
		t.Fatalf("off schema call in the reserve was not refused: failed=%v out=%q", failed, out)
	}
	if _, err := os.Stat(filepath.Join(h.WorkDir, "late.go")); !os.IsNotExist(err) {
		t.Fatalf("refused write still executed: %v", err)
	}
	if out, failed, _ := tools.Dispatch(t.Context(), "git_diff", `{"stat_only":true}`); failed && strings.Contains(out, "turn limit reserve") {
		t.Fatalf("git_diff must stay available in the reserve: %q", out)
	}
	a.setFinishReserve(false)
	if out, failed, _ := tools.Dispatch(t.Context(), "write_file", `{"path":"late.go","content":"package main\n"}`); failed {
		t.Fatalf("write outside the reserve failed: %q", out)
	}
}

func TestAgentRepeatGuardReusesPassingVerificationUntilEdit(t *testing.T) {
	m, in, h, ctx := newRepeatGuardTestContext(t)
	sensorCalls := 0
	a := &agentConversation{}
	tools, err := agenttools.NewToolset(m.Runtime, h, agenttools.Options{
		WorkDir: h.WorkDir,
		Gate:    a.toolGate(m.Metrics),
		Record:  a.recordRepeatOutcome,
		RunSensors: func(context.Context) ([]brain.SensorVerdict, bool) {
			sensorCalls++
			return []brain.SensorVerdict{{Name: "go-test", Passed: true}}, true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	runBatch := func(call engine.ToolCall, seq int) string {
		t.Helper()
		results, err := m.runAgentToolBatch(ctx, in, tools, []engine.ToolCall{call}, seq, 1, fmt.Sprintf("agent_tools_1_%d", seq), a)
		if err != nil {
			t.Fatal(err)
		}
		return results[0].Message.Content
	}
	sensors := engine.ToolCall{ID: "call-sensors", Type: "function", Function: engine.ToolFunction{Name: "run_sensors", Arguments: "{}"}}
	if out := runBatch(sensors, 1); sensorCalls != 1 || !strings.Contains(out, "All sensors passed: true") {
		t.Fatalf("first sensor run output = %q calls=%d", out, sensorCalls)
	}
	cached := runBatch(sensors, 2)
	if sensorCalls != 1 || !strings.Contains(cached, "unchanged since the identical passing run") || !strings.Contains(cached, "All sensors passed: true") {
		t.Fatalf("second sensor run was not served from the guard: %q calls=%d", cached, sensorCalls)
	}
	if got := repeatGuardCount(t, m, "verify"); got != 1 {
		t.Fatalf("repeat guard verify counter = %v, want 1", got)
	}
	write := engine.ToolCall{ID: "call-write", Type: "function", Function: engine.ToolFunction{
		Name: "write_file", Arguments: `{"path":"main.go","content":"package main\n"}`,
	}}
	if out := runBatch(write, 3); !strings.Contains(out, "Wrote main.go") {
		t.Fatalf("write_file output = %q", out)
	}
	if out := runBatch(sensors, 4); sensorCalls != 2 || strings.Contains(out, "Pantheon repeat guard") || !strings.Contains(out, "All sensors passed: true") {
		t.Fatalf("sensor run after edit was not re-executed: %q calls=%d", out, sensorCalls)
	}
	if got := repeatGuardCount(t, m, "verify"); got != 1 {
		t.Fatalf("repeat guard verify counter after edit = %v, want 1", got)
	}
}

func TestAgentVerificationCallDetection(t *testing.T) {
	for _, tc := range []struct {
		name, args string
		want       bool
	}{
		{"run_sensors", "{}", true},
		{"run", `{"command":"go test ./..."}`, true},
		{"run", `{"command":"CGO_ENABLED=1 go test -race -count=1 ./internal/..."}`, true},
		{"run", `{"command":"go vet ./..."}`, true},
		{"run", `{"command":"gofmt -s -l ."}`, true},
		{"run", `{"command":"cd web && npm run build"}`, true},
		{"run", `{"command":"npm test"}`, true},
		{"run", `{"command":"helm lint charts/pantheon"}`, true},
		{"run", `{"command":"go run ./tools/rsi --suite=core --out=/tmp/rsi"}`, true},
		{"run", `{"command":"go test ./... 2>&1 | grep -E \"^(--- FAIL|FAIL|ok)\" | head -40"}`, true},
		{"run", `{"command":"ls -la"}`, false},
		{"run", `{"command":"gofmt -w ."}`, false},
		{"run", `{"command":"gofmt -s -l internal; go vet ./..."}`, false},
		{"run", `{"command":"go test ./... > out.txt"}`, false},
		{"run", `{"command":"go test ./... | tee out.txt"}`, false},
		{"run", `{"command":"go test $(go list ./...)"}`, false},
		{"run", `{"command":"go test ./... -update"}`, false},
		{"run", `{"command":"go test ./... || true"}`, false},
		{"run", `{"command":"go test -coverprofile=coverage.out ./..."}`, false},
		{"run", `{"command":"go test -c -o pkg.test ./internal/x"}`, false},
		{"run", `{"command":"go test -c ./internal/workflow"}`, false},
		{"run", `{"command":"go test -count=1 ./internal/workflow"}`, true},
		{"run", `{"command":"go test ./...\ntouch x"}`, false},
		{"read_file", `{"path":"main.go"}`, false},
	} {
		if got := isAgentVerificationCall(tc.name, tc.args); got != tc.want {
			t.Errorf("isAgentVerificationCall(%q, %q) = %v, want %v", tc.name, tc.args, got, tc.want)
		}
	}
}

func TestAgentHardFinishReserveRestrictsToolsAndWarnsOnce(t *testing.T) {
	type modelRequest struct {
		Tools    []map[string]any
		Messages []engine.Message
	}
	var mu sync.Mutex
	var requests []modelRequest
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req modelRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		i := len(requests)
		requests = append(requests, req)
		mu.Unlock()
		tool := func(name, args string) engine.ToolCall {
			return engine.ToolCall{ID: fmt.Sprintf("call-%d-%s", i, name), Type: "function", Function: engine.ToolFunction{Name: name, Arguments: args}}
		}
		var calls []engine.ToolCall
		switch i {
		case 0:
			calls = []engine.ToolCall{tool("write_file", `{"path":"main.go","content":"package main\n"}`)}
		case 1:
			calls = []engine.ToolCall{tool("git_diff", `{}`)}
		case 2:
			calls = []engine.ToolCall{tool("finish", `{"summary":"Updated main.go"}`)}
		default:
			t.Errorf("unexpected model request %d", i)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": engine.Message{Role: "assistant", ToolCalls: calls}, "finish_reason": "tool_calls"}},
			"usage":   map[string]int{"prompt_tokens": 30, "completion_tokens": 10},
		})
	}))
	defer model.Close()
	m := buildTestManager(t, model)
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	in := testBuildInput(t, m, "Create main.go")
	in.JournalVersion, in.Mode, in.Budget.MaxSteps = agentBudgetJournalVersion, serverconfig.WorkerModeAgent, 4
	verdict, err := m.executeRunSteps(t.Context(), in, nil)
	if err != nil || verdict == nil || !verdict.Success {
		t.Fatalf("agent run with finish reserve failed: %+v %v", verdict, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 {
		t.Fatalf("got %d model requests, want 3", len(requests))
	}
	toolNames := func(tools []map[string]any) map[string]bool {
		names := make(map[string]bool, len(tools))
		for _, tool := range tools {
			if fn, ok := tool["function"].(map[string]any); ok {
				if name, ok := fn["name"].(string); ok {
					names[name] = true
				}
			}
		}
		return names
	}
	first := toolNames(requests[0].Tools)
	if !first["tools"] || !first["finish"] || first["write_file"] || first["run"] {
		t.Fatalf("first turn must start with the core tools only: %v", first)
	}
	countReserve := func(messages []engine.Message) int {
		count := 0
		for _, msg := range messages {
			if msg.Role == "user" && strings.Contains(msg.Content, "finish, git_diff and read_file") {
				count++
			}
		}
		return count
	}
	if countReserve(requests[0].Messages) != 0 {
		t.Fatalf("first turn received a premature finish reserve warning")
	}
	for _, i := range []int{1, 2} {
		// The schema stays the same so the prompt cache holds. The gate enforces the reserve.
		if names := toolNames(requests[i].Tools); !maps.Equal(names, first) {
			t.Fatalf("turn %d tool schema = %v, want the unchanged %v", i+1, names, first)
		}
		if got := countReserve(requests[i].Messages); got != 1 {
			t.Fatalf("turn %d received %d finish reserve warnings, want 1", i+1, got)
		}
	}
}

func TestSelectWorkerMode(t *testing.T) {
	for _, tc := range []struct {
		mode, want serverconfig.WorkerMode
	}{
		{"auto", "agent"},
		{"bundle", "bundle"},
		{"agent", "agent"},
	} {
		if got := selectWorkerMode(tc.mode); got != tc.want {
			t.Errorf("mode %q selected %q, want %q", tc.mode, got, tc.want)
		}
	}
}

func TestAutoWorkerUsesAgentInNewSpace(t *testing.T) {
	for _, checkout := range []string{"empty workspace", "empty clone", "seed README"} {
		t.Run(checkout, func(t *testing.T) {
			var m *Manager
			var in RunInput
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Messages []engine.Message
					Tools    []map[string]any
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				if len(req.Tools) == 0 {
					t.Error("new Space received bundle mode")
				}
				call := engine.ToolCall{ID: "write-1", Type: "function", Function: engine.ToolFunction{Name: "write_file", Arguments: `{"path":"main.go","content":"package main\n"}`}}
				if slices.ContainsFunc(req.Messages, func(msg engine.Message) bool { return msg.Role == "tool" }) {
					run, err := m.Brain.Store.GetRun(r.Context(), in.RunID)
					if err != nil || run.Mode != "agent" || run.InputTokens != 11 || run.OutputTokens != 23 {
						t.Errorf("first agent turn usage not visible while running: %+v %v", run, err)
					}
					call = engine.ToolCall{ID: "finish-1", Type: "function", Function: engine.ToolFunction{Name: "finish", Arguments: `{"summary":"Added main."}`}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"message": engine.Message{Role: "assistant", ToolCalls: []engine.ToolCall{call}}, "finish_reason": "tool_calls"}},
					"usage":   map[string]int{"prompt_tokens": 11, "completion_tokens": 23},
				})
			}))
			defer srv.Close()
			m = buildTestManager(t, srv)
			m.Runtime = &freshLocalRuntime{root: t.TempDir()}
			in = testBuildInput(t, m, "Create a package")
			if checkout != "seed README" {
				m.Forge = nil
			}
			if checkout == "empty clone" {
				origin := t.TempDir()
				if out, err := exec.CommandContext(t.Context(), "git", "init", "--bare", "--initial-branch=main", origin).CombinedOutput(); err != nil {
					t.Fatalf("init empty origin: %v: %s", err, out)
				}
				in.RepoURL = "file://" + origin
			}
			in.JournalVersion, in.Mode = agentBudgetJournalVersion, "auto"
			in.Budget.MaxSteps = 5
			v, err := m.executeRunSteps(t.Context(), in, nil)
			if err != nil || !v.Success || !slices.Equal(v.FilesCreated, []string{"main.go"}) {
				t.Fatalf("new Space agent did not verify its file: %+v %v", v, err)
			}
		})
	}
}

// leakCommand writes a secret shaped Go string through the shell, past the
// write_file publish check, without a literal secret in this source.
const leakCommand = `t=Ab3Ab3Ab3Ab3Ab3Ab3Ab3Ab3Ab3Ab3; printf 'package main\n\nvar sample = "gh%s_%s"\n' p $t > main.go`

func TestAgentPublishRejectionBecomesRepairFeedback(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []engine.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		i := requests
		requests++
		mu.Unlock()
		tool := func(name, args string) engine.ToolCall {
			return engine.ToolCall{ID: fmt.Sprintf("call-%d-%s", i, name), Type: "function", Function: engine.ToolFunction{Name: name, Arguments: args}}
		}
		var calls []engine.ToolCall
		switch i {
		case 0:
			calls = []engine.ToolCall{tool("run", `{"command":`+jsonQuote(leakCommand)+`}`), tool("finish", `{"summary":"Added main.go"}`)}
		case 1:
			last := req.Messages[len(req.Messages)-1]
			if last.Role != "user" || !strings.Contains(last.Content, `Forge cannot publish "main.go" because line 3 contains sensitive content (rule api-token)`) {
				t.Errorf("repair turn did not receive the publish rejection: %+v", last)
			}
			calls = []engine.ToolCall{tool("write_file", `{"path":"main.go","content":"package main\n"}`), tool("finish", `{"summary":"Removed the sample secret"}`)}
		default:
			t.Errorf("unexpected request %d", i)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": engine.Message{Role: "assistant", ToolCalls: calls}, "finish_reason": "tool_calls"}},
			"usage":   map[string]int{"prompt_tokens": 30, "completion_tokens": 10},
		})
	}))
	defer model.Close()
	m := buildTestManager(t, model)
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	in := testBuildInput(t, m, "Create main.go")
	in.JournalVersion, in.Mode = agentBudgetJournalVersion, serverconfig.WorkerModeAgent
	verdict, err := m.executeRunSteps(t.Context(), in, nil)
	if err != nil || verdict == nil || !verdict.Success || verdict.PublishRejection != "" {
		t.Fatalf("publish rejection was not repaired: %+v %v", verdict, err)
	}
	change, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
	if err != nil || change.Status != brain.ForgeStatusReady || change.Files["main.go"] != "package main\n" {
		t.Fatalf("unexpected repaired change: %+v %v", change, err)
	}
	if requests != 2 {
		t.Fatalf("got %d model requests, want 2", requests)
	}
}

func TestAgentBudgetStopWithPublishRejectionKeepsFailedDraft(t *testing.T) {
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		message := engine.Message{Role: "assistant", ToolCalls: []engine.ToolCall{{ID: "leak", Type: "function", Function: engine.ToolFunction{
			Name: "run", Arguments: `{"command":` + jsonQuote(leakCommand) + `}`,
		}}}}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": message, "finish_reason": "tool_calls"}},
			"usage":   map[string]int{"prompt_tokens": 30, "completion_tokens": 10},
		})
	}))
	defer model.Close()
	m := buildTestManager(t, model)
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	in := testBuildInput(t, m, "Create main.go")
	in.JournalVersion, in.Mode = agentBudgetJournalVersion, serverconfig.WorkerModeAgent
	in.Budget.MaxTokens = 10
	verdict, err := m.executeRunSteps(t.Context(), in, nil)
	if err != nil || verdict == nil || verdict.Success || verdict.BudgetHit != "output_tokens" || !strings.Contains(verdict.PublishRejection, `"main.go" because line 3`) {
		t.Fatalf("unexpected budget verdict: %+v %v", verdict, err)
	}
	change, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
	if err != nil || change.Status != brain.ForgeStatusFailed || change.Gate != nil || !strings.Contains(change.StatusReason, "Forge cannot publish") ||
		!strings.Contains(change.Files["main.go"], "[REDACTED") {
		t.Fatalf("budget stop did not keep an ungated failed draft: %+v %v", change, err)
	}
}

func jsonQuote(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}

func TestAgentFinishNudgeAfterChecksPass(t *testing.T) {
	step := func(_ string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		return fn(context.Background())
	}
	run := func(focus bool, editAt int) []engine.Message {
		a := &agentConversation{lastEditTurn: 2, sensorsPassedTurn: 3}
		for a.turns = 3; a.turns <= 9; a.turns++ {
			if a.turns == editAt {
				a.lastEditTurn = a.turns
			}
			if err := a.nudgeProgress(step, 60, time.Time{}, 1, a.turns+1, focus); err != nil {
				t.Fatal(err)
			}
		}
		return a.history
	}
	got := run(true, 0)
	if len(got) != 1 || !strings.Contains(got[0].Content, "The official checks passed 4 turns ago") {
		t.Fatalf("want one finish nudge, got %+v", got)
	}
	if got := run(false, 0); len(got) != 0 {
		t.Fatalf("older journals must not get the nudge: %+v", got)
	}
	if got := run(true, 5); len(got) != 0 {
		t.Fatalf("an edit after the checks must cancel the nudge: %+v", got)
	}
}
