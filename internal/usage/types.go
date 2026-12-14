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
	ResetAt      *time.Time `json:"reset_at,omitempty"`
	LengthSec    int64      `json:"length_sec,omitempty"`
	ModelScope   string     `json:"model_scope,omitempty"`
}

// PlanQuota is the normalized, provider-independent quota reading for one subscription or flat-rate pool.
type PlanQuota struct {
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

// PoolMetadata describes human-facing labels and notes for a pool.
func PoolLabel(pool string) string {
	switch pool {
	case "google":
		return "Google AI Ultra"
	case "claude":
		return "Claude Subscription"
	case "chatgpt":
		return "ChatGPT / Codex"
	case "minimax":
		return "MiniMax Token Plan"
	case "opencode-go":
		return "OpenCode Go"
	default:
		return pool
	}
}

// PoolForModel maps a logical model name to its backing quota pool, or "" for metered/local models.
func PoolForModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(m, "sub/agy/"), strings.HasPrefix(m, "sub/google-ai-ultra/"):
		return "google"
	case strings.HasPrefix(m, "sub/claude/"):
		return "claude"
	case strings.HasPrefix(m, "sub/codex/"):
		return "chatgpt"
	case strings.HasPrefix(m, "minimax/"):
		return "minimax"
	case strings.HasPrefix(m, "opencode-go/"):
		return "opencode-go"
	default:
		return ""
	}
}

// QuotaNoteForModel returns optional clarifying metadata for shared-subset tanks.
func QuotaNoteForModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if strings.HasPrefix(m, "sub/google-ai-ultra/") {
		return "Shared subset of Google AI Ultra quota (lower than agy)"
	}
	return ""
}

// WindowApplies checks whether a model-scoped window governs the given logical model.
func WindowApplies(w QuotaWindow, model string) bool {
	if strings.TrimSpace(w.ModelScope) == "" {
		return true
	}
	re, err := regexp.Compile("(?i)" + w.ModelScope)
	if err != nil {
		return strings.Contains(strings.ToLower(model), strings.ToLower(w.ModelScope))
	}
	return re.MatchString(model)
}

// EffectiveForModel computes the binding remaining percentage, reset time, and applicable windows for a model.
func EffectiveForModel(plan PlanQuota, model string, now time.Time) (float64, *time.Time, []QuotaWindow) {
	if plan.LimitedUntil != nil && plan.LimitedUntil.After(now) {
		var matched []QuotaWindow
		for _, w := range plan.Windows {
			if WindowApplies(w, model) {
				matched = append(matched, w)
			}
		}
		return 0, plan.LimitedUntil, matched
	}
	var matched []QuotaWindow
	for _, w := range plan.Windows {
		if WindowApplies(w, model) {
			matched = append(matched, w)
		}
	}
	if len(matched) == 0 {
		matched = plan.Windows
	}
	if len(matched) == 0 {
		return plan.EffectiveRemainingPct, plan.NextResetAt, nil
	}
	minRem := 100.0
	var reset *time.Time
	for i := range matched {
		rem := clampPct(matched[i].RemainingPct)
		if rem < minRem || (rem == minRem && reset == nil && matched[i].ResetAt != nil) {
			minRem = rem
			if matched[i].ResetAt != nil {
				cp := *matched[i].ResetAt
				reset = &cp
			}
		}
	}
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
	if p.LimitedUntil != nil && p.LimitedUntil.After(now) {
		p.EffectiveRemainingPct = 0
		p.EffectiveUsedPct = 100
		cp := *p.LimitedUntil
		p.NextResetAt = &cp
		return
	}
	if len(p.Windows) == 0 {
		p.EffectiveRemainingPct = clampPct(p.EffectiveRemainingPct)
		p.EffectiveUsedPct = clampPct(100 - p.EffectiveRemainingPct)
		return
	}
	minRem := 100.0
	var nextReset *time.Time
	for i := range p.Windows {
		p.Windows[i].RemainingPct = clampPct(p.Windows[i].RemainingPct)
		p.Windows[i].UsedPct = clampPct(100 - p.Windows[i].RemainingPct)
		if p.Windows[i].RemainingPct < minRem {
			minRem = p.Windows[i].RemainingPct
			if p.Windows[i].ResetAt != nil {
				cp := *p.Windows[i].ResetAt
				nextReset = &cp
			} else {
				nextReset = nil
			}
		} else if p.Windows[i].RemainingPct == minRem && nextReset == nil && p.Windows[i].ResetAt != nil {
			cp := *p.Windows[i].ResetAt
			nextReset = &cp
		}
	}
	p.EffectiveRemainingPct = clampPct(minRem)
	p.EffectiveUsedPct = clampPct(100 - minRem)
	p.NextResetAt = nextReset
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
	// Preserve active reactive rate-limit override until it expires.
	if prev != nil && prev.LimitedUntil != nil && prev.LimitedUntil.After(now) {
		if next.LimitedUntil == nil || next.LimitedUntil.Before(*prev.LimitedUntil) {
			cp := *prev.LimitedUntil
			next.LimitedUntil = &cp
		}
	}

	if next.Status == StatusOK {
		cp := now.UTC()
		next.LastOKAt = &cp
		next.Stale = false
		next.Error = ""
		ComputeEffective(&next, now)
		return next
	}

	if next.Status == StatusUnconfigured {
		next.EffectiveRemainingPct = 100
		next.EffectiveUsedPct = 0
		return next
	}

	// On parse_error or transient stale failure, retain the last good windows marked stale.
	if prev != nil && len(prev.Windows) > 0 {
		next.Windows = append([]QuotaWindow(nil), prev.Windows...)
		if next.Plan == "" {
			next.Plan = prev.Plan
		}
		if prev.LastOKAt != nil {
			cp := *prev.LastOKAt
			next.LastOKAt = &cp
		}
		next.Stale = true
		if next.Status != StatusParseError {
			next.Status = StatusStale
		}
		ComputeEffective(&next, now)
		return next
	}

	// No prior good reading exists yet: keep headroom non-blocking unless reactively rate-limited.
	next.EffectiveRemainingPct = 100
	next.EffectiveUsedPct = 0
	if next.LimitedUntil != nil && next.LimitedUntil.After(now) {
		ComputeEffective(&next, now)
	}
	if prev != nil && prev.LastOKAt != nil && now.Sub(*prev.LastOKAt) > staleAfter {
		next.Stale = true
	}
	return next
}

