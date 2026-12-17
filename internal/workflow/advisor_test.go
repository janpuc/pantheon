package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
)

type advisorModelRequest struct {
	Model     string `json:"model"`
	MaxTokens int    `json:"max_tokens"`
	Messages  []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

func newAdvisorTestServer(t *testing.T) (*httptest.Server, func() []advisorModelRequest) {
	t.Helper()
	var mu sync.Mutex
	var requests []advisorModelRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req advisorModelRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode model request: %v", err)
			return
		}
		mu.Lock()
		requests = append(requests, req)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"Advisor reply"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []advisorModelRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]advisorModelRequest(nil), requests...)
	}
}

func advisorEvents(t *testing.T, m *Manager, in RunInput) []map[string]any {
	t.Helper()
	events, err := m.Brain.Store.ListEventsAfterSeq(context.Background(), 0, in.ProjectID, in.RunID, 0)
	if err != nil {
		t.Fatalf("list advisor events: %v", err)
	}
	var out []map[string]any
	for _, ev := range events {
		if ev.Kind != brain.EventAgentStep {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal(ev.Data, &data); err != nil {
			t.Fatalf("decode advisor event: %v", err)
		}
		if data["kind"] == "advisor" {
			out = append(out, data)
		}
	}
	return out
}

func TestAdvisorDeclinesEveryUngroundedOrUnneededCall(t *testing.T) {
	srv, _ := newAdvisorTestServer(t)
	baseInput := func() RunInput {
		return RunInput{RunID: brain.NewID(), ProjectID: "test-space", Role: string(router.RoleCode)}
	}
	readyAgent := func() *agentConversation {
		return &agentConversation{turns: 2, readsOrSearches: 1}
	}
	cases := []struct {
		name  string
		setup func(m *Manager, in *RunInput, a *agentConversation)
		kind  string
		ask   string
		evid  string
		want  string
	}{
		{
			name: "first turn before reading",
			setup: func(_ *Manager, _ *RunInput, a *agentConversation) {
				*a = agentConversation{turns: 1, failedVerify: 2}
			},
			kind: "plan", ask: "what next", evid: "compiler output", want: "first turn before any read or search",
		},
		{
			name: "empty evidence",
			setup: func(_ *Manager, _ *RunInput, a *agentConversation) {
				*a = *readyAgent()
				a.failedVerify = 2
			},
			kind: "debug", ask: "why does it fail", evid: "   ", want: "empty evidence",
		},
		{
			name: "empty question",
			setup: func(_ *Manager, _ *RunInput, a *agentConversation) {
				*a = *readyAgent()
				a.failedVerify = 2
			},
			kind: "plan", ask: "  ", evid: "compiler output", want: "empty question",
		},
		{
			name: "unsupported kind",
			setup: func(_ *Manager, _ *RunInput, a *agentConversation) {
				*a = *readyAgent()
				a.failedVerify = 2
			},
			kind: "chat", ask: "help", evid: "compiler output", want: "unsupported kind",
		},
		{
			name: "no earned need",
			setup: func(_ *Manager, _ *RunInput, a *agentConversation) {
				*a = *readyAgent()
			},
			kind: "plan", ask: "is there a better approach", evid: "current plan", want: "no earned-need condition met",
		},
		{
			name: "call ceiling",
			setup: func(_ *Manager, _ *RunInput, a *agentConversation) {
				*a = *readyAgent()
				a.failedVerify = 2
				a.advisor = newAdvisorRunState()
				a.advisor.calls = DefaultAdvisorConfig().MaxCallsPerRun
			},
			kind: "debug", ask: "next attempt", evid: "failing test", want: "per-run call ceiling reached",
		},
		{
			name: "token ceiling",
			setup: func(_ *Manager, _ *RunInput, a *agentConversation) {
				*a = *readyAgent()
				a.failedVerify = 2
				a.advisor = newAdvisorRunState()
				a.advisor.frontierTokens = DefaultAdvisorConfig().MaxFrontierTokensPerRun
			},
			kind: "debug", ask: "next attempt", evid: "failing test", want: "per-run frontier token ceiling reached",
		},
		{
			name: "frontier quota below minimum",
			setup: func(m *Manager, _ *RunInput, a *agentConversation) {
				*a = *readyAgent()
				a.failedVerify = 2
				now := usage.PlanQuota{Pool: "frontier", Status: usage.StatusOK, EffectiveRemainingPct: 12.5, EffectiveUsedPct: 87.5}
				m.Router.SetQuotaLookup(func(string) (usage.PlanQuota, bool) { return now, true })
			},
			kind: "plan", ask: "next step", evid: "failing test", want: "frontier quota 12.5% is below 20.0% minimum",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := buildTestManager(t, srv)
			in := baseInput()
			a := &agentConversation{}
			tc.setup(m, &in, a)
			out, err := m.adviseAgent(t.Context(), in, a, tc.kind, tc.ask, tc.evid)
			if err != nil || !strings.Contains(out, tc.want) {
				t.Fatalf("advise = %q, %v, want decline containing %q", out, err, tc.want)
			}
			events := advisorEvents(t, m, in)
			reason := strings.TrimPrefix(out, "Advisor declined: ")
			if len(events) != 1 || events[0]["decision"] != "decline" || events[0]["reason"] != reason || !strings.Contains(reason, tc.want) {
				t.Fatalf("advisor decline log = %+v, want exact reason %q", events, reason)
			}
		})
	}
}

