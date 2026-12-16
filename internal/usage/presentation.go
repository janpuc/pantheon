package usage

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"
)

// SortPools orders quota pools by their effective remaining percentage and then by ID.
func SortPools(pools []PlanQuota) {
	slices.SortFunc(pools, func(a, b PlanQuota) int {
		if n := cmp.Compare(a.EffectiveRemainingPct, b.EffectiveRemainingPct); n != 0 {
			return n
		}
		return cmp.Compare(a.Pool, b.Pool)
	})
}

// LegacyGooglePool is the aggregate Google pool that older runners report and that
// model aliases without a recognized family still resolve to.
const LegacyGooglePool = "google"

func splitGoogleQuota(q PlanQuota, now time.Time) map[string]PlanQuota {
	out := make(map[string]PlanQuota, 3)
	aggregate := q
	aggregate.Pool, aggregate.Label, aggregate.Windows = LegacyGooglePool, PoolLabel(LegacyGooglePool), nil
	for _, w := range q.Windows {
		w.ModelScope = ""
		aggregate.Windows = append(aggregate.Windows, w)
	}
	for _, pool := range []string{"google-gemini", "google-claude-gpt"} {
		bucket := q
		bucket.Pool, bucket.Label, bucket.Windows = pool, PoolLabel(pool), nil
		for _, w := range q.Windows {
			scope := strings.ToLower(strings.TrimSpace(w.ModelScope))
			matches := (pool == "google-gemini" && strings.Contains(scope, "gemini")) ||
				(pool == "google-claude-gpt" && (strings.Contains(scope, "claude") || strings.Contains(scope, "gpt")))
			if !matches && scope != "" {
				continue
			}
			w.ModelScope = ""
			bucket.Windows = append(bucket.Windows, w)
		}
		if len(bucket.Windows) == 0 && q.Status == StatusOK {
			bucket.Status, bucket.Error = StatusParseError, "Probe did not report this bucket"
		}
		ComputeEffective(&bucket, now)
		out[pool] = bucket
	}
	ComputeEffective(&aggregate, now)
	out[LegacyGooglePool] = aggregate
	return out
}

// mergeGoogleBuckets builds the aggregate Google pool from split bucket readings so an
// alias without a recognized family still receives a quota update when a runner only
// reports the per-family buckets.
func mergeGoogleBuckets(now time.Time, buckets ...PlanQuota) (PlanQuota, bool) {
	agg := PlanQuota{Pool: LegacyGooglePool, Label: PoolLabel(LegacyGooglePool), Status: StatusUnconfigured}
	byLabel := map[string]QuotaWindow{}
	found := false
	for _, b := range buckets {
		if b.Pool == "" || b.Status == StatusUnconfigured {
			continue
		}
		found = true
		if b.Status == StatusOK {
			agg.Status = StatusOK
		} else if agg.Status != StatusOK {
			agg.Status = b.Status
		}
		for _, w := range b.Windows {
			w.ModelScope = ""
			if prev, ok := byLabel[w.Label]; !ok || w.RemainingPct < prev.RemainingPct {
				byLabel[w.Label] = w
			}
		}
	}
	if !found {
		return agg, false
	}
	for _, w := range byLabel {
		agg.Windows = append(agg.Windows, w)
	}
	slices.SortFunc(agg.Windows, func(a, b QuotaWindow) int { return strings.Compare(a.Label, b.Label) })
	ComputeEffective(&agg, now)
	return agg, true
}

// LimitingWindow selects the binding window, preferring a known reset on a tie.
func LimitingWindow(windows []QuotaWindow) (QuotaWindow, bool) {
	var best QuotaWindow
	for i, w := range windows {
		if i == 0 || w.RemainingPct < best.RemainingPct || (w.RemainingPct == best.RemainingPct && best.ResetAt == nil && w.ResetAt != nil) {
			best = w
		}
	}
	return best, len(windows) > 0
}

// WindowLabel names the window in plain words without exposing model matching patterns.
func WindowLabel(pool string, window QuotaWindow) string {
	suffix := ""
	switch pool {
	case "google-gemini":
		suffix = "Gemini models"
	case "google-claude-gpt":
		suffix = "Claude and GPT models"
	default:
		switch scope := strings.ToLower(strings.TrimSpace(window.ModelScope)); scope {
		case "fable", "opus", "sonnet", "haiku":
			suffix = strings.ToUpper(scope[:1]) + scope[1:] + " only"
		case "":
		default:
			suffix = "Selected models only"
		}
	}
	if suffix == "" {
		return window.Label
	}
	return window.Label + ", " + suffix
}

type quotaSample struct {
	at     time.Time
	window QuotaWindow
}

func sampleBurn(samples []quotaSample, window QuotaWindow, now time.Time) (*float64, *time.Time) {
	if window.ResetAt == nil || !window.ResetAt.After(now) || len(samples) < 2 {
		return nil, nil
	}
	latest := samples[len(samples)-1]
	if !sameWindow(latest.window, window) {
		return nil, nil
	}
	oldest := latest
	for i := len(samples) - 2; i >= 0; i-- {
		s := samples[i]
		if s.at.Before(now.Add(-time.Hour)) || !sameWindow(s.window, window) || s.window.RemainingPct < oldest.window.RemainingPct {
			break
		}
		oldest = s
	}
	if delta := latest.at.Sub(oldest.at).Hours(); delta > 0 {
		burn := (oldest.window.RemainingPct - latest.window.RemainingPct) / delta
		if burn > 0 {
			toEmpty := window.RemainingPct / burn
			var emptyAt *time.Time
			if toEmpty < window.ResetAt.Sub(latest.at).Hours() {
				t := latest.at.Add(time.Duration(toEmpty * float64(time.Hour)))
				emptyAt = &t
			}
			rate := math.Round(burn*100) / 100
			return &rate, emptyAt
		}
		zero := 0.0
		return &zero, nil
	}
	return nil, nil
}

func sameWindow(a, b QuotaWindow) bool {
	return a.Label == b.Label && a.ModelScope == b.ModelScope && a.ResetAt != nil && b.ResetAt != nil && a.ResetAt.Equal(*b.ResetAt)
}
