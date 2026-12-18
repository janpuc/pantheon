package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
)

const (
	MythKindModelUpgrade  = "model_upgrade"
	MythKindRuleCandidate = "rule_candidate"
	MythKindSpaceLink     = "space_link"

	mythPendingKey = "myth_discovery_pending"
	mythLatestKey  = "myth_discovery_latest"
	mythSeenKey    = "myth_discovery_seen"
	mythSeenLimit  = 64
	mythLookback   = 14 * 24 * time.Hour
)

// MythDiscovery is at most one high-signal finding tucked into the next Morning Reveal.
type MythDiscovery struct {
	Title           string `json:"title"`
	Kind            string `json:"kind"`
	Summary         string `json:"summary"`
	Evidence        string `json:"evidence"`
	SuggestedAction string `json:"suggested_action"`
}

// Key returns the stable deduplication key for a discovery.
func (d MythDiscovery) Key() string {
	return strings.ToLower(strings.TrimSpace(d.Kind)) + "|" + strings.ToLower(strings.TrimSpace(d.Title))
}

// Render formats a discovery for the Morning Reveal string field.
func (d MythDiscovery) Render() string {
	title := strings.TrimSpace(d.Title)
	summary := strings.TrimSpace(d.Summary)
	if title == "" {
		return summary
	}
	if summary == "" {
		return title
	}
	return title + ": " + summary
}

// ScoutMyth inspects scoreboard statistics, honest friction metrics, and live Spaces to
// produce at most one high-signal discovery. It uses the background_allowed self purpose
// and performs zero work when the pool quota reading is unknown or unhealthy.
func (m *Manager) ScoutMyth(ctx context.Context) (*MythDiscovery, error) {
	if m.Brain == nil || m.Brain.Store == nil {
		return nil, fmt.Errorf("brain store is not configured")
	}
	if m.Router == nil {
		return nil, nil
	}
	model, err := m.resolveBackgroundModel(ctx, "self", "")
	if err != nil {
		return nil, nil
	}
	pool := strings.ToLower(strings.TrimSpace(m.Router.PoolForModel(model)))
	q, ok := m.Router.LookupQuota(pool)
	if !ok || q.Status != usage.StatusOK || q.Stale {
		return nil, nil
	}
	candidates, err := m.mythCandidates(ctx)
	if err != nil {
		return nil, err
	}
	seen := m.loadMythSeen(ctx)
	pending := m.loadMythPending(ctx)
	for i := range candidates {
		candidate := candidates[i]
		if strings.TrimSpace(candidate.Title) == "" || strings.TrimSpace(candidate.Kind) == "" {
			continue
		}
		if seen[candidate.Key()] {
			continue
		}
		if pending != nil && pending.Key() == candidate.Key() {
			continue
		}
		raw, err := json.Marshal(candidate)
		if err != nil {
			return nil, err
		}
		if err := m.Brain.Store.SetMeta(ctx, mythPendingKey, string(raw)); err != nil {
			return nil, err
		}
		if err := m.Brain.Store.SetMeta(ctx, mythLatestKey, candidate.Render()); err != nil {
			return nil, err
		}
		out := candidate
		return &out, nil
	}
	return nil, nil
}

func (m *Manager) mythCandidates(ctx context.Context) ([]MythDiscovery, error) {
	var out []MythDiscovery
	if scoreboard, err := m.Brain.Store.ListScoreboard(ctx); err == nil {
		if d, ok := m.mythModelUpgrade(ctx, scoreboard); ok {
			out = append(out, d)
		}
	}
	if report, err := m.Brain.Store.EvaluateFriction(ctx, time.Now().UTC().Add(-mythLookback)); err == nil {
		out = append(out, mythFrictionCandidates(report)...)
	}
	if projects, err := m.Brain.Store.ListProjects(ctx); err == nil {
		if d, ok := mythSpaceLink(projects); ok {
			out = append(out, d)
		}
	}
	return out, nil
}