func TestAdvisorDeclinesDuplicateNormalizedQuestion(t *testing.T) {
	srv, _ := newAdvisorTestServer(t)
	m := buildTestManager(t, srv)
	in := RunInput{RunID: brain.NewID(), ProjectID: "test-space", Role: string(router.RoleCode)}
	a := &agentConversation{turns: 2, readsOrSearches: 1, failedVerify: 2}
	if out, err := m.adviseAgent(t.Context(), in, a, "debug", "Why does the test fail?", "exit code 1"); err != nil || out != "Advisor reply" {
		t.Fatalf("first ask = %q, %v", out, err)
	}
	out, err := m.adviseAgent(t.Context(), in, a, "debug", "  why   does THE test fail ", "exit code 1")
	if err != nil || !strings.Contains(out, "duplicate question already asked in this run") {
		t.Fatalf("duplicate ask = %q, %v", out, err)
	}
	events := advisorEvents(t, m, in)
	if len(events) != 2 || events[0]["decision"] != "grant" || events[1]["decision"] != "decline" ||
		events[1]["reason"] != "duplicate question already asked in this run" {
		t.Fatalf("duplicate advisor log = %+v", events)
	}
}

func TestAdvisorGrantsEachEarnedNeedAndLogsDecision(t *testing.T) {
	const leak = "FULL_TRANSCRIPT_SHOULD_NOT_LEAK"
	cases := []struct {
		name  string
		setup func(in *RunInput, a *agentConversation)
	}{
		{
			name: "repeated failed verification",
			setup: func(_ *RunInput, a *agentConversation) {
				*a = agentConversation{turns: 2, readsOrSearches: 1, failedVerify: 2}
			},
		},
		{
			name: "many turns without edit",
			setup: func(_ *RunInput, a *agentConversation) {
				*a = agentConversation{turns: 6, readsOrSearches: 1}
			},
		},
		{
			name: "repeated same tool error",
			setup: func(_ *RunInput, a *agentConversation) {
				*a = agentConversation{turns: 2, readsOrSearches: 1, maxSameToolError: 3}
			},
		},
		{
			name: "model failover",
			setup: func(_ *RunInput, a *agentConversation) {
				*a = agentConversation{turns: 2, readsOrSearches: 1, hadFailover: true}
			},
		},
		{
			name: "review after edit",
			setup: func(_ *RunInput, a *agentConversation) {
				*a = agentConversation{turns: 2, readsOrSearches: 1, editCalls: 1}
			},
		},
		{
			name: "task marked hard",
			setup: func(in *RunInput, a *agentConversation) {
				*a = agentConversation{turns: 2, readsOrSearches: 1}
				in.HardTask = true
			},
		},
		{
			name: "deep role ignores low frontier quota",
			setup: func(in *RunInput, a *agentConversation) {
				*a = agentConversation{turns: 2, readsOrSearches: 1, failedVerify: 2}
				in.Role = string(router.RoleDeep)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, requests := newAdvisorTestServer(t)
			m := buildTestManager(t, srv)
			in := RunInput{RunID: brain.NewID(), ProjectID: "test-space", Role: string(router.RoleCode)}
			a := &agentConversation{history: nil}
			a.appendUser(leak)
			tc.setup(&in, a)
			if tc.name == "deep role ignores low frontier quota" {
				low := usage.PlanQuota{Pool: "frontier", Status: usage.StatusOK, EffectiveRemainingPct: 5, EffectiveUsedPct: 95}
				m.Router.SetQuotaLookup(func(string) (usage.PlanQuota, bool) { return low, true })
			}
			kind := "debug"
			if tc.name == "review after edit" {
				kind = "review"
			}
			out, err := m.adviseAgent(t.Context(), in, a, kind, "Why is the counter wrong?", "test output: race on counter")
			if err != nil || out != "Advisor reply" {
				t.Fatalf("advise = %q, %v", out, err)
			}
			reqs := requests()
			if len(reqs) != 1 || reqs[0].Model != "openai/frontier-test" {
				t.Fatalf("advisor model requests = %+v, want one deep model call", reqs)
			}
			payload, _ := json.Marshal(reqs[0])
			if strings.Contains(string(payload), leak) || !strings.Contains(string(payload), "Why is the counter wrong?") || !strings.Contains(string(payload), "race on counter") {
				t.Fatalf("advisor prompt was not compact or leaked transcript: %s", payload)
			}
			if a.advisor.frontierTokens != 120 {
				t.Fatalf("frontier tokens = %d, want 120", a.advisor.frontierTokens)
			}
			events := advisorEvents(t, m, in)
			if len(events) != 1 || events[0]["decision"] != "grant" || !strings.Contains(events[0]["reason"].(string), "earned need") {
				t.Fatalf("advisor grant log = %+v", events)
			}
		})
	}
}

