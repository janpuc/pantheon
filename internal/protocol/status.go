package protocol

import (
	"context"
	"maps"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/fabric"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/usage"
)

const statusRefreshEvery = 2 * time.Second

// statusSectionTimeout bounds one status section so a slow query cannot consume the whole refresh budget.
const statusSectionTimeout = time.Second

// runStatusSection reads one section under its own deadline, so a slow section cannot
// consume the budget of the other sections.
func runStatusSection[T any](ctx context.Context, read func(context.Context) (T, error)) (T, error) {
	var zero T
	sectionCtx, cancel := context.WithTimeout(ctx, statusSectionTimeout)
	defer cancel()
	value, err := read(sectionCtx)
	if err != nil {
		return zero, err
	}
	return value, nil
}

// statusSectionFns holds the independent readers behind the status snapshot sections.
// A section that fails keeps its own previous value instead of discarding the refresh.
type statusSectionFns struct {
	spaceCounts func(context.Context) (int, int, error)
	attention   func(context.Context) (brain.AttentionCounters, error)
	inbox       func(context.Context) (int, error)
}

// statusSections returns the section readers, defaulting to the store backed ones.
func (s *Server) statusSections() statusSectionFns {
	store := s.Brain.Store
	fns := s.statusSectionOverrides
	if fns.spaceCounts == nil {
		fns.spaceCounts = store.SpaceCounts
	}
	if fns.attention == nil {
		fns.attention = store.AttentionCounters
	}
	if fns.inbox == nil {
		fns.inbox = store.InboxOpenCount
	}
	return fns
}

type statusScope struct{ session, space string }

type statusSnapshot struct {
	generated time.Time
	sections  map[string]time.Time
	payload   map[string]any
	allTanks  []EnrichedTank
}

// statusSectionAge reports the age of the oldest published section. A retained section
// keeps the snapshot honestly stale.
func (s *statusSnapshot) statusSectionAge() time.Duration {
	age := time.Since(s.generated)
	for _, at := range s.sections {
		if sectionAge := time.Since(at); sectionAge > age {
			age = sectionAge
		}
	}
	return age
}

// statusSectionAges reports the age of every published section.
func (s *statusSnapshot) statusSectionAges() map[string]int64 {
	out := make(map[string]int64, len(s.sections))
	for key, at := range s.sections {
		out[key] = max(int64(0), time.Since(at).Milliseconds())
	}
	return out
}

type statusCache struct {
	start     sync.Once
	latest    atomic.Pointer[statusSnapshot]
	contexts  atomic.Pointer[map[statusScope]ContextMeter]
	probes    atomic.Pointer[statusProbeResults]
	dirty     atomic.Bool
	rebuild   sync.Mutex
	pulseMu   sync.Mutex
	lastPulse string
}

type statusProbes struct {
	buildkit func(context.Context) runtime.BuildKitStatus
	iroh     func(context.Context) fabric.IrohStatus
	runner   func(context.Context) engine.SubRunnerStatus
}

type statusProbeResults struct {
	buildkit atomic.Pointer[runtime.BuildKitStatus]
	iroh     atomic.Pointer[fabric.IrohStatus]
	runner   atomic.Pointer[engine.SubRunnerStatus]
}

// StartStatusRefresh ties the snapshot and independent probe workers to the server lifetime.
func (s *Server) StartStatusRefresh(ctx context.Context) {
	s.startStatusRefresh(ctx, statusProbes{
		buildkit: func(ctx context.Context) runtime.BuildKitStatus { return runtime.ProbeBuildKit(ctx, s.BuildKitHost) },
		iroh: func(ctx context.Context) fabric.IrohStatus {
			if blobs := s.blobs(); blobs != nil {
				return blobs.ProbeIroh(ctx)
			}
			return fabric.IrohStatus{}
		},
		runner: func(ctx context.Context) engine.SubRunnerStatus {
			return engine.FetchSubRunnerStatus(ctx, s.SubRunnerURL, s.SubRunnerToken)
		},
	})
}

func (s *Server) startStatusRefresh(ctx context.Context, probes statusProbes) {
	s.status.start.Do(func() {
		results := new(statusProbeResults)
		wake := make(chan struct{}, 1)
		s.status.probes.Store(results)
		s.status.latest.Store(s.baseStatusSnapshot(results))
		go runStatusProbe(ctx, 30*time.Second, probes.buildkit, &results.buildkit, wake)
		go runStatusProbe(ctx, 30*time.Second, probes.iroh, &results.iroh, wake)
		go runStatusProbe(ctx, time.Minute, probes.runner, &results.runner, wake)
		go s.refreshMouthContexts(ctx)
		hub := s.Realtime()
		changes := hub.Subscribe()
		var brokerEvents chan AGUIEvent
		if s.Broker != nil {
			brokerEvents = s.Broker.Subscribe()
		}
		go func() {
			defer hub.Unsubscribe(changes)
			if brokerEvents != nil {
				defer s.Broker.Unsubscribe(brokerEvents)
			}
			s.refreshStatusLoop(ctx, results, wake, changes, brokerEvents)
		}()
	})
}

