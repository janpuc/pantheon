package protocol

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
	"github.com/janpuc/pantheon/internal/workflow"
)

const v2EventPageSize = 500

// agentV2 enriches an Agent with readable naming, Preview metadata, and latest step progress.
type agentV2 struct {
	brain.Agent
	PreviewURL           string `json:"preview_url,omitempty"`
	ScreenshotArtifactID string `json:"screenshot_artifact_id,omitempty"`
	LatestStepSummary    string `json:"latest_step_summary,omitempty"`
}

// spaceV2 enriches a Space with its deterministic Where-We-Are resume card.
type spaceV2 struct {
	brain.Project
	WhereWeAre *brain.WhereWeAreCard `json:"where_we_are,omitempty"`
}

// v2Snapshot is the complete state projection clients load before replaying events after watermark_seq.
type v2Snapshot struct {
	WatermarkSeq int64                      `json:"watermark_seq"`
	Spaces       []spaceV2                  `json:"spaces"`
	Agents       []agentV2                  `json:"agents"`
	Blocked      []brain.BlockedItem        `json:"blocked"`
	Previews     []brain.Preview            `json:"previews"`
	Usage        map[string]usage.PlanQuota `json:"usage"`
}

func normalizedPreview(p brain.Preview) brain.Preview {
	if strings.TrimSpace(p.URL) == "" {
		if id := firstNonEmptyStr(strings.TrimSpace(p.AgentID), strings.TrimSpace(p.ID)); id != "" {
			p.URL = "/preview/" + id + "/"
		}
	}
	return p
}

func activePreviewMap(previews []brain.Preview, now time.Time) map[string]brain.Preview {
	out := make(map[string]brain.Preview)
	for _, p := range previews {
		p = normalizedPreview(p)
		if !p.IsActive(now) {
			continue
		}
		if current, ok := out[p.AgentID]; ok && current.UpdatedAt.After(p.UpdatedAt) {
			continue
		}
		out[p.AgentID] = p
	}
	return out
}

func latestStepSummary(steps []brain.RunStep) string {
	for i := len(steps) - 1; i >= 0; i-- {
		step := steps[i]
		if summary := firstNonEmptyStr(strings.TrimSpace(step.Summary), strings.TrimSpace(step.Detail), strings.TrimSpace(step.StepName)); summary != "" {
			return summary
		}
	}
	return ""
}

func agentV2WithSteps(ag brain.Agent, preview *brain.Preview, steps []brain.RunStep) agentV2 {
	if strings.TrimSpace(ag.Name) == "" {
		ag.Name = workflow.DeriveAgentName(ag.Intent, nil)
	}
	out := agentV2{Agent: ag, LatestStepSummary: latestStepSummary(steps)}
	if preview != nil {
		out.PreviewURL = normalizedPreview(*preview).URL
		out.ScreenshotArtifactID = preview.ArtifactID
	}
	return out
}

func (s *Server) enrichAgentV2(ctx context.Context, ag brain.Agent, active map[string]brain.Preview) agentV2 {
	var preview *brain.Preview
	if p, ok := active[ag.ID]; ok {
		copy := p
		preview = &copy
	}
	steps, _ := s.Brain.Store.ListRunSteps(ctx, ag.ID)
	return agentV2WithSteps(ag, preview, steps)
}

