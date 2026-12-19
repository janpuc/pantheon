package brain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	pathpkg "path"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	CheckedRuleRegexForbid  = "regex_forbid"
	CheckedRuleRegexRequire = "regex_require"
	CheckedRulePathForbid   = "path_forbid"
	CheckedRuleCommand      = "command"
)

// CheckedRule is one versioned executable Brain check run during delivery verification.
type CheckedRule struct {
	ID        string          `json:"id"`
	SpaceID   string          `json:"space_id"`
	Title     string          `json:"title"`
	Kind      string          `json:"kind"`
	Spec      json.RawMessage `json:"spec"`
	Enabled   bool            `json:"enabled"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// RuleCheckResult is the deterministic outcome of one checked rule against candidate files.
type RuleCheckResult struct {
	RuleID string `json:"rule_id"`
	Title  string `json:"title"`
	Kind   string `json:"kind"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

type checkedRuleSpec struct {
	Pattern  string   `json:"pattern"`
	Patterns []string `json:"patterns"`
	Paths    []string `json:"paths"`
	Command  string   `json:"command"`
	Cmd      string   `json:"cmd"`
	Message  string   `json:"message"`
}

// ValidCheckedRuleKind reports whether kind is a supported checked rule kind.
func ValidCheckedRuleKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case CheckedRuleRegexForbid, CheckedRuleRegexRequire, CheckedRulePathForbid, CheckedRuleCommand:
		return true
	}
	return false
}

func parseCheckedRuleSpec(raw json.RawMessage) (checkedRuleSpec, error) {
	var spec checkedRuleSpec
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return spec, fmt.Errorf("spec is required")
	}
	if err := json.Unmarshal([]byte(trimmed), &spec); err != nil {
		return spec, fmt.Errorf("spec must be a JSON object: %w", err)
	}
	return spec, nil
}

func validateCheckedRule(rule *CheckedRule) error {
	if rule == nil {
		return fmt.Errorf("checked rule is required")
	}
	rule.Kind = strings.ToLower(strings.TrimSpace(rule.Kind))
	if !ValidCheckedRuleKind(rule.Kind) {
		return fmt.Errorf("rule kind must be regex_forbid, regex_require, path_forbid, or command")
	}
	if strings.TrimSpace(rule.Title) == "" {
		return fmt.Errorf("rule title is required")
	}
	spec, err := parseCheckedRuleSpec(rule.Spec)
	if err != nil {
		return err
	}
	switch rule.Kind {
	case CheckedRuleRegexForbid, CheckedRuleRegexRequire:
		pattern := strings.TrimSpace(spec.Pattern)
		if pattern == "" {
			return fmt.Errorf("%s requires spec.pattern", rule.Kind)
		}
		if _, err := regexp.Compile(pattern); err != nil {
			return fmt.Errorf("invalid rule pattern: %w", err)
		}
	case CheckedRulePathForbid:
		patterns := append([]string{}, spec.Patterns...)
		if strings.TrimSpace(spec.Pattern) != "" {
			patterns = append(patterns, spec.Pattern)
		}
		if len(patterns) == 0 {
			return fmt.Errorf("path_forbid requires spec.pattern or spec.patterns")
		}
		for _, pattern := range patterns {
			if strings.TrimSpace(pattern) == "" {
				return fmt.Errorf("path_forbid pattern cannot be empty")
			}
			if strings.ContainsAny(pattern, "*?[") {
				if _, err := pathpkg.Match(strings.TrimSpace(pattern), "probe"); err != nil {
					return fmt.Errorf("invalid path pattern %q: %w", pattern, err)
				}
			}
		}
	case CheckedRuleCommand:
		if strings.TrimSpace(firstNonEmptyText(spec.Command, spec.Cmd)) == "" {
			return fmt.Errorf("command requires spec.command")
		}
	}
	return nil
}

const checkedRuleCols = `id, space_id, title, kind, spec_json, enabled, created_at, updated_at`

func scanCheckedRule(r rowScanner) (CheckedRule, error) {
	var rule CheckedRule
	var raw string
	if err := r.Scan(&rule.ID, &rule.SpaceID, &rule.Title, &rule.Kind, &raw, &rule.Enabled, &rule.CreatedAt, &rule.UpdatedAt); err != nil {
		return rule, err
	}
	if strings.TrimSpace(raw) == "" {
		raw = "{}"
	}
	rule.Spec = json.RawMessage(raw)
	return rule, nil
}

func ruleUpdatedEventData(action string, rule CheckedRule) (json.RawMessage, error) {
	data := map[string]any{
		"action": action, "rule_id": rule.ID, "space_id": rule.SpaceID,
		"title": rule.Title, "kind": rule.Kind, "enabled": rule.Enabled, "rule": rule,
	}
	raw, err := json.Marshal(data)
	return raw, err
}

