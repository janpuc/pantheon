package brain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// WhereWeAreCard is the deterministic resume snapshot for a Space.
type WhereWeAreCard struct {
	SpaceID string       `json:"space_id"`
	Stage   ProjectStage `json:"stage"`
	// StageLabel is the word to show: Built for a working result, Live only while its app answers.
	StageLabel    string    `json:"stage_label,omitempty"`
	LastLanded    string    `json:"last_landed,omitempty"`
	ActiveAgents  []string  `json:"active_agents"`
	OpenBlocked   int       `json:"open_blocked"`
	OpenQuestions int       `json:"open_questions"`
	LatestPreview string    `json:"latest_preview,omitempty"`
	Summary       string    `json:"summary"`
	UpdatedAt     time.Time `json:"updated_at"`
	// Recent is the latest work in the Space, newest first, for the card shown on /in.
	Recent []RecentForgeChange `json:"recent,omitempty"`
	// LastSaid is the last thing the user said in this Space and when.
	LastSaid   string     `json:"last_said,omitempty"`
	LastSaidAt *time.Time `json:"last_said_at,omitempty"`
}

func spaceEventsAll(ctx context.Context, s *Store, spaceID string) ([]OrderedEvent, error) {
	const pageSize = 500
	var out []OrderedEvent
	var after int64
	for {
		page, err := s.ListEventsAfterSeq(ctx, after, spaceID, "", pageSize)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < pageSize {
			return out, nil
		}
		after = page[len(page)-1].Seq
	}
}

