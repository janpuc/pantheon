package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
)

type v2SnapshotMsg struct {
	snap *V2Snapshot
	err  error
}

type v2EventsStartedMsg struct {
	ch     <-chan V2Event
	cancel context.CancelFunc
}

type v2EventMsg struct {
	ev V2Event
	ch <-chan V2Event
}

type v2EventsClosedMsg struct{}

type v2AgentsMsg struct {
	agents []V2Agent
	err    error
}

type v2AgentDetailMsg struct {
	ref    string
	detail *V2AgentDetail
	err    error
}

type v2SteerMsg struct {
	id      string
	message string
	err     error
}

type v2AnswerMsg struct {
	id   string
	text string
	err  error
}

const (
	playKindSketch   = "sketch"
	playKindPromote  = "promote"
	playKindArena    = "arena"
	playKindPick     = "pick"
	playKindRemix    = "remix"
	playKindOverride = "override"
)

const (
	flowKindCook   = "cook"
	flowKindLive   = "live"
	flowKindRule   = "rule"
	flowKindRules  = "rules"
	flowKindWatch  = "watch"
	flowKindReveal = "reveal"
)

type playResultMsg struct {
	kind      string
	sketch    *Sketch
	arena     *Arena
	blockedID string
	err       error
}

type flowResultMsg struct {
	kind   string
	reveal *MorningReveal
	live   *MakeLiveResult
	rules  []brain.CheckedRule
	note   string
	err    error
}

type whereWeAreMsg struct {
	spaceID string
	card    *brain.WhereWeAreCard
	err     error
}

func (m Model) v2Available() bool {
	return m.client != nil && strings.TrimSpace(m.client.BaseURL) != ""
}

func (m Model) cmdFetchSnapshotV2() tea.Cmd {
	if !m.v2Available() {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		snap, err := client.GetSnapshot(ctx)
		return v2SnapshotMsg{snap: snap, err: err}
	})
}

func (m Model) cmdStartV2Events(afterSeq int64) tea.Cmd {
	if !m.v2Available() {
		return nil
	}
	client := m.client
	parent := m.realtimeCtx
	if parent == nil {
		parent = context.Background()
	}
	return func() tea.Msg {
		ctx, cancel := context.WithCancel(parent)
		return v2EventsStartedMsg{ch: client.StreamEventsV2(ctx, afterSeq), cancel: cancel}
	}
}

func waitV2Event(ch <-chan V2Event) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return v2EventsClosedMsg{}
		}
		return v2EventMsg{ev: ev, ch: ch}
	}
}

func (m Model) cmdFetchWhereWeAre(spaceID string) tea.Cmd {
	if !m.v2Available() || strings.TrimSpace(spaceID) == "" {
		return nil
	}
	client, id := m.client, strings.TrimSpace(spaceID)
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		card, err := client.ResumeSpace(ctx, id)
		return whereWeAreMsg{spaceID: id, card: card, err: err}
	})
}

func (m Model) cmdStartCook(in CookRequest) tea.Cmd {
	client := m.client
	return withTimeoutCmd(5*time.Minute, func(ctx context.Context) tea.Msg {
		if client == nil {
			return flowResultMsg{kind: flowKindCook, err: fmt.Errorf("not connected to Pantheon")}
		}
		reveal, err := client.StartCook(ctx, in)
		return flowResultMsg{kind: flowKindCook, reveal: reveal, err: err}
	})
}

func (m Model) cmdMakeSpaceLive(spaceID string, in MakeLiveRequest) tea.Cmd {
	client := m.client
	return withTimeoutCmd(7*time.Minute, func(ctx context.Context) tea.Msg {
		if client == nil {
			return flowResultMsg{kind: flowKindLive, err: fmt.Errorf("not connected to Pantheon")}
		}
		live, err := client.MakeSpaceLive(ctx, spaceID, in)
		return flowResultMsg{kind: flowKindLive, live: live, err: err}
	})
}

func (m Model) cmdAddRule(spaceID, title, pattern string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		if client == nil {
			return flowResultMsg{kind: flowKindRule, err: fmt.Errorf("not connected to Pantheon")}
		}
		rule, err := client.CreateRule(ctx, RuleRequest{SpaceID: spaceID, Title: title, Kind: brain.CheckedRuleRegexForbid, Spec: map[string]any{"pattern": pattern}})
		if err != nil {
			return flowResultMsg{kind: flowKindRule, err: err}
		}
		return flowResultMsg{kind: flowKindRule, note: "Rule added: " + rule.Title}
	})
}

func (m Model) cmdManageRules(spaceID, target string, enabled *bool) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		if client == nil {
			return flowResultMsg{kind: flowKindRules, err: fmt.Errorf("not connected to Pantheon")}
		}
		rules, err := client.ListRules(ctx, spaceID)
		if err != nil {
			return flowResultMsg{kind: flowKindRules, err: err}
		}
		if enabled == nil {
			return flowResultMsg{kind: flowKindRules, rules: rules}
		}
		ref := resolveRuleRef(rules, target)
		if ref == "" {
			return flowResultMsg{kind: flowKindRules, err: fmt.Errorf("Rule not found: %s", target)}
		}
		if _, err := client.SetRuleEnabled(ctx, ref, *enabled); err != nil {
			return flowResultMsg{kind: flowKindRules, err: err}
		}
		rules, err = client.ListRules(ctx, spaceID)
		if err != nil {
			return flowResultMsg{kind: flowKindRules, err: err}
		}
		return flowResultMsg{kind: flowKindRules, rules: rules, note: pick(*enabled, "Rule enabled", "Rule disabled")}
	})
}

func resolveRuleRef(rules []brain.CheckedRule, target string) string {
	target = strings.TrimSpace(target)
	if target == "" {
		return ""
	}
	if n, err := strconv.Atoi(target); err == nil && n >= 1 && n <= len(rules) {
		return rules[n-1].ID
	}
	for _, rule := range rules {
		if strings.EqualFold(rule.ID, target) || strings.EqualFold(strings.TrimSpace(rule.Title), target) {
			return rule.ID
		}
	}
	return ""
}

func (m Model) cmdAddWatcher(spaceID string, in WatcherRequest) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		if client == nil {
			return flowResultMsg{kind: flowKindWatch, err: fmt.Errorf("not connected to Pantheon")}
		}
		watcher, err := client.CreateWatcher(ctx, in)
		if err != nil {
			return flowResultMsg{kind: flowKindWatch, err: err}
		}
		return flowResultMsg{kind: flowKindWatch, note: "Watcher added: " + watcher.Kind}
	})
}

func (m Model) cmdFetchLatestReveal(spaceID string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		if client == nil {
			return flowResultMsg{kind: flowKindReveal, err: fmt.Errorf("not connected to Pantheon")}
		}
		reveal, err := client.LatestReveal(ctx, spaceID)
		return flowResultMsg{kind: flowKindReveal, reveal: reveal, err: err}
	})
}

func (m Model) cmdFetchAgentsV2(spaceID string) tea.Cmd {
	if !m.v2Available() {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		agents, err := client.ListAgents(ctx, spaceID, 200)
		return v2AgentsMsg{agents: agents, err: err}
	})
}

func (m Model) cmdFetchAgentDetail(ref, spaceID string) tea.Cmd {
	if !m.v2Available() || strings.TrimSpace(ref) == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		detail, err := client.GetAgent(ctx, ref, spaceID)
		return v2AgentDetailMsg{ref: ref, detail: detail, err: err}
	})
}

func (m Model) cmdSteerAgent(id, message string) tea.Cmd {
	id, message = strings.TrimSpace(id), strings.TrimSpace(message)
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		if client == nil {
			return v2SteerMsg{id: id, message: message}
		}
		return v2SteerMsg{id: id, message: message, err: client.SteerAgent(ctx, id, message)}
	})
}

func (m Model) cmdAnswerBlocked(id, text string) tea.Cmd {
	id, text = strings.TrimSpace(id), strings.TrimSpace(text)
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		if client == nil {
			return v2AnswerMsg{id: id, text: text}
		}
		return v2AnswerMsg{id: id, text: text, err: client.AnswerBlocked(ctx, id, text)}
	})
}

func (m Model) cmdStartSketch(prompt string) tea.Cmd {
	prompt = strings.TrimSpace(prompt)
	client := m.client
	return withTimeoutCmd(2*time.Minute, func(ctx context.Context) tea.Msg {
		if client == nil {
			return playResultMsg{kind: playKindSketch, err: fmt.Errorf("not connected to Pantheon")}
		}
		sk, err := client.StartSketch(ctx, SketchInput{Prompt: prompt})
		return playResultMsg{kind: playKindSketch, sketch: sk, err: err}
	})
}

func (m Model) cmdPromoteSketch(sketchID, spaceName string) tea.Cmd {
	sketchID, spaceName = strings.TrimSpace(sketchID), strings.TrimSpace(spaceName)
	client := m.client
	return withTimeoutCmd(2*time.Minute, func(ctx context.Context) tea.Msg {
		if client == nil {
			return playResultMsg{kind: playKindPromote, err: fmt.Errorf("not connected to Pantheon")}
		}
		id := sketchID
		if id == "" {
			sketches, err := client.ListSketches(ctx)
			if err != nil {
				return playResultMsg{kind: playKindPromote, err: err}
			}
			for _, sk := range sketches {
				if strings.EqualFold(strings.TrimSpace(sk.Status), "active") {
					id = sk.ID
					break
				}
			}
			if id == "" && len(sketches) > 0 {
				id = sketches[0].ID
			}
		}
		if id == "" {
			return playResultMsg{kind: playKindPromote, err: fmt.Errorf("no Sketch to promote. Start one with /sketch <idea>.")}
		}
		in := PromoteSketchInput{}
		if spaceName != "" {
			in.Name = spaceName
			in.SpaceID = sanitizeSpaceSlug(spaceName)
		}
		sk, err := client.PromoteSketch(ctx, id, in)
		return playResultMsg{kind: playKindPromote, sketch: sk, err: err}
	})
}

func (m Model) cmdStartArena(prompt string) tea.Cmd {
	prompt = strings.TrimSpace(prompt)
	spaceID := strings.TrimSpace(m.project)
	client := m.client
	return withTimeoutCmd(3*time.Minute, func(ctx context.Context) tea.Msg {
		if client == nil {
			return playResultMsg{kind: playKindArena, err: fmt.Errorf("not connected to Pantheon")}
		}
		space := spaceID
		if space == "" {
			space = "play"
			_, _ = client.CreateProject(ctx, brain.Project{ID: space, Name: "Play", Stage: brain.StageBuilding, DefaultBranch: "main"})
		}
		arena, err := client.StartArena(ctx, ArenaInput{SpaceID: space, Prompt: prompt})
		return playResultMsg{kind: playKindArena, arena: arena, err: err}
	})
}