func (s *Server) resolveAgentV2(ctx context.Context, ref, spaceID string) (*brain.Agent, error) {
	ref, spaceID = strings.TrimSpace(ref), strings.TrimSpace(spaceID)
	if ref == "" {
		return nil, sql.ErrNoRows
	}
	if ag, err := s.Brain.Store.GetAgent(ctx, ref); err == nil {
		if spaceID == "" || ag.SpaceID == spaceID {
			return ag, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	agents, err := s.Brain.Store.ListAgents(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	var matches []brain.Agent
	for _, ag := range agents {
		if strings.EqualFold(strings.TrimSpace(ag.Name), ref) {
			matches = append(matches, ag)
		}
	}
	if len(matches) == 0 {
		return nil, sql.ErrNoRows
	}
	return &matches[len(matches)-1], nil
}

// handleV2Snapshot returns state with a watermark read before the state queries.
// A state write that commits after the watermark is replayed by the event stream, so no event is skipped.
func (s *Server) handleV2Snapshot() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		state, err := s.Brain.Store.ReadV2State(r.Context())
		if err != nil {
			return nil, err
		}
		quota := s.quotaSnapshot()
		if quota == nil {
			quota = map[string]usage.PlanQuota{}
		}
		previews := make([]brain.Preview, len(state.Previews))
		for i, p := range state.Previews {
			previews[i] = normalizedPreview(p)
		}
		active := activePreviewMap(previews, time.Now().UTC())
		agents := make([]agentV2, len(state.Agents))
		for i, ag := range state.Agents {
			agents[i] = s.enrichAgentV2(r.Context(), ag, active)
		}
		spaces := make([]spaceV2, len(state.Spaces))
		for i, sp := range state.Spaces {
			spaces[i] = spaceV2{Project: sp}
			if card, cerr := s.Brain.SynthesizeWhereWeAre(r.Context(), sp.ID); cerr == nil {
				spaces[i].WhereWeAre = card
			}
		}
		return v2Snapshot{
			WatermarkSeq: state.WatermarkSeq,
			Spaces:       spaces,
			Agents:       agents,
			Blocked:      state.Blocked,
			Previews:     previews,
			Usage:        quota,
		}, nil
	})
}

func (s *Server) handleListAgentsV2() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		status := strings.TrimSpace(r.URL.Query().Get("status"))
		limit := parseLimitQuery(r, 100)
		agents, err := s.Brain.Store.ListAgentsFiltered(r.Context(), spaceID, status, limit)
		if err != nil {
			return nil, err
		}
		previews, err := s.Brain.Store.ListPreviews(r.Context(), spaceID)
		if err != nil {
			return nil, err
		}
		active := activePreviewMap(previews, time.Now().UTC())
		out := make([]agentV2, len(agents))
		for i, ag := range agents {
			out[i] = s.enrichAgentV2(r.Context(), ag, active)
		}
		return map[string]any{"agents": nonNil(out), "count": len(out)}, nil
	})
}

func (s *Server) handleGetAgentV2() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		ref := strings.TrimSpace(r.PathValue("id"))
		ag, err := s.resolveAgentV2(r.Context(), ref, r.URL.Query().Get("space_id"))
		if err != nil {
			return nil, wrapNotFound(err, "agent", ref, http.StatusInternalServerError)
		}
		previews, err := s.Brain.Store.ListPreviewsForAgent(r.Context(), ag.ID)
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		normalized := make([]brain.Preview, len(previews))
		active := make(map[string]brain.Preview)
		for i, p := range previews {
			p = normalizedPreview(p)
			normalized[i] = p
			if p.IsActive(now) {
				if current, ok := active[ag.ID]; !ok || p.UpdatedAt.After(current.UpdatedAt) {
					active[ag.ID] = p
				}
			}
		}
		events, err := s.Brain.Store.ListEventsAfterSeq(r.Context(), 0, "", ag.ID, 1000)
		if err != nil {
			return nil, err
		}
		steps, err := s.Brain.Store.ListRunSteps(r.Context(), ag.ID)
		if err != nil {
			return nil, err
		}
		var enrichedPreview *brain.Preview
		if p, ok := active[ag.ID]; ok {
			copy := p
			enrichedPreview = &copy
		}
		var result any
		if run, rerr := s.Brain.Store.GetRun(r.Context(), ag.ID); rerr == nil {
			result = run
		} else if !errors.Is(rerr, sql.ErrNoRows) {
			return nil, rerr
		}
		return map[string]any{
			"agent":    agentV2WithSteps(*ag, enrichedPreview, steps),
			"events":   nonNil(events),
			"steps":    nonNil(steps),
			"previews": nonNil(normalized),
			"result":   result,
		}, nil
	})
}

