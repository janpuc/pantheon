package protocol

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/telemetry"
)

func (s *Server) forge() *forge.Manager {
	s.forgeOnce.Do(func() {
		if s.Forge == nil && s.Brain != nil && s.Brain.Store != nil {
			reposDir := strings.TrimSpace(os.Getenv("PANTHEON_REPOS_DIR"))
			if reposDir == "" {
				reposDir = filepath.Join(os.TempDir(), "pantheon-repos")
			}
			s.Forge = forge.NewManager(s.Brain.Store, reposDir, os.Getenv("PANTHEON_GITHUB_TOKEN"), s.Logger)
		}
	})
	return s.Forge
}

// publishForgeChange announces a Forge transition and marks the status snapshot dirty
// so a later read never observes the previous change counters.
func (s *Server) publishForgeChange(payload map[string]any) {
	s.markStatusDirty()
	s.Broker.Publish("FORGE_UPDATED", payload)
}

func (s *Server) handleListForgeChanges() http.HandlerFunc {
	return listEP("changes", func(r *http.Request) ([]forgeListRow, error) {
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		if spaceID == "" {
			spaceID = strings.TrimSpace(r.URL.Query().Get("project_id"))
		}
		status := brain.ForgeChangeStatus(strings.TrimSpace(r.URL.Query().Get("status")))
		return s.listForgeRows(r.Context(), spaceID, status, parseLimitQuery(r, 80))
	})
}

func forgeRequestReference(r *http.Request, param string) string {
	return brain.QualifyForgeReference(r.PathValue(param), r.URL.Query().Get("space_id"))
}

func (s *Server) handleGetForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.GetForgeChange(r.Context(), id)
		return ch, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
	})
}

func (s *Server) handleForgeDeliveryEvents() http.HandlerFunc {
	return listEP("events", func(r *http.Request) ([]brain.DeliveryEvent, error) {
		id := forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.GetForgeChange(r.Context(), id)
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		return s.Brain.Store.ListDeliveryEvents(r.Context(), ch.ID)
	})
}

func (s *Server) handleSyncForgeChange() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, ch brain.ForgeChange) (any, error) {
		if strings.TrimSpace(ch.SpaceID) == "" {
			return nil, errStatus(http.StatusBadRequest, "space_id is required")
		}
		if strings.TrimSpace(ch.Title) == "" {
			return nil, errStatus(http.StatusBadRequest, "title is required")
		}
		synced, err := s.forge().SyncChange(r.Context(), &ch)
		if err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		s.publishForgeChange(map[string]any{"change_id": synced.ID, "space_id": synced.SpaceID, "status": synced.Status})
		return synced, nil
	})
}

func (s *Server) handleLandForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		start := time.Now()
		id := forgeRequestReference(r, "id")
		ctx, sp := telemetry.StartSpan(r.Context(), "forge.land", map[string]any{"change_id": id})
		res, err := s.forge().LandChangeAs(ctx, id, "human")
		dur := time.Since(start)
		if err != nil {
			sp.End(err)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, forgeActionError(err)
		}
		sp.SetAttr("space_id", res.Change.SpaceID)
		sp.SetAttr("symbols_indexed", res.SymbolsIndexed)
		sp.End(nil)
		if s.Metrics != nil && s.Metrics.Telemetry != nil {
			s.Metrics.Telemetry.ObserveForgeLand(dur)
		}
		s.Logger.Info("forge_action",
			"trace_id", telemetry.TraceIDFromContext(ctx),
			"action", "land",
			"change_id", res.Change.ID,
			"space_id", res.Change.SpaceID,
			"status", res.Change.Status,
			"symbols_indexed", res.SymbolsIndexed,
			"duration_ms", dur.Milliseconds(),
		)
		s.publishForgeChange(map[string]any{"change_id": res.Change.ID, "space_id": res.Change.SpaceID, "status": res.Change.Status, "action": "land"})
		s.Broker.Publish("INBOX_UPDATED", map[string]any{"space_id": res.Change.SpaceID, "resolved": true})
		s.refreshForgeMetrics(ctx)
		return res, nil
	})
}