func (m Model) cmdPickArena(arenaID, winner string) tea.Cmd {
	arenaID, winner = strings.TrimSpace(arenaID), strings.TrimSpace(winner)
	client := m.client
	return withTimeoutCmd(2*time.Minute, func(ctx context.Context) tea.Msg {
		if client == nil {
			return playResultMsg{kind: playKindPick, err: fmt.Errorf("not connected to Pantheon")}
		}
		arena, err := client.PickArena(ctx, arenaID, ArenaPickInput{WinnerAgentID: winner})
		return playResultMsg{kind: playKindPick, arena: arena, err: err}
	})
}

func (m Model) cmdRemixArena(arenaID, instruction string) tea.Cmd {
	arenaID, instruction = strings.TrimSpace(arenaID), strings.TrimSpace(instruction)
	client := m.client
	return withTimeoutCmd(2*time.Minute, func(ctx context.Context) tea.Msg {
		if client == nil {
			return playResultMsg{kind: playKindRemix, err: fmt.Errorf("not connected to Pantheon")}
		}
		arena, err := client.PickArena(ctx, arenaID, ArenaPickInput{RemixPrompt: instruction})
		return playResultMsg{kind: playKindRemix, arena: arena, err: err}
	})
}

func (m Model) cmdGuardOverride(item brain.BlockedItem, reason string) tea.Cmd {
	client := m.client
	in := GuardOverrideInput{
		SpaceID: item.SpaceID, AgentID: item.AgentID, BlockedID: item.ID,
		Command: item.Command, Rule: item.Rule, Reason: strings.TrimSpace(reason),
	}
	return withTimeoutCmd(20*time.Second, func(ctx context.Context) tea.Msg {
		if client == nil {
			return playResultMsg{kind: playKindOverride, blockedID: item.ID, err: fmt.Errorf("not connected to Pantheon")}
		}
		_, err := client.GuardOverride(ctx, in)
		return playResultMsg{kind: playKindOverride, blockedID: item.ID, err: err}
	})
}

func decodeStringField(fields map[string]json.RawMessage, key string) string {
	raw, ok := fields[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	return ""
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func v2EventFields(ev V2Event) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	if len(ev.Data) > 0 {
		_ = json.Unmarshal(ev.Data, &fields)
	}
	return fields
}

func populateV2Event(ev *V2Event) {
	if ev.Event == "" {
		ev.Event = ev.Kind
	}
	if ev.Kind == "" {
		ev.Kind = ev.Event
	}
	fields := v2EventFields(*ev)
	if ev.Kind == "" {
		ev.Kind = firstNonEmptyString(decodeStringField(fields, "kind"), decodeStringField(fields, "event"))
		ev.Event = ev.Kind
	}
	if ev.SpaceID == "" {
		ev.SpaceID = decodeStringField(fields, "space_id")
	}
	if ev.AgentID == "" {
		ev.AgentID = decodeStringField(fields, "agent_id")
		if ev.AgentID == "" && strings.HasPrefix(ev.Kind, "agent.") {
			ev.AgentID = decodeStringField(fields, "run_id")
		}
	}
}

func agentDisplayName(ag V2Agent) string {
	if n := strings.TrimSpace(ag.Name); n != "" {
		return n
	}
	if slug := agentIntentSlug(ag.Intent); slug != "" {
		return slug
	}
	if p := strings.TrimSpace(ag.Purpose); p != "" {
		return p
	}
	return "Agent"
}

func agentIntentSlug(intent string) string {
	fields := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(intent)), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
	var kept []string
	for _, f := range fields {
		if f == "" {
			continue
		}
		kept = append(kept, f)
		if len(kept) == 2 {
			break
		}
	}
	slug := strings.Join(kept, "-")
	if len(slug) > 18 {
		slug = strings.TrimRight(slug[:18], "-")
	}
	return slug
}

func isAgentActiveStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "queued", "waiting", "pending", "claimed", "active":
		return true
	}
	return false
}

func agentStatusBadge(theme Theme, status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "queued", "waiting", "pending", "claimed", "active":
		return theme.BadgeInfo.Render("● " + defaultIfEmpty(strings.TrimSpace(status), "running"))
	case "succeeded", "done", "completed", "ready":
		return theme.BadgeOK.Render("● " + defaultIfEmpty(strings.TrimSpace(status), "done"))
	case "failed", "cancelled", "error", "timed_out":
		return theme.BadgeErr.Render("● " + defaultIfEmpty(strings.TrimSpace(status), "failed"))
	}
	return theme.MetaText.Render(pick(status != "", "● "+status, "● idle"))
}

func (m Model) agentByRef(ref string) *V2Agent {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil
	}
	for i := range m.agents {
		ag := &m.agents[i]
		if strings.EqualFold(ag.ID, ref) || strings.EqualFold(ag.Name, ref) {
			return ag
		}
	}
	if m.focusedAgent != nil && (strings.EqualFold(m.focusedAgent.ID, ref) || strings.EqualFold(m.focusedAgent.Name, ref)) {
		return m.focusedAgent
	}
	return nil
}

func (m Model) agentDisplayNameForID(id string) string {
	if id == "" {
		return "Agent"
	}
	if ag := m.agentByRef(id); ag != nil {
		return agentDisplayName(*ag)
	}
	if m.focusedAgent != nil && strings.EqualFold(m.focusedAgent.ID, id) {
		return agentDisplayName(*m.focusedAgent)
	}
	return "Agent"
}

func mergeV2Agent(old, in V2Agent) V2Agent {
	out := old
	if in.ID != "" {
		out.ID = in.ID
	}
	if in.SpaceID != "" {
		out.SpaceID = in.SpaceID
	}
	if in.ParentID != "" {
		out.ParentID = in.ParentID
	}
	if in.Name != "" {
		out.Name = in.Name
	}
	if in.Purpose != "" {
		out.Purpose = in.Purpose
	}
	if in.Intent != "" {
		out.Intent = in.Intent
	}
	if in.Status != "" {
		out.Status = in.Status
	}
	if in.WaitReason != "" {
		out.WaitReason = in.WaitReason
	}
	if in.Model != "" {
		out.Model = in.Model
	}
	if in.ResultID != "" {
		out.ResultID = in.ResultID
	}
	if !in.StartedAt.IsZero() {
		out.StartedAt = in.StartedAt
	}
	if in.FinishedAt != nil {
		out.FinishedAt = in.FinishedAt
	}
	if in.PreviewURL != "" {
		out.PreviewURL = in.PreviewURL
	}
	if in.ScreenshotArtifactID != "" {
		out.ScreenshotArtifactID = in.ScreenshotArtifactID
	}
	if in.LatestStepSummary != "" {
		out.LatestStepSummary = in.LatestStepSummary
	}
	if out.Name == "" {
		out.Name = agentDisplayName(out)
	}
	return out
}

func (m *Model) upsertV2Agent(ag V2Agent) {
	if ag.ID == "" && ag.Name == "" {
		return
	}
	for i := range m.agents {
		if (ag.ID != "" && m.agents[i].ID == ag.ID) || (ag.Name != "" && strings.EqualFold(m.agents[i].Name, ag.Name)) {
			m.agents[i] = mergeV2Agent(m.agents[i], ag)
			if m.focusedAgentID != "" && strings.EqualFold(m.focusedAgentID, m.agents[i].ID) {
				copy := m.agents[i]
				m.focusedAgent = &copy
				m.focusedAgentName = agentDisplayName(copy)
			}
			return
		}
	}
	if ag.StartedAt.IsZero() {
		ag.StartedAt = m.now()
	}
	if ag.Name == "" {
		ag.Name = agentDisplayName(ag)
	}
	m.agents = append(m.agents, ag)
}

func (m *Model) removeV2Agent(id string) {
	m.agents = slices.DeleteFunc(m.agents, func(ag V2Agent) bool { return ag.ID == id })
}

func previewKey(p brain.Preview) string {
	if id := strings.TrimSpace(p.ID); id != "" {
		return id
	}
	if id := strings.TrimSpace(p.AgentID); id != "" {
		return "agent:" + id
	}
	return strings.TrimSpace(p.URL)
}

func normalizeV2Preview(p brain.Preview) brain.Preview {
	if strings.TrimSpace(p.Status) == "" {
		p.Status = "ready"
	}
	if strings.TrimSpace(p.URL) == "" && strings.TrimSpace(p.AgentID) != "" {
		p.URL = "/preview/" + strings.TrimSpace(p.AgentID) + "/"
	}
	return p
}

func (m *Model) putV2Preview(p brain.Preview) {
	p = normalizeV2Preview(p)
	if m.previews == nil {
		m.previews = make(map[string]brain.Preview)
	}
	key := previewKey(p)
	if key == "" {
		return
	}
	if strings.EqualFold(p.Status, "expired") || strings.EqualFold(p.Status, "deleted") || strings.EqualFold(p.Status, "abandoned") {
		if existing, ok := m.previews[key]; ok && p.AgentID == "" {
			p.AgentID = existing.AgentID
		}
		delete(m.previews, key)
		for k, existing := range m.previews {
			if p.AgentID != "" && existing.AgentID == p.AgentID {
				delete(m.previews, k)
			}
		}
		for i := range m.agents {
			if p.AgentID != "" && m.agents[i].ID == p.AgentID {
				m.agents[i].PreviewURL = ""
				m.agents[i].ScreenshotArtifactID = ""
			}
		}
		if m.focusedAgent != nil && p.AgentID != "" && m.focusedAgent.ID == p.AgentID {
			m.focusedAgent.PreviewURL = ""
			m.focusedAgent.ScreenshotArtifactID = ""
		}
		return
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = m.now()
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = p.UpdatedAt
	}
	m.previews[key] = p
	for i := range m.agents {
		if p.AgentID != "" && m.agents[i].ID == p.AgentID {
			m.agents[i].PreviewURL = p.URL
			m.agents[i].ScreenshotArtifactID = p.ArtifactID
		}
	}
	if m.focusedAgent != nil && p.AgentID != "" && m.focusedAgent.ID == p.AgentID {
		m.focusedAgent.PreviewURL = p.URL
		m.focusedAgent.ScreenshotArtifactID = p.ArtifactID
	}
}

