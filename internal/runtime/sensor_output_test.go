package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/redact"
	kubeexec "k8s.io/client-go/util/exec"
)

func TestGoTestDigestNamesFailuresInsteadOfFrames(t *testing.T) {
	raw, err := os.ReadFile("testdata/gotest-fail.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	digest, ok := goTestDigest(string(raw), "", false, nil)
	if !ok {
		t.Fatal("go test -json output was not recognized")
	}
	for _, want := range []string{
		"FAIL fx/a TestBad", "want 3 got 4",
		"FAIL fx/a TestParent/child", "child broke",
		"FAIL fx/b TestPanics", "assignment to entry in nil map",
		"undefined: undefinedThing",
	} {
		if !strings.Contains(digest, want) {
			t.Errorf("digest is missing %q:\n%s", want, digest)
		}
	}
	for _, noise := range []string{`"Action"`, "=== RUN", "noise line 0", "FAIL fx/a TestParent\n", "TestOK"} {
		if strings.Contains(digest, noise) {
			t.Errorf("digest still contains %q:\n%s", noise, digest)
		}
	}
	if len(digest) > goTestDigestLimit+40 {
		t.Fatalf("digest is %d bytes", len(digest))
	}
	head := string(raw)[:1024]
	if strings.Contains(head, "want 3 got 4") {
		t.Fatal("fixture no longer shows the head-only problem")
	}
}

func TestGoTestDigestPassIsOneLine(t *testing.T) {
	stream := `{"Action":"start","Package":"fx/a"}
{"Action":"run","Package":"fx/a","Test":"TestOK"}
{"Action":"output","Package":"fx/a","Test":"TestOK","Output":"=== RUN   TestOK\n"}
{"Action":"pass","Package":"fx/a","Test":"TestOK"}
{"Action":"pass","Package":"fx/a"}`
	digest, ok := goTestDigest(stream, "", true, nil)
	if !ok || digest != "1 of 1 tests passed in 1 packages." {
		t.Fatalf("digest = %q ok=%v", digest, ok)
	}
	if _, ok := goTestDigest("go: -race requires cgo\n", "", false, nil); ok {
		t.Fatal("plain text was treated as go test -json output")
	}
}

func TestRaceUnavailableReadsRawToolchainOutputOnly(t *testing.T) {
	toolchain := `{"ImportPath":"runtime/cgo","Action":"build-output","Output":"go: -race requires cgo\n"}`
	if !raceUnavailable(toolchain) {
		t.Fatal("toolchain build output must signal that race is unavailable")
	}
	fromTest := `{"Action":"output","Package":"fx/a","Test":"TestPrints","Output":"go: -race requires cgo\n"}
{"Action":"fail","Package":"fx/a","Test":"TestPrints"}`
	if raceUnavailable(fromTest) {
		t.Fatal("a test printing the toolchain message must not turn a race failure into a skip")
	}
}

func readFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestGoTestDigestShowsTimedOutTest(t *testing.T) {
	digest, ok := goTestDigest(readFixture(t, "gotest-timeout.jsonl"), "", false, nil)
	if !ok {
		t.Fatal("not recognized")
	}
	for _, want := range []string{"TestHangs (did not finish)", "DID NOT FINISH fx/slow TestHangs", "panic: test timed out", "waiting on the queue"} {
		if !strings.Contains(digest, want) {
			t.Errorf("timeout digest is missing %q:\n%s", want, digest)
		}
	}
	if strings.Contains(digest, "TestQuick") {
		t.Errorf("a passing test leaked into the digest:\n%s", digest)
	}
}

func TestGoTestDigestKeepsRaceReportFromAnotherTest(t *testing.T) {
	digest, ok := goTestDigest(readFixture(t, "gotest-race.jsonl"), "", false, nil)
	if !ok {
		t.Fatal("not recognized")
	}
	for _, want := range []string{"FAIL fx/racy TestWriterB", "race detected during execution of test", "DATA RACE in fx/racy", "WARNING: DATA RACE", "TestWriter"} {
		if !strings.Contains(digest, want) {
			t.Errorf("race digest is missing %q:\n%s", want, digest)
		}
	}
}

func TestGoTestDigestKeepsParentAssertion(t *testing.T) {
	stream := `{"Action":"run","Package":"fx/a","Test":"TestParent"}
{"Action":"output","Package":"fx/a","Test":"TestParent","Output":"    a_test.go:4: parent setup broke\n"}
{"Action":"run","Package":"fx/a","Test":"TestParent/child"}
{"Action":"output","Package":"fx/a","Test":"TestParent/child","Output":"    a_test.go:6: child broke\n"}
{"Action":"fail","Package":"fx/a","Test":"TestParent/child"}
{"Action":"output","Package":"fx/a","Test":"TestParent","Output":"--- FAIL: TestParent (0.00s)\n"}
{"Action":"fail","Package":"fx/a","Test":"TestParent"}
{"Action":"fail","Package":"fx/a"}`
	digest, _ := goTestDigest(stream, "", false, nil)
	if !strings.Contains(digest, "parent setup broke") || !strings.Contains(digest, "child broke") {
		t.Fatalf("parent or child assertion lost:\n%s", digest)
	}
}

func TestGoTestDigestBudgetKeepsEveryName(t *testing.T) {
	var b strings.Builder
	for i := range 15 {
		name := fmt.Sprintf("TestLoud%02d", i)
		fmt.Fprintf(&b, "{\"Action\":\"run\",\"Package\":\"fx/a\",\"Test\":%q}\n", name)
		for j := range 40 {
			fmt.Fprintf(&b, "{\"Action\":\"output\",\"Package\":\"fx/a\",\"Test\":%q,\"Output\":%q}\n", name, fmt.Sprintf("line %d %s\n", j, strings.Repeat("y", 400)))
		}
		fmt.Fprintf(&b, "{\"Action\":\"fail\",\"Package\":\"fx/a\",\"Test\":%q}\n", name)
	}
	b.WriteString(`{"Action":"fail","Package":"fx/a"}` + "\n")
	stderr := strings.Repeat("stderr noise\n", 100) + "final stderr line\n"
	digest, _ := goTestDigest(b.String(), stderr, false, nil)
	if len(digest) > goTestDigestLimit {
		t.Fatalf("digest is %d bytes, limit %d", len(digest), goTestDigestLimit)
	}
	for i := range 15 {
		if name := fmt.Sprintf("TestLoud%02d", i); !strings.Contains(digest, name) {
			t.Fatalf("budget dropped %s:\n%s", name, digest)
		}
	}
	if !strings.Contains(digest, "lines omitted]") || !strings.Contains(digest, "[line cut]") {
		t.Fatalf("budget markers missing:\n%s", digest)
	}
	if n := strings.Count(digest, "line 39 "); n != 15 {
		t.Fatalf("every failing test must keep its last line, kept %d:\n%s", n, digest)
	}
}

func TestGoTestDigestRedactsWholeStreamsBeforeExcerpts(t *testing.T) {
	redact := func(s string) string {
		for {
			i, j := strings.Index(s, "BEGIN KEY"), strings.Index(s, "END KEY")
			if i < 0 || j < i {
				return s
			}
			s = s[:i] + "[REDACTED]" + s[j+len("END KEY"):]
		}
	}
	stderr := "BEGIN KEY\n" + strings.Repeat("secretmaterial\n", 30) + "END KEY\nfailed\n"
	stream := `{"Action":"fail","Package":"fx/a"}`
	digest, _ := goTestDigest(stream, stderr, false, redact)
	if strings.Contains(digest, "secretmaterial") {
		t.Fatalf("secret survived because the tail lost its opening line:\n%s", digest)
	}
}

func TestExcerptSensorOutputKeepsTail(t *testing.T) {
	var b strings.Builder
	for i := range 200 {
		b.WriteString("progress line ")
		b.WriteString(strings.Repeat("x", i%7))
		b.WriteString("\n")
	}
	b.WriteString("main.go:12:3: real error at the end\n")
	out := excerptSensorOutput(b.String())
	if !strings.Contains(out, "real error at the end") || !strings.Contains(out, "bytes omitted]") || len(out) > sensorOutputLimit+64 {
		t.Fatalf("excerpt lost the tail or is too long (%d bytes):\n%s", len(out), out)
	}
	if short := "short output"; excerptSensorOutput(short) != short {
		t.Fatal("short output changed")
	}
}

func TestRunSensorsGoTestFailureShowsFailingTest(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the go toolchain")
	}
	rt := &LocalRuntime{BaseDir: filepath.Join(t.TempDir(), "workspace")}
	h, err := rt.Create(t.Context(), SandboxSpec{RunID: "digest"})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod":       "module fx\n\ngo 1.24\n",
		"a/a_test.go":  "package a\n\nimport \"testing\"\n\nfunc TestNoise(t *testing.T) {\n\tfor i := 0; i < 200; i++ {\n\t\tt.Logf(\"progress %d\", i)\n\t}\n}\n",
		"z/zz_test.go": "package z\n\nimport \"testing\"\n\nfunc TestLate(t *testing.T) { t.Fatal(\"late assertion broke\") }\n",
	}
	for name, body := range files {
		p := filepath.Join(h.WorkDir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	verdicts, ok := RunSensors(t.Context(), rt, h, []brain.SensorSpec{
		{Name: "go-test", Command: []string{"go", "test", "-json", "-v", "./..."}, Timeout: 120},
	})
	if ok || len(verdicts) != 1 {
		t.Fatalf("want one failing verdict, got ok=%v %+v", ok, verdicts)
	}
	out := verdicts[0].Output
	if !strings.Contains(out, "FAIL fx/z TestLate") || !strings.Contains(out, "late assertion broke") ||
		strings.Contains(out, `"Action"`) || strings.Contains(out, "Execution error:") {
		t.Fatalf("sensor output does not name the failing test:\n%s", out)
	}
}

type sensorExecErrorRuntime struct {
	LocalRuntime
	err error
}

func (rt sensorExecErrorRuntime) Exec(context.Context, SandboxHandle, []string, ExecOpts) (ExecResult, error) {
	out := `{"Action":"fail","Package":"example.com/pkg","Test":"TestTodo"}`
	return ExecResult{Stdout: out, ExitCode: 1}, rt.err
}

func TestExecuteSensorDistinguishesExitFromExecutionError(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		wantMessage bool
	}{
		{"nonzero exit", kubeexec.CodeExitError{Code: 1, Err: errors.New("command terminated with exit code 1")}, false},
		{"deadline", context.DeadlineExceeded, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sensor := brain.SensorSpec{Name: "go-test", Command: []string{"go", "test", "-json", "./..."}}
			v, _ := executeSensor(t.Context(), &sensorExecErrorRuntime{err: tc.err}, SandboxHandle{}, sensor, sensor.Command, ExecOpts{})
			if v.Passed || strings.Contains(v.Output, "Execution error:") != tc.wantMessage {
				t.Fatalf("unexpected verdict: %+v", v)
			}
		})
	}
}

