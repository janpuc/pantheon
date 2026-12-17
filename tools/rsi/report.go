package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	schemaVersion = 1

	StatusPass    = "pass"
	StatusFail    = "fail"
	StatusSkipped = "skipped"

	SeverityCritical = "critical"
	SeverityHigh     = "high"
	SeverityMedium   = "medium"
	SeverityLow      = "low"

	clipMarker      = "\u2192"
	summaryTop      = 20
	summaryMsgRunes = 160
)

// Report is the machine readable result of one run.
type Report struct {
	SchemaVersion int           `json:"schema_version"`
	StartedAt     time.Time     `json:"started_at"`
	DurationMS    int64         `json:"duration_ms"`
	RepoHead      string        `json:"repo_head"`
	Suites        []Suite       `json:"suites"`
	Shortcomings  []Shortcoming `json:"shortcomings"`
	Totals        Totals        `json:"totals"`
}

// Suite is a named group of checks.
type Suite struct {
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Reason     string  `json:"reason,omitempty"`
	DurationMS int64   `json:"duration_ms"`
	Checks     []Check `json:"checks"`
}

// Check is one step of a suite.
type Check struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	OutputTail string `json:"output_tail"`
}

// Shortcoming is one concrete thing to amend.
type Shortcoming struct {
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Message  string `json:"message"`
	Snippet  string `json:"snippet,omitempty"`
	Hint     string `json:"hint"`
}

// Totals counts shortcomings by severity.
type Totals struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
}

func severityRank(s string) int {
	switch s {
	case SeverityCritical:
		return 0
	case SeverityHigh:
		return 1
	case SeverityMedium:
		return 2
	default:
		return 3
	}
}

func sortShortcomings(list []Shortcoming) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if ra, rb := severityRank(a.Severity), severityRank(b.Severity); ra != rb {
			return ra < rb
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Rule < b.Rule
	})
}

// finalize sorts the shortcomings, counts them and keeps JSON arrays non null.
func (r *Report) finalize() {
	if r.Suites == nil {
		r.Suites = []Suite{}
	}
	if r.Shortcomings == nil {
		r.Shortcomings = []Shortcoming{}
	}
	sortShortcomings(r.Shortcomings)
	r.Totals = Totals{}
	for _, s := range r.Shortcomings {
		switch severityRank(s.Severity) {
		case 0:
			r.Totals.Critical++
		case 1:
			r.Totals.High++
		case 2:
			r.Totals.Medium++
		default:
			r.Totals.Low++
		}
	}
}

// failed reports whether the run must exit non zero.
func (r Report) failed() bool {
	for _, s := range r.Suites {
		if s.Status == StatusFail {
			return true
		}
		for _, c := range s.Checks {
			if c.Status == StatusFail {
				return true
			}
		}
	}
	return r.Totals.Critical+r.Totals.High > 0
}

// cleanProse spells out the characters the copy law forbids, so quoting an
// offending line never makes a report offend too.
func cleanProse(s string) string {
	return strings.NewReplacer(
		"\u2014", "<U+2014>",
		"\u2013", "<U+2013>",
		"\u2026", "<U+2026>",
		strings.Repeat(".", 3), "<3 dots>",
	).Replace(s)
}

func cell(s string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "|", "\\|")
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + clipMarker
}

func summaryMarkdown(r Report) string {
	var b strings.Builder
	head := r.RepoHead
	if head == "" {
		head = "unknown"
	}
	fmt.Fprintf(&b, "# RSI summary\n\n")
	fmt.Fprintf(&b, "Head `%s`, started %s, took %d ms.\n\n", head, r.StartedAt.Format(time.RFC3339), r.DurationMS)
	b.WriteString("| Suite | Status | Checks | Duration ms |\n|---|---|---|---|\n")
	for _, s := range r.Suites {
		var checks []string
		for _, c := range s.Checks {
			checks = append(checks, c.Name+" "+c.Status)
		}
		detail := strings.Join(checks, ", ")
		if s.Reason != "" {
			detail = s.Reason
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %d |\n", cell(s.Name), s.Status, cell(detail), s.DurationMS)
	}

	t := r.Totals
	fmt.Fprintf(&b, "\n## Counts\n\ncritical %d, high %d, medium %d, low %d, total %d\n", t.Critical, t.High, t.Medium, t.Low, len(r.Shortcomings))

	rules := map[string]int{}
	var names []string
	for _, s := range r.Shortcomings {
		if rules[s.Rule] == 0 {
			names = append(names, s.Rule)
		}
		rules[s.Rule]++
	}
	sort.Strings(names)
	for i, name := range names {
		names[i] = fmt.Sprintf("%s %d", name, rules[name])
	}
	if len(names) > 0 {
		fmt.Fprintf(&b, "\nBy rule: %s\n", strings.Join(names, ", "))
	}

	b.WriteString("\n## Top shortcomings\n\n")
	if len(r.Shortcomings) == 0 {
		b.WriteString("None.\n")
	}
	for i, s := range r.Shortcomings {
		if i == summaryTop {
			fmt.Fprintf(&b, "\n%d more in report.json.\n", len(r.Shortcomings)-summaryTop)
			break
		}
		where := s.File
		if where == "" {
			where = "(repository)"
		} else if s.Line > 0 {
			where = fmt.Sprintf("%s:%d", s.File, s.Line)
		}
		text := s.Message
		if s.Snippet != "" {
			text += ": " + s.Snippet
		}
		fmt.Fprintf(&b, "%d. **%s** `%s` %s: %s\n", i+1, s.Severity, s.Rule, where, clipRunes(cell(text), summaryMsgRunes))
	}
	return cleanProse(b.String())
}

// writeReports writes report.json and summary.md under dir.
func writeReports(dir string, r Report) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(dir, "report.json"), append(data, '\n')); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, "summary.md"), []byte(summaryMarkdown(r)))
}

// writeAtomic writes through a temporary file and a rename, so readers never
// see a partial report.
func writeAtomic(path string, data []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Chmod(0o644); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