// CreateCheckedRule inserts one enabled checked rule and emits rule.updated in the same transaction.
func (s *Store) CreateCheckedRule(ctx context.Context, rule *CheckedRule) error {
	if err := validateCheckedRule(rule); err != nil {
		return err
	}
	if strings.TrimSpace(rule.ID) == "" {
		rule.ID = NewID()
	}
	rule.SpaceID = strings.TrimSpace(rule.SpaceID)
	rule.Title = strings.TrimSpace(rule.Title)
	rule.Enabled = true
	now := time.Now().UTC()
	rule.CreatedAt, rule.UpdatedAt = now, now
	var ev OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO checked_rules (`+checkedRuleCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
			rule.ID, rule.SpaceID, rule.Title, rule.Kind, jsonText(rule.Spec, "{}"), rule.Enabled, rule.CreatedAt, rule.UpdatedAt); err != nil {
			return err
		}
		data, err := ruleUpdatedEventData("created", *rule)
		if err != nil {
			return err
		}
		ev, err = s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: rule.SpaceID, Kind: EventRuleUpdated, Data: data})
		return err
	})
	if err != nil {
		return err
	}
	s.emitOrderedPulse(ev)
	return nil
}

// ListCheckedRules lists checked rules ordered by creation time, optionally scoped to a Space
// plus global rules that carry an empty space_id.
func (s *Store) ListCheckedRules(ctx context.Context, spaceID string) ([]CheckedRule, error) {
	q := `SELECT ` + checkedRuleCols + ` FROM checked_rules`
	var args []any
	if space := strings.TrimSpace(spaceID); space != "" {
		q += ` WHERE space_id = ? OR space_id = ''`
		args = append(args, space)
	}
	q += ` ORDER BY created_at ASC, id ASC`
	out, err := queryAll(ctx, s, q, scanCheckedRule, args...)
	if out == nil {
		out = []CheckedRule{}
	}
	return out, err
}

// SetCheckedRuleEnabled toggles one rule for instant undo and emits rule.updated in the same transaction.
func (s *Store) SetCheckedRuleEnabled(ctx context.Context, id string, enabled bool) (*CheckedRule, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, sql.ErrNoRows
	}
	now := time.Now().UTC()
	var updated CheckedRule
	var ev OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		rule, err := scanCheckedRule(tx.QueryRowContext(ctx, s.rebind(`SELECT `+checkedRuleCols+` FROM checked_rules WHERE id = ?`), id))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE checked_rules SET enabled = ?, updated_at = ? WHERE id = ?`), enabled, now, id); err != nil {
			return err
		}
		rule.Enabled, rule.UpdatedAt = enabled, now
		updated = rule
		action := "disabled"
		if enabled {
			action = "enabled"
		}
		data, err := ruleUpdatedEventData(action, rule)
		if err != nil {
			return err
		}
		ev, err = s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: rule.SpaceID, Kind: EventRuleUpdated, Data: data})
		return err
	})
	if err != nil {
		return nil, err
	}
	s.emitOrderedPulse(ev)
	return &updated, nil
}

