package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

// SandboxSpec describes an isolated worker sandbox.
type SandboxSpec struct {
	RunID          string
	ProjectID      string
	Image          string
	Namespace      string
	RepoURL        string
	Branch         string
	TTLSeconds     int32
	MaxWallSec     int64
	Env            map[string]string
	ImageVolumes   []ToolchainVolume
	BuildKitHost   string
	UseLandlock    bool
	HoldForPreview bool
}

// SandboxHandle identifies a live worker sandbox instance.
type SandboxHandle struct {
	ID             string `json:"id"`
	Driver         string `json:"driver"`
	Namespace      string `json:"namespace,omitempty"`
	JobName        string `json:"job_name,omitempty"`
	ClaimName      string `json:"claim_name,omitempty"`
	SandboxName    string `json:"sandbox_name,omitempty"`
	PodName        string `json:"pod_name,omitempty"`
	WorkDir        string `json:"work_dir,omitempty"`
	ClaimMs        int64  `json:"claim_ms,omitempty"`
	LandlockActive bool   `json:"landlock_active,omitempty"`
	HoldForPreview bool   `json:"hold_for_preview,omitempty"`
}

// ExecOpts controls command execution inside a worker sandbox.
type ExecOpts struct {
	WorkDir string
	Timeout time.Duration
	Stdin   io.Reader
}

// ExecResult holds command output and exit status.
type ExecResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
}

// WorkerRuntime is the pluggable sandbox execution driver interface (k8s-job, openshell, local).
type WorkerRuntime interface {
	Driver() string
	Create(ctx context.Context, spec SandboxSpec) (SandboxHandle, error)
	Exec(ctx context.Context, h SandboxHandle, cmd []string, opts ExecOpts) (ExecResult, error)
	StreamExec(ctx context.Context, h SandboxHandle, cmd []string, out io.Writer) error
	Destroy(ctx context.Context, h SandboxHandle) error
}

// PodIPResolver resolves the pod IP of a live sandbox handle for dynamic Previews.
type PodIPResolver interface {
	PodIP(ctx context.Context, h SandboxHandle) (string, error)
}

// LoopBreaker tracks repeated failures and the current consecutive streak.
type LoopBreaker struct {
	MaxStrikes  int
	strikes     map[[32]byte]int
	last        [32]byte
	consecutive int
}

func NewLoopBreaker(maxStrikes int) *LoopBreaker {
	if maxStrikes <= 0 {
		maxStrikes = 3
	}
	return &LoopBreaker{
		MaxStrikes: maxStrikes,
		strikes:    make(map[[32]byte]int),
	}
}

// Record hashes normalized failure output + diff and returns (tripped, count).
func (l *LoopBreaker) Record(errText, diffText string) (bool, int) {
	norm := strings.ToLower(strings.Join(strings.Fields(errText+"|"+diffText), " "))
	key := sha256.Sum256([]byte(norm))
	if key != l.last {
		l.last, l.consecutive = key, 0
	}
	l.consecutive++
	l.strikes[key]++
	return l.strikes[key] >= l.MaxStrikes, l.strikes[key]
}

func (l *LoopBreaker) Consecutive() int {
	return l.consecutive
}

// RunSensors executes a project's deterministic verification sensors inside a sandbox.
func RunSensors(ctx context.Context, rt WorkerRuntime, h SandboxHandle, sensors []brain.SensorSpec) ([]brain.SensorVerdict, bool) {
	verdicts := make([]brain.SensorVerdict, 0, len(sensors))
	allOK := true
	var gcc gccProbe
	for _, s := range sensors {
		timeout := time.Duration(s.Timeout) * time.Second
		if timeout <= 0 {
			timeout = 120 * time.Second
		}
		if err := router.CheckCommand(strings.Join(s.Command, " ")); err != nil {
			verdicts = append(verdicts, brain.SensorVerdict{
				Name:     s.Name,
				Passed:   false,
				ExitCode: 126,
				Output:   err.Error(),
				Status:   "skipped",
				Reason:   "The command was blocked by sandbox policy.",
			})
			allOK = false
			continue
		}
		opts := ExecOpts{WorkDir: s.Workdir, Timeout: timeout}
		if ctx.Err() != nil {
			verdicts = append(verdicts, brain.SensorVerdict{Name: s.Name, Status: "skipped", Reason: "The build stopped before this check ran."})
			allOK = false
			continue
		}
		verdict, noRace := executeSensor(ctx, rt, h, s, sensorCommand(ctx, rt, h, s.Command, opts, &gcc), opts)
		if !verdict.Passed && len(s.Command) > 2 && s.Command[0] == "go" && s.Command[1] == "test" && slices.Contains(s.Command, "-race") && noRace {
			verdict.Status, verdict.Reason = "skipped", "The race detector is unavailable in this sandbox."
			verdicts = append(verdicts, verdict)
			s.Name = "go-test"
			s.Command = slices.DeleteFunc(slices.Clone(s.Command), func(arg string) bool { return arg == "-race" })
			verdict, _ = executeSensor(ctx, rt, h, s, s.Command, opts)
			verdict.Reason = "Ran without the race detector."
		}
		allOK = allOK && verdict.Passed
		verdicts = append(verdicts, verdict)
	}
	return verdicts, allOK
}

