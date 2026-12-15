package usage

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var agyScopeRe = regexp.MustCompile(`(?i)\b(gemini|claude|gpt)\b`)

func decodeQuotaJSON[T any](raw []byte, label string) (T, error) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("%s quota json: %w", label, err)
	}
	return v, nil
}

func newOKQuota(pool, plan string, now time.Time) *PlanQuota {
	return &PlanQuota{Pool: pool, Label: PoolLabel(pool), Plan: strings.ToLower(strings.TrimSpace(plan)), Status: StatusOK, CheckedAt: now.UTC()}
}

func makeUsedWindow(label string, usedPct float64, reset any, lengthSec int64, scope string) QuotaWindow {
	used := clampPct(usedPct)
	return QuotaWindow{Label: label, RemainingPct: clampPct(100 - used), UsedPct: used, ResetAt: parseFlexibleTimestamp(reset), LengthSec: lengthSec, ModelScope: scope}
}

func finalizeQuota(q *PlanQuota, now time.Time, emptyMsg string) (*PlanQuota, error) {
	if len(q.Windows) == 0 {
		return nil, fmt.Errorf("%s", emptyMsg)
	}
	ComputeEffective(q, now)
	return q, nil
}

// ParseAgyQuota parses JSON from `agy -p /quota --output-format json`.
func ParseAgyQuota(raw []byte, now time.Time) (*PlanQuota, error) {
	type agyGroup struct {
		Name    string `json:"name"`
		Buckets []struct {
			Window            string   `json:"window"`
			RemainingFraction *float64 `json:"remaining_fraction"`
			ResetTime         any      `json:"reset_time"`
		} `json:"buckets"`
	}
	env, err := decodeQuotaJSON[struct {
		Command struct {
			Data struct {
				Groups []agyGroup `json:"groups"`
			} `json:"data"`
		} `json:"command"`
		Groups []agyGroup `json:"groups"`
	}](raw, "agy")
	if err != nil {
		return nil, err
	}
	groups := env.Command.Data.Groups
	if len(groups) == 0 {
		groups = env.Groups
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("agy quota missing command.data.groups")
	}
	q := newOKQuota("google", "ultra", now)
	for _, g := range groups {
		seen := make(map[string]bool)
		var scopes []string
		for _, m := range agyScopeRe.FindAllString(g.Name, -1) {
			if low := strings.ToLower(m); !seen[low] {
				seen[low] = true
				scopes = append(scopes, low)
			}
		}
		modelScope := strings.Join(scopes, "|")
		for _, b := range g.Buckets {
			if b.RemainingFraction == nil {
				continue
			}
			label, lengthSec := normalizeWindowLabel(b.Window)
			q.Windows = append(q.Windows, makeUsedWindow(label, 100-*b.RemainingFraction*100.0, b.ResetTime, lengthSec, modelScope))
		}
	}
	return finalizeQuota(q, now, "agy quota contained no valid buckets")
}

// ParseCodexQuota parses the JSON-RPC result from `codex app-server` `account/rateLimits/read`.
func ParseCodexQuota(raw []byte, now time.Time) (*PlanQuota, error) {
	type codexBucket struct {
		UsedPercent        *float64 `json:"usedPercent"`
		WindowDurationMins *float64 `json:"windowDurationMins"`
		ResetsAt           any      `json:"resetsAt"`
	}
	type codexRateLimits struct {
		Primary              *codexBucket `json:"primary"`
		Secondary            *codexBucket `json:"secondary"`
		PlanType             string       `json:"planType"`
		RateLimitReachedType string       `json:"rateLimitReachedType"`
	}
	type codexPayload struct {
		OrdinaryUsageAllowed *bool            `json:"ordinaryUsageAllowed"`
		RateLimits           *codexRateLimits `json:"rateLimits"`
	}
	env, err := decodeQuotaJSON[struct {
		Result *codexPayload `json:"result"`
		codexPayload
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}](raw, "codex")
	if err != nil {
		return nil, err
	}
	if env.Error != nil {
		return nil, fmt.Errorf("codex quota rpc error: %s", env.Error.Message)
	}
	rl, ordinaryAllowed := env.RateLimits, env.OrdinaryUsageAllowed
	if env.Result != nil {
		if env.Result.RateLimits != nil {
			rl = env.Result.RateLimits
		}
		if env.Result.OrdinaryUsageAllowed != nil {
			ordinaryAllowed = env.Result.OrdinaryUsageAllowed
		}
	}
	if rl == nil {
		return nil, fmt.Errorf("codex quota missing rateLimits")
	}
	q := newOKQuota("chatgpt", rl.PlanType, now)
	addBucket := func(b *codexBucket, fallbackLabel string) {
		if b == nil || b.UsedPercent == nil {
			return
		}
		label, lengthSec := fallbackLabel, int64(0)
		if b.WindowDurationMins != nil && *b.WindowDurationMins > 0 {
			mins := int64(*b.WindowDurationMins)
			lengthSec = mins * 60
			switch {
			case mins == 300:
				label = "5h"
			case mins == 10080:
				label = "week"
			case mins%1440 == 0:
				label = fmt.Sprintf("%dd", mins/1440)
			case mins%60 == 0:
				label = fmt.Sprintf("%dh", mins/60)
			default:
				label = fmt.Sprintf("%dm", mins)
			}
		}
		q.Windows = append(q.Windows, makeUsedWindow(label, *b.UsedPercent, b.ResetsAt, lengthSec, ""))
	}
	addBucket(rl.Primary, "5h")
	addBucket(rl.Secondary, "week")
	if _, err := finalizeQuota(q, now, "codex quota missing primary and secondary windows"); err != nil {
		return nil, err
	}
	if (ordinaryAllowed != nil && !*ordinaryAllowed) || strings.TrimSpace(rl.RateLimitReachedType) != "" {
		q.EffectiveRemainingPct, q.EffectiveUsedPct = 0, 100
	}
	return q, nil
}