// DeleteCheckedRule removes one checked rule and emits rule.updated in the same transaction.
func (s *Store) DeleteCheckedRule(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return sql.ErrNoRows
	}
	var ev OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		rule, err := scanCheckedRule(tx.QueryRowContext(ctx, s.rebind(`SELECT `+checkedRuleCols+` FROM checked_rules WHERE id = ?`), id))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM checked_rules WHERE id = ?`), id); err != nil {
			return err
		}
		data, err := ruleUpdatedEventData("deleted", rule)
		if err != nil {
			return err
		}
		ev, err = s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: rule.SpaceID, Kind: EventRuleUpdated, Data: data})
		return err
	})
	if err != nil {
		return err
	}
	s.emitOrderedPulse(ev)
	return nil
}

func checkedRulePathMatch(pattern, filePath string) bool {
	pattern = strings.TrimSpace(strings.TrimPrefix(pattern, "./"))
	target := strings.TrimSpace(strings.TrimPrefix(filePath, "./"))
	if pattern == "" || target == "" {
		return false
	}
	pattern = strings.TrimSuffix(pathpkg.Clean(pattern), "/")
	target = pathpkg.Clean(target)
	if pattern == "." || target == "." || target == ".." || strings.HasPrefix(target, "../") {
		return false
	}
	if !strings.ContainsAny(pattern, "*?[") {
		return target == pattern || strings.HasPrefix(target, pattern+"/")
	}
	return matchCheckedRuleSegments(strings.Split(pattern, "/"), strings.Split(target, "/"))
}

func matchCheckedRuleSegments(pat, parts []string) bool {
	if len(pat) == 0 {
		return len(parts) == 0
	}
	if pat[0] == "**" {
		if matchCheckedRuleSegments(pat[1:], parts) {
			return true
		}
		return len(parts) > 0 && matchCheckedRuleSegments(pat, parts[1:])
	}
	if len(parts) == 0 {
		return false
	}
	ok, err := pathpkg.Match(pat[0], parts[0])
	if err != nil || !ok {
		return false
	}
	return matchCheckedRuleSegments(pat[1:], parts[1:])
}

func selectedRuleFiles(files map[string]string, paths []string) []string {
	var matched []string
	for name := range files {
		if len(paths) == 0 {
			matched = append(matched, name)
			continue
		}
		for _, pattern := range paths {
			if checkedRulePathMatch(pattern, name) {
				matched = append(matched, name)
				break
			}
		}
	}
	slices.Sort(matched)
	return matched
}

func truncateRuleDetail(text string, limit int) string {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) > limit {
		return trimmed[:limit] + " [truncated]"
	}
	return trimmed
}

func evaluateCheckedRule(kind, title string, spec checkedRuleSpec, files map[string]string, runCmd func(context.Context, string) (int, string, error)) (bool, string) {
	switch kind {
	case CheckedRuleRegexForbid, CheckedRuleRegexRequire:
		re, err := regexp.Compile(strings.TrimSpace(spec.Pattern))
		if err != nil {
			return false, "invalid pattern: " + err.Error()
		}
		selected := selectedRuleFiles(files, spec.Paths)
		if len(selected) == 0 {
			return true, "no matching changed files"
		}
		if kind == CheckedRuleRegexForbid {
			for _, name := range selected {
				if loc := re.FindStringIndex(files[name]); loc != nil {
					where := name + matchedLine(files[name], loc[0])
					detail := fmt.Sprintf("pattern matched %s", where)
					if msg := strings.TrimSpace(spec.Message); msg != "" {
						detail = msg + " (" + where + ")"
					}
					return false, detail
				}
			}
			return true, ""
		}
		for _, name := range selected {
			if re.MatchString(files[name]) {
				return true, ""
			}
		}
		detail := fmt.Sprintf("required pattern not found in %s", strings.Join(selected, ", "))
		if msg := strings.TrimSpace(spec.Message); msg != "" {
			detail = msg
		}
		return false, detail
	case CheckedRulePathForbid:
		patterns := append([]string{}, spec.Patterns...)
		if strings.TrimSpace(spec.Pattern) != "" {
			patterns = append(patterns, spec.Pattern)
		}
		var forbidden []string
		for _, name := range selectedRuleFiles(files, nil) {
			for _, pattern := range patterns {
				if checkedRulePathMatch(pattern, name) {
					forbidden = append(forbidden, name)
					break
				}
			}
		}
		if len(forbidden) > 0 {
			detail := "forbidden paths changed: " + strings.Join(forbidden, ", ")
			if msg := strings.TrimSpace(spec.Message); msg != "" {
				detail = msg
			}
			return false, detail
		}
		return true, ""
	case CheckedRuleCommand:
		command := strings.TrimSpace(firstNonEmptyText(spec.Command, spec.Cmd))
		if command == "" {
			return false, "command rule is missing spec.command"
		}
		if runCmd == nil {
			return false, "command runner is not configured"
		}
		exitCode, output, err := runCmd(context.Background(), command)
		if err != nil {
			detail := "command failed: " + err.Error()
			if strings.TrimSpace(output) != "" {
				detail += ": " + truncateRuleDetail(output, 400)
			}
			return false, detail
		}
		if exitCode != 0 {
			detail := fmt.Sprintf("command exited %d", exitCode)
			if strings.TrimSpace(output) != "" {
				detail += ": " + truncateRuleDetail(output, 400)
			}
			return false, detail
		}
		return true, ""
	}
	return false, "unsupported rule kind " + kind
}

// EvaluateCheckedRules runs every enabled checked rule deterministically over candidate files.
func EvaluateCheckedRules(rules []CheckedRule, files map[string]string, runCmd func(context.Context, string) (int, string, error)) []RuleCheckResult {
	out := make([]RuleCheckResult, 0, len(rules))
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		spec, err := parseCheckedRuleSpec(rule.Spec)
		passed, detail := false, ""
		if err != nil {
			detail = err.Error()
		} else {
			passed, detail = evaluateCheckedRule(rule.Kind, rule.Title, spec, files, runCmd)
		}
		out = append(out, RuleCheckResult{
			RuleID: rule.ID, Title: rule.Title, Kind: rule.Kind, Passed: passed, Detail: detail,
		})
	}
	return out
}

// matchedLine names the line of a match and quotes it, so a repair prompt can find it.
func matchedLine(content string, offset int) string {
	line := strings.Count(content[:offset], "\n") + 1
	start := strings.LastIndex(content[:offset], "\n") + 1
	end := strings.IndexByte(content[offset:], '\n')
	if end < 0 {
		end = len(content)
	} else {
		end += offset
	}
	text := []rune(strings.TrimSpace(content[start:end]))
	if len(text) > 160 {
		text = text[:160]
	}
	return fmt.Sprintf(" line %d: %s", line, string(text))
}
