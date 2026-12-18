package brain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// FrictionReport summarizes forced friction and outcome metrics computed read-only
// from the commit-ordered event log, Spaces, Agents, and scoreboard statistics.
// Voluntary watching and Play steering never increment any forced friction counter.
type FrictionReport struct {
	Since               time.Time `json:"since"`
	GeneratedAt         time.Time `json:"generated_at"`
	LivenessQuestions   int       `json:"liveness_questions"`
	RelayPastes         int       `json:"relay_pastes"`
	RubberStampAcks     int       `json:"rubber_stamp_acks"`
	OpaqueStalls        int       `json:"opaque_stalls"`
	RepeatedCorrections int       `json:"repeated_corrections"`
	GuardRefusals       int       `json:"guard_refusals"`
	IdeasToLive         int       `json:"ideas_to_live"`
	LiveSpacesHealthy   int       `json:"live_spaces_healthy"`
	TendFixesDelivered  int       `json:"tend_fixes_delivered"`
	ResultsDelivered    int       `json:"results_delivered"`
	QuotaPerResult      float64   `json:"quota_per_result"`
}

// ForcedFrictionTotal returns the sum of every forced friction counter that must go down.
func (r FrictionReport) ForcedFrictionTotal() int {
	return r.LivenessQuestions + r.RelayPastes + r.RubberStampAcks + r.OpaqueStalls + r.RepeatedCorrections + r.GuardRefusals
}

type frictionEvent struct {
	seq       int64
	spaceID   string
	agentID   string
	kind      string
	data      map[string]any
	createdAt time.Time
}

type correctionGroup struct {
	space    string
	category string
	count    int
}

// EvaluateFriction computes forced friction and outcome metrics from durable state since one timestamp.
func (s *Store) EvaluateFriction(ctx context.Context, since time.Time) (FrictionReport, error) {
	if s == nil {
		return FrictionReport{}, fmt.Errorf("store is required")
	}
	if !since.IsZero() {
		since = since.UTC()
	}
	report := FrictionReport{Since: since, GeneratedAt: time.Now().UTC()}
	events, err := s.listFrictionEvents(ctx, since)
	if err != nil {
		return report, err
	}
	projects, err := s.ListProjects(ctx)
	if err != nil {
		return report, err
	}
	agents, err := s.ListAgents(ctx, "")
	if err != nil {
		return report, err
	}
	scoreboard, err := s.ListScoreboard(ctx)
	if err != nil {
		return report, err
	}
	openBlocked, err := s.openBlockedCounts(ctx)
	if err != nil {
		return report, err
	}
	agentPurpose := make(map[string]string, len(agents))
	stalledSpaces := map[string]bool{}
	for _, ag := range agents {
		agentPurpose[ag.ID] = strings.ToLower(strings.TrimSpace(ag.Purpose))
		if strings.EqualFold(strings.TrimSpace(ag.Status), "stalled") || strings.Contains(strings.ToLower(ag.WaitReason), "stalled") {
			if strings.TrimSpace(ag.SpaceID) != "" {
				stalledSpaces[ag.SpaceID] = true
			}
		}
	}
	corrections := map[string]*correctionGroup{}
	liveTransitions := map[string]bool{}
	delivered := map[string]bool{}
	deliveredTend := map[string]bool{}
	unhealthySpaces := map[string]bool{}

	markCorrection := func(space, category string) {
		space = strings.TrimSpace(space)
		category = strings.ToLower(strings.TrimSpace(category))
		if space == "" || category == "" {
			return
		}
		key := space + "|" + category
		group := corrections[key]
		if group == nil {
			group = &correctionGroup{space: space, category: category}
			corrections[key] = group
		}
		group.count++
	}

	for _, ev := range events {
		if ev.kind == EventAgentSteered {
			continue
		}
		data := ev.data
		signal := frictionSignal(data)
		text := eventText(data)
		if hasSignal(signal, "liveness") || (ev.kind == EventMsgUser && isLivenessQuestion(text)) {
			report.LivenessQuestions++
		}
		if hasSignal(signal, "relay") || (ev.kind == EventMsgUser && isRelayPaste(text)) {
			report.RelayPastes++
		}
		if hasSignal(signal, "rubber") || hasSignal(signal, "stamp") ||
			(ev.kind == EventMsgUser && isRubberStampAck(text)) ||
			(ev.kind == EventBlockedClosed && isRubberStampAck(blockedAnswer(data))) {
			report.RubberStampAcks++
		}
		switch ev.kind {
		case EventAgentStalled:
			report.OpaqueStalls++
		case EventGuardRefused:
			report.GuardRefusals++
		case EventRuleUpdated:
			if strings.EqualFold(stringField(data, "action"), "deleted") {
				continue
			}
			category := ruleCorrectionCategory(data)
			markCorrection(ev.spaceID, category)
		case EventGuardOverridden:
			category := firstNonEmptyDataText(data, "rule", "category", "command_hash")
			if category == "" {
				category = "hard-deny"
			}
			markCorrection(ev.spaceID, category)
		case EventSpaceStage:
			stage := strings.ToLower(strings.TrimSpace(stageFromEventData(data)))
			if stage == "live" {
				space := strings.TrimSpace(ev.spaceID)
				if space == "" {
					space = nestedStringField(data, "project", "id")
				}
				key := space
				if key == "" {
					key = fmt.Sprintf("event:%d", ev.seq)
				}
				liveTransitions[key] = true
			}
		case EventSpaceHealth:
			if !spaceHealthyFromEventData(data) {
				space := strings.TrimSpace(ev.spaceID)
				if space == "" {
					space = stringField(data, "space_id", "id")
				}
				if space != "" {
					unhealthySpaces[space] = true
				}
			}
		case EventResultLanded, EventResultPublished, EventResultDeployed:
			key := resultChangeKey(ev)
			delivered[key] = true
			purpose := strings.ToLower(firstNonEmptyDataText(data, "purpose", "agent_purpose"))
			if purpose == "tend" || agentPurpose[ev.agentID] == "tend" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(ev.agentID)), "tend-") {
				deliveredTend[key] = true
			}
		}
	}

	for _, group := range corrections {
		if group.count >= 2 {
			report.RepeatedCorrections++
		}
	}
	report.IdeasToLive = len(liveTransitions)
	report.ResultsDelivered = len(delivered)
	report.TendFixesDelivered = len(deliveredTend)

	var spend float64
	for _, row := range scoreboard {
		if !since.IsZero() && row.UpdatedAt.Before(since) {
			continue
		}
		spend += row.ActualSpendUSD
	}
	if report.ResultsDelivered > 0 {
		report.QuotaPerResult = spend / float64(report.ResultsDelivered)
	}
	for _, p := range projects {
		if p.Stage != StageLive {
			continue
		}
		if openBlocked[p.ID] > 0 || unhealthySpaces[p.ID] || stalledSpaces[p.ID] {
			continue
		}
		report.LiveSpacesHealthy++
	}
	return report, nil
}