// ParseClaudeQuota parses JSON emitted by claude-usage.mjs (Claude Agent SDK /usage data).
func ParseClaudeQuota(raw []byte, now time.Time) (*PlanQuota, error) {
	type legacyWindow struct {
		Utilization *float64 `json:"utilization"`
		ResetsAt    any      `json:"resets_at"`
	}
	env, err := decodeQuotaJSON[struct {
		Error               string `json:"error"`
		SubscriptionType    string `json:"subscription_type"`
		RateLimitsAvailable *bool  `json:"rate_limits_available"`
		RateLimits          *struct {
			Limits []struct {
				Percent  *float64 `json:"percent"`
				Group    string   `json:"group"`
				ResetsAt any      `json:"resets_at"`
				Scope    *struct {
					Model *struct {
						DisplayName string `json:"display_name"`
					} `json:"model"`
				} `json:"scope"`
			} `json:"limits"`
			FiveHour       *legacyWindow `json:"five_hour"`
			SevenDay       *legacyWindow `json:"seven_day"`
			SevenDayOpus   *legacyWindow `json:"seven_day_opus"`
			SevenDaySonnet *legacyWindow `json:"seven_day_sonnet"`
		} `json:"rate_limits"`
	}](raw, "claude")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(env.Error) != "" {
		return nil, fmt.Errorf("claude usage probe: %s", env.Error)
	}
	rl := env.RateLimits
	if rl == nil {
		return nil, fmt.Errorf("claude quota missing rate_limits")
	}
	if env.RateLimitsAvailable != nil && !*env.RateLimitsAvailable && len(rl.Limits) == 0 && rl.FiveHour == nil && rl.SevenDay == nil {
		return nil, fmt.Errorf("claude rate_limits_available is false")
	}
	q := newOKQuota("claude", env.SubscriptionType, now)
	for _, lim := range rl.Limits {
		if lim.Percent == nil {
			continue
		}
		label, lengthSec := normalizeWindowLabel(lim.Group)
		var scope string
		if lim.Scope != nil && lim.Scope.Model != nil {
			scope = strings.ToLower(strings.TrimSpace(lim.Scope.Model.DisplayName))
		}
		q.Windows = append(q.Windows, makeUsedWindow(label, *lim.Percent, lim.ResetsAt, lengthSec, scope))
	}
	if len(q.Windows) == 0 {
		for _, s := range []struct {
			w         *legacyWindow
			label     string
			lengthSec int64
			scope     string
		}{
			{rl.FiveHour, "5h", 5 * 3600, ""},
			{rl.SevenDay, "week", 7 * 24 * 3600, ""},
			{rl.SevenDayOpus, "week", 7 * 24 * 3600, "opus"},
			{rl.SevenDaySonnet, "week", 7 * 24 * 3600, "sonnet"},
		} {
			if s.w != nil && s.w.Utilization != nil {
				q.Windows = append(q.Windows, makeUsedWindow(s.label, *s.w.Utilization, s.w.ResetsAt, s.lengthSec, s.scope))
			}
		}
	}
	return finalizeQuota(q, now, "claude quota contained no usable windows")
}