func (m Model) activePreviewsForAgent(agentID string) []brain.Preview {
	if strings.TrimSpace(agentID) == "" {
		return nil
	}
	now := m.now()
	var out []brain.Preview
	seen := map[string]bool{}
	for _, p := range m.previews {
		if !strings.EqualFold(p.AgentID, agentID) || !p.IsActive(now) {
			continue
		}
		key := previewKey(p)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, normalizeV2Preview(p))
	}
	if len(out) == 0 {
		if ag := m.agentByRef(agentID); ag != nil && strings.TrimSpace(ag.PreviewURL) != "" {
			out = append(out, previewFromAgent(*ag))
		}
	}
	slices.SortFunc(out, func(a, b brain.Preview) int {
		if a.UpdatedAt.Equal(b.UpdatedAt) {
			return strings.Compare(a.ID, b.ID)
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	return out
}

func previewFromAgent(ag V2Agent) brain.Preview {
	return normalizeV2Preview(brain.Preview{
		ID:         "agent:" + ag.ID,
		AgentID:    ag.ID,
		SpaceID:    ag.SpaceID,
		Kind:       "preview",
		URL:        ag.PreviewURL,
		ArtifactID: ag.ScreenshotArtifactID,
		Status:     "ready",
		UpdatedAt:  ag.StartedAt,
	})
}

func (m Model) allActivePreviews() []brain.Preview {
	now := m.now()
	seen := map[string]bool{}
	var out []brain.Preview
	for _, p := range m.previews {
		if !p.IsActive(now) {
			continue
		}
		p = normalizeV2Preview(p)
		key := firstNonEmptyString(p.ID, p.AgentID, p.URL)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	for _, ag := range m.agents {
		if strings.TrimSpace(ag.PreviewURL) == "" {
			continue
		}
		if len(m.activePreviewsForAgent(ag.ID)) > 0 {
			continue
		}
		p := previewFromAgent(ag)
		key := firstNonEmptyString(p.ID, p.AgentID, p.URL)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b brain.Preview) int {
		an, bn := m.agentDisplayNameForID(a.AgentID), m.agentDisplayNameForID(b.AgentID)
		if an != bn {
			return strings.Compare(an, bn)
		}
		return strings.Compare(a.URL, b.URL)
	})
	return out
}

func (m Model) agentHasPreview(ag V2Agent) bool {
	if len(m.activePreviewsForAgent(ag.ID)) > 0 {
		return true
	}
	return strings.TrimSpace(ag.PreviewURL) != ""
}

func (m Model) focusedBlockedItem() *brain.BlockedItem {
	if len(m.blocked) == 0 {
		return nil
	}
	if m.focusedAgentID != "" {
		for i := range m.blocked {
			if strings.EqualFold(m.blocked[i].AgentID, m.focusedAgentID) {
				return &m.blocked[i]
			}
		}
	}
	return &m.blocked[0]
}

func (m *Model) removeV2Blocked(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	m.blocked = slices.DeleteFunc(m.blocked, func(b brain.BlockedItem) bool { return b.ID == id })
}

func revealKey(r *MorningReveal) string {
	if r == nil {
		return ""
	}
	if !r.GeneratedAt.IsZero() {
		return r.SpaceID + "|" + r.GeneratedAt.UTC().Format(time.RFC3339Nano) + "|" + r.Summary
	}
	return r.SpaceID + "|" + r.Summary
}

func (m *Model) showReveal(r *MorningReveal) {
	if r == nil {
		return
	}
	copy := *r
	m.reveal = &copy
	m.revealDismissedKey = ""
}

func (m *Model) dismissReveal() {
	if m.reveal == nil {
		return
	}
	m.revealDismissedKey = revealKey(m.reveal)
	m.reveal = nil
	m.resizeLayout()
	m.refreshViewportContent()
}

func (m *Model) applyV2Snapshot(snap *V2Snapshot) {
	if snap == nil {
		return
	}
	m.v2Watermark = snap.WatermarkSeq
	m.spaces = make([]brain.Project, len(snap.Spaces))
	for i, sp := range snap.Spaces {
		m.spaces[i] = sp.Project
	}
	if snap.LatestReveal != nil {
		if key := revealKey(snap.LatestReveal); key != "" && key != m.revealDismissedKey && (m.reveal == nil || key != revealKey(m.reveal)) {
			m.showReveal(snap.LatestReveal)
		}
	}
	m.agents = append([]V2Agent(nil), snap.Agents...)
	for i := range m.agents {
		if m.agents[i].Name == "" {
			m.agents[i].Name = agentDisplayName(m.agents[i])
		}
	}
	m.blocked = append([]brain.BlockedItem(nil), snap.Blocked...)
	m.previews = make(map[string]brain.Preview, len(snap.Previews))
	for _, p := range snap.Previews {
		p = normalizeV2Preview(p)
		if p.IsActive(m.now()) {
			m.previews[previewKey(p)] = p
		}
	}
	for i := range m.agents {
		if strings.TrimSpace(m.agents[i].PreviewURL) == "" {
			if ps := m.activePreviewsForAgent(m.agents[i].ID); len(ps) > 0 {
				m.agents[i].PreviewURL = ps[0].URL
				m.agents[i].ScreenshotArtifactID = ps[0].ArtifactID
			}
		}
	}
	if m.focusedAgentID != "" {
		if ag := m.agentByRef(m.focusedAgentID); ag != nil {
			copy := *ag
			m.focusedAgent = &copy
			m.focusedAgentName = agentDisplayName(copy)
		}
	}
	m.refreshPaletteItems()
	m.resizeLayout()
	m.refreshViewportContent()
}

func eventAgentID(ev V2Event, fields map[string]json.RawMessage) string {
	id := firstNonEmptyString(decodeStringField(fields, "agent_id"), ev.AgentID, decodeStringField(fields, "run_id"))
	if id == "" && strings.HasPrefix(ev.Kind, "agent.") {
		id = decodeStringField(fields, "id")
	}
	return id
}

func stepSummaryFromEvent(ev V2Event, fields map[string]json.RawMessage) string {
	if s := firstNonEmptyString(decodeStringField(fields, "summary"), decodeStringField(fields, "text"), decodeStringField(fields, "message")); s != "" {
		return s
	}
	kind := decodeStringField(fields, "kind")
	if kind == "advisor" {
		decision := decodeStringField(fields, "decision")
		ask := decodeStringField(fields, "ask_kind")
		if decision != "" {
			return strings.TrimSpace("Advisor " + decision + pick(ask != "", " for "+ask, ""))
		}
	}
	tool := firstNonEmptyString(decodeStringField(fields, "tool"), decodeStringField(fields, "step_name"), decodeStringField(fields, "phase"))
	if tool != "" {
		name := cleanToolDisplayName(tool)
		status := decodeStringField(fields, "status")
		out := firstNonEmptyString(decodeStringField(fields, "output"), decodeStringField(fields, "detail"), decodeStringField(fields, "reason"))
		parts := appendNonEmpty(nil, name, status)
		if out != "" {
			parts = append(parts, singleLine(out, 90))
		}
		return strings.Join(parts, "  ")
	}
	if out := firstNonEmptyString(decodeStringField(fields, "output"), decodeStringField(fields, "detail"), decodeStringField(fields, "reason"), decodeStringField(fields, "status")); out != "" {
		return singleLine(out, 90)
	}
	return ev.Kind
}

func (m *Model) applyV2Event(ev V2Event) {
	populateV2Event(&ev)
	if ev.Seq > 0 && ev.Seq <= m.v2Watermark {
		return
	}
	if ev.Seq > m.v2Watermark {
		m.v2Watermark = ev.Seq
	}
	fields := v2EventFields(ev)
	agentID := eventAgentID(ev, fields)
	if m.focusedAgentID != "" && agentID != "" && strings.EqualFold(agentID, m.focusedAgentID) {
		m.focusedEvents = append(m.focusedEvents, ev)
		if len(m.focusedEvents) > 240 {
			m.focusedEvents = m.focusedEvents[len(m.focusedEvents)-240:]
		}
	}
	switch ev.Kind {
	case brain.EventAgentStarted:
		ag := V2Agent{
			Agent: brain.Agent{
				ID:        firstNonEmptyString(agentID, decodeStringField(fields, "id")),
				SpaceID:   firstNonEmptyString(decodeStringField(fields, "space_id"), ev.SpaceID, m.project),
				ParentID:  decodeStringField(fields, "parent_id"),
				Name:      decodeStringField(fields, "name"),
				Purpose:   decodeStringField(fields, "purpose"),
				Intent:    decodeStringField(fields, "intent"),
				Model:     decodeStringField(fields, "model"),
				Status:    firstNonEmptyString(decodeStringField(fields, "status"), "running"),
				StartedAt: m.now(),
			},
			LatestStepSummary: decodeStringField(fields, "summary"),
		}
		if ag.Name == "" {
			ag.Name = agentDisplayName(ag)
		}
		m.upsertV2Agent(ag)
	case brain.EventAgentStep, brain.EventAgentWaiting, brain.EventAgentStalled:
		ag := V2Agent{Agent: brain.Agent{ID: agentID, Status: pick(ev.Kind == brain.EventAgentStep, "running", decodeStringField(fields, "status"))}}
		ag.LatestStepSummary = stepSummaryFromEvent(ev, fields)
		if ag.Status == "" {
			ag.Status = "running"
		}
		if ev.Kind == brain.EventAgentWaiting || ev.Kind == brain.EventAgentStalled {
			ag.WaitReason = firstNonEmptyString(decodeStringField(fields, "wait_reason"), decodeStringField(fields, "reason"), ag.LatestStepSummary)
			if ag.Status == "" || ag.Status == "running" {
				ag.Status = pick(ev.Kind == brain.EventAgentStalled, "stalled", "waiting")
			}
		}
		m.upsertV2Agent(ag)
		if m.focusedAgentID != "" && strings.EqualFold(agentID, m.focusedAgentID) && m.focusedAgentDetail != nil {
			m.focusedAgentDetail.Agent.LatestStepSummary = ag.LatestStepSummary
		}
	case brain.EventAgentSteered:
		msg := firstNonEmptyString(decodeStringField(fields, "message"), decodeStringField(fields, "steer"))
		ag := V2Agent{Agent: brain.Agent{ID: agentID}, LatestStepSummary: firstNonEmptyString("Steered: "+msg, "Steered")}
		if msg == "" {
			ag.LatestStepSummary = "Steered"
		}
		m.upsertV2Agent(ag)
	case brain.EventAgentFinished:
		status := firstNonEmptyString(decodeStringField(fields, "status"), "succeeded")
		now := m.now()
		ag := V2Agent{Agent: brain.Agent{ID: agentID, Status: status, FinishedAt: &now}, LatestStepSummary: decodeStringField(fields, "summary")}
		m.upsertV2Agent(ag)
	case brain.EventPreviewReady, brain.EventPreviewUpdated, brain.EventPreviewExpired:
		var p brain.Preview
		_ = json.Unmarshal(ev.Data, &p)
		if p.ID == "" {
			p.ID = firstNonEmptyString(decodeStringField(fields, "id"), decodeStringField(fields, "preview_id"))
		}
		if p.AgentID == "" {
			p.AgentID = firstNonEmptyString(decodeStringField(fields, "agent_id"), ev.AgentID)
		}
		if p.SpaceID == "" {
			p.SpaceID = firstNonEmptyString(decodeStringField(fields, "space_id"), ev.SpaceID, m.project)
		}
		if p.Status == "" {
			p.Status = pick(ev.Kind == brain.EventPreviewExpired, "expired", "ready")
		}
		if ev.Kind == brain.EventPreviewExpired {
			p.Status = "expired"
		}
		if p.UpdatedAt.IsZero() {
			p.UpdatedAt = m.now()
		}
		if p.CreatedAt.IsZero() {
			p.CreatedAt = p.UpdatedAt
		}
		if p.ArtifactID == "" {
			p.ArtifactID = decodeStringField(fields, "screenshot_artifact_id")
		}
		m.putV2Preview(p)
		if ev.Kind == brain.EventPreviewExpired && p.ID == "" && p.AgentID != "" {
			for k, existing := range m.previews {
				if existing.AgentID == p.AgentID {
					delete(m.previews, k)
				}
			}
		}
	case brain.EventBlockedOpened:
		var item brain.BlockedItem
		_ = json.Unmarshal(ev.Data, &item)
		if item.ID == "" {
			item.ID = firstNonEmptyString(decodeStringField(fields, "blocked_id"), decodeStringField(fields, "id"), fmt.Sprintf("blocked-%d", ev.Seq))
		}
		if item.AgentID == "" {
			item.AgentID = firstNonEmptyString(decodeStringField(fields, "agent_id"), ev.AgentID)
		}
		if item.SpaceID == "" {
			item.SpaceID = firstNonEmptyString(decodeStringField(fields, "space_id"), ev.SpaceID, m.project)
		}
		if item.Title == "" {
			item.Title = firstNonEmptyString(decodeStringField(fields, "title"), "Needs your answer")
		}
		if item.Resume == "" {
			item.Resume = decodeStringField(fields, "resume")
		}
		if item.Kind == "" {
			item.Kind = firstNonEmptyString(decodeStringField(fields, "kind"), "question")
		}
		if item.OpenedAt.IsZero() {
			item.OpenedAt = m.now()
		}
		item.ClosedAt = nil
		replaced := false
		for i := range m.blocked {
			if m.blocked[i].ID == item.ID {
				m.blocked[i], replaced = item, true
				break
			}
		}
		if !replaced {
			m.blocked = append(m.blocked, item)
		}
	case brain.EventBlockedClosed:
		id := firstNonEmptyString(decodeStringField(fields, "blocked_id"), decodeStringField(fields, "id"))
		if id == "" {
			var item brain.BlockedItem
			_ = json.Unmarshal(ev.Data, &item)
			id = item.ID
		}
		m.removeV2Blocked(id)
	case brain.EventResultReady, brain.EventResultLanded, brain.EventResultPublished, brain.EventResultDeployed, brain.EventResultUndone:
		m.v2Results = append(m.v2Results, ev)
		if len(m.v2Results) > 20 {
			m.v2Results = m.v2Results[len(m.v2Results)-20:]
		}
		verb := map[string]string{
			brain.EventResultReady:     "Result ready",
			brain.EventResultLanded:    "Landed",
			brain.EventResultPublished: "Published",
			brain.EventResultDeployed:  "Deployed",
			brain.EventResultUndone:    "Undone",
		}[ev.Kind]
		ag := V2Agent{Agent: brain.Agent{ID: agentID}, LatestStepSummary: firstNonEmptyString(decodeStringField(fields, "summary"), verb)}
		m.upsertV2Agent(ag)
	case brain.EventMsgReveal:
		var reveal MorningReveal
		if json.Unmarshal(ev.Data, &reveal) == nil {
			if reveal.SpaceID == "" {
				reveal.SpaceID = ev.SpaceID
			}
			if reveal.GeneratedAt.IsZero() {
				reveal.GeneratedAt = m.now()
			}
			if key := revealKey(&reveal); key != "" && key != m.revealDismissedKey {
				m.showReveal(&reveal)
			}
		}
	case brain.EventSpaceCreated, brain.EventSpaceUpdated, brain.EventSpaceStage, brain.EventSpaceHealth:
		var proj brain.Project
		_ = json.Unmarshal(ev.Data, &proj)
		if proj.ID == "" {
			proj.ID = firstNonEmptyString(decodeStringField(fields, "space_id"), decodeStringField(fields, "id"), ev.SpaceID)
		}
		if proj.ID != "" {
			found := false
			for i := range m.spaces {
				if m.spaces[i].ID == proj.ID {
					if proj.Name != "" {
						m.spaces[i].Name = proj.Name
					}
					if proj.Stage != "" {
						m.spaces[i].Stage = proj.Stage
					}
					if proj.DefaultBranch != "" {
						m.spaces[i].DefaultBranch = proj.DefaultBranch
					}
					if !proj.UpdatedAt.IsZero() {
						m.spaces[i].UpdatedAt = proj.UpdatedAt
					}
					found = true
					break
				}
			}
			if !found && (proj.Name != "" || proj.Stage != "" || !proj.UpdatedAt.IsZero()) {
				if proj.Name == "" {
					proj.Name = proj.ID
				}
				m.spaces = append(m.spaces, proj)
			}
		}
	}
	m.refreshAfterV2Change()
}

func (m *Model) refreshAfterV2Change() {
	if m.palette.Open {
		m.refreshPaletteItems()
	}
	m.resizeLayout()
	m.refreshViewportContent()
}

func (m Model) liveAgents() []V2Agent {
	var active []V2Agent
	for _, ag := range m.agents {
		if isAgentActiveStatus(ag.Status) {
			active = append(active, ag)
		}
	}
	return active
}

func (m Model) orderedLiveAgents() []V2Agent {
	active := m.liveAgents()
	if len(active) <= 1 {
		return active
	}
	inSet := make(map[string]bool, len(active))
	for _, ag := range active {
		if ag.ID != "" {
			inSet[ag.ID] = true
		}
	}
	children := make(map[string][]int)
	var roots []int
	for i, ag := range active {
		if ag.ParentID != "" && inSet[ag.ParentID] && ag.ParentID != ag.ID {
			children[ag.ParentID] = append(children[ag.ParentID], i)
		} else {
			roots = append(roots, i)
		}
	}
	var out []V2Agent
	seen := make(map[int]bool, len(active))
	var walk func(idx, depth int)
	walk = func(idx, depth int) {
		if idx < 0 || idx >= len(active) || seen[idx] || depth > 8 {
			return
		}
		seen[idx] = true
		out = append(out, active[idx])
		for _, child := range children[active[idx].ID] {
			walk(child, depth+1)
		}
	}
	for _, root := range roots {
		walk(root, 0)
	}
	for i := range active {
		if !seen[i] {
			walk(i, 0)
		}
	}
	return out
}

func (m Model) selectedLiveAgent() *V2Agent {
	ordered := m.orderedLiveAgents()
	if len(ordered) == 0 {
		return nil
	}
	idx := clampSlashIdx(m.agentSel, len(ordered))
	return &ordered[idx]
}

func (m *Model) moveAgentSelection(delta int) {
	ordered := m.orderedLiveAgents()
	if len(ordered) == 0 {
		m.agentSel = 0
		return
	}
	cur := clampSlashIdx(m.agentSel, len(ordered))
	m.agentSel = (cur + delta + len(ordered)) % len(ordered)
}

func (m Model) liveAgentRows(width int) (rows []string, ids []string) {
	ordered := m.orderedLiveAgents()
	if len(ordered) == 0 {
		return nil, nil
	}
	maxRows := max(1, min(8, m.layout().bodyH/3))
	if len(ordered) > maxRows {
		ordered = ordered[:maxRows]
	}
	sel := clampSlashIdx(m.agentSel, len(ordered))
	depthOf := func(ag V2Agent) int {
		depth, cur := 0, ag
		seen := map[string]bool{}
		for cur.ParentID != "" && depth < 4 && !seen[cur.ID] {
			seen[cur.ID] = true
			var parent *V2Agent
			for i := range m.agents {
				if m.agents[i].ID == cur.ParentID {
					parent = &m.agents[i]
					break
				}
			}
			if parent == nil {
				break
			}
			depth++
			cur = *parent
		}
		return depth
	}
	for i, ag := range ordered {
		id := fmt.Sprintf("stream:agent:%d", i)
		hov := m.hoveredTarget == id
		selected := i == sel
		rail, nameSt, metaSt := selectableRowParts(m.theme, selected, hov, m.theme.MetaText)
		indent := strings.Repeat("  ", depthOf(ag))
		name := agentDisplayName(ag)
		modelName := shortName(ag.Model)
		summary := strings.TrimSpace(ag.LatestStepSummary)
		if summary == "" {
			summary = defaultIfEmpty(strings.TrimSpace(ag.Status), "working")
		}
		elapsed := ""
		if !ag.StartedAt.IsZero() {
			if ag.FinishedAt != nil && !ag.FinishedAt.IsZero() {
				elapsed = formatDurationMs(ag.FinishedAt.Sub(ag.StartedAt).Milliseconds())
			} else if isAgentActiveStatus(ag.Status) {
				elapsed = formatLiveTimer(m.now().Sub(ag.StartedAt))
			}
		}
		leftLead := " " + rail + indent
		leftPlain := name
		if modelName != "" {
			leftPlain += "  " + modelName
		}
		rightPlain := strings.TrimSpace(elapsed)
		dot := ""
		if m.agentHasPreview(ag) {
			dot = m.theme.BadgeOK.Render("●")
			rightPlain = strings.TrimSpace(rightPlain + " " + "●")
		}
		summaryW := max(10, width-ansi.StringWidth(leftLead)-ansi.StringWidth(leftPlain)-ansi.StringWidth(rightPlain)-4)
		left := leftLead + nameSt.Render(clipText(name, 20))
		if modelName != "" {
			left += "  " + metaSt.Render(clipText(modelName, 18))
		}
		left += "  " + m.theme.MetaText.Render(clipText(summary, summaryW))
		right := ""
		if elapsed != "" {
			right += m.theme.MetaText.Render(elapsed)
		}
		if dot != "" {
			right += pick(right != "", " ", "") + dot
		}
		line := spreadLine(left, right+" ", width, 2)
		rows = append(rows, clampPaneLine(line, width))
		ids = append(ids, ag.ID)
	}
	return rows, ids
}

func (m Model) blockedBannerLines(width int) []string {
	item := m.focusedBlockedItem()
	if item == nil {
		return nil
	}
	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = "Needs your answer"
	}
	resume := strings.TrimSpace(item.Resume)
	if resume == "" {
		resume = strings.TrimSpace(item.Body)
	}
	if resume == "" {
		resume = "Waiting for your answer"
	}
	hint := "/answer <text>"
	irreversible := strings.EqualFold(strings.TrimSpace(item.Kind), "irreversible")
	if irreversible {
		hint = "/answer <reason>"
	}
	line1 := " " + m.theme.BadgeWarn.Render("◆ Blocked") + "  " + m.theme.AsstLabel.Render(clipText(singleLine(title, 120), max(12, width-30)))
	if extra := len(m.blocked) - 1; extra > 0 {
		line1 += m.theme.MetaText.Render(fmt.Sprintf("  +%d more", extra))
	}
	lines := []string{clampPaneLine(line1, width)}
	if irreversible {
		if details := strings.TrimSpace(strings.Join(appendNonEmpty(nil, strings.TrimSpace(item.Rule), strings.TrimSpace(item.Command)), "  ")); details != "" {
			lines = append(lines, clampPaneLine("   "+m.theme.MetaText.Render(clipText(singleLine(details, 200), max(10, width-4))), width))
		}
	}
	resumeW := max(10, width-len(hint)-10)
	line2 := "   " + m.theme.MetaText.Render(clipText(singleLine(resume, 200), resumeW)) + "  " + m.theme.BadgeInfo.Render(hint)
	lines = append(lines, clampPaneLine(line2, width))
	return lines
}

func (m Model) renderBlockedBanner(width int) string {
	lines := m.blockedBannerLines(width)
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

func (m Model) topBannerLines(width int) []string {
	var lines []string
	add := func(block string) {
		if block == "" {
			return
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, strings.Split(block, "\n")...)
	}
	add(m.renderMorningRevealCard(width))
	add(m.renderBlockedBanner(width))
	add(m.renderWhereWeAre(width))
	return lines
}

func (m Model) renderTopBanner(width int) string {
	return strings.Join(m.topBannerLines(width), "\n")
}

func (m Model) revealDetailLine(label, value string, width int) string {
	left := "   " + m.theme.MetaText.Render(label+"  ")
	avail := max(10, width-ansi.StringWidth(ansi.Strip(left))-1)
	return clampPaneLine(left+m.theme.TextStyle.Render(clipText(singleLine(value, 200), avail)), width)
}

func (m Model) morningRevealLines(width int) []string {
	r := m.reveal
	if r == nil {
		return nil
	}
	header := " " + m.theme.BadgeInfo.Render("Morning Reveal")
	if goal := strings.TrimSpace(r.Goal); goal != "" {
		hintW := ansi.StringWidth("  Esc dismiss") + 2
		avail := max(10, width-ansi.StringWidth(ansi.Strip(header))-hintW)
		header += "  " + m.theme.AsstLabel.Render(clipText(singleLine(goal, 90), avail))
	}
	header += "  " + m.theme.MetaText.Render("Esc dismiss")
	lines := []string{clampPaneLine(header, width)}

	var stats []string
	if len(r.Shipped) > 0 {
		stats = append(stats, fmt.Sprintf("%d shipped", len(r.Shipped)))
	}
	if len(r.Previews) > 0 {
		stats = append(stats, fmt.Sprintf("%d previews", len(r.Previews)))
	}
	if len(r.RolledBack) > 0 {
		stats = append(stats, fmt.Sprintf("%d rolled back", len(r.RolledBack)))
	}
	if len(r.ParkedNotes) > 0 {
		stats = append(stats, fmt.Sprintf("%d parked notes", len(r.ParkedNotes)))
	}
	if r.QuotaSpent.Tokens > 0 {
		stats = append(stats, fmt.Sprintf("%d tokens", r.QuotaSpent.Tokens))
	}
	if r.QuotaSpent.CostUSD > 0 {
		stats = append(stats, fmt.Sprintf("$%.2f", r.QuotaSpent.CostUSD))
	}
	if len(r.QuotaSpent.PoolUsedPct) > 0 {
		pools := make([]string, 0, len(r.QuotaSpent.PoolUsedPct))
		for pool := range r.QuotaSpent.PoolUsedPct {
			pools = append(pools, pool)
		}
		sort.Strings(pools)
		for _, pool := range pools {
			stats = append(stats, fmt.Sprintf("%s %.0f%%", pool, r.QuotaSpent.PoolUsedPct[pool]))
		}
	}
	if len(stats) > 0 {
		lines = append(lines, clampPaneLine("   "+m.theme.MetaText.Render(strings.Join(stats, "  ")), width))
	}

	var details []string
	for _, item := range r.Shipped {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			details = append(details, m.revealDetailLine("Shipped", trimmed, width))
		}
	}
	for _, rawURL := range r.Previews {
		display := strings.TrimSpace(rawURL)
		if display == "" {
			continue
		}
		resolved := resolvePreviewURL(m.baseURL(), display)
		left := "   " + m.theme.BadgeInfo.Render("Preview") + "  "
		avail := max(10, width-ansi.StringWidth(ansi.Strip(left))-1)
		details = append(details, clampPaneLine(left+FormatOSC8Link(resolved, clipText(display, avail)), width))
	}
	for _, item := range r.RolledBack {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			details = append(details, m.revealDetailLine("Rolled back", trimmed, width))
		}
	}
	for _, item := range r.ParkedNotes {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			details = append(details, m.revealDetailLine("Parked", trimmed, width))
		}
	}
	if myth := strings.TrimSpace(r.MythDiscovery); myth != "" {
		details = append(details, m.revealDetailLine("Discovery", myth, width))
	}

	maxLines := max(2, min(10, m.layout().bodyH-4))
	room := maxLines - len(lines)
	if room > 0 && len(details) > 0 {
		if len(details) <= room {
			lines = append(lines, details...)
		} else if room == 1 {
			lines = append(lines, details[0])
		} else {
			lines = append(lines, details[:room-1]...)
			lines = append(lines, clampPaneLine("   "+m.theme.MetaText.Render(fmt.Sprintf("+%d more", len(details)-(room-1))), width))
		}
	}
	return lines
}

