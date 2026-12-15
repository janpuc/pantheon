package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os/exec"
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

// LoopBreaker tracks normalized error + diff hashes to abort after N non-converging strikes.
type LoopBreaker struct {
	MaxStrikes int
	strikes    map[string]int
}

func NewLoopBreaker(maxStrikes int) *LoopBreaker {
	if maxStrikes <= 0 {
		maxStrikes = 3
	}
	return &LoopBreaker{
		MaxStrikes: maxStrikes,
		strikes:    make(map[string]int),
	}
}

// Record hashes normalized failure output + diff and returns (tripped, count).
func (l *LoopBreaker) Record(errText, diffText string) (bool, int) {
	norm := strings.ToLower(strings.Join(strings.Fields(errText+"|"+diffText), " "))
	sum := sha256.Sum256([]byte(norm))
	key := hex.EncodeToString(sum[:16])
	l.strikes[key]++
	return l.strikes[key] >= l.MaxStrikes, l.strikes[key]
}

// RunSensors executes a project's deterministic verification sensors inside a sandbox.
func RunSensors(ctx context.Context, rt WorkerRuntime, h SandboxHandle, sensors []brain.SensorSpec) ([]brain.SensorVerdict, bool) {
	verdicts := make([]brain.SensorVerdict, 0, len(sensors))
	allOK := true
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
			})
			allOK = false
			continue
		}
		res, err := rt.Exec(ctx, h, s.Command, ExecOpts{
			WorkDir: s.Workdir,
			Timeout: timeout,
		})
		out := router.RedactSecrets(strings.TrimSpace(res.Stdout + "\n" + res.Stderr))
		if len(out) > 2048 {
			out = out[:1024] + "\n...[truncated]...\n" + out[len(out)-768:]
		}
		passed := err == nil && res.ExitCode == 0
		if !passed {
			allOK = false
		}
		if err != nil && out == "" {
			out = err.Error()
		}
		verdicts = append(verdicts, brain.SensorVerdict{
			Name:       s.Name,
			Passed:     passed,
			ExitCode:   res.ExitCode,
			DurationMs: res.DurationMs,
			Output:     out,
		})
	}
	return verdicts, allOK
}

// LocalRuntime executes commands in an isolated temp directory (for unit tests and local dev).
type LocalRuntime struct {
	BaseDir string
}

func (l *LocalRuntime) Driver() string { return "local" }

func (l *LocalRuntime) Create(_ context.Context, spec SandboxSpec) (SandboxHandle, error) {
	return SandboxHandle{
		ID:      "local-" + spec.RunID,
		Driver:  "local",
		WorkDir: defaultStr(l.BaseDir, "/tmp/pantheon-local-"+spec.RunID),
	}, nil
}

func (l *LocalRuntime) Exec(ctx context.Context, h SandboxHandle, cmd []string, opts ExecOpts) (ExecResult, error) {
	if res, err := validateExecCmd(cmd); err != nil {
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

func validateExecCmd(cmd []string) (ExecResult, error) {
	if len(cmd) == 0 {
		return ExecResult{}, fmt.Errorf("empty command")
	}
	if err := router.CheckCommand(strings.Join(cmd, " ")); err != nil {
		return ExecResult{ExitCode: 126, Stderr: err.Error()}, err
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