func (s *Server) handleUndoForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		start := time.Now()
		id := forgeRequestReference(r, "id")
		ctx, sp := telemetry.StartSpan(r.Context(), "forge.undo", map[string]any{"change_id": id})
		ch, err := s.forge().UndoChange(ctx, id)
		if err != nil {
			sp.End(err)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		sp.SetAttr("space_id", ch.SpaceID)
		sp.End(nil)
		if proj, perr := s.Brain.Store.GetProject(ctx, ch.SpaceID); perr == nil && proj != nil && strings.TrimSpace(proj.MirrorURL()) != "" {
			head, _ := s.forge().HeadCommit(ctx, ch.SpaceID)
			data, _ := json.Marshal(map[string]any{
				"space_id": ch.SpaceID, "change_id": ch.ID, "run_id": ch.RunID, "agent_id": ch.RunID,
				"commit": head, "reverted_commit": head, "summary": "Undid the published change with a forward revert commit.",
			})
			if _, eerr := s.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: ch.SpaceID, AgentID: ch.RunID, RunID: ch.RunID, Kind: brain.EventResultUndone, Data: data}); eerr != nil && s.Logger != nil {
				s.Logger.Warn("append undo event failed", "change_id", ch.ID, "err", eerr)
			}
		}
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(ctx), "action", "undo", "change_id", ch.ID, "space_id", ch.SpaceID, "status", ch.Status, "duration_ms", time.Since(start).Milliseconds())
		s.publishForgeChange(map[string]any{"change_id": ch.ID, "space_id": ch.SpaceID, "status": ch.Status, "action": "undo"})
		s.refreshForgeMetrics(ctx)
		return map[string]any{"change": ch}, nil
	})
}

func (s *Server) handleAbandonForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		start := time.Now()
		id := forgeRequestReference(r, "id")
		ctx, sp := telemetry.StartSpan(r.Context(), "forge.abandon", map[string]any{"change_id": id})
		ch, err := s.Brain.Store.GetForgeChange(ctx, id)
		if err == nil && ch.RunID != "" {
			if run, lookupErr := s.Brain.Store.GetRun(ctx, ch.RunID); lookupErr == nil && (run.Status == "queued" || run.Status == "running") {
				cancel := s.Brain.Store.CancelRun
				if s.Workflows != nil {
					cancel = s.Workflows.CancelRun
				}
				_, err = cancel(ctx, run.ID, "Abandoned by you while the build was running.")
			}
		}
		if err == nil {
			ch, err = s.forge().AbandonChange(ctx, ch.ID)
		}
		if err != nil {
			sp.End(err)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, forgeActionError(err)
		}
		sp.SetAttr("space_id", ch.SpaceID)
		sp.End(nil)
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(ctx), "action", "abandon", "change_id", ch.ID, "space_id", ch.SpaceID, "status", ch.Status, "duration_ms", time.Since(start).Milliseconds())
		s.publishForgeChange(map[string]any{"change_id": ch.ID, "space_id": ch.SpaceID, "status": ch.Status, "action": "abandon"})
		s.Broker.Publish("INBOX_UPDATED", map[string]any{"space_id": ch.SpaceID, "resolved": true})
		s.refreshForgeMetrics(ctx)
		return map[string]any{"change": ch}, nil
	})
}

func (s *Server) handleResolveForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		start := time.Now()
		id := forgeRequestReference(r, "id")
		req := decodeOptionalJSON[struct {
			Notes string `json:"notes"`
		}](r)
		ctx, sp := telemetry.StartSpan(r.Context(), "forge.resolve", map[string]any{"change_id": id})
		ch, err := s.forge().ResolveChange(ctx, id, req.Notes)
		if err != nil {
			sp.End(err)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, forgeActionError(err)
		}
		sp.SetAttr("space_id", ch.SpaceID)
		sp.End(nil)
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(ctx), "action", "resolve", "change_id", ch.ID, "space_id", ch.SpaceID, "status", ch.Status, "duration_ms", time.Since(start).Milliseconds())
		s.publishForgeChange(map[string]any{"change_id": ch.ID, "space_id": ch.SpaceID, "status": ch.Status, "action": "resolve"})
		s.Broker.Publish("INBOX_UPDATED", map[string]any{"space_id": ch.SpaceID, "resolved": true})
		s.refreshForgeMetrics(ctx)
		return map[string]any{"change": ch}, nil
	})
}