func (m *Manager) mythModelUpgrade(ctx context.Context, rows []brain.ScoreboardRow) (MythDiscovery, bool) {
	var eligible []brain.ScoreboardRow
	for _, row := range rows {
		if row.Runs <= 0 || row.Passes <= 0 || row.PassRate < 0.8 {
			continue
		}
		eligible = append(eligible, row)
	}
	if len(eligible) == 0 {
		return MythDiscovery{}, false
	}
	sort.SliceStable(eligible, func(i, j int) bool {
		a, b := eligible[i], eligible[j]
		if a.PassRate != b.PassRate {
			return a.PassRate > b.PassRate
		}
		if a.AvgSteps != b.AvgSteps {
			return a.AvgSteps < b.AvgSteps
		}
		if a.AvgTokPerSec != b.AvgTokPerSec {
			return a.AvgTokPerSec > b.AvgTokPerSec
		}
		return a.Model < b.Model
	})
	best := eligible[0]
	primary := ""
	if m.Router != nil {
		if role := router.Role(best.Role); router.ValidWorkRole(role) {
			if dec := m.Router.ResolveRole(ctx, role, "", "", ""); strings.TrimSpace(dec.Model) != "" {
				primary = strings.TrimSpace(dec.Model)
			}
		}
	}
	summary := fmt.Sprintf("%s scored a %.0f%% pass rate over %d runs on the Pantheon scoreboard.", best.Model, best.PassRate*100, best.Runs)
	if primary != "" && !strings.EqualFold(primary, best.Model) {
		summary += fmt.Sprintf(" The configured %s primary is %s.", best.Role, primary)
	}
	evidence := fmt.Sprintf("role=%s runs=%d passes=%d avg_steps=%.1f avg_tok_per_sec=%.1f actual_spend_usd=%.4f list_value_usd=%.4f savings_usd=%.4f",
		best.Role, best.Runs, best.Passes, best.AvgSteps, best.AvgTokPerSec, best.ActualSpendUSD, best.ListValueUSD, best.SavingsUSD)
	title := "Model upgrade candidate: " + best.Model
	action := fmt.Sprintf("Confirm %s for %s on the sealed Pantheon versus Pi bench before promoting it.", best.Model, firstNonEmpty(best.Role, "code"))
	return MythDiscovery{Title: title, Kind: MythKindModelUpgrade, Summary: summary, Evidence: evidence, SuggestedAction: action}, true
}

func mythFrictionCandidates(report brain.FrictionReport) []MythDiscovery {
	var out []MythDiscovery
	if report.RepeatedCorrections > 0 {
		out = append(out, MythDiscovery{
			Title:           "Checked rule candidate: repeated corrections",
			Kind:            MythKindRuleCandidate,
			Summary:         fmt.Sprintf("%d Space correction categories graduated or overrode rules at least twice.", report.RepeatedCorrections),
			Evidence:        fmt.Sprintf("repeated_corrections=%d guard_refusals=%d opaque_stalls=%d", report.RepeatedCorrections, report.GuardRefusals, report.OpaqueStalls),
			SuggestedAction: "Graduate one executable checked rule for the repeated correction category with instant undo.",
		})
	}
	if report.GuardRefusals > 0 {
		out = append(out, MythDiscovery{
			Title:           "Checked rule candidate: guard refusals",
			Kind:            MythKindRuleCandidate,
			Summary:         fmt.Sprintf("The hard-deny guard refused %d commands.", report.GuardRefusals),
			Evidence:        fmt.Sprintf("guard_refusals=%d repeated_corrections=%d", report.GuardRefusals, report.RepeatedCorrections),
			SuggestedAction: "Add a focused checked rule or workflow guard so repeated refusals become a clear preflight check.",
		})
	}
	if report.OpaqueStalls > 0 {
		out = append(out, MythDiscovery{
			Title:           "Checked rule candidate: opaque stalls",
			Kind:            MythKindRuleCandidate,
			Summary:         fmt.Sprintf("%d Agents stalled without a clear wait reason.", report.OpaqueStalls),
			Evidence:        fmt.Sprintf("opaque_stalls=%d liveness_questions=%d", report.OpaqueStalls, report.LivenessQuestions),
			SuggestedAction: "Add a named wait reason or lease checkpoint rule for the stalled workflow.",
		})
	}
	if report.LivenessQuestions > 0 {
		out = append(out, MythDiscovery{
			Title:           "Workflow guide candidate: liveness questions",
			Kind:            MythKindRuleCandidate,
			Summary:         fmt.Sprintf("Jan asked %d liveness questions about background work.", report.LivenessQuestions),
			Evidence:        fmt.Sprintf("liveness_questions=%d relay_pastes=%d rubber_stamp_acks=%d", report.LivenessQuestions, report.RelayPastes, report.RubberStampAcks),
			SuggestedAction: "Add a one-line mirror or progress rule so waiting periods stay visibly alive.",
		})
	}
	if report.RelayPastes > 0 {
		out = append(out, MythDiscovery{
			Title:           "Workflow guide candidate: relay pastes",
			Kind:            MythKindRuleCandidate,
			Summary:         fmt.Sprintf("Jan relayed %d pasted messages between Spaces.", report.RelayPastes),
			Evidence:        fmt.Sprintf("relay_pastes=%d liveness_questions=%d", report.RelayPastes, report.LivenessQuestions),
			SuggestedAction: "Use fork across Spaces and retain the shared decision as a Brain claim instead of pasting.",
		})
	}
	if report.RubberStampAcks > 0 {
		out = append(out, MythDiscovery{
			Title:           "Workflow guide candidate: rubber stamp acks",
			Kind:            MythKindRuleCandidate,
			Summary:         fmt.Sprintf("Jan sent %d short approval acknowledgements for trivial decisions.", report.RubberStampAcks),
			Evidence:        fmt.Sprintf("rubber_stamp_acks=%d", report.RubberStampAcks),
			SuggestedAction: "Remove the repeated approval prompt and keep only irreversible actions behind Blocked items.",
		})
	}
	return out
}