// ParseMinimaxQuota parses JSON from GET https://api.minimax.io/v1/token_plan/remains.
func ParseMinimaxQuota(raw []byte, now time.Time) (*PlanQuota, error) {
	env, err := decodeQuotaJSON[struct {
		BaseResp *struct {
			StatusCode int    `json:"status_code"`
			StatusMsg  string `json:"status_msg"`
		} `json:"base_resp"`
		ModelRemains []struct {
			ModelName                       string   `json:"model_name"`
			CurrentIntervalRemainingPercent *float64 `json:"current_interval_remaining_percent"`
			CurrentIntervalStatus           int      `json:"current_interval_status"`
			EndTime                         any      `json:"end_time"`
			CurrentWeeklyRemainingPercent   *float64 `json:"current_weekly_remaining_percent"`
			CurrentWeeklyStatus             int      `json:"current_weekly_status"`
			WeeklyEndTime                   any      `json:"weekly_end_time"`
		} `json:"model_remains"`
	}](raw, "minimax")
	if err != nil {
		return nil, err
	}
	if env.BaseResp != nil && env.BaseResp.StatusCode != 0 {
		return nil, fmt.Errorf("minimax api error %d: %s", env.BaseResp.StatusCode, env.BaseResp.StatusMsg)
	}
	if len(env.ModelRemains) == 0 {
		return nil, fmt.Errorf("minimax quota missing model_remains")
	}
	chosen := env.ModelRemains[0]
	for _, entry := range env.ModelRemains {
		if strings.EqualFold(entry.ModelName, "general") {
			chosen = entry
			break
		}
	}
	q := newOKQuota("minimax", "token-plan", now)
	for _, spec := range []struct {
		remPct    *float64
		status    int
		endTime   any
		label     string
		lengthSec int64
	}{
		{chosen.CurrentIntervalRemainingPercent, chosen.CurrentIntervalStatus, chosen.EndTime, "5h", 5 * 3600},
		{chosen.CurrentWeeklyRemainingPercent, chosen.CurrentWeeklyStatus, chosen.WeeklyEndTime, "week", 7 * 24 * 3600},
	} {
		var used float64
		switch spec.status {
		case 2:
			used = 100
		case 3:
			used = 0
		default:
			if spec.remPct == nil {
				continue
			}
			used = clampPct(100 - *spec.remPct)
		}
		q.Windows = append(q.Windows, makeUsedWindow(spec.label, used, spec.endTime, spec.lengthSec, ""))
	}
	return finalizeQuota(q, now, "minimax quota contained no valid windows")
}

// ParseOpencodeGoQuota parses JSON from GET https://opencode.ai/zen/go/v1/usage.
func ParseOpencodeGoQuota(raw []byte, now time.Time) (*PlanQuota, error) {
	type bucket struct {
		Percent  *float64 `json:"percent"`
		Status   string   `json:"status"`
		ResetsAt any      `json:"resetsAt"`
	}
	env, err := decodeQuotaJSON[struct {
		Plan  string `json:"plan"`
		Usage *struct {
			Rolling, Weekly, Monthly *bucket
		} `json:"usage"`
	}](raw, "opencode-go")
	if err != nil {
		return nil, err
	}
	if env.Usage == nil {
		return nil, fmt.Errorf("opencode-go quota missing usage")
	}
	q := newOKQuota("opencode-go", env.Plan, now)
	for _, spec := range []struct {
		b         *bucket
		label     string
		lengthSec int64
	}{
		{env.Usage.Rolling, "5h", 5 * 3600},
		{env.Usage.Weekly, "week", 7 * 24 * 3600},
		{env.Usage.Monthly, "month", 30 * 24 * 3600},
	} {
		if spec.b == nil {
			continue
		}
		var used float64
		if strings.EqualFold(strings.TrimSpace(spec.b.Status), "rate-limited") {
			used = 100
		} else if spec.b.Percent != nil {
			used = *spec.b.Percent
		} else {
			continue
		}
		q.Windows = append(q.Windows, makeUsedWindow(spec.label, used, spec.b.ResetsAt, spec.lengthSec, ""))
	}
	return finalizeQuota(q, now, "opencode-go quota contained no valid windows")
}

func normalizeWindowLabel(raw string) (string, int64) {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "5h", "session", "five_hour", "rolling":
		return "5h", 5 * 3600
	case "week", "weekly", "seven_day", "7d":
		return "week", 7 * 24 * 3600
	case "month", "monthly", "30d":
		return "month", 30 * 24 * 3600
	case "":
		return "window", 0
	default:
		return s, 0
	}
}