func TestGoTestDigestKilledRunListsUnfinishedTests(t *testing.T) {
	stream := `{"Action":"start","Package":"fx/a"}
{"Action":"run","Package":"fx/a","Test":"TestQuick"}
{"Action":"pass","Package":"fx/a","Test":"TestQuick"}
{"Action":"run","Package":"fx/a","Test":"TestSlow"}
{"Action":"output","Package":"fx/a","Test":"TestSlow","Output":"    a_test.go:9: still indexing\n"}`
	digest, ok := goTestDigest(stream, "", false, nil)
	if !ok || !strings.Contains(digest, "DID NOT FINISH fx/a TestSlow") || !strings.Contains(digest, "still indexing") || strings.Contains(digest, "TestQuick") {
		t.Fatalf("killed run digest:\n%s", digest)
	}
}

func TestGoTestDigestRaceReportSurvivesNoise(t *testing.T) {
	var b strings.Builder
	for i := range 30 {
		name := fmt.Sprintf("TestNoisy%02d", i)
		for j := range 20 {
			fmt.Fprintf(&b, "{\"Action\":\"output\",\"Package\":\"fx/a\",\"Test\":%q,\"Output\":%q}\n", name, fmt.Sprintf("noise %d %s\n", j, strings.Repeat("n", 200)))
		}
		fmt.Fprintf(&b, "{\"Action\":\"fail\",\"Package\":\"fx/a\",\"Test\":%q}\n", name)
	}
	b.WriteString(`{"Action":"output","Package":"fx/a","Test":"TestQuiet","Output":"WARNING: DATA RACE\n"}` + "\n")
	b.WriteString(`{"Action":"output","Package":"fx/a","Test":"TestQuiet","Output":"Write at 0x00c000 by goroutine 7:\n"}` + "\n")
	b.WriteString(`{"Action":"output","Package":"fx/a","Test":"TestQuiet","Output":"  fx/a.bump()\n"}` + "\n")
	b.WriteString(`{"Action":"fail","Package":"fx/a"}` + "\n")
	digest, _ := goTestDigest(b.String(), "", false, nil)
	for _, want := range []string{"DATA RACE in fx/a", "WARNING: DATA RACE", "Write at 0x00c000", "fx/a.bump()"} {
		if !strings.Contains(digest, want) {
			t.Errorf("race report lost %q:\n%s", want, digest)
		}
	}
	if len(digest) > goTestDigestLimit {
		t.Fatalf("digest is %d bytes", len(digest))
	}
}