func mythSpaceLink(projects []brain.Project) (MythDiscovery, bool) {
	live := make([]brain.Project, 0, len(projects))
	for _, p := range projects {
		if p.Stage == brain.StageLive {
			live = append(live, p)
		}
	}
	if len(live) < 2 {
		return MythDiscovery{}, false
	}
	sort.SliceStable(live, func(i, j int) bool { return live[i].ID < live[j].ID })
	for i := 0; i < len(live); i++ {
		leftTokens := mythTokenSet(live[i])
		for j := i + 1; j < len(live); j++ {
			rightTokens := mythTokenSet(live[j])
			var shared []string
			for token := range leftTokens {
				if rightTokens[token] {
					shared = append(shared, token)
				}
			}
			if len(shared) == 0 {
				continue
			}
			sort.Strings(shared)
			token := shared[0]
			leftName := firstNonEmpty(strings.TrimSpace(live[i].Name), live[i].ID)
			rightName := firstNonEmpty(strings.TrimSpace(live[j].Name), live[j].ID)
			title := fmt.Sprintf("Space link: %s and %s", leftName, rightName)
			summary := fmt.Sprintf("%s and %s are both live and connect through %q.", leftName, rightName, token)
			evidence := fmt.Sprintf("left=%s stage=%s right=%s stage=%s shared=%s", live[i].ID, live[i].Stage, live[j].ID, live[j].Stage, strings.Join(shared, ","))
			action := fmt.Sprintf("Open a shared Brain claim or fork an Agent between %s and %s.", live[i].ID, live[j].ID)
			return MythDiscovery{Title: title, Kind: MythKindSpaceLink, Summary: summary, Evidence: evidence, SuggestedAction: action}, true
		}
	}
	return MythDiscovery{}, false
}

var mythStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "space": true, "app": true,
	"service": true, "repo": true, "main": true, "com": true, "http": true, "https": true,
}

func mythTokenSet(p brain.Project) map[string]bool {
	var parts []string
	parts = append(parts, p.ID, p.Name, p.RepoURL)
	for _, repo := range p.Manifest.Repos {
		parts = append(parts, repo.Name, repo.URL)
	}
	if p.Resume != nil {
		parts = append(parts, p.Resume.CurrentState, p.Resume.NextSuggestedAction)
	}
	out := map[string]bool{}
	for _, part := range parts {
		var current strings.Builder
		flush := func() {
			token := strings.ToLower(current.String())
			current.Reset()
			if len(token) >= 3 && !mythStopWords[token] {
				out[token] = true
			}
		}
		for _, r := range part {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
				current.WriteRune(r)
			} else {
				flush()
			}
		}
		flush()
	}
	return out
}