func (s *Store) listFrictionEvents(ctx context.Context, since time.Time) ([]frictionEvent, error) {
	q := `SELECT seq, project_id, agent_id, kind, data, created_at FROM events WHERE seq IS NOT NULL`
	var args []any
	if !since.IsZero() {
		q += ` AND created_at >= ?`
		args = append(args, since)
	}
	q += ` ORDER BY seq ASC`
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []frictionEvent
	for rows.Next() {
		var ev frictionEvent
		var rawData string
		if err := rows.Scan(&ev.seq, &ev.spaceID, &ev.agentID, &ev.kind, &rawData, &ev.createdAt); err != nil {
			return nil, err
		}
		ev.data = map[string]any{}
		if strings.TrimSpace(rawData) != "" {
			_ = json.Unmarshal([]byte(rawData), &ev.data)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) openBlockedCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.query(ctx, `SELECT space_id, COUNT(*) FROM blocked_items WHERE closed_at IS NULL GROUP BY space_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var space string
		var count int
		if err := rows.Scan(&space, &count); err != nil {
			return nil, err
		}
		out[space] = count
	}
	return out, rows.Err()
}

func frictionSignal(data map[string]any) string {
	if len(data) == 0 {
		return ""
	}
	var parts []string
	for _, key := range []string{"friction", "friction_kind", "classification", "category", "signal", "intent_kind"} {
		if v, ok := data[key].(string); ok && strings.TrimSpace(v) != "" {
			parts = append(parts, v)
		}
	}
	for _, key := range []string{"liveness_question", "relay_paste", "rubber_stamp_ack", "rubber_stamp"} {
		if v, ok := data[key]; ok {
			switch tv := v.(type) {
			case bool:
				if tv {
					parts = append(parts, key)
				}
			case string:
				if strings.TrimSpace(tv) != "" {
					parts = append(parts, key)
				}
			}
		}
	}
	return strings.ToLower(strings.ReplaceAll(strings.Join(parts, " "), "_", " "))
}

func hasSignal(signal string, needles ...string) bool {
	if signal == "" {
		return false
	}
	for _, needle := range needles {
		if strings.Contains(signal, needle) {
			return true
		}
	}
	return false
}

func eventText(data map[string]any) string {
	for _, key := range []string{"text", "message", "content", "summary"} {
		if v, ok := data[key].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func blockedAnswer(data map[string]any) string {
	if v, ok := data["answer"].(string); ok {
		return v
	}
	if raw := stringField(data, "answer_json"); raw != "" {
		var decoded any
		if json.Unmarshal([]byte(raw), &decoded) == nil {
			switch tv := decoded.(type) {
			case string:
				return tv
			case map[string]any:
				return firstNonEmptyDataText(tv, "answer", "reason")
			}
		}
		return raw
	}
	return ""
}

func stringField(data map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := data[key].(string); ok {
			return v
		}
	}
	return ""
}

func firstNonEmptyDataText(data map[string]any, keys ...string) string {
	for _, key := range keys {
		if v := strings.TrimSpace(stringField(data, key)); v != "" {
			return v
		}
	}
	return ""
}

func nestedStringField(data map[string]any, outer, inner string) string {
	switch obj := data[outer].(type) {
	case map[string]any:
		return stringField(obj, inner)
	case string:
		var decoded map[string]any
		if json.Unmarshal([]byte(obj), &decoded) == nil {
			return stringField(decoded, inner)
		}
	}
	return ""
}

func ruleCorrectionCategory(data map[string]any) string {
	if nested := nestedStringField(data, "rule", "kind"); nested != "" {
		return nested
	}
	for _, key := range []string{"kind", "category", "title", "rule_id"} {
		if v := strings.TrimSpace(stringField(data, key)); v != "" {
			return v
		}
	}
	return ""
}

func stageFromEventData(data map[string]any) string {
	for _, key := range []string{"stage", "new_stage", "to", "target_stage"} {
		if v := strings.TrimSpace(stringField(data, key)); v != "" {
			return v
		}
	}
	if nested := nestedStringField(data, "project", "stage"); nested != "" {
		return nested
	}
	return ""
}

func spaceHealthyFromEventData(data map[string]any) bool {
	if v, ok := data["healthy"].(bool); ok {
		return v
	}
	status := strings.ToLower(strings.TrimSpace(firstNonEmptyDataText(data, "status", "health", "state")))
	switch status {
	case "unhealthy", "down", "failed", "error", "degraded":
		return false
	}
	return true
}

func resultChangeKey(ev frictionEvent) string {
	if key := firstNonEmptyDataText(ev.data, "change_id", "change", "result_id"); key != "" {
		return key
	}
	return fmt.Sprintf("event:%d", ev.seq)
}

func isLivenessQuestion(text string) bool {
	trimmed := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(text))), " ")
	if trimmed == "" {
		return false
	}
	for _, phrase := range []string{
		"are you still", "still working", "still running", "still alive", "are you there",
		"still there", "you there", "liveness", "any update", "any progress",
		"what's the status", "what is the status", "how is it going", "how's it going",
		"done yet", "is it done",
	} {
		if strings.Contains(trimmed, phrase) {
			return true
		}
	}
	short := strings.Trim(trimmed, "?!. ")
	if short == "hello" || short == "ping" || short == "status" || short == "progress" {
		return true
	}
	if strings.HasSuffix(trimmed, "?") && (strings.Contains(trimmed, "status") || strings.Contains(trimmed, "progress")) {
		return true
	}
	return false
}

func isRelayPaste(text string) bool {
	trimmed := strings.ToLower(strings.Join(strings.Fields(text), " "))
	if trimmed == "" {
		return false
	}
	for _, phrase := range []string{
		"relay paste", "relay message", "pasted from", "pasting from", "paste from",
		"forwarded from", "message from another agent", "from another agent", "agent relay", "relay:",
	} {
		if strings.Contains(trimmed, phrase) {
			return true
		}
	}
	if strings.Contains(trimmed, "relay") && strings.Contains(trimmed, "paste") {
		return true
	}
	return false
}

func isRubberStampAck(text string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(text))
	if trimmed == "" {
		return false
	}
	replacer := strings.NewReplacer("!", " ", "?", " ", ".", " ", ",", " ", ";", " ", ":", " ")
	normalized := strings.Join(strings.Fields(replacer.Replace(trimmed)), " ")
	if normalized == "" {
		return false
	}
	words := strings.Fields(normalized)
	if len(words) > 5 {
		return false
	}
	switch normalized {
	case "ok", "okay", "k", "yes", "yeah", "yep", "y", "sure", "go", "go ahead", "do it",
		"lgtm", "looks good", "sounds good", "approve", "approved", "fine", "continue",
		"proceed", "ship it", "yes go ahead", "yes please", "all good":
		return true
	}
	return false
}