func TestAdvisorCallCeilingAfterMaxGrants(t *testing.T) {
	srv, requests := newAdvisorTestServer(t)
	m := buildTestManager(t, srv)
	in := RunInput{RunID: brain.NewID(), ProjectID: "test-space", Role: string(router.RoleCode)}
	a := &agentConversation{turns: 2, readsOrSearches: 1, failedVerify: 2}
	for i, question := range []string{"first question", "second question", "third question"} {
		if out, err := m.adviseAgent(t.Context(), in, a, "debug", question, "evidence "+question); err != nil || out != "Advisor reply" {
			t.Fatalf("grant %d = %q, %v", i+1, out, err)
		}
	}
	if out, err := m.adviseAgent(t.Context(), in, a, "debug", "fourth question", "evidence four"); err != nil || !strings.Contains(out, "per-run call ceiling reached") {
		t.Fatalf("fourth ask = %q, %v", out, err)
	}
	if got := len(requests()); got != 3 {
		t.Fatalf("deep model calls = %d, want 3", got)
	}
}

func TestAdvisorPersistsUsageAcrossConversationReconstruction(t *testing.T) {
	srv, requests := newAdvisorTestServer(t)
	m := buildTestManager(t, srv)
	m.AdvisorConfig = AdvisorConfig{
		MaxCallsPerRun:            1,
		MaxFrontierTokensPerRun:   60000,
		MinQuotaPct:               20,
		TurnsWithoutEditThreshold: 6,
		SameToolErrorThreshold:    3,
		FailedVerifyThreshold:     2,
	}
	in := RunInput{RunID: brain.NewID(), ProjectID: "test-space", Role: string(router.RoleCode)}
	first := &agentConversation{turns: 2, readsOrSearches: 1, failedVerify: 2}
	if out, err := m.adviseAgent(t.Context(), in, first, "debug", "first question", "evidence one"); err != nil || out != "Advisor reply" {
		t.Fatalf("first ask = %q, %v", out, err)
	}
	reconstructed := &agentConversation{turns: 3, readsOrSearches: 1, failedVerify: 2}
	out, err := m.adviseAgent(t.Context(), in, reconstructed, "debug", "second question after restart", "evidence two")
	if err != nil || !strings.Contains(out, "per-run call ceiling reached") {
		t.Fatalf("reconstructed ask = %q, %v, want call ceiling decline", out, err)
	}
	if got := len(requests()); got != 1 {
		t.Fatalf("deep model calls = %d, want 1", got)
	}
}