func (s *Server) handleSearchSpaceSymbols() http.HandlerFunc {
	return listEP("symbols", func(r *http.Request) ([]brain.SpaceSymbol, error) {
		spaceID := strings.TrimSpace(r.PathValue("id"))
		if spaceID == "" {
			return nil, errStatus(http.StatusBadRequest, "space id is required")
		}
		return s.Brain.Store.SearchSpaceSymbols(r.Context(), spaceID, r.URL.Query().Get("q"), parseLimitQuery(r, 30))
	})
}

func (s *Server) handleGetForgeXRay() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		ctx, id := r.Context(), forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.GetForgeChange(ctx, id)
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		events, err := s.Brain.Store.ListXRayEvents(ctx, ch.ID, ch.RunID, parseLimitQuery(r, 200))
		if err != nil {
			return nil, err
		}
		summary, err := s.Brain.Store.SummarizeForgeXRay(ctx, ch.ID, ch.RunID)
		return map[string]any{"events": nonNil(events), "summary": summary}, err
	})
}

func (s *Server) handleFreezeForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := forgeRequestReference(r, "id")
		req := decodeOptionalJSON[struct {
			StepNum int `json:"step_num"`
		}](r)
		res, err := s.forge().FreezeChange(r.Context(), id, s.blobs(), forge.FreezeInput{StepNum: req.StepNum})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(r.Context()), "action", "freeze", "change_id", res.Change.ID, "space_id", res.Change.SpaceID, "status", res.Change.Status)
		s.publishForgeChange(map[string]any{"change_id": res.Change.ID, "space_id": res.Change.SpaceID, "status": res.Change.Status, "action": "freeze"})
		s.refreshForgeMetrics(r.Context())
		return res, nil
	})
}

func (s *Server) handleResumeForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := forgeRequestReference(r, "id")
		res, err := s.forge().ResumeChange(r.Context(), id)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(r.Context()), "action", "resume", "change_id", res.Change.ID, "space_id", res.Change.SpaceID, "status", res.Change.Status)
		s.publishForgeChange(map[string]any{"change_id": res.Change.ID, "space_id": res.Change.SpaceID, "status": res.Change.Status, "action": "resume"})
		s.refreshForgeMetrics(r.Context())
		return res, nil
	})
}

func (s *Server) handleListForgeCheckpoints() http.HandlerFunc {
	return listEP("checkpoints", func(r *http.Request) ([]brain.ForgeCheckpoint, error) {
		id := forgeRequestReference(r, "id")
		if id == "" {
			return nil, errStatus(http.StatusBadRequest, "change id is required")
		}
		ch, err := s.Brain.Store.GetForgeChange(r.Context(), id)
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		return s.Brain.Store.ListForgeCheckpoints(r.Context(), ch.ID, parseLimitQuery(r, 50))
	})
}

func (s *Server) handleForkForgeChange() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, in forge.ForkInput) (any, error) {
		id := forgeRequestReference(r, "id")
		forked, err := s.forge().ForkChange(r.Context(), id, in)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(r.Context()), "action", "fork", "change_id", forked.ID, "space_id", forked.SpaceID, "status", forked.Status, "parent_id", id)
		s.publishForgeChange(map[string]any{"change_id": forked.ID, "space_id": forked.SpaceID, "status": forked.Status, "action": "fork", "parent_id": id})
		s.refreshForgeMetrics(r.Context())
		return map[string]any{"change": forked}, nil
	})
}