func eventField(data json.RawMessage, keys ...string) string {
	var decoded map[string]any
	if json.Unmarshal(data, &decoded) != nil {
		return ""
	}
	for _, key := range keys {
		switch v := decoded[key].(type) {
		case string:
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		case map[string]any:
			for _, nested := range keys {
				if s, ok := v[nested].(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
	}
	return ""
}

func activeAgentStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued", "running", "waiting", "waiting_human":
		return true
	}
	return false
}

func normalizePreviewURL(p Preview) string {
	if strings.TrimSpace(p.URL) != "" {
		return strings.TrimSpace(p.URL)
	}
	id := firstNonEmptyText(p.AgentID, p.ID)
	if id == "" {
		return ""
	}
	return "/preview/" + id + "/"
}

func firstNonEmptyText(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// SynthesizeWhereWeAre deterministically builds the Where-We-Are resume card for one Space
// from the commit-ordered event log plus current Space, Agent, Blocked, and Preview state.
func (e *Engine) SynthesizeWhereWeAre(ctx context.Context, spaceID string) (*WhereWeAreCard, error) {
	if e == nil || e.Store == nil {
		return nil, fmt.Errorf("brain store is not configured")
	}
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return nil, sql.ErrNoRows
	}
	project, err := e.Store.GetProject(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	events, err := spaceEventsAll(ctx, e.Store, spaceID)
	if err != nil {
		return nil, err
	}
	agents, err := e.Store.ListAgents(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	blocked, err := e.Store.ListOpenBlockedItems(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	previews, err := e.Store.ListPreviews(ctx, spaceID)
	if err != nil {
		return nil, err
	}

	e.Store.ApplyLiveLabel(ctx, project)
	card := &WhereWeAreCard{SpaceID: spaceID, Stage: project.Stage, StageLabel: project.StageLabel, ActiveAgents: []string{}}
	for _, b := range blocked {
		if b.IsQuestion() {
			card.OpenQuestions++
		} else {
			card.OpenBlocked++
		}
	}
	updated := project.UpdatedAt
	var lastEventStage ProjectStage
	for _, ev := range events {
		if ev.CreatedAt.After(updated) {
			updated = ev.CreatedAt
		}
		switch ev.Kind {
		case EventSpaceStage:
			if stage := normalizeProjectStage(ProjectStage(eventField(ev.Data, "stage"))); stage != "" {
				lastEventStage = stage
			}
		case EventResultLanded, EventResultPublished, EventResultDeployed:
			if text := eventField(ev.Data, "summary", "landed_commit", "published_commit", "commit", "revision", "change_id"); text != "" {
				card.LastLanded = text
			}
		}
	}
	if card.Stage == "" {
		card.Stage = lastEventStage
	}
	if card.Stage == "" {
		card.Stage = StageIdea
	}
	for _, ag := range agents {
		if activeAgentStatus(ag.Status) {
			card.ActiveAgents = append(card.ActiveAgents, firstNonEmptyText(ag.Name, ag.ID))
		}
		if ag.StartedAt.After(updated) {
			updated = ag.StartedAt
		}
		if ag.FinishedAt != nil && ag.FinishedAt.After(updated) {
			updated = *ag.FinishedAt
		}
	}
	now := time.Now().UTC()
	var latestPreviewPreview *Preview
	for i := range previews {
		p := previews[i]
		if !p.IsActive(now) {
			continue
		}
		if p.UpdatedAt.After(updated) {
			updated = p.UpdatedAt
		}
		if latestPreviewPreview == nil || p.UpdatedAt.After(latestPreviewPreview.UpdatedAt) {
			copy := p
			latestPreviewPreview = &copy
		}
	}
	if latestPreviewPreview != nil {
		card.LatestPreview = normalizePreviewURL(*latestPreviewPreview)
	}
	for _, item := range blocked {
		if item.OpenedAt.After(updated) {
			updated = item.OpenedAt
		}
	}
	if updated.IsZero() && len(events) > 0 {
		updated = events[len(events)-1].CreatedAt
	}
	card.UpdatedAt = updated
	if recent, err := e.Store.RecentForgeChanges(ctx, spaceID, 3); err == nil {
		card.Recent = recent
	}
	if said, err := e.Store.ListEvents(ctx, spaceID, 12); err == nil {
		for i := len(said) - 1; i >= 0; i-- {
			if said[i].Kind != EventUserMsg {
				continue
			}
			if text := eventField(said[i].Payload, "text"); text != "" {
				at := said[i].CreatedAt
				card.LastSaid, card.LastSaidAt = text, &at
				break
			}
		}
	}
	card.Summary = whereWeAreSummary(project.Name, spaceID, card)
	return card, nil
}

func whereWeAreSummary(name, spaceID string, card *WhereWeAreCard) string {
	label := firstNonEmptyText(name, spaceID)
	var parts []string
	parts = append(parts, fmt.Sprintf("%s is %s.", label, card.Stage))
	if card.LastLanded != "" {
		parts = append(parts, "Last landed: "+card.LastLanded+".")
	}
	if len(card.ActiveAgents) > 0 {
		parts = append(parts, fmt.Sprintf("%d active agents (%s).", len(card.ActiveAgents), strings.Join(card.ActiveAgents, ", ")))
	} else {
		parts = append(parts, "No active agents.")
	}
	if card.OpenBlocked > 0 {
		parts = append(parts, fmt.Sprintf("%d open Blocked items.", card.OpenBlocked))
	}
	if card.OpenQuestions > 0 {
		parts = append(parts, fmt.Sprintf("%d questions open.", card.OpenQuestions))
	}
	if card.LatestPreview != "" {
		parts = append(parts, "Latest preview: "+card.LatestPreview+".")
	}
	return strings.Join(parts, " ")
}

// ApplyLiveLabel says Live for a Space whose live watcher is on. A landed result alone is Built.
func (s *Store) ApplyLiveLabel(ctx context.Context, p *Project) {
	if p == nil || p.Stage != StageLive {
		return
	}
	if watchers, err := s.ListWatchers(ctx, p.ID); err == nil && slices.ContainsFunc(watchers, func(w Watcher) bool { return w.Kind == "live" && w.Enabled }) {
		p.StageLabel = "Live"
	}
}
