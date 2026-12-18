package runtime

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const (
	sensorOutputLimit    = 2048
	goTestDigestLimit    = 4096
	goTestLinesPerTest   = 12
	goTestLinesPerPkg    = 15
	goTestRaceLines      = 30
	goTestBuildLineLimit = 20
	goTestNamesLimit     = 20
	goTestLineBytes      = 300
	sensorStderrTail     = 15
)

type goTestKey struct{ pkg, test string }

// goTestDigest turns go test -json output into what a reader needs. A pass becomes one
// count line. A failure first names every failing test, then shows each one with the
// end of its own output, tests that never finished (a timeout or a crash kills the
// package before they report), the first data race report of each failing package,
// failing packages without a failing test, build errors and the stderr tail. The raw
// stream starts with start and run frames, so a head excerpt never showed what failed.
// redact runs on each whole stream before any excerpt is taken, so a secret split over
// two lines cannot survive by losing its first line. ok is false when stdout held no
// go test events.
func goTestDigest(stdout, stderr string, passed bool, redact func(string) string) (digest string, ok bool) {
	if redact == nil {
		redact = func(s string) string { return s }
	}
	outputs := map[goTestKey][]string{}
	finished := map[goTestKey]bool{}
	var started, failedTests, failedPkgs []goTestKey
	var build []string
	pkgs := map[string]bool{}
	testsPassed, testsTotal := 0, 0
	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		var ev struct{ Action, Package, Test, Output, ImportPath string }
		if json.Unmarshal([]byte(line), &ev) != nil || (ev.Package == "" && ev.ImportPath == "") {
			build = append(build, line)
			continue
		}
		ok = true
		k := goTestKey{ev.Package, ev.Test}
		switch ev.Action {
		case "build-output":
			build = append(build, strings.TrimRight(ev.Output, "\n"))
		case "run":
			started = append(started, k)
		case "output":
			outputs[k] = append(outputs[k], strings.TrimRight(ev.Output, "\n"))
		case "pass", "skip", "fail":
			finished[k] = true
			if ev.Test == "" {
				pkgs[ev.Package] = true
				if ev.Action == "fail" {
					failedPkgs = append(failedPkgs, k)
				}
				continue
			}
			testsTotal++
			switch ev.Action {
			case "pass":
				testsPassed++
			case "fail":
				failedTests = append(failedTests, k)
			}
		}
	}
	if !ok {
		return "", false
	}
	if passed {
		return fmt.Sprintf("%d of %d tests passed in %d packages.", testsPassed, testsTotal, len(pkgs)), true
	}
	failedPkg := map[string]bool{}
	for _, k := range failedPkgs {
		failedPkg[k.pkg] = true
	}
	var incomplete []goTestKey
	for _, k := range started {
		if !finished[k] && failedPkg[k.pkg] {
			incomplete = append(incomplete, k)
		}
	}

	var d digestBuilder
	d.limit = goTestDigestLimit
	summary := fmt.Sprintf("%d of %d tests failed.", len(failedTests), testsTotal)
	if len(incomplete) > 0 {
		summary = fmt.Sprintf("%d of %d tests failed, %d did not finish.", len(failedTests), testsTotal, len(incomplete))
	}
	d.line(summary)
	if names := testNames(failedTests, incomplete); len(names) > 0 {
		d.line("Failed: " + strings.Join(names, ", "))
	}
	if lines := clipLines(nonEmptyLines(strings.Split(redact(strings.Join(build, "\n")), "\n"), goTestBuildLineLimit, false)); len(lines) > 0 {
		d.block("Build output:", lines)
	}
	pkgShown := map[string]bool{}
	for _, k := range failedTests {
		pkgShown[k.pkg] = true
		lines := testOutputLines(strings.Split(redact(strings.Join(outputs[k], "\n")), "\n"))
		if hasFailedSubtest(failedTests, k) {
			// A parent fails with its children. Keep only its own assertions.
			lines = withoutSummaryLines(lines)
			if len(lines) == 0 {
				continue
			}
		}
		d.block("FAIL "+k.pkg+" "+k.test, indent(clipLines(failureLines(lines, goTestLinesPerTest))))
	}
	for _, k := range incomplete {
		pkgShown[k.pkg] = true
		lines := testOutputLines(strings.Split(redact(strings.Join(outputs[k], "\n")), "\n"))
		d.block("DID NOT FINISH "+k.pkg+" "+k.test, indent(clipLines(failureLines(lines, goTestLinesPerTest))))
	}
	for _, pkg := range sortedFailedPkgs(failedPkgs) {
		if report := raceReport(pkg, outputs, redact); len(report) > 0 {
			d.block("DATA RACE in "+pkg, indent(clipLines(report)))
		}
		if pkgShown[pkg] {
			continue
		}
		lines := strings.Split(redact(strings.Join(outputs[goTestKey{pkg, ""}], "\n")), "\n")
		d.block("FAIL "+pkg, indent(clipLines(failureLines(lines, goTestLinesPerPkg))))
	}
	if lines := clipLines(nonEmptyLines(strings.Split(redact(stderr), "\n"), sensorStderrTail, true)); len(lines) > 0 {
		d.block("Stderr:", lines)
	}
	return d.String(), true
}