func (m Model) renderMorningRevealCard(width int) string {
	lines := m.morningRevealLines(width)
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

func (m Model) whereWeAreLines(width int) []string {
	card := m.whereWeAre
	if card == nil {
		return nil
	}
	stage := strings.TrimSpace(string(card.Stage))
	if stage == "" {
		stage = "idea"
	}
	last := strings.TrimSpace(card.LastLanded)
	if last == "" {
		last = "none yet"
	}
	head := " " + m.theme.BadgeInfo.Render("Where we are") + "  " + m.theme.AsstLabel.Render(stage) + "  "
	avail := max(10, width-ansi.StringWidth(ansi.Strip(head))-2)
	line1 := head + m.theme.MetaText.Render(clipText(singleLine("Last landed  "+last, 160), avail))
	active := "none"
	if len(card.ActiveAgents) > 0 {
		active = strings.Join(card.ActiveAgents, ", ")
	}
	next := "Type to continue"
	switch {
	case card.OpenBlocked > 0:
		next = fmt.Sprintf("Answer %d Blocked", card.OpenBlocked)
	case len(card.ActiveAgents) > 0:
		next = "Watch active Agents"
	case strings.TrimSpace(card.LatestPreview) != "":
		next = "Open latest Preview"
	}
	line2 := "   " + m.theme.MetaText.Render("Active  "+clipText(singleLine(active, 80), max(10, width/3))) + "  " + m.theme.BadgeInfo.Render("Next  "+next)
	return []string{clampPaneLine(line1, width), clampPaneLine(line2, width)}
}

func (m Model) renderWhereWeAre(width int) string {
	lines := m.whereWeAreLines(width)
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

func (m Model) streamBannerHeight(width int) int {
	return len(m.topBannerLines(width))
}

func resolvePreviewURL(baseURL, raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		return ""
	}
	if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		return u
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return u
	}
	if strings.HasPrefix(u, "/") {
		return base + u
	}
	return base + "/" + u
}