var quotaErrorRe = regexp.MustCompile(`(?i)(\b429\b|rate[ _-]?limit|usage[ _-]?limit|quota[ _-]?(exceeded|exhausted|reached)|too many requests|hit your limit|out of extra usage|weekly limit|5h limit|token plan.*(exceeded|exhausted))`)

// IsQuotaError detects rate-limit and quota-exhaustion errors from live LLM or CLI responses.
func IsQuotaError(errText string) bool {
	return quotaErrorRe.MatchString(errText)
}

var (
	resetISOInErrRe = regexp.MustCompile(`(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))`)
	resetInDurRe    = regexp.MustCompile(`(?i)(?:try again in|retry after|resets? in)\s+(?:(\d+)\s*h(?:ours?)?)?\s*(?:(\d+)\s*m(?:in(?:ute)?s?)?)?\s*(?:(\d+)\s*s(?:ec(?:ond)?s?)?)?`)
)

// LimitedUntilFrom extracts a reset timestamp from a rate-limit error message, falling back to now + 1h.
func LimitedUntilFrom(errText string, now time.Time) time.Time {
	fallback := now.UTC().Add(time.Hour)
	if m := resetISOInErrRe.FindStringSubmatch(errText); len(m) == 2 {
		if ts, err := time.Parse(time.RFC3339, m[1]); err == nil && ts.After(now) {
			return ts.UTC()
		}
	}
	if m := resetInDurRe.FindStringSubmatch(errText); len(m) == 4 {
		var d time.Duration
		if m[1] != "" {
			var h int
			_, _ = fmt.Sscanf(m[1], "%d", &h)
			d += time.Duration(h) * time.Hour
		}
		if m[2] != "" {
			var mins int
			_, _ = fmt.Sscanf(m[2], "%d", &mins)
			d += time.Duration(mins) * time.Minute
		}
		if m[3] != "" {
			var secs int
			_, _ = fmt.Sscanf(m[3], "%d", &secs)
			d += time.Duration(secs) * time.Second
		}
		if d > 0 {
			return now.UTC().Add(d)
		}
	}
	return fallback
}

func clampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}

func parseFlexibleTimestamp(v any) *time.Time {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, s); err == nil {
				u := t.UTC()
				return &u
			}
		}
	case float64:
		if x <= 0 || math.IsNaN(x) || math.IsInf(x, 0) {
			return nil
		}
		var u time.Time
		if x > 1e12 {
			u = time.UnixMilli(int64(x)).UTC()
		} else {
			u = time.Unix(int64(x), 0).UTC()
		}
		return &u
	case int64:
		if x <= 0 {
			return nil
		}
		var u time.Time
		if x > 1e12 {
			u = time.UnixMilli(x).UTC()
		} else {
			u = time.Unix(x, 0).UTC()
		}
		return &u
	}
	return nil
}
