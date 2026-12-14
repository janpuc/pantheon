package usage

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var agyScopeRe = regexp.MustCompile(`(?i)\b(gemini|claude|gpt)\b`)

// ParseAgyQuota parses JSON from `agy -p /quota --output-format json`.
func ParseAgyQuota(raw []byte, now time.Time) (*PlanQuota, error) {
	var env struct {
		Status  string `json:"status"`
		Command struct {
			Data struct {
				Status string `json:"status"`
				Groups []struct {
					Name    string `json:"name"`
					Buckets []struct {
						Window            string   `json:"window"`
						RemainingFraction *float64 `json:"remaining_fraction"`
						ResetTime         any      `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
		// Direct fallback in case agy flattens groups to top-level in future versions.
		Groups []struct {
			Name    string `json:"name"`
			Buckets []struct {
				Window            string   `json:"window"`
				RemainingFraction *float64 `json:"remaining_fraction"`
				ResetTime         any      `json:"reset_time"`
			} `json:"buckets"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("agy quota json: %w", err)
	}
	groups := env.Command.Data.Groups
	if len(groups) == 0 {
		groups = env.Groups
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("agy quota missing command.data.groups")
	}

	q := &PlanQuota{
		Pool:      "google",
		Label:     PoolLabel("google"),
		Plan:      "ultra",
		Status:    StatusOK,
		CheckedAt: now.UTC(),
	}
	for _, g := range groups {
		matches := agyScopeRe.FindAllString(g.Name, -1)
		scopeSet := make(map[string]struct{})
		var scopes []string
		for _, m := range matches {
			low := strings.ToLower(m)
			if _, ok := scopeSet[low]; !ok {
				scopeSet[low] = struct{}{}
				scopes = append(scopes, low)
			}
		}
		modelScope := strings.Join(scopes, "|")
		for _, b := range g.Buckets {
			if b.RemainingFraction == nil {
				continue
			}
			remPct := clampPct(*b.RemainingFraction * 100.0)
			label, lengthSec := normalizeWindowLabel(b.Window)
			q.Windows = append(q.Windows, QuotaWindow{
				Label:        label,
				RemainingPct: remPct,
				UsedPct:      clampPct(100 - remPct),
				ResetAt:      parseFlexibleTimestamp(b.ResetTime),
				LengthSec:    lengthSec,
				ModelScope:   modelScope,
			})
		}
	}
	if len(q.Windows) == 0 {
		return nil, fmt.Errorf("agy quota contained no valid buckets")
	}
	ComputeEffective(q, now)
	return q, nil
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
	var env struct {
		Result *struct {
			OrdinaryUsageAllowed *bool            `json:"ordinaryUsageAllowed"`
			RateLimits           *codexRateLimits `json:"rateLimits"`
		} `json:"result"`
		// Direct result fallback if caller strips the JSON-RPC envelope.
		OrdinaryUsageAllowed *bool            `json:"ordinaryUsageAllowed"`
		RateLimits           *codexRateLimits `json:"rateLimits"`
		Error                *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("codex quota json: %w", err)
	}
	if env.Error != nil {
		return nil, fmt.Errorf("codex quota rpc error: %s", env.Error.Message)
	}
	rl := env.RateLimits
	ordinaryAllowed := env.OrdinaryUsageAllowed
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

	q := &PlanQuota{
		Pool:      "chatgpt",
		Label:     PoolLabel("chatgpt"),
		Plan:      strings.ToLower(strings.TrimSpace(rl.PlanType)),
		Status:    StatusOK,
		CheckedAt: now.UTC(),
	}
	addBucket := func(b *codexBucket, fallbackLabel string) {
		if b == nil || b.UsedPercent == nil {
			return
		}
		used := clampPct(*b.UsedPercent)
		rem := clampPct(100 - used)
		label := fallbackLabel
		var lengthSec int64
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
		q.Windows = append(q.Windows, QuotaWindow{
			Label:        label,
			RemainingPct: rem,
			UsedPct:      used,
			ResetAt:      parseFlexibleTimestamp(b.ResetsAt),
			LengthSec:    lengthSec,
		})
	}
	addBucket(rl.Primary, "5h")
	addBucket(rl.Secondary, "week")
	if len(q.Windows) == 0 {
		return nil, fmt.Errorf("codex quota missing primary and secondary windows")
	}
	ComputeEffective(q, now)
	if (ordinaryAllowed != nil && !*ordinaryAllowed) || strings.TrimSpace(rl.RateLimitReachedType) != "" {
		q.EffectiveRemainingPct = 0
		q.EffectiveUsedPct = 100
	}
	return q, nil
}

// ParseClaudeQuota parses JSON emitted by claude-usage.mjs (Claude Agent SDK /usage data).
func ParseClaudeQuota(raw []byte, now time.Time) (*PlanQuota, error) {
	type legacyWindow struct {
		Utilization *float64 `json:"utilization"`
		ResetsAt    any      `json:"resets_at"`
	}
	var env struct {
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
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("claude quota json: %w", err)
	}
	if strings.TrimSpace(env.Error) != "" {
		return nil, fmt.Errorf("claude usage probe: %s", env.Error)
	}
	if env.RateLimits == nil {
		return nil, fmt.Errorf("claude quota missing rate_limits")
	}
	if env.RateLimitsAvailable != nil && !*env.RateLimitsAvailable && len(env.RateLimits.Limits) == 0 && env.RateLimits.FiveHour == nil && env.RateLimits.SevenDay == nil {
		return nil, fmt.Errorf("claude rate_limits_available is false")
	}

	q := &PlanQuota{
		Pool:      "claude",
		Label:     PoolLabel("claude"),
		Plan:      strings.ToLower(strings.TrimSpace(env.SubscriptionType)),
		Status:    StatusOK,
		CheckedAt: now.UTC(),
	}

	for _, lim := range env.RateLimits.Limits {
		if lim.Percent == nil {
			continue
		}
		used := clampPct(*lim.Percent)
		rem := clampPct(100 - used)
		label, lengthSec := normalizeWindowLabel(lim.Group)
		var modelScope string
		if lim.Scope != nil && lim.Scope.Model != nil {
			modelScope = strings.ToLower(strings.TrimSpace(lim.Scope.Model.DisplayName))
		}
		q.Windows = append(q.Windows, QuotaWindow{
			Label:        label,
			RemainingPct: rem,
			UsedPct:      used,
			ResetAt:      parseFlexibleTimestamp(lim.ResetsAt),
			LengthSec:    lengthSec,
			ModelScope:   modelScope,
		})
	}

	if len(q.Windows) == 0 {
		addLegacy := func(w *legacyWindow, label string, lengthSec int64, scope string) {
			if w == nil || w.Utilization == nil {
				return
			}
			used := clampPct(*w.Utilization)
			q.Windows = append(q.Windows, QuotaWindow{
				Label:        label,
				RemainingPct: clampPct(100 - used),
				UsedPct:      used,
				ResetAt:      parseFlexibleTimestamp(w.ResetsAt),
				LengthSec:    lengthSec,
				ModelScope:   scope,
			})
		}
		addLegacy(env.RateLimits.FiveHour, "5h", 5*3600, "")
		addLegacy(env.RateLimits.SevenDay, "week", 7*24*3600, "")
		addLegacy(env.RateLimits.SevenDayOpus, "week", 7*24*3600, "opus")
		addLegacy(env.RateLimits.SevenDaySonnet, "week", 7*24*3600, "sonnet")
	}

	if len(q.Windows) == 0 {
		return nil, fmt.Errorf("claude quota contained no usable windows")
	}
	ComputeEffective(q, now)
	return q, nil
}

// ParseMinimaxQuota parses JSON from GET https://api.minimax.io/v1/token_plan/remains.
func ParseMinimaxQuota(raw []byte, now time.Time) (*PlanQuota, error) {
	var env struct {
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
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("minimax quota json: %w", err)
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

	usedFrom := func(remPct *float64, status int) (float64, bool) {
		switch status {
		case 2:
			return 100, true
		case 3:
			return 0, true
		}
		if remPct == nil {
			return 0, false
		}
		return clampPct(100 - *remPct), true
	}

	q := &PlanQuota{
		Pool:      "minimax",
		Label:     PoolLabel("minimax"),
		Plan:      "token-plan",
		Status:    StatusOK,
		CheckedAt: now.UTC(),
	}
	if used, ok := usedFrom(chosen.CurrentIntervalRemainingPercent, chosen.CurrentIntervalStatus); ok {
		q.Windows = append(q.Windows, QuotaWindow{
			Label:        "5h",
			RemainingPct: clampPct(100 - used),
			UsedPct:      used,
			ResetAt:      parseFlexibleTimestamp(chosen.EndTime),
			LengthSec:    5 * 3600,
		})
	}
	if used, ok := usedFrom(chosen.CurrentWeeklyRemainingPercent, chosen.CurrentWeeklyStatus); ok {
		q.Windows = append(q.Windows, QuotaWindow{
			Label:        "week",
			RemainingPct: clampPct(100 - used),
			UsedPct:      used,
			ResetAt:      parseFlexibleTimestamp(chosen.WeeklyEndTime),
			LengthSec:    7 * 24 * 3600,
		})
	}
	if len(q.Windows) == 0 {
		return nil, fmt.Errorf("minimax quota contained no valid windows")
	}
	ComputeEffective(q, now)
	return q, nil
}

// ParseOpencodeGoQuota parses JSON from GET https://opencode.ai/zen/go/v1/usage.
func ParseOpencodeGoQuota(raw []byte, now time.Time) (*PlanQuota, error) {
	type bucket struct {
		Percent  *float64 `json:"percent"`
		Status   string   `json:"status"`
		ResetsAt any      `json:"resetsAt"`
	}
	var env struct {
		Plan  string `json:"plan"`
		Usage *struct {
			Rolling *bucket `json:"rolling"`
			Weekly  *bucket `json:"weekly"`
			Monthly *bucket `json:"monthly"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("opencode-go quota json: %w", err)
	}
	if env.Usage == nil {
		return nil, fmt.Errorf("opencode-go quota missing usage")
	}

	q := &PlanQuota{
		Pool:      "opencode-go",
		Label:     PoolLabel("opencode-go"),
		Plan:      strings.ToLower(strings.TrimSpace(env.Plan)),
		Status:    StatusOK,
		CheckedAt: now.UTC(),
	}
	add := func(b *bucket, label string, lengthSec int64) {
		if b == nil {
			return
		}
		var used float64
		if strings.EqualFold(strings.TrimSpace(b.Status), "rate-limited") {
			used = 100
		} else if b.Percent != nil {
			used = clampPct(*b.Percent)
		} else {
			return
		}
		q.Windows = append(q.Windows, QuotaWindow{
			Label:        label,
			RemainingPct: clampPct(100 - used),
			UsedPct:      used,
			ResetAt:      parseFlexibleTimestamp(b.ResetsAt),
			LengthSec:    lengthSec,
		})
	}
	add(env.Usage.Rolling, "5h", 5*3600)
	add(env.Usage.Weekly, "week", 7*24*3600)
	add(env.Usage.Monthly, "month", 30*24*3600)
	if len(q.Windows) == 0 {
		return nil, fmt.Errorf("opencode-go quota contained no valid windows")
	}
	ComputeEffective(q, now)
	return q, nil
}

func normalizeWindowLabel(raw string) (string, int64) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "5h", "session", "five_hour", "rolling":
		return "5h", 5 * 3600
	case "week", "weekly", "seven_day", "7d":
		return "week", 7 * 24 * 3600
	case "month", "monthly", "30d":
		return "month", 30 * 24 * 3600
	default:
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			return "window", 0
		}
		return s, 0
	}
}
