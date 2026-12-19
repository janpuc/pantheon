package workflow

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

const (
	defaultWatcherEverySec = 300
	momentumIdleDays       = 14
	momentumParkNoticesKey = "momentum_park_notices"
)

// WatcherTickResult reports one watcher evaluation outcome.
type WatcherTickResult struct {
	WatcherID   string `json:"watcher_id"`
	SpaceID     string `json:"space_id"`
	Kind        string `json:"kind"`
	Action      string `json:"action"`
	Fingerprint string `json:"fingerprint,omitempty"`
	AgentID     string `json:"agent_id,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

// ParkNotice is a reversible quiet parking note queued for the next Morning Reveal.
type ParkNotice struct {
	SpaceID    string                `json:"space_id"`
	Name       string                `json:"name"`
	Note       string                `json:"note"`
	ParkedAt   time.Time             `json:"parked_at"`
	Reversible bool                  `json:"reversible"`
	WhereWeAre *brain.WhereWeAreCard `json:"where_we_are,omitempty"`
}

type watcherConfig struct {
	URL        string `json:"url"`
	Target     string `json:"target"`
	Command    string `json:"command"`
	Repo       string `json:"repo"`
	Branch     string `json:"branch"`
	Commit     string `json:"commit"`
	Prompt     string `json:"prompt"`
	Title      string `json:"title"`
	TimeoutSec int    `json:"timeout_sec"`
}

func parseWatcherConfig(raw json.RawMessage) watcherConfig {
	var cfg watcherConfig
	_ = json.Unmarshal(raw, &cfg)
	return cfg
}

func truncateWatcherDetail(text string, limit int) string {
	trimmed := strings.TrimSpace(text)
	if limit > 0 && len(trimmed) > limit {
		return trimmed[:limit] + " [truncated]"
	}
	return trimmed
}

func fingerprintHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:8])
}

func watcherInterval(w brain.Watcher) time.Duration {
	every := w.EverySec
	if every <= 0 {
		every = defaultWatcherEverySec
	}
	return time.Duration(every) * time.Second
}

func nextWatcherTime(w brain.Watcher, now time.Time) time.Time {
	every := watcherInterval(w)
	next := now.UTC().Add(every)
	if w.Kind != "schedule" {
		return next
	}
	base := now.UTC()
	if w.NextAt != nil && !w.NextAt.IsZero() {
		base = w.NextAt.UTC()
	}
	slot := base.Truncate(every)
	next = slot.Add(every)
	for !next.After(now.UTC()) {
		next = next.Add(every)
	}
	return next
}

func scheduleSlot(w brain.Watcher, now time.Time) time.Time {
	every := watcherInterval(w)
	base := now.UTC()
	if w.NextAt != nil && !w.NextAt.IsZero() {
		base = w.NextAt.UTC()
	}
	return base.Truncate(every)
}

// resolveBackgroundModel selects a background_allowed model for unattended cook and tend work,
// never Alibaba and never a pool whose quota is unknown.
func (m *Manager) resolveBackgroundModel(ctx context.Context, purpose, spaceID string) (string, error) {
	if m.Router == nil {
		return "", fmt.Errorf("router is not configured for background purpose %s", purpose)
	}
	dec := m.Router.ResolveRoleWithContext(ctx, router.RoleCode, purpose, spaceID, "", "")
	model := strings.TrimSpace(dec.Model)
	if model == "" {
		return "", fmt.Errorf("no background-allowed model available for purpose %s: %s", purpose, dec.Reason)
	}
	pool := strings.ToLower(strings.TrimSpace(m.Router.PoolForModel(model)))
	if pool == "alibaba" || strings.HasPrefix(strings.ToLower(model), "alibaba/") {
		return "", fmt.Errorf("Alibaba Token Plan is interactive only and cannot run purpose %s", purpose)
	}
	if !m.Router.IsPoolBackgroundAllowed(pool) {
		return "", fmt.Errorf("pool %s is not background_allowed for purpose %s", pool, purpose)
	}
	return model, nil
}

// RunDueWatchers evaluates every enabled watcher due at now.
func (m *Manager) RunDueWatchers(ctx context.Context, now time.Time) ([]WatcherTickResult, error) {
	if m.Brain == nil || m.Brain.Store == nil {
		return nil, fmt.Errorf("brain store is not configured")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	due, err := m.Brain.Store.ListDueWatchers(ctx, now)
	if err != nil {
		return nil, err
	}
	results := make([]WatcherTickResult, 0, len(due))
	for _, w := range due {
		if ctx.Err() != nil {
			break
		}
		result, runErr := m.runWatcher(ctx, w, now)
		if result.Action != "redeployed" {
			// A live rollout can outlast the watcher tick. Save its next check
			// before leaving so one slow app does not block the rest every tick.
			advanceCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			advanceErr := m.Brain.Store.AdvanceWatcherNextAt(advanceCtx, w.ID, nextWatcherTime(w, now))
			stop()
			if runErr == nil {
				runErr = advanceErr
			}
		}
		if runErr != nil {
			result.Action = "error"
			result.Detail = runErr.Error()
		}
		results = append(results, result)
	}
	return results, nil
}

// RunWatcherByID evaluates one watcher immediately and advances its next due time.
func (m *Manager) RunWatcherByID(ctx context.Context, id string) (WatcherTickResult, error) {
	if m.Brain == nil || m.Brain.Store == nil {
		return WatcherTickResult{}, fmt.Errorf("brain store is not configured")
	}
	watchers, err := m.Brain.Store.ListWatchers(ctx, "")
	if err != nil {
		return WatcherTickResult{}, err
	}
	id = strings.TrimSpace(id)
	for _, w := range watchers {
		if w.ID != id {
			continue
		}
		now := time.Now().UTC()
		result, runErr := m.runWatcher(ctx, w, now)
		if result.Action != "redeployed" {
			if advanceErr := m.Brain.Store.AdvanceWatcherNextAt(ctx, w.ID, nextWatcherTime(w, now)); advanceErr != nil && runErr == nil {
				runErr = advanceErr
			}
		}
		return result, runErr
	}
	return WatcherTickResult{}, sql.ErrNoRows
}

func (m *Manager) runWatcher(ctx context.Context, w brain.Watcher, now time.Time) (WatcherTickResult, error) {
	result := WatcherTickResult{WatcherID: w.ID, SpaceID: w.SpaceID, Kind: w.Kind, Action: "ok"}
	cfg := parseWatcherConfig(w.Config)
	switch w.Kind {
	case "ci":
		fingerprint, finding, err := m.checkCIWatcher(ctx, w, cfg)
		if err != nil {
			return result, err
		}
		if finding == "" {
			if fingerprint != "" {
				_ = m.Brain.Store.ResolveIncident(ctx, fingerprint, "resolved")
			}
			return result, nil
		}
		return m.handleWatcherFinding(ctx, w, cfg, fingerprint, finding)
	case "live":
		if m.LiveApps.Enabled && strings.HasPrefix(w.ID, liveWatcherPrefix) {
			project, err := m.Brain.Store.GetProject(ctx, w.SpaceID)
			if err != nil {
				return result, err
			}
			if project.LiveURL != "" {
				source, err := m.detectLiveSource(ctx, w.SpaceID)
				if err != nil {
					return result, err
				}
				if source.commit != cfg.Commit {
					live, err := m.MakeSpaceLive(ctx, MakeLiveInput{SpaceID: w.SpaceID, redeployOnly: true})
					if err != nil {
						return result, err
					}
					if live.URL != "" {
						result.Action = "redeployed"
						result.Detail = live.Warning
					}
					return result, nil
				}
			}
		}
		return m.runCheckWatcher(ctx, w, cfg)
	case "schedule":
		slot := scheduleSlot(w, now)
		fingerprint := fmt.Sprintf("schedule:%s:%d", w.ID, slot.Unix())
		finding := strings.TrimSpace(cfg.Prompt)
		if finding == "" {
			finding = "Scheduled check-in for " + firstNonEmpty(strings.TrimSpace(w.SpaceID), "this Space")
		}
		return m.handleWatcherFinding(ctx, w, cfg, fingerprint, finding)
	case "deps", "logs", "upstream":
		if m.WatcherHook != nil {
			fingerprint, finding, fired, err := m.WatcherHook(ctx, w)
			if err != nil {
				return result, err
			}
			if !fired || strings.TrimSpace(finding) == "" {
				return result, nil
			}
			if strings.TrimSpace(fingerprint) == "" {
				fingerprint = fmt.Sprintf("%s:%s:%s", w.Kind, w.ID, fingerprintHash(finding))
			}
			return m.handleWatcherFinding(ctx, w, cfg, fingerprint, finding)
		}
		if strings.TrimSpace(cfg.Command) == "" && strings.TrimSpace(cfg.URL) == "" && strings.TrimSpace(cfg.Target) == "" {
			result.Action = "skipped"
			result.Detail = w.Kind + " hook is not configured"
			return result, nil
		}
		return m.runCheckWatcher(ctx, w, cfg)
	}
	result.Action = "skipped"
	result.Detail = "unsupported watcher kind " + w.Kind
	return result, nil
}

func (m *Manager) checkCIWatcher(ctx context.Context, w brain.Watcher, cfg watcherConfig) (string, string, error) {
	space, err := m.Brain.Store.GetProject(ctx, w.SpaceID)
	if err != nil {
		return "", "", err
	}
	repo := strings.TrimSpace(cfg.Repo)
	if repo == "" {
		repo = githubRepository(strings.TrimSpace(firstNonEmpty(space.MirrorURL(), space.RepoURL)))
	}
	if repo == "" {
		return "", "", nil
	}
	commit := strings.TrimSpace(cfg.Commit)
	if commit == "" && m.Forge != nil {
		commit, _ = m.Forge.HeadCommit(ctx, w.SpaceID)
	}
	if commit == "" {
		return "", "", nil
	}
	check := m.CheckCommitCI
	if check == nil {
		token := ""
		if m.Forge != nil {
			token = m.Forge.GitToken
		}
		check = func(cctx context.Context, repoSlug, sha string) (CIResult, error) {
			return githubCommitCI(cctx, token, repoSlug, sha)
		}
	}
	ci, err := check(ctx, repo, commit)
	if err != nil {
		return "", "", err
	}
	fingerprint := fmt.Sprintf("ci:%s:%s:%s", w.SpaceID, w.ID, commit)
	if !ci.Complete || len(ci.Failures) == 0 {
		return fingerprint, "", nil
	}
	var names []string
	var details []string
	for _, failure := range ci.Failures {
		names = append(names, failure.Name)
		if tail := strings.TrimSpace(failure.LogTail); tail != "" {
			details = append(details, failure.Name+": "+tail)
		}
	}
	finding := fmt.Sprintf("CI is red for %s at %s: %s", repo, commit, strings.Join(names, ", "))
	if len(details) > 0 {
		finding += "\n" + truncateWatcherDetail(strings.Join(details, "\n"), 1200)
	}
	return fingerprint, finding, nil
}

func (m *Manager) runCheckWatcher(ctx context.Context, w brain.Watcher, cfg watcherConfig) (WatcherTickResult, error) {
	result := WatcherTickResult{WatcherID: w.ID, SpaceID: w.SpaceID, Kind: w.Kind, Action: "ok"}
	target := strings.TrimSpace(firstNonEmpty(cfg.Command, cfg.Target, cfg.URL))
	if target == "" && (w.Kind == "live" || w.Kind == "deps" || w.Kind == "logs" || w.Kind == "upstream") {
		if space, err := m.Brain.Store.GetProject(ctx, w.SpaceID); err == nil && space.LiveCheck != nil {
			target = strings.TrimSpace(space.LiveCheck.Target)
			if cfg.Command == "" && strings.EqualFold(space.LiveCheck.Kind, "command") {
				cfg.Command = target
			}
		}
	}
	if target == "" {
		result.Action = "skipped"
		result.Detail = "watcher has no target"
		return result, nil
	}
	kind := "http"
	if strings.TrimSpace(cfg.Command) != "" {
		kind = "command"
	}
	check := brain.LiveCheck{Kind: kind, Target: target, TimeoutSec: cfg.TimeoutSec}
	probe, err := m.runLiveCheck(ctx, check, "")
	if err != nil {
		probe = LiveCheckResult{Healthy: false, Detail: err.Error()}
	}
	fingerprint := fmt.Sprintf("%s:%s:%s:%s", w.Kind, w.SpaceID, w.ID, fingerprintHash(kind, target))
	if probe.Healthy {
		_ = m.Brain.Store.ResolveIncident(ctx, fingerprint, "resolved")
		return result, nil
	}
	finding := fmt.Sprintf("%s check is unhealthy for %s: %s", w.Kind, target, firstNonEmpty(probe.Detail, "probe failed"))
	return m.handleWatcherFinding(ctx, w, cfg, fingerprint, finding)
}

func (m *Manager) handleWatcherFinding(ctx context.Context, w brain.Watcher, cfg watcherConfig, fingerprint, finding string) (WatcherTickResult, error) {
	result := WatcherTickResult{WatcherID: w.ID, SpaceID: w.SpaceID, Kind: w.Kind, Fingerprint: fingerprint}
	incident, err := m.Brain.Store.RecordIncidentFinding(ctx, w.SpaceID, w.ID, fingerprint, finding)
	if err != nil {
		return result, err
	}
	switch incident.State {
	case "blocked":
		result.Action = "blocked"
		result.AgentID = incident.AgentID
		return result, nil
	case "running":
		result.Action = "coalesced"
		result.AgentID = incident.AgentID
		return result, nil
	}
	maxAttempts := w.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 2
	}
	if incident.Attempts >= maxAttempts {
		result.Action = "cooling_down"
		return result, nil
	}
	model, err := m.resolveBackgroundModel(ctx, "tend", w.SpaceID)
	if err != nil {
		result.Action = "no_model"
		result.Detail = err.Error()
		return result, nil
	}
	agentID := "tend-" + brain.NewID()
	claimed, err := m.Brain.Store.ClaimIncidentAgent(ctx, fingerprint, w.SpaceID, w.ID, agentID)
	if err != nil {
		return result, err
	}
	if !claimed {
		result.Action = "coalesced"
		return result, nil
	}
	title := strings.TrimSpace(cfg.Title)
	if title == "" {
		title = "Tend " + w.Kind + " for " + firstNonEmpty(strings.TrimSpace(w.SpaceID), "Space")
	}
	brief := finding + "\nRepair this bounded watcher finding with the smallest safe change and leave checks green."
	in := RunInput{
		RunID: agentID, ProjectID: w.SpaceID, Title: title, Brief: brief,
		Role: string(router.RoleCode), Purpose: "tend", Model: model,
	}
	if err := m.launchTend(ctx, w, fingerprint, in); err != nil {
		_ = m.Brain.Store.ReleaseIncidentAgent(ctx, fingerprint, agentID, "open")
		return result, err
	}
	result.Action = "fired"
	result.AgentID = agentID
	return result, nil
}

type tendRequest struct {
	RunInput    RunInput
	Fingerprint string
	WatcherID   string
	Finding     string
}

func (m *Manager) launchTend(ctx context.Context, w brain.Watcher, fingerprint string, in RunInput) error {
	req := tendRequest{RunInput: in, Fingerprint: fingerprint, WatcherID: w.ID}
	if m.tendStart != nil {
		_, err := m.tendStart(ctx, req)
		return err
	}
	if _, err := m.StartRun(ctx, in); err != nil {
		return err
	}
	go m.monitorTendRun(ctx, fingerprint, in.RunID)
	return nil
}

func (m *Manager) monitorTendRun(ctx context.Context, fingerprint, agentID string) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	deadline := time.NewTimer(2 * time.Hour)
	defer deadline.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			_ = m.Brain.Store.ReleaseIncidentAgent(context.Background(), fingerprint, agentID, "open")
			return
		case <-ticker.C:
			run, err := m.Brain.Store.GetRun(ctx, agentID)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return
			}
			switch run.Status {
			case "queued", "running":
				continue
			case "succeeded":
				_ = m.Brain.Store.ResolveIncident(context.Background(), fingerprint, "resolved")
			default:
				_ = m.Brain.Store.ReleaseIncidentAgent(context.Background(), fingerprint, agentID, "open")
			}
			return
		}
	}
}

func (m *Manager) listSpaceEventsAll(ctx context.Context, spaceID string) ([]brain.OrderedEvent, error) {
	const pageSize = 500
	var out []brain.OrderedEvent
	var after int64
	for {
		page, err := m.Brain.Store.ListEventsAfterSeq(ctx, after, spaceID, "", pageSize)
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

func (m *Manager) loadParkNotices(ctx context.Context) ([]ParkNotice, error) {
	raw, err := m.Brain.Store.GetMeta(ctx, momentumParkNoticesKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil, err
	}
	var notices []ParkNotice
	if err := json.Unmarshal([]byte(raw), &notices); err != nil {
		return nil, nil
	}
	return notices, nil
}

func (m *Manager) saveParkNotices(ctx context.Context, notices []ParkNotice) error {
	if notices == nil {
		notices = []ParkNotice{}
	}
	raw, err := json.Marshal(notices)
	if err != nil {
		return err
	}
	return m.Brain.Store.SetMeta(ctx, momentumParkNoticesKey, string(raw))
}

func (m *Manager) consumeParkNotices(ctx context.Context) ([]ParkNotice, error) {
	notices, err := m.loadParkNotices(ctx)
	if err != nil || len(notices) == 0 {
		return nil, err
	}
	if err := m.saveParkNotices(ctx, nil); err != nil {
		return nil, err
	}
	return notices, nil
}

// RunGentleMomentumCheck quietly parks Building Spaces with no landed result or activity for 14 days.
// It never creates a Blocked item or a nagging Inbox card and queues one reversible note for the next reveal.
func (m *Manager) RunGentleMomentumCheck(ctx context.Context) (int, error) {
	if m.Brain == nil || m.Brain.Store == nil {
		return 0, fmt.Errorf("brain store is not configured")
	}
	projects, err := m.Brain.Store.ListProjects(ctx)
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	cutoff := now.Add(-time.Duration(momentumIdleDays) * 24 * time.Hour)
	notices, err := m.loadParkNotices(ctx)
	if err != nil {
		return 0, err
	}
	parked := 0
	for _, p := range projects {
		if p.Stage != brain.StageBuilding && p.Stage != brain.StageIdea {
			continue
		}
		if !p.LastTouchedAt.IsZero() && p.LastTouchedAt.After(cutoff) {
			continue
		}
		events, err := m.listSpaceEventsAll(ctx, p.ID)
		if err != nil {
			return parked, err
		}
		active := false
		for _, ev := range events {
			if !ev.CreatedAt.After(cutoff) {
				continue
			}
			switch ev.Kind {
			case brain.EventRuleUpdated, brain.EventUsageUpdated, brain.EventWatchFired:
				continue
			}
			active = true
			break
		}
		if active {
			continue
		}
		card, cardErr := m.Brain.SynthesizeWhereWeAre(ctx, p.ID)
		previousStage := p.Stage
		p.Stage = brain.StageParked
		p.StageLabel = "Parked"
		name := firstNonEmpty(strings.TrimSpace(p.Name), p.ID)
		note := fmt.Sprintf("Parked %s quietly after %d days without activity. Say resume %s to wake it.", name, momentumIdleDays, p.ID)
		stageData, err := json.Marshal(map[string]any{
			"space_id": p.ID, "stage": string(brain.StageParked), "stage_label": p.StageLabel,
			"previous_stage": string(previousStage), "project": p, "parked_notice": note, "reversible": true,
			"where_we_are": card,
		})
		if err != nil {
			return parked, err
		}
		if _, err := m.Brain.Store.UpsertProjectWithOrderedEvents(ctx, &p, []brain.OrderedEventInput{{SpaceID: p.ID, Kind: brain.EventSpaceStage, Data: stageData}}); err != nil {
			return parked, err
		}
		if cardErr == nil && card != nil {
			notices = append(notices, ParkNotice{
				SpaceID: p.ID, Name: name, Note: note, ParkedAt: now, Reversible: true, WhereWeAre: card,
			})
		} else {
			notices = append(notices, ParkNotice{SpaceID: p.ID, Name: name, Note: note, ParkedAt: now, Reversible: true})
		}
		m.emit("STATE_DELTA", map[string]any{"entity": "spaces", "space_id": p.ID, "stage": string(brain.StageParked)})
		parked++
	}
	if parked > 0 {
		if err := m.saveParkNotices(ctx, notices); err != nil {
			return parked, err
		}
	}
	return parked, nil
}
