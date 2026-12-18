package runtime

import (
	"encoding/json"
	"fmt"
	"slices"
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
	goTestNameBytes      = 120
	goTestNamesBytes     = 800
	goTestRaceMinBody    = 700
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
	// A test is unfinished when its package failed or never reported at all, which is
	// what a sandbox deadline that kills go test looks like.
	var incomplete []goTestKey
	for _, k := range started {
		if !finished[k] && (failedPkg[k.pkg] || !finished[goTestKey{k.pkg, ""}]) {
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
	if names := testNames(failedTests, incomplete, packageOnlyFailures(failedPkgs, failedTests, incomplete)); len(names) > 0 {
		d.line(failedLine(names, redact))
	}
	var blocks []digestBlock
	if lines := clipLines(nonEmptyLines(strings.Split(redact(strings.Join(build, "\n")), "\n"), goTestBuildLineLimit, false)); len(lines) > 0 {
		blocks = append(blocks, digestBlock{"Build output:", lines, true, 0})
	}
	// Build errors, races and package crashes come before single tests, whose names
	// are already on the Failed line.
	pkgShown := map[string]bool{}
	var testBlocks []digestBlock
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
		testBlocks = append(testBlocks, digestBlock{heading("FAIL ", k.pkg+" "+k.test, redact), indent(clipLines(failureLines(lines, goTestLinesPerTest))), startsWithCrash(lines), 0})
	}
	for _, k := range incomplete {
		pkgShown[k.pkg] = true
		lines := testOutputLines(strings.Split(redact(strings.Join(outputs[k], "\n")), "\n"))
		testBlocks = append(testBlocks, digestBlock{heading("DID NOT FINISH ", k.pkg+" "+k.test, redact), indent(clipLines(failureLines(lines, goTestLinesPerTest))), startsWithCrash(lines), 0})
	}
	for _, pkg := range sortedFailedPkgs(failedPkgs) {
		if report := raceReport(pkg, outputs, redact); len(report) > 0 {
			blocks = append(blocks, digestBlock{heading("DATA RACE in ", pkg, redact), indent(clipLines(report)), true, goTestRaceMinBody})
		}
		if pkgShown[pkg] {
			continue
		}
		lines := strings.Split(redact(strings.Join(outputs[goTestKey{pkg, ""}], "\n")), "\n")
		blocks = append(blocks, digestBlock{heading("FAIL ", pkg, redact), indent(clipLines(failureLines(lines, goTestLinesPerPkg))), startsWithCrash(lines), 0})
	}
	blocks = append(blocks, testBlocks...)
	if lines := clipLines(nonEmptyLines(strings.Split(redact(stderr), "\n"), sensorStderrTail, true)); len(lines) > 0 {
		blocks = append(blocks, digestBlock{"Stderr:", lines, false, 0})
	}
	d.blocks(blocks)
	return d.String(), true
}

// digestBuilder writes sections up to a byte limit and counts any it could not fit.
type digestBuilder struct {
	b       strings.Builder
	limit   int
	omitted int
}

func (d *digestBuilder) line(s string) {
	d.block(s, nil)
}

type digestBlock struct {
	header   string
	lines    []string
	keepHead bool
	minBody  int
}

// blocks writes sections so that every heading fits first. The body room left after
// all remaining headings is shared evenly, and a section that needs less passes the
// rest on. A section with minBody gets at least that much, so a data race report keeps
// its warning and first frames next to noisy test output.
func (d *digestBuilder) blocks(blocks []digestBlock) {
	headers := 0
	for _, blk := range blocks {
		headers += len(blk.header) + 1
	}
	for i, blk := range blocks {
		headers -= len(blk.header) + 1
		bodyRoom := d.limit - 64 - d.b.Len() - headers - len(blk.header) - 1
		share := bodyRoom / (len(blocks) - i)
		if blk.minBody > share {
			// A minimum outranks headings still to come. Their names are on the
			// Failed line, and a race report has nowhere else to appear.
			share = min(blk.minBody, d.limit-64-d.b.Len()-len(blk.header)-1)
		}
		d.block(blk.header, fitLines(blk.lines, share, blk.keepHead))
	}
}

func fitLines(lines []string, share int, keepHead bool) []string {
	const marker = 24
	if len(lines) == 0 || share <= 0 {
		return nil
	}
	total := 0
	for _, l := range lines {
		total += len(l) + 1
	}
	if total <= share {
		return lines
	}
	budget := share - marker
	ordered := slices.Clone(lines)
	if !keepHead {
		slices.Reverse(ordered)
	}
	var kept []string
	for _, l := range ordered {
		if len(l)+1 > budget {
			if len(kept) == 0 && budget > 40 {
				kept = append(kept, strings.ToValidUTF8(l[:budget-12], "")+" [line cut]")
			}
			break
		}
		kept = append(kept, l)
		budget -= len(l) + 1
	}
	if !keepHead {
		slices.Reverse(kept)
	}
	note := fmt.Sprintf("  [%d lines omitted]", len(lines)-len(kept))
	if share < marker {
		// Even the marker does not fit. Leave the room to later headings.
		return kept
	}
	if keepHead {
		return append(kept, note)
	}
	return append([]string{note}, kept...)
}

// block adds a heading and as many of its lines as fit. A heading always gets in while
// any room is left, so a noisy early section cannot hide which later checks failed.
func (d *digestBuilder) block(header string, lines []string) {
	const reserve = 64
	room := d.limit - reserve - d.b.Len() - 1
	if room <= 0 {
		d.omitted++
		return
	}
	if len(header) > room {
		header = strings.ToValidUTF8(header[:room], "")
	}
	if d.b.Len() > 0 {
		d.b.WriteByte('\n')
	}
	d.b.WriteString(header)
	room -= len(header)
	for i, l := range lines {
		if len(l)+1 > room {
			fmt.Fprintf(&d.b, "\n  [%d lines omitted]", len(lines)-i)
			return
		}
		d.b.WriteString("\n" + l)
		room -= len(l) + 1
	}
}

func (d *digestBuilder) String() string {
	out := d.b.String()
	if d.omitted > 0 {
		out += fmt.Sprintf("\n[%d more sections omitted]", d.omitted)
	}
	return out
}

func packageOnlyFailures(pkgs, failed, incomplete []goTestKey) []string {
	has := map[string]bool{}
	for _, k := range append(slices.Clone(failed), incomplete...) {
		has[k.pkg] = true
	}
	var out []string
	for _, pkg := range sortedFailedPkgs(pkgs) {
		if !has[pkg] {
			out = append(out, pkg)
		}
	}
	return out
}

func heading(prefix, name string, redact func(string) string) string {
	name = redact(name)
	if len(name) > goTestNameBytes {
		name = strings.ToValidUTF8(name[:goTestNameBytes], "") + " [cut]"
	}
	return prefix + name
}

// failedLine lists failure names within a fixed size so headings below always fit.
func failedLine(names []string, redact func(string) string) string {
	line := "Failed:"
	for i, n := range names {
		n = redact(n)
		if len(n) > goTestNameBytes {
			n = strings.ToValidUTF8(n[:goTestNameBytes], "") + " [cut]"
		}
		sep := " "
		if i > 0 {
			sep = ", "
		}
		if len(line)+len(sep)+len(n) > goTestNamesBytes {
			return line + fmt.Sprintf(", %d more", len(names)-i)
		}
		line += sep + n
	}
	return line
}

func testNames(failed, incomplete []goTestKey, pkgOnly []string) []string {
	names := make([]string, 0, len(failed)+len(incomplete)+len(pkgOnly))
	for _, k := range failed {
		if !hasFailedSubtest(failed, k) {
			names = append(names, k.test)
		}
	}
	for _, k := range incomplete {
		names = append(names, k.test+" (did not finish)")
	}
	for _, pkg := range pkgOnly {
		names = append(names, pkg+" (package)")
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

// startsWithCrash reports whether failureLines will read the lines from a panic or a
// data race forward.
func startsWithCrash(lines []string) bool {
	for _, l := range lines {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "panic:") || strings.Contains(t, "WARNING: DATA RACE") {
			return true
		}
	}
	return false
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
