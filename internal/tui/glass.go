package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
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

func (m Model) agentByRef(ref string) *V2Agent {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil
	}
	// Match exact run ID first so two agents sharing a readable name across Spaces never collide.
	for i := range m.agents {
		if strings.EqualFold(m.agents[i].ID, ref) {
			return &m.agents[i]
		}
	}
	if m.focusedAgent != nil && strings.EqualFold(m.focusedAgent.ID, ref) {
		return m.focusedAgent
	}
	for i := range m.agents {
		if strings.EqualFold(m.agents[i].Name, ref) && (m.project == "" || m.agents[i].SpaceID == m.project) {
			return &m.agents[i]
		}
	}
	for i := range m.agents {
		if strings.EqualFold(m.agents[i].Name, ref) {
			return &m.agents[i]
		}
	}
	if m.focusedAgent != nil && strings.EqualFold(m.focusedAgent.Name, ref) {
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
	matchIdx := -1
	if ag.ID != "" {
		for i := range m.agents {
			if m.agents[i].ID == ag.ID {
				matchIdx = i
				break
			}
		}
	}
	// Only match by readable name when at least one side has no ID yet, so two distinct runs
	// sharing a readable name (for example "mvp-build-dogfood") never merge previews or state.
	if matchIdx < 0 && ag.Name != "" {
		for i := range m.agents {
			if (ag.ID == "" || m.agents[i].ID == "") && strings.EqualFold(m.agents[i].Name, ag.Name) &&
				(ag.SpaceID == "" || m.agents[i].SpaceID == "" || m.agents[i].SpaceID == ag.SpaceID) {
				matchIdx = i
				break
			}
		}
	}
	if matchIdx >= 0 {
		m.agents[matchIdx] = mergeV2Agent(m.agents[matchIdx], ag)
		if m.focusedAgentID != "" && strings.EqualFold(m.focusedAgentID, m.agents[matchIdx].ID) {
			copy := m.agents[matchIdx]
			m.focusedAgent = &copy
			m.focusedAgentName = agentDisplayName(copy)
		}
		return
	}
	if ag.StartedAt.IsZero() {
		ag.StartedAt = m.now()
	}
	if ag.Name == "" {
		ag.Name = agentDisplayName(ag)
	}
	m.agents = append(m.agents, ag)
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

// blockedItems lists what truly waits for the user. A Question never does, it has its own line.
func (m Model) blockedItems() []brain.BlockedItem {
	var out []brain.BlockedItem
	for _, b := range m.blocked {
		if !b.IsQuestion() {
			out = append(out, b)
		}
	}
	return out
}

func (m Model) focusedBlockedItem() *brain.BlockedItem {
	blocked := m.blockedItems()
	if len(blocked) == 0 {
		return nil
	}
	if m.focusedAgentID != "" {
		for i := range blocked {
			if strings.EqualFold(blocked[i].AgentID, m.focusedAgentID) {
				return &blocked[i]
			}
		}
	}
	return &blocked[0]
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
	for _, sp := range snap.Spaces {
		m.upsertSpace(sp.Space)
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
		var p Space
		_ = json.Unmarshal(ev.Data, &p)
		p.ID = firstNonEmptyString(p.ID, decodeStringField(fields, "space_id"), ev.SpaceID)
		if ev.Kind == brain.EventSpaceStage {
			p.LiveURL = decodeStringField(fields, "url")
		}
		if p.ID != "" {
			m.upsertSpace(p)
			if m.spaceDetail != nil && m.spaceDetail.Project.ID == p.ID {
				m.spaceDetail = nil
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
	irreversible := strings.EqualFold(strings.TrimSpace(item.Kind), "irreversible")
	line1 := " " + m.theme.AmberPill.Render("◆ Blocked") + "  " + m.theme.AsstLabel.Render(clipText(singleLine(title, 120), max(12, width-30)))
	if extra := len(m.blockedItems()) - 1; extra > 0 {
		line1 += m.theme.MetaText.Render(fmt.Sprintf("  +%d more", extra))
	}
	lines := []string{clampPaneLine(line1, width)}
	if irreversible {
		if details := strings.TrimSpace(strings.Join(appendNonEmpty(nil, strings.TrimSpace(item.Rule), strings.TrimSpace(item.Command)), "  ")); details != "" {
			lines = append(lines, clampPaneLine("   "+m.theme.MetaText.Render(clipText(singleLine(details, 200), max(10, width-4))), width))
		}
	}
	line2 := "   " + m.theme.MetaText.Render(clipText(singleLine(resume, 200), max(10, width-4)))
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
	if m.focusedAgentID != "" {
		return nil
	}
	if m.project != "" {
		return m.spaceBannerLines(width)
	}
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
		avail := max(10, width-ansi.StringWidth(ansi.Strip(header))-3)
		header += "  " + m.theme.AsstLabel.Render(clipText(singleLine(goal, 90), avail))
	}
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

func (m Model) currentSpace() Space {
	if m.spaceDetail != nil && m.spaceDetail.Project.ID == m.project {
		return m.spaceDetail.Project
	}
	for _, p := range m.spaces {
		if p.ID == m.project {
			return p
		}
	}
	return Space{}
}

func (m Model) spaceBannerLines(width int) []string {
	var lines []string
	if url := m.liveURL(m.project); url != "" {
		lines = append(lines, " "+m.theme.MetaText.Render("● ")+FormatOSC8Link(url, m.theme.TextStyle.Render(clipText(url, width-4))))
	} else if stage := strings.TrimSpace(string(m.currentSpace().Stage)); stage != "" {
		lines = append(lines, " "+m.theme.MetaText.Render(clipText("· "+stage, width-2)))
	}
	if banner := m.blockedBannerLines(width); len(banner) > 0 {
		lines = append(append(lines, ""), banner...)
	}
	return lines
}

func (m Model) liveURL(spaceID string) string {
	for i := len(m.items) - 1; i >= 0; i-- {
		if c := m.items[i].RunCard; c != nil && c.State == "live" && c.SpaceID == spaceID && c.PreviewURL != "" {
			return c.PreviewURL
		}
	}
	if m.spaceDetail != nil && m.spaceDetail.Project.ID == spaceID && m.spaceDetail.Project.LiveURL != "" {
		return m.spaceDetail.Project.LiveURL
	}
	for _, p := range m.spaces {
		if p.ID == spaceID {
			return p.LiveURL
		}
	}
	return ""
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
		return theme.BadgeNote.Render("● " + s)
	case "failed", "error":
		return theme.BadgeErr.Render("● " + s)
	}
	return theme.BadgeInfo.Render("● " + s)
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
	lines = append(lines, clampPaneLine("   "+m.theme.MetaText.Render("Say which variant to pick or how to remix it"), width))
	return strings.Join(lines, "\n")
}

func (m Model) renderStreamExtras(width int) string {
	var sections []string
	if arena := m.renderArenaCard(width); arena != "" {
		sections = append(sections, arena)
	}
	return strings.Join(sections, "\n\n")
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
			} else if !strings.EqualFold(p.AgentID, m.focusedAgentID) {
				continue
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
	if m.focusedAgentID == "" {
		m.chatRestoreY, m.chatAutoScroll = m.viewport.YOffset, m.autoScroll
		m.cardSelected, m.cardIdx = false, -1
		m.q.focus, m.q.textMode = "", false
	}
	if m.focusedAgentID != "" && !strings.EqualFold(m.focusedAgentID, id) && !m.agentRestoring {
		m.agentStack = append(m.agentStack, agentFrame{id: m.focusedAgentID, yoff: m.viewport.YOffset})
	}
	m.agentRestoring = false
	m.agentSeen, m.agentHelperIdx, m.agentFresh = 0, 0, true
	m.focusedAgentID = id
	m.focusedAgentName = agentDisplayName(ag)
	copy := ag
	m.focusedAgent = &copy
	m.focusedAgentDetail = nil
	m.focusedEvents = nil
	if existing := m.agentByRef(id); existing == nil {
		m.agents = append(m.agents, ag)
	}
	m.composer.Blur()
	m.autoScroll = true
	m.resizeLayout()
	m.refreshViewportContent()
	return m, m.cmdFetchAgentDetail(id, ag.SpaceID)
}

func (m *Model) clearAgentFocus() {
	m.agentStack = nil
	m.focusedAgentID, m.focusedAgentName = "", ""
	m.focusedAgent, m.focusedAgentDetail = nil, nil
	m.focusedEvents = nil
	m.autoScroll = true
}

// stepOutAgent goes back one level: out of a nested helper to the agent that started it at
// the same spot, else out of the agent view to the Stream.
func (m Model) stepOutAgent() (tea.Model, tea.Cmd) {
	if m.focusedAgentID == "" {
		return m, nil
	}
	if n := len(m.agentStack); n > 0 {
		f := m.agentStack[n-1]
		m.agentStack = m.agentStack[:n-1]
		ag := V2Agent{Agent: brain.Agent{ID: f.id}}
		if found := m.agentByRef(f.id); found != nil {
			ag = *found
		}
		m.agentRestoring, m.agentRestoreY = true, f.yoff
		return m.diveAgent(ag)
	}
	m.clearAgentFocus()
	m.autoScroll = m.chatAutoScroll
	m.composer.Focus()
	m.resizeLayout()
	m.refreshViewportContent()
	if !m.autoScroll {
		m.viewport.SetYOffset(m.chatRestoreY)
	}
	return m, nil
}

func (m Model) handleV2Snapshot(msg v2SnapshotMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil || msg.snap == nil {
		return m, nil
	}
	m.applyV2Snapshot(msg.snap)
	cmds := []tea.Cmd{m.cmdFetchVisibleImages()}
	if !m.v2EventsStarted && m.v2Available() {
		m.v2EventsStarted = true
		cmds = append(cmds, m.cmdStartV2Events(msg.snap.WatermarkSeq))
	}
	if len(m.liveAgents()) > 0 || len(m.blockedItems()) > 0 || len(m.allActivePreviews()) > 0 {
		cmds = append(cmds, m.ensureAnimTick())
	}
	return m, batchNonNil(cmds...)
}

func (m Model) handleV2EventMsg(msg v2EventMsg) (tea.Model, tea.Cmd) {
	m.applyV2Event(msg.ev)
	cmds := []tea.Cmd{m.cmdFetchVisibleImages()}
	if m.focusedAgentID != "" && strings.EqualFold(msg.ev.AgentID, m.focusedAgentID) && m.now().Sub(m.agentFetchedAt) > time.Second {
		m.agentFetchedAt = m.now()
		cmds = append(cmds, m.cmdFetchAgentDetail(m.focusedAgentID, ""))
	}
	if m.v2EventsCh != nil {
		cmds = append(cmds, waitV2Event(m.v2EventsCh))
	}
	if len(m.liveAgents()) > 0 || len(m.blockedItems()) > 0 {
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
	return m, m.cmdFetchVisibleImages()
}

func (m Model) handleV2AgentDetail(msg v2AgentDetailMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil || msg.detail == nil || m.focusedAgentID == "" {
		return m, nil
	}
	ref := msg.ref
	matches := false
	if msg.detail.Agent.ID != "" && m.focusedAgentID != "" {
		matches = strings.EqualFold(msg.detail.Agent.ID, m.focusedAgentID) || strings.EqualFold(ref, m.focusedAgentID)
	} else {
		matches = ref == "" || strings.EqualFold(ref, m.focusedAgentID) || strings.EqualFold(ref, m.focusedAgentName) ||
			strings.EqualFold(msg.detail.Agent.Name, m.focusedAgentName)
	}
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
		} else if !strings.EqualFold(p.AgentID, m.focusedAgentID) {
			continue
		}
		if p.IsActive(m.now()) {
			m.putV2Preview(p)
		}
	}
	m.refreshViewportContent()
	return m, m.cmdFetchVisibleImages()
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
		if msg.sketch.PromotedSpace != nil {
			m.upsertSpace(Space{Project: *msg.sketch.PromotedSpace})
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