func runStatusProbe[T any](ctx context.Context, cadence time.Duration, probe func(context.Context) T, result *atomic.Pointer[T], wake chan<- struct{}) {
	ticker := time.NewTicker(cadence)
	defer ticker.Stop()
	for ctx.Err() == nil {
		probeCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		v := probe(probeCtx)
		cancel()
		result.Store(&v)
		select {
		case wake <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) refreshStatusLoop(ctx context.Context, probes *statusProbeResults, wake <-chan struct{}, changes <-chan brain.PulseEvent, brokerEvents <-chan AGUIEvent) {
	tick := time.NewTicker(statusRefreshEvery - 50*time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		refreshCtx, cancel := context.WithTimeout(ctx, statusRefreshEvery)
		s.refreshStatusSnapshot(refreshCtx, probes)
		cancel()
	wait:
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				break wait
			case <-wake:
				break wait
			case ev := <-changes:
				switch ev.Kind {
				case brain.PulseForgeUpdated, brain.PulseProjectUpdated, brain.PulseRunUpdated, brain.PulseRunStep, brain.PulseInboxUpdated, brain.PulseStreamEvent:
					s.markStatusDirty()
					break wait
				}
			case ev := <-brokerEvents:
				switch ev.Type {
				case "STATE_DELTA", "RUN_UPDATED", "INBOX_UPDATED", "FORGE_UPDATED", "RUN_STARTED", "RUN_FINISHED":
					s.markStatusDirty()
					break wait
				}
			}
		}
		// Coalesce bursts from one write before reading the store again.
		quiet := time.NewTimer(50 * time.Millisecond)
	coalesce:
		for {
			select {
			case <-ctx.Done():
				quiet.Stop()
				return
			case <-quiet.C:
				break coalesce
			case <-changes:
			case <-brokerEvents:
			case <-wake:
			}
		}
	}
}

func probeValue[T any](p *T, fallback T) T {
	if p != nil {
		return *p
	}
	return fallback
}

func (s *Server) baseStatusSnapshot(probes *statusProbeResults) *statusSnapshot {
	var driver, workerDriver string
	var searchEngines []string
	var fg, display string
	if s.Brain != nil && s.Brain.Store != nil {
		driver = string(s.Brain.Store.Driver())
		searchEngines = s.Brain.Store.SearchEngines()
	}
	if s.Workflows != nil {
		workerDriver = s.Workflows.DriverName()
	}
	if s.Router != nil {
		fg = s.Router.ForegroundModel()
		display = s.Router.DisplayName(fg)
	}
	var mcpServers []string
	if s.CodeMode != nil && s.CodeMode.MCP != nil {
		mcpServers = s.CodeMode.MCP.Servers()
	}
	br, ir, sr := probes.buildkit.Load(), probes.iroh.Load(), probes.runner.Load()
	return &statusSnapshot{generated: time.Now().UTC(), payload: map[string]any{
		"version": s.Version, "namespace": firstNonEmptyStr(s.Namespace, "pantheon"), "database_driver": driver,
		"restate_enabled": s.Workflows != nil && s.Workflows.RestateEnabled(), "worker_driver": workerDriver,
		"buildkit": probeValue(br, runtime.BuildKitStatus{Enabled: s.BuildKitHost != ""}), "brain_engines": searchEngines,
		"fabric":   fabric.FabricStatus{HTTP3Enabled: s.HTTP3AltSvcPort != "", TSNet: fabric.TSNetStatusFor(s.TSNetConfig), Iroh: probeValue(ir, fabric.IrohStatus{})},
		"zero_url": s.ZeroURL, "mcp_servers": mcpServers, "foreground_model": fg, "display_name": display,
		"project_count": 0, "inbox_open_count": 0, "active_runs": 0, "counters": brain.AttentionCounters{},
		"warming": br == nil || ir == nil || sr == nil, "low_pool_warning": nil,
		"quotas": []usage.PlanQuota{}, "tanks": []EnrichedTank{}, "usage": []EnrichedTankUsage{}, "policies": []router.PolicyView{},
		"status_line": "", "active_run_steps": map[string]brain.RunStep{}, "recent_runs": []brain.Run{},
		"subscription_runner": probeValue(sr, engine.SubRunnerStatus{Enabled: s.SubRunnerURL != ""}),
	}, allTanks: []EnrichedTank{}}
}

