package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestGoTestDigestNamesFailuresInsteadOfFrames(t *testing.T) {
	raw, err := os.ReadFile("testdata/gotest-fail.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	digest, ok := goTestDigest(string(raw), "", false)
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
	digest, ok := goTestDigest(stream, "", true)
	if !ok || digest != "1 of 1 tests passed in 1 packages." {
		t.Fatalf("digest = %q ok=%v", digest, ok)
	}
	if _, ok := goTestDigest("go: -race requires cgo\n", "", false); ok {
		t.Fatal("plain text was treated as go test -json output")
	}
}

func TestGoTestDigestKeepsRaceUnavailableSignal(t *testing.T) {
	stream := `{"ImportPath":"runtime/cgo","Action":"build-output","Output":"go: -race requires cgo; enable cgo by setting CGO_ENABLED=1\n"}
{"Action":"start","Package":"fx/a"}
{"Action":"fail","Package":"fx/a"}`
	digest, ok := goTestDigest(stream, "", false)
	if !ok || !raceUnavailable(digest) {
		t.Fatalf("race unavailable signal lost: %q", digest)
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
	if !strings.Contains(out, "FAIL fx/z TestLate") || !strings.Contains(out, "late assertion broke") || strings.Contains(out, `"Action"`) {
		t.Fatalf("sensor output does not name the failing test:\n%s", out)
	}
}