type gccProbe struct {
	checked, available bool
}

// sensorCommand enables cgo for race tests when the sandbox has a C compiler.
func sensorCommand(ctx context.Context, rt WorkerRuntime, h SandboxHandle, cmd []string, opts ExecOpts, gcc *gccProbe) []string {
	if len(cmd) < 2 || cmd[0] != "go" || cmd[1] != "test" || !slices.Contains(cmd, "-race") {
		return cmd
	}
	if !gcc.checked {
		gcc.checked = true
		res, err := rt.Exec(ctx, h, []string{"sh", "-c", "command -v gcc >/dev/null 2>&1"}, ExecOpts{WorkDir: opts.WorkDir, Timeout: 10 * time.Second})
		gcc.available = err == nil && res.ExitCode == 0
	}
	if !gcc.available {
		return cmd
	}
	return append([]string{"env", "CGO_ENABLED=1"}, cmd...)
}

func raceUnavailable(output string) bool {
	for line := range strings.SplitSeq(output, "\n") {
		var ev struct{ Action, ImportPath, Output string }
		if json.Unmarshal([]byte(line), &ev) == nil {
			if ev.Action != "build-output" || ev.ImportPath != "runtime/cgo" {
				continue
			}
			line = ev.Output
		}
		line = strings.ToLower(strings.TrimSpace(line))
		if strings.HasPrefix(line, "go: -race requires cgo") || strings.HasPrefix(line, "go: -race is not supported") ||
			strings.HasPrefix(line, "go: race detector is not supported") || strings.HasPrefix(line, "cgo: c compiler ") && strings.Contains(line, "not found") {
			return true
		}
	}
	return false
}

func sensorExecutionError(err error) bool {
	if err == nil {
		return false
	}
	var remoteExit interface{ ExitStatus() int }
	var localExit *exec.ExitError
	return !errors.As(err, &remoteExit) && (!errors.As(err, &localExit) || localExit.ExitCode() < 0)
}

// executeSensor runs one sensor. raceUnavailableHint is read from the raw streams, where
// test output is still JSON encoded and cannot pass for a toolchain message.
func executeSensor(ctx context.Context, rt WorkerRuntime, h SandboxHandle, s brain.SensorSpec, cmd []string, opts ExecOpts) (v brain.SensorVerdict, raceUnavailableHint bool) {
	start := time.Now()
	res, err := rt.Exec(ctx, h, cmd, opts)
	out := router.RedactSecrets(strings.TrimSpace(res.Stdout + "\n" + res.Stderr))
	if err != nil && out == "" {
		out = router.RedactSecrets(err.Error())
	}
	raceUnavailableHint = raceUnavailable(res.Stdout + "\n" + res.Stderr)
	v = brain.SensorVerdict{Name: s.Name, ExitCode: res.ExitCode, DurationMs: res.DurationMs, Passed: err == nil && res.ExitCode == 0, Status: "failed", StartedAt: start.UTC()}
	if v.DurationMs == 0 {
		v.DurationMs = time.Since(start).Milliseconds()
	}
	if v.Passed {
		v.Status = "passed"
	}
	digested := false
	if len(s.Command) > 1 && s.Command[0] == "go" && s.Command[1] == "test" && slices.Contains(s.Command, "-json") {
		v.PassCount, v.TotalCount = goTestCounts(res.Stdout)
		if digest, ok := goTestDigest(res.Stdout, res.Stderr, v.Passed, router.RedactSecrets); ok {
			// Streams are redacted before excerpts inside the digest. Redact the result
			// again for anything built from names, such as dynamic subtest names.
			out, digested = router.RedactSecrets(digest), true
			if sensorExecutionError(err) {
				msg := router.RedactSecrets(err.Error())
				if len(msg) > 200 {
					msg = strings.ToValidUTF8(msg[:200], "") + " [cut]"
				}
				out += "\nExecution error: " + msg
			}
		}
	} else if v.Passed && slices.Equal(s.Command, []string{"go", "vet", "./..."}) {
		// Vet is silent on success, so use the package list for the coverage count.
		listed, err := rt.Exec(ctx, h, []string{"go", "list", "./..."}, opts)
		if err == nil && listed.ExitCode == 0 {
			n := len(strings.Fields(listed.Stdout))
			v.PassCount, v.TotalCount = &n, &n
		}
	}
	if !digested {
		out = excerptSensorOutput(out)
	}
	v.Output = out
	return v, raceUnavailableHint
}