func previewStatusBadge(theme Theme, status string) string {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" {
		s = "ready"
	}
	switch s {
	case "ready", "live", "active":
		return theme.BadgeOK.Render("● " + s)
	case "expired", "deleted", "abandoned":
		return theme.BadgeWarn.Render("● " + s)
	case "failed", "error":
		return theme.BadgeErr.Render("● " + s)
	}
	return theme.BadgeInfo.Render("● " + s)
}

func (m Model) renderStreamResults(width int) string {
	if len(m.v2Results) == 0 {
		return ""
	}
	var lines []string
	for _, ev := range m.v2Results {
		fields := v2EventFields(ev)
		agent := m.agentDisplayNameForID(eventAgentID(ev, fields))
		verb := strings.TrimPrefix(ev.Kind, "result.")
		summary := firstNonEmptyString(decodeStringField(fields, "summary"), decodeStringField(fields, "text"), verb)
		left := " " + m.theme.BadgeInfo.Render("Result") + "  " + m.theme.AsstLabel.Render(clipText(agent, 20)) + "  "
		avail := max(12, width-ansi.StringWidth(ansi.Strip(left))-2)
		lines = append(lines, clampPaneLine(left+m.theme.MetaText.Render(clipText(singleLine(summary, 200), avail)), width))
	}
	return strings.Join(lines, "\n")
}

