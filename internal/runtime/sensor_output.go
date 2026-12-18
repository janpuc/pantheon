package runtime

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	sensorOutputLimit    = 2048
	goTestDigestLimit    = 4096
	goTestLinesPerTest   = 12
	goTestLinesPerPkg    = 15
	goTestBuildLineLimit = 20
	sensorStderrTail     = 15
)

// goTestDigest turns go test -json output into what a reader needs. A pass becomes one
// count line. A failure lists each failing test with the tail of its own output, failing
// packages without a failing test with their package output (panics, timeouts), and
// build errors as plain text. The raw stream starts with start and run frames, so a
// head excerpt never shows which test failed. ok is false when stdout held no events.
func goTestDigest(stdout, stderr string, passed bool) (digest string, ok bool) {
	type key = goTestKey
	outputs := map[key][]string{}
	var failedTests, failedPkgs []key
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
		switch ev.Action {
		case "build-output":
			build = append(build, strings.TrimRight(ev.Output, "\n"))
		case "output":
			k := key{ev.Package, ev.Test}
			outputs[k] = append(outputs[k], strings.TrimRight(ev.Output, "\n"))
		case "pass", "skip":
			if ev.Test != "" {
				testsTotal++
				if ev.Action == "pass" {
					testsPassed++
				}
			} else {
				pkgs[ev.Package] = true
			}
		case "fail":
			if ev.Test != "" {
				testsTotal++
				failedTests = append(failedTests, key{ev.Package, ev.Test})
			} else {
				pkgs[ev.Package] = true
				failedPkgs = append(failedPkgs, key{ev.Package, ""})
			}
		}
	}
	if !ok {
		return "", false
	}
	if passed {
		return fmt.Sprintf("%d of %d tests passed in %d packages.", testsPassed, testsTotal, len(pkgs)), true
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d of %d tests failed.\n", len(failedTests), testsTotal)
	if lines := nonEmptyLines(build, goTestBuildLineLimit, false); len(lines) > 0 {
		b.WriteString("Build output:\n" + strings.Join(lines, "\n") + "\n")
	}
	pkgWithFailedTest := map[string]bool{}
	for _, k := range failedTests {
		pkgWithFailedTest[k.pkg] = true
		// A parent test fails with its subtests. Its own output is only the summary line.
		if hasFailedSubtest(failedTests, k) {
			continue
		}
		fmt.Fprintf(&b, "FAIL %s %s\n", k.pkg, k.test)
		for _, l := range failureLines(testOutputLines(outputs[k]), goTestLinesPerTest) {
			b.WriteString("  " + l + "\n")
		}
	}
	for _, k := range failedPkgs {
		if pkgWithFailedTest[k.pkg] {
			continue
		}
		fmt.Fprintf(&b, "FAIL %s\n", k.pkg)
		for _, l := range failureLines(outputs[k], goTestLinesPerPkg) {
			b.WriteString("  " + l + "\n")
		}
	}
	if lines := nonEmptyLines(strings.Split(stderr, "\n"), sensorStderrTail, true); len(lines) > 0 {
		b.WriteString("Stderr:\n" + strings.Join(lines, "\n") + "\n")
	}
	out := strings.TrimSpace(b.String())
	if len(out) > goTestDigestLimit {
		out = strings.TrimSpace(out[:strings.LastIndex(out[:goTestDigestLimit], "\n")+1]) + "\n[digest truncated]"
	}
	return out, true
}

type goTestKey struct{ pkg, test string }

func hasFailedSubtest(failed []goTestKey, parent goTestKey) bool {
	for _, k := range failed {
		if k.pkg == parent.pkg && strings.HasPrefix(k.test, parent.test+"/") {
			return true
		}
	}
	return false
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

// failureLines keeps the end of a failure, where assertions land. A panic is read from
// its panic line forward instead, because the tail of a panic is only stack frames.
func failureLines(lines []string, n int) []string {
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "panic:") {
			return nonEmptyLines(lines[i:], n, false)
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

// excerptSensorOutput keeps the head and the tail of long output. Errors usually come
// last, so a head only excerpt hides them.
func excerptSensorOutput(out string) string {
	if len(out) <= sensorOutputLimit {
		return out
	}
	const head, tail = 640, 1280
	h := out[:head]
	if i := strings.LastIndexAny(h, "\n"); i > 0 {
		h = h[:i]
	}
	t := out[len(out)-tail:]
	if i := strings.IndexByte(t, '\n'); i >= 0 && i < len(t)-1 {
		t = t[i+1:]
	}
	omitted := len(out) - len(h) - len(t)
	return strings.TrimSpace(h) + fmt.Sprintf("\n[%d bytes omitted]\n", omitted) + strings.TrimSpace(t)
}