func (s *Server) handleSteerAgentV2() http.HandlerFunc {
	return jsonEP(http.StatusAccepted, func(r *http.Request, req struct {
		Message   string `json:"message"`
		Immediate bool   `json:"immediate"`
	}) (any, error) {
		ref := strings.TrimSpace(r.PathValue("id"))
		if strings.TrimSpace(req.Message) == "" {
			return nil, errStatus(http.StatusBadRequest, "message is required")
		}
		ag, err := s.resolveAgentV2(r.Context(), ref, r.URL.Query().Get("space_id"))
		if err != nil {
			return nil, wrapNotFound(err, "agent", ref, http.StatusInternalServerError)
		}
		var st *brain.RunSteer
		if s.Workflows != nil {
			st, err = s.Workflows.SteerRunImmediate(r.Context(), ag.ID, req.Message, req.Immediate)
		} else {
			run, runErr := s.Brain.Store.GetRun(r.Context(), ag.ID)
			switch {
			case runErr != nil:
				err = runErr
			case run.Status != "queued" && run.Status != "running":
				err = brain.ErrStateChanged
			default:
				st, err = s.Brain.Store.AddRunSteer(r.Context(), ag.ID, req.Message)
			}
		}
		if errors.Is(err, brain.ErrStateChanged) {
			return nil, errStatus(http.StatusConflict, "agent is not running")
		}
		if err != nil {
			return nil, wrapNotFound(err, "run", ag.ID, http.StatusInternalServerError)
		}
		data, _ := json.Marshal(map[string]any{
			"agent_id": ag.ID, "steer_id": st.ID, "message": st.Message, "immediate": req.Immediate, "steer": st,
		})
		if _, err := s.Brain.Store.AppendOrderedEvent(r.Context(), brain.OrderedEventInput{
			SpaceID: ag.SpaceID, AgentID: ag.ID, RunID: ag.ID, Kind: brain.EventAgentSteered, Data: data,
		}); err != nil {
			return nil, err
		}
		return map[string]any{"agent_id": ag.ID, "steer": st, "immediate": req.Immediate}, nil
	})
}

func (s *Server) handleStopAgentV2() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		ref := strings.TrimSpace(r.PathValue("id"))
		ag, err := s.resolveAgentV2(r.Context(), ref, r.URL.Query().Get("space_id"))
		if err != nil {
			return nil, wrapNotFound(err, "agent", ref, http.StatusInternalServerError)
		}
		reason := decodeOptionalJSON[struct {
			Reason string `json:"reason"`
		}](r).Reason
		cancel := s.Brain.Store.CancelRun
		if s.Workflows != nil {
			cancel = s.Workflows.CancelRun
		}
		run, err := cancel(r.Context(), ag.ID, reason)
		s.markStatusDirty()
		if err != nil {
			return nil, wrapNotFound(err, "run", ag.ID, http.StatusBadGateway)
		}
		if run != nil && run.Status == "cancelled" && s.Broker != nil {
			s.Broker.Publish("RUN_FINISHED", map[string]any{"run_id": run.ID, "project_id": run.ProjectID, "status": run.Status})
		}
		return map[string]any{"agent_id": ag.ID, "run": run, "cancelled": run != nil && run.Status == "cancelled"}, nil
	})
}

func (s *Server) handleAnswerBlockedV2() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			writeDomainError(w, http.StatusBadRequest, fmt.Errorf("blocked item id is required"))
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if err != nil {
			writeDomainError(w, http.StatusBadRequest, err)
			return
		}
		raw = bytes.TrimSpace(raw)
		var answer json.RawMessage
		if len(raw) > 0 {
			if !json.Valid(raw) {
				writeDomainError(w, http.StatusBadRequest, fmt.Errorf("answer must be valid JSON"))
				return
			}
			var wrapper map[string]json.RawMessage
			if json.Unmarshal(raw, &wrapper) == nil {
				if value, ok := wrapper["answer"]; ok {
					answer = value
				} else {
					answer = raw
				}
			} else {
				answer = raw
			}
		}
		var item *brain.BlockedItem
		if s.Workflows != nil {
			item, err = s.Workflows.AnswerBlocked(r.Context(), id, answer)
		} else {
			item, err = s.Brain.Store.AnswerBlockedItem(r.Context(), id, answer)
		}
		switch {
		case errors.Is(err, brain.ErrBlockedAlreadyClosed):
			writeDomainError(w, http.StatusConflict, fmt.Errorf("blocked item %s is already closed", id))
			return
		case errors.Is(err, sql.ErrNoRows):
			writeDomainError(w, http.StatusNotFound, fmt.Errorf("blocked item %q not found", id))
			return
		case err != nil:
			writeDomainError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, item)
	}
}