func (s *Server) collectStatusSnapshot(ctx context.Context, probes *statusProbeResults) *statusSnapshot {
	store := s.Brain.Store
	prev := s.currentStatus()
	out := s.baseStatusSnapshot(probes)
	p := out.payload
	fns := s.statusSections()

	// Every section runs under its own deadline and the sections run at the same time, so a
	// section that always times out cannot hold back the counters of the other sections.
	type spaceCounts struct{ projects, activeRuns int }
	var spaceResult struct {
		value spaceCounts
		err   error
	}
	var counterResult struct {
		value brain.AttentionCounters
		err   error
	}
	var inboxResult struct {
		value int
		err   error
	}
	var sections sync.WaitGroup
	sections.Add(3)
	go func() {
		defer sections.Done()
		countCtx, cancelCount := context.WithTimeout(ctx, statusSectionTimeout)
		defer cancelCount()
		projects, activeRuns, err := fns.spaceCounts(countCtx)
		spaceResult.value, spaceResult.err = spaceCounts{projects, activeRuns}, err
	}()
	go func() {
		defer sections.Done()
		counters, err := runStatusSection(ctx, fns.attention)
		counterResult.value, counterResult.err = counters, err
	}()
	go func() {
		defer sections.Done()
		inbox, err := runStatusSection(ctx, fns.inbox)
		inboxResult.value, inboxResult.err = inbox, err
	}()
	sections.Wait()

	readAt := time.Now().UTC()
	sectionTimes := map[string]time.Time{}
	if spaceResult.err == nil {
		p["project_count"], p["active_runs"] = spaceResult.value.projects, spaceResult.value.activeRuns
		sectionTimes["project_count"], sectionTimes["active_runs"] = readAt, readAt
	} else {
		p["project_count"], p["active_runs"] = prevInt(prev, "project_count"), prevInt(prev, "active_runs")
		sectionTimes["project_count"] = prevSectionTime(prev, "project_count", readAt)
		sectionTimes["active_runs"] = prevSectionTime(prev, "active_runs", readAt)
	}
	if counterResult.err == nil {
		p["counters"] = counterResult.value
		sectionTimes["counters"] = readAt
	} else {
		p["counters"] = prev.payload["counters"]
		sectionTimes["counters"] = prevSectionTime(prev, "counters", readAt)
	}
	if inboxResult.err == nil {
		p["inbox_open_count"] = inboxResult.value
		sectionTimes["inbox_open_count"] = readAt
		if s.Metrics != nil {
			s.Metrics.InboxOpen.Set(float64(inboxResult.value))
		}
	} else {
		p["inbox_open_count"] = prev.payload["inbox_open_count"]
		sectionTimes["inbox_open_count"] = prevSectionTime(prev, "inbox_open_count", readAt)
	}
	out.sections = sectionTimes
	if s.Metrics != nil && s.Metrics.Telemetry != nil {
		s.refreshForgeMetrics(ctx)
	}
	if s.Router != nil {
		policies, policyErr := s.Router.EffectivePolicies(ctx, "")
		if policyErr != nil {
			policies = prevPolicies(prev)
		}
		snap := s.quotaSnapshot()
		fg := chatPolicyModel(policies, s.Router.ForegroundModel())
		tanks, tankErr := store.ListTanks(ctx)
		if tankErr != nil {
			out.allTanks = prev.allTanks
		} else {
			out.allTanks = s.enrichTanksWithQuotas(tanks, true, snap)
		}
		filtered := make([]EnrichedTank, 0, len(out.allTanks))
		hasCatalog := s.hasModelCatalog()
		for _, t := range out.allTanks {
			if visibleTank(t, hasCatalog) {
				filtered = append(filtered, t)
			}
		}
		s.addCostHints(policies, snap)
		p["foreground_model"], p["display_name"] = fg, s.Router.DisplayName(fg)
		p["status_line"], p["tanks"], p["usage"], p["policies"] = s.statusLine(fg, filtered), filtered, s.enrichedTankUsage(ctx), policies
		p["quotas"], p["low_pool_warning"] = s.describePools(snap, policies, fg), s.describeLowPool(snap, policies, fg)
	}
	runs, runErr := store.ListRuns(ctx, "", 10)
	if runErr != nil {
		runs = prevRuns(prev)
	}
	for i := range runs {
		runs[i].CostUSD = roundUSD(runs[i].CostUSD)
	}
	p["active_run_steps"], p["recent_runs"] = s.activeRunStepMap(ctx, runs), nonNil(runs)
	out.generated = time.Now().UTC()
	return out
}