func goTestCounts(output string) (*int, *int) {
	passed, total, found := 0, 0, false
	for line := range strings.SplitSeq(output, "\n") {
		var ev struct{ Action, Package, Test string }
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Package == "" {
			continue
		}
		found = true
		if ev.Test == "" {
			continue
		}
		switch ev.Action {
		case "pass":
			passed++
			total++
		case "fail", "skip":
			total++
		}
	}
	if !found {
		return nil, nil
	}
	return &passed, &total
}

// LocalRuntime executes commands in an isolated temp directory (for unit tests and local dev).
type LocalRuntime struct {
	BaseDir string
}

func (l *LocalRuntime) Driver() string { return "local" }

func (l *LocalRuntime) Create(_ context.Context, spec SandboxSpec) (SandboxHandle, error) {
	dir := l.BaseDir
	var err error
	if dir == "" {
		dir, err = os.MkdirTemp("", "pantheon-local-")
	} else {
		err = os.MkdirAll(dir, 0o750)
	}
	if err != nil {
		return SandboxHandle{}, fmt.Errorf("create local sandbox workspace: %w", err)
	}
	return SandboxHandle{ID: "local-" + spec.RunID, Driver: "local", WorkDir: dir}, nil
}

func (l *LocalRuntime) Exec(ctx context.Context, h SandboxHandle, cmd []string, opts ExecOpts) (ExecResult, error) {
	if res, err := validateExecCmd(ctx, cmd); err != nil {
		return res, err
	}
	runCtx, cancel := withOptionalTimeout(ctx, opts.Timeout)
	defer cancel()

	start := time.Now()
	c := exec.CommandContext(runCtx, cmd[0], cmd[1:]...)
	c.Dir = defaultStr(opts.WorkDir, h.WorkDir)
	if opts.Stdin != nil {
		c.Stdin = opts.Stdin
	}
	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = 1
		}
	}
	return ExecResult{
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		ExitCode:   code,
		DurationMs: time.Since(start).Milliseconds(),
	}, err
}

func (l *LocalRuntime) StreamExec(ctx context.Context, h SandboxHandle, cmd []string, out io.Writer) error {
	return streamExec(ctx, l, h, cmd, out)
}

func (l *LocalRuntime) Destroy(_ context.Context, _ SandboxHandle) error { return nil }

func defaultStr(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}

func validateExecCmd(ctx context.Context, cmd []string) (ExecResult, error) {
	if len(cmd) == 0 {
		return ExecResult{}, fmt.Errorf("empty command")
	}
	joined := strings.Join(cmd, " ")
	if violation := router.CheckCommandWithOverride(joined, router.GuardOverrideFromContext(ctx)); violation != nil {
		return ExecResult{ExitCode: 126, Stderr: violation.Error()}, violation
	}
	return ExecResult{}, nil
}

func withOptionalTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d > 0 {
		return context.WithTimeout(ctx, d)
	}
	return ctx, func() {}
}

func streamExec(ctx context.Context, rt WorkerRuntime, h SandboxHandle, cmd []string, out io.Writer) error {
	res, err := rt.Exec(ctx, h, cmd, ExecOpts{})
	if out != nil {
		_, _ = io.WriteString(out, res.Stdout+res.Stderr)
	}
	return err
}
