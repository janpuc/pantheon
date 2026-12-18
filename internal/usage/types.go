package usage

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

// QuotaStatus reports the health of a single provider quota probe.
type QuotaStatus string

const (
	StatusOK           QuotaStatus = "ok"
	StatusStale        QuotaStatus = "stale"
	StatusParseError   QuotaStatus = "parse_error"
	StatusUnconfigured QuotaStatus = "unconfigured"
)

// QuotaWindow captures one rolling or periodic rate-limit bucket (for example 5h, week, or month).
type QuotaWindow struct {
	Label        string     `json:"label"`
	RemainingPct float64    `json:"remaining_pct"`
	UsedPct      float64    `json:"used_pct"`
	ResetAt      *time.Time `json:"reset_at"`
	ResetStatus  string     `json:"reset_status"`
	DisplayLabel string     `json:"display_label"`
	LengthSec    int64      `json:"length_sec,omitempty"`
	ModelScope   string     `json:"model_scope,omitempty"`
}

// PlanQuota is the normalized, provider-independent quota reading for one subscription or flat-rate pool.
type PlanQuota struct {
	LeftPct               int           `json:"left_pct"`
	ResetAt               *time.Time    `json:"reset_at"`
	Roles                 []string      `json:"roles"`
	Active                bool          `json:"active"`
	BurnPctPerHour        *float64      `json:"burn_pct_per_hour"`
	EmptyAt               *time.Time    `json:"empty_at"`
	Pool                  string        `json:"pool"`
	Label                 string        `json:"label"`
	Plan                  string        `json:"plan,omitempty"`
	Windows               []QuotaWindow `json:"windows,omitempty"`
	EffectiveRemainingPct float64       `json:"effective_remaining_pct"`
	EffectiveUsedPct      float64       `json:"effective_used_pct"`
	NextResetAt           *time.Time    `json:"next_reset_at,omitempty"`
	Status                QuotaStatus   `json:"status"`
	Stale                 bool          `json:"stale,omitempty"`
	LastOKAt              *time.Time    `json:"last_ok_at,omitempty"`
	CheckedAt             time.Time     `json:"checked_at"`
	LimitedUntil          *time.Time    `json:"limited_until,omitempty"`
	Error                 string        `json:"error,omitempty"`
}

var (
	poolLabels = map[string]string{
		"google":            "Google AI Ultra",
		"google-gemini":     "Google AI Ultra (agy), Gemini",
		"google-claude-gpt": "Google AI Ultra (agy), Claude and GPT",
		"google-ai-ultra":   "Google AI Ultra (Pi per-user)",
		"claude":            "Claude",
		"chatgpt":           "ChatGPT",
		"alibaba":           "Alibaba Token Plan",
		"minimax":           "MiniMax Token Plan",
		"opencode-go":       "OpenCode Go",
	}
	quotaErrorRe    = regexp.MustCompile(`(?i)(\b429\b|rate[ _-]?limit|usage[ _-]?limit|quota[ _-]?(exceeded|exhausted|reached)|too many requests|hit your limit|out of extra usage|weekly limit|5h limit|token plan.*(exceeded|exhausted))`)
	resetISOInErrRe = regexp.MustCompile(`(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))`)
	resetInDurRe    = regexp.MustCompile(`(?i)(?:try again in|retry after|resets? in)\s+(?:(\d+)\s*h(?:ours?)?)?\s*(?:(\d+)\s*m(?:in(?:ute)?s?)?)?\s*(?:(\d+)\s*s(?:ec(?:ond)?s?)?)?`)
)

// PoolLabel returns the human-facing label for a pool.
func PoolLabel(pool string) string {
	if label, ok := poolLabels[pool]; ok {
		return label
	}
	return pool
}

