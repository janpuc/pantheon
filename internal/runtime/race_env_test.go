package runtime

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

type gccSensorRuntime struct {
	commands [][]string
}

func (r *gccSensorRuntime) Driver() string { return "test" }
func (r *gccSensorRuntime) Create(context.Context, SandboxSpec) (SandboxHandle, error) {
	return SandboxHandle{}, nil
}
func (r *gccSensorRuntime) Destroy(context.Context, SandboxHandle) error { return nil }
func (r *gccSensorRuntime) StreamExec(context.Context, SandboxHandle, []string, io.Writer) error {
	return nil
}
func (r *gccSensorRuntime) Exec(_ context.Context, _ SandboxHandle, cmd []string, _ ExecOpts) (ExecResult, error) {
	r.commands = append(r.commands, slices.Clone(cmd))
	switch {
	case len(cmd) == 3 && cmd[0] == "sh" && strings.Contains(cmd[2], "command -v gcc"):
		return ExecResult{ExitCode: 0}, nil
	case len(cmd) >= 5 && cmd[0] == "env" && cmd[1] == "CGO_ENABLED=1" && cmd[2] == "go" && cmd[3] == "test":
		return ExecResult{Stdout: `{"Action":"pass","Package":"example.com/demo","Test":"TestOne"}`}, nil
	}
	return ExecResult{ExitCode: 1, Stderr: "unexpected command"}, nil
}

func TestRunSensorsEnablesCGOForRaceTestsWhenGCCExists(t *testing.T) {
	rt := &gccSensorRuntime{}
	verdicts, ok := RunSensors(t.Context(), rt, SandboxHandle{}, []brain.SensorSpec{{
		Name: "go-test-race", Command: []string{"go", "test", "-race", "-json", "./..."},
	}})
	if !ok || len(verdicts) != 1 || !verdicts[0].Passed || verdicts[0].PassCount == nil || *verdicts[0].PassCount != 1 {
		t.Fatalf("race sensor verdicts = %+v ok=%v", verdicts, ok)
	}
	want := []string{"env", "CGO_ENABLED=1", "go", "test", "-race", "-json", "./..."}
	if len(rt.commands) != 2 || !slices.Equal(rt.commands[1], want) {
		t.Fatalf("commands = %v, want probe then %v", rt.commands, want)
	}
}