func (m *Manager) loadMythPending(ctx context.Context) *MythDiscovery {
	raw, err := m.Brain.Store.GetMeta(ctx, mythPendingKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	var discovery MythDiscovery
	if json.Unmarshal([]byte(raw), &discovery) != nil || strings.TrimSpace(discovery.Title) == "" {
		return nil
	}
	return &discovery
}

func (m *Manager) loadMythSeen(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	raw, err := m.Brain.Store.GetMeta(ctx, mythSeenKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return out
	}
	var keys []string
	if json.Unmarshal([]byte(raw), &keys) != nil {
		return out
	}
	for _, key := range keys {
		if strings.TrimSpace(key) != "" {
			out[key] = true
		}
	}
	return out
}

func (m *Manager) markMythSeen(ctx context.Context, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	seen := m.loadMythSeen(ctx)
	if seen[key] {
		return nil
	}
	seen[key] = true
	keys := make([]string, 0, len(seen))
	for existing := range seen {
		keys = append(keys, existing)
	}
	sort.Strings(keys)
	if len(keys) > mythSeenLimit {
		keys = keys[len(keys)-mythSeenLimit:]
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	return m.Brain.Store.SetMeta(ctx, mythSeenKey, string(raw))
}

func claimMythFromMeta(meta map[string]string) (string, *MythDiscovery, map[string]string) {
	updates := map[string]string{}
	seen := map[string]bool{}
	if rawSeen := strings.TrimSpace(meta[mythSeenKey]); rawSeen != "" {
		var keys []string
		if json.Unmarshal([]byte(rawSeen), &keys) == nil {
			for _, k := range keys {
				if strings.TrimSpace(k) != "" {
					seen[k] = true
				}
			}
		}
	}
	if rawPending := strings.TrimSpace(meta[mythPendingKey]); rawPending != "" {
		var pending MythDiscovery
		if json.Unmarshal([]byte(rawPending), &pending) == nil && strings.TrimSpace(pending.Title) != "" {
			updates[mythPendingKey] = ""
			updates[mythLatestKey] = ""
			key := strings.TrimSpace(pending.Key())
			if key != "" && seen[key] {
				return "", nil, updates
			}
			if key != "" {
				seen[key] = true
				keys := make([]string, 0, len(seen))
				for existing := range seen {
					keys = append(keys, existing)
				}
				sort.Strings(keys)
				if len(keys) > mythSeenLimit {
					keys = keys[len(keys)-mythSeenLimit:]
				}
				if b, err := json.Marshal(keys); err == nil {
					updates[mythSeenKey] = string(b)
				}
			}
			out := pending
			return pending.Render(), &out, updates
		}
	}
	if rendered := strings.TrimSpace(meta[mythLatestKey]); rendered != "" {
		updates[mythLatestKey] = ""
		return rendered, nil, updates
	}
	return "", nil, updates
}

func (m *Manager) consumeMythDiscovery(ctx context.Context) (string, *MythDiscovery) {
	var rendered string
	var myth *MythDiscovery
	_, err := m.Brain.Store.MutateMetaAndAppendOrderedEvent(ctx, []string{mythPendingKey, mythLatestKey, mythSeenKey},
		func(meta map[string]string) (map[string]string, brain.OrderedEventInput, error) {
			r, d, updates := claimMythFromMeta(meta)
			rendered, myth = r, d
			return updates, brain.OrderedEventInput{Kind: brain.EventUsageUpdated, Data: json.RawMessage(`{"myth_consumed":true}`)}, nil
		})
	if err != nil {
		return "", nil
	}
	return rendered, myth
}

func (m *Manager) appendRevealWithAtomicMyth(ctx context.Context, spaceID string, reveal *MorningReveal) error {
	_, err := m.Brain.Store.MutateMetaAndAppendOrderedEvent(ctx, []string{mythPendingKey, mythLatestKey, mythSeenKey},
		func(meta map[string]string) (map[string]string, brain.OrderedEventInput, error) {
			r, d, updates := claimMythFromMeta(meta)
			reveal.MythDiscovery = r
			reveal.Myth = d
			reveal.GeneratedAt = time.Now().UTC()
			reveal.Summary = morningRevealSummary(reveal)
			raw, err := json.Marshal(reveal)
			if err != nil {
				return nil, brain.OrderedEventInput{}, err
			}
			return updates, brain.OrderedEventInput{
				SpaceID: spaceID, Kind: brain.EventMsgReveal, Data: raw,
			}, nil
		})
	return err
}