// PoolForModel maps a logical model name to its backing quota pool, or "" for metered/local models.
func PoolForModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if strings.HasPrefix(m, "sub/google-ai-ultra/") {
		return "google-ai-ultra"
	}
	if strings.HasPrefix(m, "sub/agy/") {
		family := m[strings.LastIndex(m, "/")+1:]
		switch agyScopeRe.FindString(family) {
		case "gemini":
			return "google-gemini"
		case "claude", "gpt":
			return "google-claude-gpt"
		}
	}
	for _, entry := range [][2]string{
		{"sub/agy/", "google"}, {"sub/claude/", "claude"},
		{"sub/codex/", "chatgpt"}, {"alibaba/", "alibaba"}, {"minimax/", "minimax"}, {"opencode-go/", "opencode-go"},
	} {
		if strings.HasPrefix(m, entry[0]) {
			return entry[1]
		}
	}
	return ""
}

// QuotaNoteForModel returns optional clarifying metadata for a model's quota pool.
func QuotaNoteForModel(string) string { return "" }

// WindowApplies checks whether a model-scoped window governs the given logical model.
func WindowApplies(w QuotaWindow, model string) bool {
	if strings.TrimSpace(w.ModelScope) == "" {
		return true
	}
	if re, err := regexp.Compile("(?i)" + w.ModelScope); err == nil {
		return re.MatchString(model)
	}
	return strings.Contains(strings.ToLower(model), strings.ToLower(w.ModelScope))
}

func cloneTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

func minWindowRemaining(windows []QuotaWindow, normalize bool) (float64, *time.Time) {
	minRem := 100.0
	var reset *time.Time
	for i := range windows {
		rem := clampPct(windows[i].RemainingPct)
		if normalize {
			windows[i].RemainingPct, windows[i].UsedPct = rem, clampPct(100-rem)
		}
		if rem < minRem {
			minRem, reset = rem, cloneTime(windows[i].ResetAt)
		} else if rem == minRem && reset == nil && windows[i].ResetAt != nil {
			reset = cloneTime(windows[i].ResetAt)
		}
	}
	return clampPct(minRem), reset
}

// EffectiveForModel computes the binding remaining percentage, reset time, and applicable windows for a model.
func EffectiveForModel(plan PlanQuota, model string, now time.Time) (float64, *time.Time, []QuotaWindow) {
	var matched []QuotaWindow
	for _, w := range plan.Windows {
		if WindowApplies(w, model) {
			matched = append(matched, w)
		}
	}
	if plan.LimitedUntil != nil && plan.LimitedUntil.After(now) {
		return 0, plan.LimitedUntil, matched
	}
	if len(matched) == 0 {
		if len(plan.Windows) > 0 {
			return 100, nil, nil
		}
		return plan.EffectiveRemainingPct, plan.NextResetAt, nil
	}
	minRem, reset := minWindowRemaining(matched, false)
	return minRem, reset, matched
}

// ComputeEffective derives the overall binding remaining/used percentages and next reset from windows.
func ComputeEffective(p *PlanQuota, now time.Time) {
	if p == nil {
		return
	}
	if p.Label == "" {
		p.Label = PoolLabel(p.Pool)
	}
	defer func() {
		p.LeftPct, p.ResetAt = int(p.EffectiveRemainingPct), p.NextResetAt
		if p.Roles == nil {
			p.Roles = []string{}
		}
	}()
	for i := range p.Windows {
		p.Windows[i].DisplayLabel = WindowLabel(p.Pool, p.Windows[i])
		p.Windows[i].ResetStatus = "known"
		if p.Windows[i].ResetAt == nil {
			p.Windows[i].ResetStatus = "unknown"
		}
	}
	if p.LimitedUntil != nil && p.LimitedUntil.After(now) {
		p.EffectiveRemainingPct, p.EffectiveUsedPct, p.NextResetAt = 0, 100, cloneTime(p.LimitedUntil)
		return
	}
	if len(p.Windows) == 0 {
		p.EffectiveRemainingPct = clampPct(p.EffectiveRemainingPct)
		p.EffectiveUsedPct = clampPct(100 - p.EffectiveRemainingPct)
		return
	}
	minRem, nextReset := minWindowRemaining(p.Windows, true)
	p.EffectiveRemainingPct, p.EffectiveUsedPct, p.NextResetAt = minRem, clampPct(100-minRem), nextReset
}