func TestGoTestDigestLongNamesKeepPackageHeading(t *testing.T) {
	var b strings.Builder
	for i := range 20 {
		name := fmt.Sprintf("TestTable/%s_%02d", strings.Repeat("case", 40), i)
		fmt.Fprintf(&b, "{\"Action\":\"fail\",\"Package\":\"fx/a\",\"Test\":%q}\n", name)
	}
	b.WriteString(`{"Action":"fail","Package":"fx/a"}` + "\n")
	b.WriteString(`{"Action":"output","Package":"fx/z","Output":"panic: init failed\n"}` + "\n")
	b.WriteString(`{"Action":"fail","Package":"fx/z"}` + "\n")
	digest, _ := goTestDigest(b.String(), "", false, nil)
	if !strings.Contains(digest, "\nFAIL fx/z\n") || !strings.Contains(digest, "panic: init failed") || len(digest) > goTestDigestLimit {
		t.Fatalf("package only failure lost behind long names (%d bytes):\n%s", len(digest), digest)
	}
}

func TestGoTestDigestRedactsTestNames(t *testing.T) {
	redact := func(s string) string { return strings.ReplaceAll(s, "tok_SECRET123", "[REDACTED]") }
	stream := `{"Action":"run","Package":"fx/a","Test":"TestAuth/tok_SECRET123"}
{"Action":"fail","Package":"fx/a","Test":"TestAuth/tok_SECRET123"}
{"Action":"run","Package":"fx/a","Test":"TestHang/tok_SECRET123"}
{"Action":"fail","Package":"fx/a"}`
	digest, _ := goTestDigest(stream, "", false, redact)
	if strings.Contains(digest, "SECRET123") || !strings.Contains(digest, "[REDACTED]") {
		t.Fatalf("secret in a test name survived:\n%s", digest)
	}
}

