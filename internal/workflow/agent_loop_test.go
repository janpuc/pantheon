package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/serverconfig"
)

func TestAgentWorkflowEditsRepairsAndReplays(t *testing.T) {
	type modelRequest struct {
		Model    string
		Messages []engine.Message
		Tools    []map[string]any
	}
	const (
		primary  = "openai/primary-test"
		fallback = "openai/fallback-test"
	)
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
		if len(req.Tools) == 0 || !strings.Contains(req.Messages[0].Content, "Forge worker") || !strings.Contains(req.Messages[0].Content, "Repository rule for test") || !strings.Contains(req.Messages[1].Content, "Space Brain rule for test") {
			t.Errorf("missing tool schema or prompt context: %+v", req.Messages)
		}
		wantModel := fallback
		if i < 2 {
			wantModel = primary
		}
		if req.Model != wantModel {
			t.Errorf("model for request %d = %q, want %q", i, req.Model, wantModel)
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
				t.Error("fallback lost the prior tool result")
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

func TestAgentRequestShortensOnlyOlderToolOutput(t *testing.T) {
	a := agentConversation{}
	long := strings.Repeat("x", 1800)
	for range 8 {
		a.history = append(a.history, engine.Message{Role: "tool", Content: long})
	}
	req := a.request(RunInput{})
	for i, msg := range req.History {
		if i < 2 {
			if !strings.Contains(msg.Content, "[older tool output truncated]") || len(msg.Content) >= len(long) {
				t.Fatalf("old tool output %d was not shortened", i)
			}
		} else if msg.Content != long {
			t.Fatalf("recent tool output %d was shortened", i)
		}
	}
	if a.history[0].Content != long {
		t.Fatal("request mutated the journaled conversation")
	}
}

func TestSelectWorkerMode(t *testing.T) {
	for _, tc := range []struct {
		name       string
		files      []string
		mode, want serverconfig.WorkerMode
	}{
		{"empty", nil, "auto", "bundle"},
		{"README only", []string{"README.md"}, "auto", "bundle"},
		{"existing project", []string{"README.md", "src/main.go"}, "auto", "agent"},
		{"force bundle", []string{"src/main.go"}, "bundle", "bundle"},
		{"force agent", nil, "agent", "agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := workerCheckout{HasNonReadme: slices.ContainsFunc(tc.files, func(p string) bool { return !isRootReadme(p) && !forge.IsProcessFile(p) })}
			if got := selectWorkerMode(tc.mode, base); got != tc.want {
				t.Fatalf("mode = %q, want %q", got, tc.want)
			}
		})
	}
}