func TestAdvisorEnforcesPreDispatchMaxTokensCap(t *testing.T) {
	srv, requests := newAdvisorTestServer(t)
	m := buildTestManager(t, srv)
	m.AdvisorConfig = AdvisorConfig{
		MaxCallsPerRun:            3,
		MaxFrontierTokensPerRun:   500,
		MinQuotaPct:               20,
		TurnsWithoutEditThreshold: 6,
		SameToolErrorThreshold:    3,
		FailedVerifyThreshold:     2,
	}
	in := RunInput{RunID: brain.NewID(), ProjectID: "test-space", Role: string(router.RoleCode)}
	a := &agentConversation{turns: 2, readsOrSearches: 1, failedVerify: 2}
	if out, err := m.adviseAgent(t.Context(), in, a, "debug", "why does this race", "short evidence"); err != nil || out != "Advisor reply" {
		t.Fatalf("bounded ask = %q, %v", out, err)
	}
	reqs := requests()
	if len(reqs) != 1 || reqs[0].MaxTokens < advisorMinReplyTokens || reqs[0].MaxTokens > 500 {
		t.Fatalf("advisor request max_tokens = %+v, want cap in [%d, 500]", reqs, advisorMinReplyTokens)
	}
	a.advisor.frontierTokens = 450
	if err := m.persistAdvisorUsage(t.Context(), in.RunID, a.advisor); err != nil {
		t.Fatalf("persistAdvisorUsage: %v", err)
	}
	out, err := m.adviseAgent(t.Context(), in, a, "debug", "another question", "short evidence")
	if err != nil || !strings.Contains(out, "below minimum useful reply") {
		t.Fatalf("tight budget ask = %q, %v, want minimum reply decline", out, err)
	}
}

func TestAdvisorBackgroundRoutesThroughBackgroundPolicy(t *testing.T) {
	srv, requests := newAdvisorTestServer(t)
	m := buildTestManager(t, srv)
	ctx := t.Context()
	if err := m.Router.SeedConfiguredModels(ctx, srv.URL+"/v1", "", []router.ModelConfig{
		{ID: "alibaba/deep-only", Tier: router.TierFrontier},
	}); err != nil {
		t.Fatalf("seed alibaba deep model: %v", err)
	}
	m.Router.SetRolesConfig(router.RolesConfig{
		Deep: router.RoleConfig{Primary: "alibaba/deep-only"},
	})
	in := RunInput{RunID: brain.NewID(), ProjectID: "test-space", Role: string(router.RoleCode), Purpose: "cook"}
	a := &agentConversation{turns: 2, readsOrSearches: 1, failedVerify: 2}
	out, err := m.adviseAgent(ctx, in, a, "debug", "background cook question", "failing test")
	if err != nil || !strings.Contains(out, "no deep model is configured") {
		t.Fatalf("background advisor ask = %q, %v, want blocked Alibaba deep model", out, err)
	}
	if got := len(requests()); got != 0 {
		t.Fatalf("background advisor made %d calls to Alibaba, want 0", got)
	}
}