func (m *Model) surfaceSketch(sk *Sketch) {
	if sk == nil {
		return
	}
	m.activeSketch = sk
	if sk.AgentID != "" {
		status := "waiting"
		switch strings.ToLower(strings.TrimSpace(sk.Status)) {
		case "promoted":
			status = "succeeded"
		case "discarded":
			status = "abandoned"
		}
		ag := V2Agent{
			Agent: brain.Agent{
				ID: sk.AgentID, SpaceID: sk.SpaceID, Name: firstNonEmptyString(sk.Name, sk.ID, "sketch"),
				Purpose: "sketch", Intent: sk.Prompt, Model: sk.Model, Status: status, StartedAt: sk.CreatedAt,
			},
			PreviewURL: sk.PreviewURL, ScreenshotArtifactID: sk.ScreenshotArtifactID,
			LatestStepSummary: firstNonEmptyString(sk.Summary, defaultIfEmpty(sk.Status, "ready")),
		}
		if ag.StartedAt.IsZero() {
			ag.StartedAt = m.now()
		}
		m.upsertV2Agent(ag)
	}
	if strings.TrimSpace(sk.PreviewURL) != "" {
		previewID := strings.TrimSpace(sk.PreviewID)
		if previewID == "" {
			for key, existing := range m.previews {
				if existing.AgentID == sk.AgentID && strings.EqualFold(existing.URL, sk.PreviewURL) {
					previewID = key
					break
				}
			}
		}
		p := brain.Preview{
			ID: firstNonEmptyString(previewID, "sketch:"+sk.ID), AgentID: sk.AgentID, SpaceID: sk.SpaceID,
			Kind: firstNonEmptyString(sk.Kind, "static"), URL: sk.PreviewURL,
			ArtifactID: strings.TrimPrefix(sk.ScreenshotArtifactID, "artifact://"), Status: "ready", UpdatedAt: sk.UpdatedAt,
		}
		if p.UpdatedAt.IsZero() {
			p.UpdatedAt = m.now()
		}
		m.putV2Preview(p)
	}
}

func (m Model) activePlayArena() *Arena {
	if m.playArena == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(m.playArena.Status)) {
	case "picked", "discarded":
		return nil
	}
	return m.playArena
}

func (m Model) renderArenaCard(width int) string {
	arena := m.activePlayArena()
	if arena == nil {
		return ""
	}
	header := " " + m.theme.BadgeInfo.Render("Arena") + "  " + m.theme.MetaText.Render("compare variants side by side")
	if prompt := strings.TrimSpace(arena.Prompt); prompt != "" {
		header += "  " + m.theme.AsstLabel.Render(clipText(singleLine(prompt, 90), max(12, width-ansi.StringWidth(ansi.Strip(header))-2)))
	}
	lines := []string{clampPaneLine(header, width)}
	renderVariant := func(v ArenaVariant) {
		name := firstNonEmptyString(v.Name, v.AgentID, "variant")
		left := "   "
		if label := strings.TrimSpace(v.Label); label != "" {
			left += m.theme.AsstLabel.Render("["+label+"]") + " "
		}
		left += m.theme.AsstLabel.Render(clipText(name, 24))
		if modelName := shortName(v.Model); modelName != "" {
			left += "  " + m.theme.MetaText.Render(clipText(modelName, 18))
		}
		if status := strings.TrimSpace(v.Status); status != "" {
			left += "  " + m.theme.MetaText.Render(clipText(status, 12))
		}
		if summary := strings.TrimSpace(v.Summary); summary != "" {
			left += "  " + m.theme.MetaText.Render(clipText(singleLine(summary, 120), max(12, width-ansi.StringWidth(ansi.Strip(left))-2)))
		}
		lines = append(lines, clampPaneLine(left, width))
		display := firstNonEmptyString(v.PreviewURL, pick(v.AgentID != "", "/preview/"+v.AgentID+"/", ""))
		if display == "" {
			return
		}
		resolved := resolvePreviewURL(m.baseURL(), display)
		left = "      " + previewStatusBadge(m.theme, defaultIfEmpty(v.Status, "ready")) + "  "
		avail := max(12, width-ansi.StringWidth(ansi.Strip(left))-2)
		lines = append(lines, clampPaneLine(left+FormatOSC8Link(resolved, clipText(display, avail)), width))
	}
	for _, variant := range arena.Variants {
		renderVariant(variant)
	}
	for _, remix := range arena.Remixes {
		renderVariant(remix)
	}
	lines = append(lines, clampPaneLine("   "+m.theme.MetaText.Render("Pick with /pick <agent-name> or remix with /remix <instruction>"), width))
	return strings.Join(lines, "\n")
}

func (m Model) renderStreamExtras(width int) string {
	var sections []string
	if results := m.renderStreamResults(width); results != "" {
		sections = append(sections, results)
	}
	if arena := m.renderArenaCard(width); arena != "" {
		sections = append(sections, arena)
	}
	if previews := m.renderStreamPreviews(width); previews != "" {
		sections = append(sections, previews)
	}
	return strings.Join(sections, "\n\n")
}