// MergePlanQuota merges a new probe reading with the previous good reading so schema drift never drops known headroom.
func MergePlanQuota(prev *PlanQuota, next PlanQuota, now time.Time, staleAfter time.Duration) PlanQuota {
	if staleAfter <= 0 {
		staleAfter = 20 * time.Minute
	}
	next.CheckedAt = now.UTC()
	if next.Label == "" {
		next.Label = PoolLabel(next.Pool)
	}
	if prev != nil && prev.LimitedUntil != nil && prev.LimitedUntil.After(now) && (next.LimitedUntil == nil || next.LimitedUntil.Before(*prev.LimitedUntil)) {
		next.LimitedUntil = cloneTime(prev.LimitedUntil)
	}
	if next.Status == StatusOK {
		t := now.UTC()
		next.LastOKAt, next.Stale, next.Error = &t, false, ""
		ComputeEffective(&next, now)
		return next
	}
	if next.Status == StatusUnconfigured {
		next.EffectiveRemainingPct, next.EffectiveUsedPct = 100, 0
		return next
	}
	if prev != nil && len(prev.Windows) > 0 {
		next.Windows = append([]QuotaWindow(nil), prev.Windows...)
		if next.Plan == "" {
			next.Plan = prev.Plan
		}
		next.LastOKAt, next.Stale = cloneTime(prev.LastOKAt), true
		if next.Status != StatusParseError {
			next.Status = StatusStale
		}
		ComputeEffective(&next, now)
		return next
	}
	next.EffectiveRemainingPct, next.EffectiveUsedPct = 100, 0
	if next.LimitedUntil != nil && next.LimitedUntil.After(now) {
		ComputeEffective(&next, now)
	}
	if prev != nil && prev.LastOKAt != nil && now.Sub(*prev.LastOKAt) > staleAfter {
		next.Stale = true
	}
	return next
}

// IsQuotaError detects rate-limit and quota-exhaustion errors from live LLM or CLI responses.
func IsQuotaError(errText string) bool { return quotaErrorRe.MatchString(errText) }

// LimitedUntilFrom extracts a reset timestamp from a rate-limit error message, falling back to now + 1h.
func LimitedUntilFrom(errText string, now time.Time) time.Time {
	if m := resetISOInErrRe.FindStringSubmatch(errText); len(m) == 2 {
		if ts, err := time.Parse(time.RFC3339, m[1]); err == nil && ts.After(now) {
			return ts.UTC()
		}
	}
	if m := resetInDurRe.FindStringSubmatch(errText); len(m) == 4 {
		var d time.Duration
		for i, u := range [3]time.Duration{time.Hour, time.Minute, time.Second} {
			if m[i+1] != "" {
				var n int
				_, _ = fmt.Sscanf(m[i+1], "%d", &n)
				d += time.Duration(n) * u
			}
		}
		if d > 0 {
			return now.UTC().Add(d)
		}
	}
	return now.UTC().Add(time.Hour)
}

func clampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}

func unixToTime(v int64) *time.Time {
	if v <= 0 {
		return nil
	}
	u := time.Unix(v, 0).UTC()
	if v > 1e12 {
		u = time.UnixMilli(v).UTC()
	}
	return &u
}

func parseFlexibleTimestamp(v any) *time.Time {
	switch x := v.(type) {
	case string:
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, strings.TrimSpace(x)); err == nil {
				u := t.UTC()
				return &u
			}
		}
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			return unixToTime(int64(x))
		}
	case int64:
		return unixToTime(x)
	}
	return nil
}