// markStatusDirty records that a write changed what the status shows.
func (s *Server) markStatusDirty() {
	s.status.dirty.Store(true)
}

// refreshStatusSnapshot rebuilds the cheap database part of the snapshot and publishes it.
func (s *Server) refreshStatusSnapshot(ctx context.Context, probes *statusProbeResults) *statusSnapshot {
	s.status.rebuild.Lock()
	defer s.status.rebuild.Unlock()
	s.status.dirty.Store(false)
	snap := s.collectStatusSnapshot(ctx, probes)
	if snap == nil {
		s.status.dirty.Store(true)
		return nil
	}
	s.status.latest.Store(snap)
	s.broadcastStatusChange(snap.payload)
	return snap
}

// rebuildStatusIfDirty refreshes the cheap database part of the snapshot on the next read
// after a write changed it. The network probes stay in the background.
func (s *Server) rebuildStatusIfDirty(ctx context.Context) {
	if !s.status.dirty.Load() {
		return
	}
	s.status.rebuild.Lock()
	defer s.status.rebuild.Unlock()
	if !s.status.dirty.Load() {
		return
	}
	probes := s.status.probes.Load()
	if probes == nil {
		probes = new(statusProbeResults)
	}
	rebuildCtx, cancel := context.WithTimeout(ctx, statusRefreshEvery)
	defer cancel()
	s.status.dirty.Store(false)
	snap := s.collectStatusSnapshot(rebuildCtx, probes)
	if snap == nil {
		s.status.dirty.Store(true)
		return
	}
	s.status.latest.Store(snap)
	s.broadcastStatusChange(snap.payload)
}

func (s *Server) currentStatus() *statusSnapshot {
	if out := s.status.latest.Load(); out != nil {
		return out
	}
	return s.baseStatusSnapshot(new(statusProbeResults))
}

// prevSectionTime keeps the time of a retained section value, so a section that keeps its
// previous value also keeps its age.
func prevSectionTime(prev *statusSnapshot, key string, fallback time.Time) time.Time {
	if prev != nil {
		if at, ok := prev.sections[key]; ok && !at.IsZero() {
			return at
		}
	}
	return fallback
}

// prevInt keeps the previous snapshot value of a counter when its section fails.
func prevInt(prev *statusSnapshot, key string) int {
	if v, ok := prev.payload[key].(int); ok {
		return v
	}
	return 0
}

// prevPolicies keeps the previous policy list when the routing section fails.
func prevPolicies(prev *statusSnapshot) []router.PolicyView {
	if v, ok := prev.payload["policies"].([]router.PolicyView); ok {
		return v
	}
	return nil
}

// prevRuns keeps the previous run list when the run section fails.
func prevRuns(prev *statusSnapshot) []brain.Run {
	if v, ok := prev.payload["recent_runs"].([]brain.Run); ok {
		return v
	}
	return nil
}

func readStatusPayload(snapshot *statusSnapshot, full bool) map[string]any {
	p := maps.Clone(snapshot.payload)
	if full {
		p["generated_at"], p["stale_ms"] = snapshot.generated, max(int64(0), snapshot.statusSectionAge().Milliseconds())
		p["section_stale_ms"] = snapshot.statusSectionAges()
	} else {
		for _, field := range []string{"status_line", "tanks", "usage", "policies", "active_run_steps", "recent_runs", "subscription_runner"} {
			delete(p, field)
		}
	}
	return p
}

func (s *Server) buildStatusPayload(ctx context.Context, full bool) map[string]any {
	s.rebuildStatusIfDirty(ctx)
	return readStatusPayload(s.currentStatus(), full)
}

func (s *Server) statusPayloadForRequest(r *http.Request) map[string]any {
	s.rebuildStatusIfDirty(r.Context())
	snapshot := s.currentStatus()
	p := readStatusPayload(snapshot, true)
	q := r.URL.Query()
	if q.Get("all") == "true" {
		p["tanks"] = snapshot.allTanks
	}
	sid := firstNonEmptyStr(q.Get("session_id"), "default")
	p["timezone"] = s.rememberClientLocation(r, sid, "").String()
	p["context"] = nil
	if contexts := s.status.contexts.Load(); contexts != nil {
		if c, ok := (*contexts)[statusScope{sid, q.Get("project_id")}]; ok {
			p["context"] = c
		}
	}
	return p
}