func (m Model) renderStreamPreviews(width int) string {
	previews := m.allActivePreviews()
	if len(previews) == 0 {
		return ""
	}
	var lines []string
	for _, p := range previews {
		name := m.agentDisplayNameForID(p.AgentID)
		display := defaultIfEmpty(strings.TrimSpace(p.URL), pick(p.AgentID != "", "/preview/"+p.AgentID+"/", ""))
		if display == "" {
			continue
		}
		resolved := resolvePreviewURL(m.baseURL(), display)
		left := " " + m.theme.BadgeInfo.Render("Preview") + "  " + m.theme.AsstLabel.Render(clipText(name, 20)) + "  " + previewStatusBadge(m.theme, p.Status) + "  "
		avail := max(12, width-ansi.StringWidth(ansi.Strip(left))-2)
		link := FormatOSC8Link(resolved, clipText(display, avail))
		lines = append(lines, clampPaneLine(left+link, width))
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

func (m Model) focusedAgentEvents() []V2Event {
	var events []V2Event
	seen := map[int64]bool{}
	if m.focusedAgentDetail != nil {
		for _, oe := range m.focusedAgentDetail.Events {
			ev := V2Event{Seq: oe.Seq, ID: oe.ID, Kind: oe.Kind, Event: oe.Kind, SpaceID: oe.SpaceID, AgentID: oe.AgentID, Data: oe.Data}
			populateV2Event(&ev)
			if ev.Seq > 0 {
				seen[ev.Seq] = true
			}
			events = append(events, ev)
		}
	}
	for _, ev := range m.focusedEvents {
		if ev.Seq > 0 && seen[ev.Seq] {
			continue
		}
		events = append(events, ev)
	}
	slices.SortStableFunc(events, func(a, b V2Event) int {
		if a.Seq == b.Seq {
			return 0
		}
		if a.Seq < b.Seq {
			return -1
		}
		return 1
	})
	return events
}

func summarizeV2EventForStream(ev V2Event) string {
	fields := v2EventFields(ev)
	switch ev.Kind {
	case brain.EventAgentStarted:
		name := firstNonEmptyString(decodeStringField(fields, "name"), "Agent")
		rest := firstNonEmptyString(decodeStringField(fields, "intent"), decodeStringField(fields, "purpose"))
		return strings.TrimSpace("Started " + name + pick(rest != "", "  "+rest, ""))
	case brain.EventAgentStep:
		return "Step  " + stepSummaryFromEvent(ev, fields)
	case brain.EventAgentWaiting:
		return "Waiting  " + firstNonEmptyString(decodeStringField(fields, "wait_reason"), decodeStringField(fields, "reason"), stepSummaryFromEvent(ev, fields))
	case brain.EventAgentStalled:
		return "Stalled  " + firstNonEmptyString(decodeStringField(fields, "reason"), stepSummaryFromEvent(ev, fields))
	case brain.EventAgentSteered:
		msg := firstNonEmptyString(decodeStringField(fields, "message"), decodeStringField(fields, "steer"))
		return strings.TrimSpace("Steered  " + msg)
	case brain.EventAgentFinished:
		return "Finished  " + firstNonEmptyString(decodeStringField(fields, "status"), "done")
	case brain.EventPreviewReady, brain.EventPreviewUpdated, brain.EventPreviewExpired:
		url := decodeStringField(fields, "url")
		status := firstNonEmptyString(decodeStringField(fields, "status"), strings.TrimPrefix(ev.Kind, "preview."))
		return strings.TrimSpace("Preview  " + status + pick(url != "", "  "+url, ""))
	case brain.EventBlockedOpened:
		return "Blocked  " + firstNonEmptyString(decodeStringField(fields, "title"), "Needs your answer")
	case brain.EventBlockedClosed:
		return "Unblocked  " + firstNonEmptyString(decodeStringField(fields, "title"), "Answered")
	case brain.EventResultLanded:
		return "Result  landed"
	case brain.EventResultUndone:
		return "Result  undone"
	case brain.EventResultReady, brain.EventResultPublished, brain.EventResultDeployed:
		return "Result  " + strings.TrimPrefix(ev.Kind, "result.")
	case brain.EventSpaceCreated, brain.EventSpaceUpdated, brain.EventSpaceStage, brain.EventSpaceHealth:
		return "Space  " + strings.TrimPrefix(ev.Kind, "space.")
	}
	return ev.Kind
}

func (m Model) focusedAgentHeader(width int) string {
	ag := m.focusedAgent
	if ag == nil {
		if found := m.agentByRef(m.focusedAgentID); found != nil {
			ag = found
		}
	}
	name := m.focusedAgentName
	modelName, status, intent := "", "", ""
	summary := ""
	if ag != nil {
		if name == "" {
			name = agentDisplayName(*ag)
		}
		modelName = shortName(ag.Model)
		status = ag.Status
		intent = ag.Intent
		summary = ag.LatestStepSummary
	}
	if m.focusedAgentDetail != nil {
		da := m.focusedAgentDetail.Agent
		if name == "" {
			name = agentDisplayName(da)
		}
		if modelName == "" {
			modelName = shortName(da.Model)
		}
		if status == "" {
			status = da.Status
		}
		if intent == "" {
			intent = da.Intent
		}
		if summary == "" {
			summary = da.LatestStepSummary
		}
	}
	if name == "" {
		name = "Agent"
	}
	parts := []string{" " + m.theme.BadgeInfo.Render("Agent") + " " + m.theme.AsstLabel.Render(clipText(name, 24))}
	if modelName != "" {
		parts = append(parts, m.theme.MetaText.Render(clipText(modelName, 20)))
	}
	if status != "" {
		parts = append(parts, agentStatusBadge(m.theme, status))
	}
	line := strings.Join(parts, "  ")
	if width > 0 {
		line = clampPaneLine(line, width)
	}
	return line
}

func (m Model) focusedTraceLines(width int) []string {
	var lines []string
	head := " " + m.theme.BadgeWarn.Render("Trace") + "  " + m.theme.MetaText.Render("raw glass-floor steps and events")
	lines = append(lines, clampPaneLine(head, width))
	events := m.focusedAgentEvents()
	for _, ev := range events {
		seq := ""
		if ev.Seq > 0 {
			seq = fmt.Sprintf("#%d ", ev.Seq)
		}
		data := singleLine(string(ev.Data), max(20, width-24))
		line := fmt.Sprintf("   %s%s  %s", seq, m.theme.AsstLabel.Render(ev.Kind), m.theme.MetaText.Render(data))
		lines = append(lines, clampPaneLine(line, width))
	}
	if m.focusedAgentDetail != nil {
		for _, st := range m.focusedAgentDetail.Steps {
			summary := firstNonEmptyString(st.Summary, st.Detail, st.StepName, st.Phase)
			line := fmt.Sprintf("   step %d  %s  %s  %s", st.Seq, defaultIfEmpty(st.Phase, st.StepName), defaultIfEmpty(st.Status, "done"), summary)
			lines = append(lines, clampPaneLine(" "+m.theme.MetaText.Render(line), width))
		}
	}
	if len(lines) == 1 {
		lines = append(lines, " "+m.theme.MetaText.Render("No trace events yet."))
	}
	return lines
}

func (m Model) focusedAgentDocument(width int) string {
	var lines []string
	lines = append(lines, m.focusedAgentHeader(width))
	if ag := m.focusedAgent; ag != nil {
		if intent := strings.TrimSpace(ag.Intent); intent != "" {
			for _, wl := range wrapPlainLines(intent, max(20, width-6)) {
				lines = append(lines, "   "+m.theme.TextStyle.Render(wl))
			}
		}
		if summary := strings.TrimSpace(ag.LatestStepSummary); summary != "" {
			lines = append(lines, "   "+m.theme.MetaText.Render("Now  "+clipText(singleLine(summary, 120), max(20, width-12))))
		}
	}
	if m.focusedTraceOpen {
		lines = append(lines, "")
		lines = append(lines, m.focusedTraceLines(width)...)
		return strings.Join(lines, "\n")
	}
	detail := m.focusedAgentDetail
	if detail != nil && len(detail.Steps) > 0 {
		lines = append(lines, "")
		lines = append(lines, " "+m.theme.BadgeInfo.Render("Steps"))
		steps := slices.Clone(detail.Steps)
		slices.SortStableFunc(steps, func(a, b brain.RunStep) int { return a.Seq - b.Seq })
		for _, st := range steps {
			glyph := m.theme.BadgeOK.Render("✓")
			switch strings.ToLower(strings.TrimSpace(st.Status)) {
			case "failed", "error":
				glyph = m.theme.BadgeErr.Render("✕")
			case "running", "", "pending":
				glyph = m.theme.BadgeInfo.Render("»")
			}
			label := firstNonEmptyString(st.StepName, st.Phase, "step")
			summary := firstNonEmptyString(st.Summary, st.Detail, st.StdoutTail)
			meta := appendNonEmpty(nil, defaultIfEmpty(st.Status, ""), formatDurationMs(st.ElapsedMs))
			line := fmt.Sprintf("   %s %s", glyph, defaultIfEmpty(label, "step"))
			if len(meta) > 0 {
				line += "  " + m.theme.MetaText.Render(strings.Join(meta, "  "))
			}
			if summary != "" {
				line += "  " + m.theme.MetaText.Render(clipText(singleLine(summary, 120), max(16, width-34)))
			}
			lines = append(lines, clampPaneLine(line, width))
		}
	}
	events := m.focusedAgentEvents()
	if len(events) > 0 {
		lines = append(lines, "")
		lines = append(lines, " "+m.theme.BadgeInfo.Render("Narration"))
		for _, ev := range events {
			switch ev.Kind {
			case brain.EventAgentStarted, brain.EventAgentFinished:
				continue
			}
			summary := summarizeV2EventForStream(ev)
			if strings.TrimSpace(summary) == "" {
				continue
			}
			lines = append(lines, clampPaneLine("   "+m.theme.MetaText.Render(clipText(singleLine(summary, 200), max(20, width-4))), width))
		}
	}
	previews := m.focusedAgentPreviews()
	if len(previews) > 0 {
		lines = append(lines, "")
		for _, p := range previews {
			display := defaultIfEmpty(strings.TrimSpace(p.URL), pick(p.AgentID != "", "/preview/"+p.AgentID+"/", ""))
			if display == "" {
				continue
			}
			resolved := resolvePreviewURL(m.baseURL(), display)
			left := " " + m.theme.BadgeInfo.Render("Preview") + "  " + previewStatusBadge(m.theme, p.Status) + "  "
			avail := max(12, width-ansi.StringWidth(ansi.Strip(left))-2)
			lines = append(lines, clampPaneLine(left+FormatOSC8Link(resolved, clipText(display, avail)), width))
			if artID := strings.TrimSpace(firstNonEmptyString(p.ArtifactID, m.focusedScreenshotArtifactID())); artID != "" {
				art := brain.Artifact{ID: strings.TrimPrefix(artID, "artifact://"), Filename: "preview.png", MimeType: "image/png"}
				if img := renderAttachmentImages(m.theme, []brain.Artifact{art}, max(30, width-2), m.inlineImagesEnabled, m.kittyCache); img != "" {
					lines = append(lines, indentBlock(img, "   "))
				}
			}
		}
	}
	if detail != nil && detail.Result != nil {
		r := detail.Result
		lines = append(lines, "")
		summary := firstNonEmptyString(r.Status, "done")
		if !r.StartedAt.IsZero() && !r.FinishedAt.IsZero() {
			summary = strings.TrimSpace(summary + "  " + formatLiveTimer(r.FinishedAt.Sub(r.StartedAt)))
		}
		lines = append(lines, clampPaneLine(" "+m.theme.BadgeInfo.Render("Result")+"  "+m.theme.AsstLabel.Render(summary), width))
	} else if ag := m.focusedAgent; ag != nil && ag.Status != "" && !isAgentActiveStatus(ag.Status) {
		lines = append(lines, "")
		lines = append(lines, clampPaneLine(" "+m.theme.BadgeInfo.Render("Result")+"  "+agentStatusBadge(m.theme, ag.Status), width))
	}
	if len(lines) <= 2 {
		lines = append(lines, " "+m.theme.MetaText.Render("Waiting for the Agent to report steps."))
	}
	return strings.Join(lines, "\n")
}

func (m Model) focusedScreenshotArtifactID() string {
	if m.focusedAgent != nil && m.focusedAgent.ScreenshotArtifactID != "" {
		return m.focusedAgent.ScreenshotArtifactID
	}
	if m.focusedAgentDetail != nil {
		return m.focusedAgentDetail.Agent.ScreenshotArtifactID
	}
	return ""
}

func (m Model) focusedAgentPreviews() []brain.Preview {
	now := m.now()
	seen := map[string]bool{}
	var out []brain.Preview
	if m.focusedAgentDetail != nil {
		for _, p := range m.focusedAgentDetail.Previews {
			p = normalizeV2Preview(p)
			if strings.TrimSpace(p.AgentID) == "" {
				p.AgentID = m.focusedAgentID
			}
			if !p.IsActive(now) {
				continue
			}
			key := previewKey(p)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, p)
		}
	}
	for _, p := range m.activePreviewsForAgent(m.focusedAgentID) {
		key := previewKey(p)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	if len(out) == 0 && m.focusedAgent != nil && strings.TrimSpace(m.focusedAgent.PreviewURL) != "" {
		out = append(out, previewFromAgent(*m.focusedAgent))
	}
	return out
}

func (m Model) agentFocusBreadcrumb() string {
	if m.focusedAgentID == "" {
		return ""
	}
	name := m.focusedAgentName
	if name == "" {
		name = m.agentDisplayNameForID(m.focusedAgentID)
	}
	if name == "" {
		name = "Agent"
	}
	if m.project != "" {
		return "in " + m.project + " / " + name
	}
	return "in " + name
}

func (m Model) focusedPreviewArtifacts() []brain.Artifact {
	var arts []brain.Artifact
	for _, p := range m.focusedAgentPreviews() {
		id := strings.TrimPrefix(strings.TrimSpace(p.ArtifactID), "artifact://")
		if id != "" {
			arts = append(arts, brain.Artifact{ID: id, Filename: "preview.png", MimeType: "image/png"})
		}
	}
	if id := strings.TrimPrefix(strings.TrimSpace(m.focusedScreenshotArtifactID()), "artifact://"); id != "" && !slices.ContainsFunc(arts, func(a brain.Artifact) bool { return a.ID == id }) {
		arts = append(arts, brain.Artifact{ID: id, Filename: "preview.png", MimeType: "image/png"})
	}
	return arts
}

func (m Model) agentHistoryItems() []PaletteItem {
	agents := slices.Clone(m.agents)
	slices.SortStableFunc(agents, func(a, b V2Agent) int {
		if a.StartedAt.Equal(b.StartedAt) {
			return strings.Compare(agentDisplayName(a), agentDisplayName(b))
		}
		return b.StartedAt.Compare(a.StartedAt)
	})
	items := make([]PaletteItem, 0, len(agents))
	for _, ag := range agents {
		name := agentDisplayName(ag)
		summary := firstNonEmptyString(ag.LatestStepSummary, ag.Intent, ag.Purpose)
		detail := strings.TrimSpace(strings.Join(appendNonEmpty(nil, ag.Status, shortName(ag.Model), singleLine(summary, 60)), "   "))
		items = append(items, PaletteItem{
			Section: "Agents",
			Label:   name,
			Detail:  detail,
			Kind:    "mount_agent",
			Payload: firstNonEmptyString(ag.ID, ag.Name),
		})
	}
	return items
}

func (m Model) openAgentHistory() (tea.Model, tea.Cmd) {
	m.closeAllOverlays()
	m.palette = PaletteState{Open: true, Scope: pickerScopeAll, History: true}
	m.refreshPaletteItems()
	return m, m.cmdFetchAgentsV2(m.project)
}

func (m Model) diveAgent(ag V2Agent) (tea.Model, tea.Cmd) {
	if strings.TrimSpace(ag.Name) == "" {
		ag.Name = agentDisplayName(ag)
	}
	id := firstNonEmptyString(ag.ID, ag.Name)
	if id == "" {
		return m, nil
	}
	if ag.ID == "" {
		ag.ID = id
	}
	m.focusedAgentID = id
	m.focusedAgentName = agentDisplayName(ag)
	copy := ag
	m.focusedAgent = &copy
	m.focusedAgentDetail = nil
	m.focusedEvents = nil
	m.focusedTraceOpen = false
	if existing := m.agentByRef(id); existing == nil {
		m.agents = append(m.agents, ag)
	}
	m.composer.Focus()
	m.autoScroll = true
	m.refreshViewportContent()
	return m, m.cmdFetchAgentDetail(id, ag.SpaceID)
}

func (m *Model) clearAgentFocus() {
	m.focusedAgentID, m.focusedAgentName = "", ""
	m.focusedAgent, m.focusedAgentDetail = nil, nil
	m.focusedEvents = nil
	m.focusedTraceOpen = false
	m.autoScroll = true
}

func (m Model) stepOutAgent() (tea.Model, tea.Cmd) {
	if m.focusedAgentID == "" {
		return m, nil
	}
	m.clearAgentFocus()
	m.refreshViewportContent()
	return m, nil
}

func (m Model) handleV2Snapshot(msg v2SnapshotMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil || msg.snap == nil {
		return m, nil
	}
	m.applyV2Snapshot(msg.snap)
	var cmds []tea.Cmd
	if !m.v2EventsStarted && m.v2Available() {
		m.v2EventsStarted = true
		cmds = append(cmds, m.cmdStartV2Events(msg.snap.WatermarkSeq))
	}
	if len(m.liveAgents()) > 0 || len(m.blocked) > 0 || len(m.allActivePreviews()) > 0 {
		cmds = append(cmds, m.ensureAnimTick())
	}
	return m, batchNonNil(cmds...)
}

func (m Model) handleV2EventMsg(msg v2EventMsg) (tea.Model, tea.Cmd) {
	m.applyV2Event(msg.ev)
	var cmds []tea.Cmd
	if m.v2EventsCh != nil {
		cmds = append(cmds, waitV2Event(m.v2EventsCh))
	}
	if len(m.liveAgents()) > 0 || len(m.blocked) > 0 {
		cmds = append(cmds, m.ensureAnimTick())
	}
	return m, batchNonNil(cmds...)
}

func (m Model) handleV2Agents(msg v2AgentsMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		return m, nil
	}
	if len(msg.agents) > 0 || len(m.agents) == 0 {
		m.agents = append([]V2Agent(nil), msg.agents...)
	}
	for i := range m.agents {
		if m.agents[i].Name == "" {
			m.agents[i].Name = agentDisplayName(m.agents[i])
		}
	}
	if m.palette.Open {
		m.refreshPaletteItems()
	}
	m.resizeLayout()
	m.refreshViewportContent()
	return m, nil
}

func (m Model) handleV2AgentDetail(msg v2AgentDetailMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil || msg.detail == nil || m.focusedAgentID == "" {
		return m, nil
	}
	ref := msg.ref
	matches := ref == "" || strings.EqualFold(ref, m.focusedAgentID) || strings.EqualFold(ref, m.focusedAgentName) ||
		strings.EqualFold(msg.detail.Agent.ID, m.focusedAgentID) || strings.EqualFold(msg.detail.Agent.Name, m.focusedAgentName)
	if !matches {
		return m, nil
	}
	detail := *msg.detail
	if detail.Agent.Name == "" {
		detail.Agent.Name = agentDisplayName(detail.Agent)
	}
	m.focusedAgentDetail = &detail
	if detail.Agent.ID != "" {
		m.focusedAgentID = detail.Agent.ID
	}
	m.focusedAgentName = agentDisplayName(detail.Agent)
	copy := detail.Agent
	m.focusedAgent = &copy
	if detail.Agent.ID != "" {
		m.upsertV2Agent(detail.Agent)
	}
	for _, p := range detail.Previews {
		p = normalizeV2Preview(p)
		if strings.TrimSpace(p.AgentID) == "" {
			p.AgentID = m.focusedAgentID
		}
		if p.IsActive(m.now()) {
			m.putV2Preview(p)
		}
	}
	m.refreshViewportContent()
	var cmds []tea.Cmd
	if m.inlineImagesEnabled {
		if cmd := m.cmdFetchInlineImagesForArtifacts(m.focusedPreviewArtifacts()); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return m, batchNonNil(cmds...)
}

func (m Model) handleV2Steer(msg v2SteerMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.setErrNotice("Steer failed: ", msg.err)
		m.syncProgramStatus()
		return m, nil
	}
	name := m.agentDisplayNameForID(msg.id)
	if name == "Agent" && m.focusedAgentName != "" {
		name = m.focusedAgentName
	}
	m.notice = "Steered " + name
	m.syncProgramStatus()
	return m, m.ensureAnimTick()
}

func (m Model) handleV2Answer(msg v2AnswerMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.setErrNotice("Answer failed: ", msg.err)
		m.syncProgramStatus()
		return m, nil
	}
	m.removeV2Blocked(msg.id)
	m.notice = "Answered"
	m.resizeLayout()
	m.refreshViewportContent()
	m.syncProgramStatus()
	return m, nil
}