// digestBuilder adds whole sections while they fit and then counts what it left out,
// so one noisy section cannot push every later failure out of view.
type digestBuilder struct {
	b       strings.Builder
	limit   int
	omitted int
}

func (d *digestBuilder) line(s string) {
	d.block(s, nil)
}

func (d *digestBuilder) block(header string, lines []string) {
	text := header
	if len(lines) > 0 {
		text += "\n" + strings.Join(lines, "\n")
	}
	const reserve = 64
	if d.b.Len()+len(text)+1 > d.limit-reserve {
		if d.b.Len() == 0 {
			text = strings.ToValidUTF8(text[:d.limit-reserve], "")
		} else {
			d.omitted++
			return
		}
	}
	if d.b.Len() > 0 {
		d.b.WriteByte('\n')
	}
	d.b.WriteString(text)
}

func (d *digestBuilder) String() string {
	out := d.b.String()
	if d.omitted > 0 {
		out += fmt.Sprintf("\n[%d more sections omitted]", d.omitted)
	}
	return out
}

func testNames(failed, incomplete []goTestKey) []string {
	names := make([]string, 0, len(failed)+len(incomplete))
	for _, k := range failed {
		if !hasFailedSubtest(failed, k) {
			names = append(names, k.test)
		}
	}
	for _, k := range incomplete {
		names = append(names, k.test+" (did not finish)")
	}
	if len(names) > goTestNamesLimit {
		more := len(names) - goTestNamesLimit
		names = append(names[:goTestNamesLimit], fmt.Sprintf("%d more", more))
	}
	return names
}

func hasFailedSubtest(failed []goTestKey, parent goTestKey) bool {
	for _, k := range failed {
		if k.pkg == parent.pkg && strings.HasPrefix(k.test, parent.test+"/") {
			return true
		}
	}
	return false
}

func sortedFailedPkgs(keys []goTestKey) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range keys {
		if !seen[k.pkg] {
			seen[k.pkg] = true
			out = append(out, k.pkg)
		}
	}
	sort.Strings(out)
	return out
}

// raceReport returns the first data race report printed anywhere in a package. The
// race detector writes it into whichever test is running, which with parallel tests is
// not always the test that fails.
func raceReport(pkg string, outputs map[goTestKey][]string, redact func(string) string) []string {
	keys := make([]goTestKey, 0)
	for k := range outputs {
		if k.pkg == pkg {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].test < keys[j].test })
	for _, k := range keys {
		lines := strings.Split(redact(strings.Join(outputs[k], "\n")), "\n")
		for i, l := range lines {
			if strings.Contains(l, "WARNING: DATA RACE") {
				return nonEmptyLines(lines[i:], goTestRaceLines, false)
			}
		}
	}
	return nil
}

// testOutputLines drops the frame lines go test prints around each test.
func testOutputLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "=== RUN") || strings.HasPrefix(t, "=== PAUSE") || strings.HasPrefix(t, "=== CONT") || strings.HasPrefix(t, "=== NAME") {
			continue
		}
		out = append(out, l)
	}
	return out
}

func withoutSummaryLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "--- FAIL") || strings.HasPrefix(t, "--- PASS") || strings.HasPrefix(t, "--- SKIP") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// failureLines keeps the end of a failure, where assertions land. A panic or a data
// race is read from its first line forward instead, because its tail is stack frames,
// with a few lines of the test's own output before it for context.
func failureLines(lines []string, n int) []string {
	const contextLines = 3
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "panic:") || strings.Contains(t, "WARNING: DATA RACE") {
			before := nonEmptyLines(lines[:i], contextLines, true)
			return append(before, nonEmptyLines(lines[i:], n-len(before), false)...)
		}
	}
	return nonEmptyLines(lines, n, true)
}

// nonEmptyLines keeps at most n non-blank lines, from the end when tail is true.
func nonEmptyLines(lines []string, n int, tail bool) []string {
	kept := make([]string, 0, len(lines))
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			kept = append(kept, l)
		}
	}
	if len(kept) <= n {
		return kept
	}
	if tail {
		return kept[len(kept)-n:]
	}
	return kept[:n]
}

func clipLines(lines []string) []string {
	for i, l := range lines {
		if len(l) > goTestLineBytes {
			lines[i] = strings.ToValidUTF8(l[:goTestLineBytes], "") + " [line cut]"
		}
	}
	return lines
}

func indent(lines []string) []string {
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return lines
}

// excerptSensorOutput keeps the head and the tail of long output. Errors usually come
// last, so a head only excerpt hides them. Callers redact before excerpting.
func excerptSensorOutput(out string) string {
	if len(out) <= sensorOutputLimit {
		return out
	}
	const head, tail = 640, 1280
	h := out[:head]
	if i := strings.LastIndexByte(h, '\n'); i > 0 {
		h = h[:i]
	}
	t := out[len(out)-tail:]
	if i := strings.IndexByte(t, '\n'); i >= 0 && i < len(t)-1 {
		t = t[i+1:]
	}
	omitted := len(out) - len(h) - len(t)
	return strings.ToValidUTF8(strings.TrimSpace(h), "") + fmt.Sprintf("\n[%d bytes omitted]\n", omitted) + strings.ToValidUTF8(strings.TrimSpace(t), "")
}