// handleEventsV2 replays persisted ordered events after the requested cursor and then streams live wakeups.
func (s *Server) handleEventsV2() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		afterSeq, err := resolveEventsAfterCursor(r)
		if err != nil {
			writeDomainError(w, http.StatusBadRequest, err)
			return
		}
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		agentID := strings.TrimSpace(r.URL.Query().Get("agent_id"))

		// Subscribe before the first read so any event committed during replay produces a wakeup.
		hub := s.Realtime()
		ch := hub.Subscribe()
		defer hub.Unsubscribe(ch)

		_, sendRaw, ok := startSSE(w)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		if s.Metrics != nil && s.Metrics.Telemetry != nil {
			s.Metrics.Telemetry.RealtimeSubscribers.Inc()
			defer s.Metrics.Telemetry.RealtimeSubscribers.Dec()
		}
		sendRaw(": connected\n\n")

		lastSent := afterSeq
		drain := func() error {
			for {
				events, err := s.Brain.Store.ListEventsAfterSeq(r.Context(), lastSent, spaceID, agentID, v2EventPageSize)
				if err != nil {
					return err
				}
				for _, ev := range events {
					if ev.Seq <= lastSent {
						continue
					}
					data := ev.Data
					if len(data) == 0 {
						data = []byte("{}")
					}
					sendRaw(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Kind, data))
					lastSent = ev.Seq
				}
				if len(events) < v2EventPageSize {
					return nil
				}
			}
		}
		if err := drain(); err != nil {
			return
		}

		keepalive := time.NewTicker(25 * time.Second)
		defer keepalive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-keepalive.C:
				if err := drain(); err != nil {
					return
				}
				sendRaw(": keepalive\n\n")
			case _, ok := <-ch:
				if !ok {
					return
				}
				if err := drain(); err != nil {
					return
				}
			}
		}
	}
}

func resolveEventsAfterCursor(r *http.Request) (int64, error) {
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("after"))
	}
	if raw == "" {
		return 0, nil
	}
	seq, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seq < 0 {
		return 0, fmt.Errorf("after must be a non-negative event seq")
	}
	return seq, nil
}

func (s *Server) handleGrantGuardOverride() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		SpaceID   string `json:"space_id"`
		AgentID   string `json:"agent_id"`
		BlockedID string `json:"blocked_id"`
		Command   string `json:"command"`
		Rule      string `json:"rule"`
		Reason    string `json:"reason"`
	}) (any, error) {
		spaceID, agentID := strings.TrimSpace(req.SpaceID), strings.TrimSpace(req.AgentID)
		blockedID, cmd, rule, reason := strings.TrimSpace(req.BlockedID), strings.TrimSpace(req.Command), strings.TrimSpace(req.Rule), strings.TrimSpace(req.Reason)
		if blockedID != "" && (cmd == "" || agentID == "" || spaceID == "") {
			if item, err := s.Brain.Store.GetBlockedItem(r.Context(), blockedID); err == nil && item != nil {
				spaceID = firstNonEmptyStr(spaceID, item.SpaceID)
				agentID = firstNonEmptyStr(agentID, item.AgentID)
				cmd = firstNonEmptyStr(cmd, item.Command)
				rule = firstNonEmptyStr(rule, item.Rule)
			} else if err != nil {
				return nil, wrapNotFound(err, "blocked item", blockedID, http.StatusInternalServerError)
			}
		}
		if reason == "" {
			return nil, errStatus(http.StatusBadRequest, "reason is required")
		}
		if err := s.Brain.Store.GrantGuardOverride(r.Context(), spaceID, agentID, blockedID, cmd, rule, reason); err != nil {
			if errors.Is(err, brain.ErrBlockedAlreadyClosed) {
				return nil, errStatus(http.StatusConflict, "blocked item %s is already closed", blockedID)
			}
			if errors.Is(err, sql.ErrNoRows) {
				return nil, errStatus(http.StatusNotFound, "blocked item %q not found", blockedID)
			}
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		hash := router.CommandHash(cmd)
		override := brain.GuardOverride{
			AgentID: agentID, CommandHash: hash, SpaceID: spaceID, BlockedID: blockedID,
			Command: cmd, Rule: rule, Reason: reason,
		}
		return map[string]any{
			"granted": true, "override": override, "command_hash": hash,
			"agent_id": agentID, "space_id": spaceID, "blocked_id": blockedID, "reason": reason,
		}, nil
	})
}
