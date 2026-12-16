package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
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