func TestGoTestDigestRaceBeatsManyHeadings(t *testing.T) {
	var b strings.Builder
	for i := range 25 {
		name := fmt.Sprintf("TestTable/%s_%02d", strings.Repeat("case", 30), i)
		fmt.Fprintf(&b, "{\"Action\":\"fail\",\"Package\":\"fx/a\",\"Test\":%q}\n", name)
	}
	b.WriteString(`{"Action":"output","Package":"fx/a","Test":"TestQuiet","Output":"WARNING: DATA RACE\n"}` + "\n")
	b.WriteString(`{"Action":"output","Package":"fx/a","Test":"TestQuiet","Output":"Write at 0x00c000 by goroutine 7:\n"}` + "\n")
	b.WriteString(`{"Action":"fail","Package":"fx/a"}` + "\n")
	digest, _ := goTestDigest(b.String(), "", false, nil)
	if !strings.Contains(digest, "WARNING: DATA RACE") || !strings.Contains(digest, "Write at 0x00c000") || len(digest) > goTestDigestLimit {
		t.Fatalf("race report lost behind headings (%d bytes):\n%s", len(digest), digest)
	}
}

func TestGoTestDigestRealRedactorCatchesTokenInSubtestName(t *testing.T) {
	tok := "ghp_" + strings.Repeat("Zz09", 6)
	stream := fmt.Sprintf(`{"Action":"run","Package":"fx/a","Test":"TestAuth/with_%[1]s_case"}
{"Action":"output","Package":"fx/a","Test":"TestAuth/with_%[1]s_case","Output":"    a_test.go:3: rejected\n"}
{"Action":"fail","Package":"fx/a","Test":"TestAuth/with_%[1]s_case"}
{"Action":"fail","Package":"fx/a"}`, tok)
	digest, _ := goTestDigest(stream, "", false, redact.RedactText)
	if strings.Contains(digest, tok) || !strings.Contains(digest, "[REDACTED_TOKEN]") {
		t.Fatalf("token in a subtest name survived:\n%s", digest)
	}
}