func (m Model) handlePlayResult(msg playResultMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		prefix := map[string]string{
			playKindSketch: "Sketch failed: ", playKindPromote: "Promote failed: ", playKindArena: "Arena failed: ",
			playKindPick: "Pick failed: ", playKindRemix: "Remix failed: ", playKindOverride: "Override failed: ",
		}[msg.kind]
		m.setErrNotice(defaultIfEmpty(prefix, "Play failed: "), msg.err)
		m.syncProgramStatus()
		return m, nil
	}
	switch msg.kind {
	case playKindSketch:
		if msg.sketch == nil {
			return m, nil
		}
		m.surfaceSketch(msg.sketch)
		m.notice = "Sketch " + firstNonEmptyString(msg.sketch.Name, msg.sketch.ID)
		m.resizeLayout()
		m.refreshViewportContent()
		m.syncProgramStatus()
		return m, m.ensureAnimTick()
	case playKindPromote:
		if msg.sketch == nil {
			return m, nil
		}
		m.surfaceSketch(msg.sketch)
		spaceID := ""
		if msg.sketch != nil {
			spaceID = strings.TrimSpace(msg.sketch.PromotedSpaceID)
		}
		if spaceID == "" {
			m.refreshViewportContent()
			m.syncProgramStatus()
			return m, nil
		}
		if !slices.ContainsFunc(m.spaces, func(p brain.Project) bool { return p.ID == spaceID }) {
			proj := brain.Project{ID: spaceID, Name: spaceID, Stage: brain.StageBuilding, DefaultBranch: "main"}
			if msg.sketch.PromotedSpace != nil {
				proj = *msg.sketch.PromotedSpace
			}
			m.spaces = append(m.spaces, proj)
		}
		m.notice = "Promoted Sketch to " + spaceID
		return m.mountProject(spaceID)
	case playKindArena, playKindPick, playKindRemix:
		m.playArena = msg.arena
		if msg.kind == playKindArena {
			m.notice = "Arena started"
		} else if msg.kind == playKindRemix {
			m.notice = "Arena remix ready"
		} else {
			winner := "variant"
			if msg.arena != nil && msg.arena.WinnerAgentID != "" {
				winner = arenaVariantName(msg.arena, msg.arena.WinnerAgentID)
			}
			m.notice = "Picked " + winner
		}
		m.resizeLayout()
		m.refreshViewportContent()
		m.syncProgramStatus()
		return m, m.ensureAnimTick()
	case playKindOverride:
		m.removeV2Blocked(msg.blockedID)
		m.notice = "Approved once"
		m.resizeLayout()
		m.refreshViewportContent()
		m.syncProgramStatus()
		return m, nil
	}
	return m, nil
}

func arenaVariantName(arena *Arena, ref string) string {
	ref = strings.TrimSpace(ref)
	if arena == nil || ref == "" {
		return ref
	}
	for _, v := range append(append([]ArenaVariant(nil), arena.Variants...), arena.Remixes...) {
		if strings.EqualFold(v.AgentID, ref) || strings.EqualFold(v.Name, ref) || strings.EqualFold(v.Label, ref) {
			if n := firstNonEmptyString(v.Name, v.AgentID); n != "" {
				return n
			}
		}
	}
	return ref
}

func arenaVariantRef(arena *Arena, ref string) string {
	ref = strings.TrimSpace(ref)
	if arena == nil || ref == "" {
		return ref
	}
	for _, v := range append(append([]ArenaVariant(nil), arena.Variants...), arena.Remixes...) {
		if strings.EqualFold(v.AgentID, ref) || strings.EqualFold(v.Name, ref) || strings.EqualFold(v.Label, ref) {
			if v.AgentID != "" {
				return v.AgentID
			}
			return firstNonEmptyString(v.Name, ref)
		}
	}
	return ref
}

func (m Model) handleFlowResult(msg flowResultMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		if msg.kind == flowKindReveal && strings.Contains(strings.ToLower(msg.err.Error()), "not found") {
			m.appendSystem("No Morning Reveal yet.")
			m.syncProgramStatus()
			return m, nil
		}
		prefix := map[string]string{
			flowKindCook: "Cook failed: ", flowKindLive: "Make live failed: ", flowKindRule: "Rule failed: ",
			flowKindRules: "Rules failed: ", flowKindWatch: "Watcher failed: ", flowKindReveal: "Reveal failed: ",
		}[msg.kind]
		m.setErrNotice(defaultIfEmpty(prefix, "Flow failed: "), msg.err)
		m.syncProgramStatus()
		return m, nil
	}
	switch msg.kind {
	case flowKindCook, flowKindReveal:
		if msg.reveal != nil {
			m.showReveal(msg.reveal)
			m.notice = pick(msg.kind == flowKindCook, "Morning Reveal ready", "Latest Morning Reveal")
		}
	case flowKindLive:
		if msg.live != nil && strings.TrimSpace(msg.live.URL) != "" {
			m.notice = "Live at " + msg.live.URL
			if msg.live.Warning != "" {
				m.notice += ". " + msg.live.Warning
			}
			m.appendSystem(m.notice)
		}
	case flowKindRule, flowKindWatch:
		if msg.note != "" {
			m.notice = msg.note
			m.appendSystem(msg.note)
		}
	case flowKindRules:
		if msg.note != "" {
			m.notice = msg.note
		}
		if len(msg.rules) == 0 {
			m.appendSystem("No rules yet.")
		} else {
			lines := []string{"Rules"}
			for i, rule := range msg.rules {
				state := pick(rule.Enabled, "enabled", "disabled")
				lines = append(lines, fmt.Sprintf("%d. [%s] %s (%s)", i+1, state, rule.Title, rule.Kind))
			}
			m.appendSystem(strings.Join(lines, "\n"))
		}
	}
	m.resizeLayout()
	m.refreshViewportContent()
	m.syncProgramStatus()
	return m, nil
}
