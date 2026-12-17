package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

type raceSensorRuntime struct {
	LocalRuntime
	commands    []string
	raceFailure bool
}

func (r *raceSensorRuntime) Exec(_ context.Context, _ SandboxHandle, cmd []string, _ ExecOpts) (ExecResult, error) {
	r.commands = append(r.commands, strings.Join(cmd, " "))
	switch {
	case slices.Contains(cmd, "-race"):
		if r.raceFailure {
			return ExecResult{ExitCode: 1, Stdout: strings.Join([]string{
				`{"Action":"pass","Package":"example.com/demo","Test":"TestOne"}`,
				`{"Action":"output","Package":"example.com/demo","Test":"TestTwo","Output":"-race requires cgo"}`,
				`{"Action":"fail","Package":"example.com/demo","Test":"TestTwo"}`,
			}, "\n")}, errors.New("exit status 1")
		}
		return ExecResult{ExitCode: 2, DurationMs: 8, Stderr: "go: -race requires cgo"}, errors.New("exit status 2")
	case cmd[1] == "test":
		return ExecResult{DurationMs: 12, Stdout: strings.Join([]string{
			`{"Action":"pass","Package":"example.com/demo","Test":"TestOne"}`,
			`{"Action":"pass","Package":"example.com/demo","Test":"TestTwo"}`,
			`{"Action":"skip","Package":"example.com/demo","Test":"TestThree"}`,
			`{"Action":"pass","Package":"example.com/demo"}`,
		}, "\n")}, nil
	case cmd[1] == "list":
		return ExecResult{Stdout: "example.com/demo\nexample.com/demo/sub\n"}, nil
	case cmd[1] == "vet":
		return ExecResult{DurationMs: 6}, nil
	}
	return ExecResult{}, fmt.Errorf("unexpected command %v", cmd)
}

func TestGoAutoSensorsRunVetAndFallBackFromUnavailableRaceDetector(t *testing.T) {
	sensors := DetectAutoSensors("/workspace", map[string]string{"go.mod": "module example.com/demo"})
	rt := &raceSensorRuntime{}
	verdicts, ok := RunSensors(t.Context(), rt, SandboxHandle{}, sensors)
	if !ok || len(verdicts) != 3 || verdicts[0].Name != "go-vet" || verdicts[1].Status != "skipped" || verdicts[2].Name != "go-test" {
		t.Fatalf("bad verdicts: %+v", verdicts)
	}
	test := verdicts[2]
	if test.PassCount == nil || *test.PassCount != 2 || test.TotalCount == nil || *test.TotalCount != 3 || test.DurationMs != 12 || !strings.Contains(test.Reason, "without the race detector") {
		t.Fatalf("bad test counts or missing fallback explanation: %+v", test)
	}
	vet := verdicts[0]
	if vet.PassCount == nil || *vet.PassCount != 2 || vet.TotalCount == nil || *vet.TotalCount != 2 {
		t.Fatalf("bad vet counts: %+v", vet)
	}
	if !slices.Contains(rt.commands, "go vet ./...") || !slices.Contains(rt.commands, "go test -race -json ./...") || !slices.Contains(rt.commands, "go test -json ./...") {
		t.Fatalf("bad sensor commands: %v", rt.commands)
	}
}

func TestGoRaceFailureIsNotRetriedWithoutRaceWhenTestPrintsDiagnostic(t *testing.T) {
	sensors := DetectAutoSensors("/workspace", map[string]string{"go.mod": "module example.com/demo"})
	rt := &raceSensorRuntime{raceFailure: true}
	verdicts, ok := RunSensors(t.Context(), rt, SandboxHandle{}, sensors)
	if ok || len(verdicts) != 2 || verdicts[1].Status != "failed" || slices.Contains(rt.commands, "go test -json ./...") {
		t.Fatalf("test output incorrectly disabled the race detector: %+v %v", verdicts, rt.commands)
	}
	v := verdicts[1]
	if v.PassCount == nil || *v.PassCount != 1 || v.TotalCount == nil || *v.TotalCount != 2 {
		t.Fatalf("incorrect race failure counts: %+v", v)
	}
}

func TestDetectAutoSensors(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string
		wantName string
	}{
		{
			name:     "go",
			files:    map[string]string{"go.mod": "module demo\n", "main.go": "package main\n"},
			wantName: "go-vet",
		},
		{
			name:     "node-test",
			files:    map[string]string{"package.json": `{"scripts":{"test":"vitest run"}}`},
			wantName: "npm-test",
		},
		{
			name:     "node-build",
			files:    map[string]string{"package.json": `{"scripts":{"build":"vite build"}}`},
			wantName: "npm-build",
		},
		{
			name:     "python",
			files:    map[string]string{"pyproject.toml": "[project]\nname='demo'\n", "test_app.py": "def test_ok(): pass\n"},
			wantName: "python-test",
		},
		{
			name:     "rust",
			files:    map[string]string{"Cargo.toml": "[package]\nname='demo'\n"},
			wantName: "cargo-test",
		},
		{
			name:     "makefile",
			files:    map[string]string{"Makefile": "test:\n\techo ok\n"},
			wantName: "make-test",
		},
		{
			name:     "static-web",
			files:    map[string]string{"index.html": "<!doctype html><html><body>Hi</body></html>"},
			wantName: "web-bundle-check",
		},
		{
			name:     "helm-chart",
			files:    map[string]string{"Chart.yaml": "apiVersion: v2\nname: demo\n"},
			wantName: "helm-lint",
		},
		{
			name:     "mise-tasks",
			files:    map[string]string{"mise.toml": "[tasks.test]\nrun = 'echo ok'\n"},
			wantName: "mise-test",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sensors := DetectAutoSensors("/workspace", tc.files)
			if len(sensors) == 0 {
				t.Fatalf("expected at least 1 sensor")
			}
			if sensors[0].Name != tc.wantName {
				t.Fatalf("got sensor %q, want %q", sensors[0].Name, tc.wantName)
			}
		})
	}
}

func TestScopeGoSensorsTestsOnlyChangedPackages(t *testing.T) {
	detected := DetectAutoSensors("/workspace", map[string]string{"go.mod": "module example.com/demo", "Chart.yaml": "present"})
	workspace := []string{"go.mod", "main.go", "internal/a/a.go", "internal/a/a_test.go", "internal/b/b.go", "internal/c/c.go"}
	changed := []string{"README.md", "internal/a/a_test.go", "internal/b/b.go", "internal/gone/gone.go"}
	got := ScopeGoSensors(detected, changed, workspace)
	names := make([]string, len(got))
	for i, s := range got {
		names[i] = s.Name
	}
	if !slices.Equal(names, []string{"go-fmt", "go-vet", "go-test-race", "helm-lint"}) {
		t.Fatalf("sensor names = %v", names)
	}
	if want := []string{"internal/a/a_test.go", "internal/b/b.go"}; !slices.Equal(got[0].Command[4:], want) {
		t.Fatalf("go-fmt files = %v, want %v", got[0].Command[4:], want)
	}
	if want := "go vet -p 2 ./..."; strings.Join(got[1].Command, " ") != want || got[1].Timeout != 300 {
		t.Fatalf("go-vet = %v timeout %d", got[1].Command, got[1].Timeout)
	}
	if want := "go test -race -json -p 2 ./internal/a ./internal/b"; strings.Join(got[2].Command, " ") != want || got[2].Timeout != 300 {
		t.Fatalf("go-test = %v timeout %d", got[2].Command, got[2].Timeout)
	}
	for _, s := range got {
		if err := router.CheckCommand(strings.Join(s.Command, " ")); err != nil {
			t.Fatalf("%s is blocked by the command guard: %v", s.Name, err)
		}
	}
}

func TestScopeGoSensorsFallsBackToWholeModule(t *testing.T) {
	detected := DetectAutoSensors("/workspace", map[string]string{"go.mod": "module example.com/demo"})
	workspace := []string{"go.mod", "internal/a/a.go", "tools/go.mod", "tools/x/x.go", "internal/a/testdata/gen.go"}
	for name, changed := range map[string][]string{
		"go.mod changed":  {"go.mod", "internal/a/a.go"},
		"go.sum changed":  {"go.sum", "internal/a/a.go"},
		"no Go package":   {"README.md"},
		"nested module":   {"tools/x/x.go"},
		"testdata source": {"internal/a/testdata/gen.go"},
	} {
		got := ScopeGoSensors(detected, changed, workspace)
		test := got[slices.IndexFunc(got, func(s brain.SensorSpec) bool { return s.Name == "go-test-race" })]
		if want := "go test -race -json -p 2 ./..."; strings.Join(test.Command, " ") != want {
			t.Errorf("%s: go-test = %v, want %s", name, test.Command, want)
		}
	}
	if got := ScopeGoSensors([]brain.SensorSpec{{Name: "npm-test"}}, []string{"a.go"}, []string{"a.go"}); len(got) != 1 || got[0].Name != "npm-test" {
		t.Fatalf("non-Go sensors changed: %+v", got)
	}
}

func TestScopedGoFmtSensorReportsUnformattedFiles(t *testing.T) {
	if _, err := exec.LookPath("gofmt"); err != nil {
		t.Skip("gofmt is not installed")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ok.go"), []byte("package demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.go"), []byte("package demo\nfunc  F( ) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	detected := DetectAutoSensors(dir, map[string]string{"go.mod": "module example.com/demo"})
	run := func(changed ...string) brain.SensorVerdict {
		fmtSensor := ScopeGoSensors(detected, changed, []string{"go.mod", "ok.go", "bad.go"})[0]
		verdicts, _ := RunSensors(t.Context(), &LocalRuntime{}, SandboxHandle{WorkDir: dir}, []brain.SensorSpec{fmtSensor})
		return verdicts[0]
	}
	if v := run("ok.go"); !v.Passed {
		t.Fatalf("formatted file failed go-fmt: %+v", v)
	}
	if v := run("ok.go", "bad.go"); v.Passed || !strings.Contains(v.Output, "bad.go") {
		t.Fatalf("unformatted file passed go-fmt: %+v", v)
	}
}
