package runtime

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/janpuc/pantheon/internal/router"
)

// OpenShellRuntime integrates Pantheon with an OpenShell gateway running on agent-sandbox-system.
type OpenShellRuntime struct {
	client       *openshell.Client
	workspace    string
	defaultImage string
}

// NewOpenShellRuntime connects to an OpenShell gRPC gateway using github.com/ai-openshell/sdk-go.
func NewOpenShellRuntime(address, token, workspace, defaultImage string) (*OpenShellRuntime, error) {
	return NewOpenShellRuntimeWithTLS(address, token, "", workspace, defaultImage)
}

// NewOpenShellRuntimeWithTLS connects to an OpenShell gateway with optional mTLS certificates directory (ca.crt, tls.crt, tls.key).
func NewOpenShellRuntimeWithTLS(address, token, tlsDir, workspace, defaultImage string) (*OpenShellRuntime, error) {
	if strings.TrimSpace(address) == "" {
		return nil, fmt.Errorf("openshell gateway address is required")
	}
	auth := openshell.NoAuth()
	if strings.TrimSpace(token) != "" {
		auth = openshell.StaticToken(token)
	}
	var tlsCfg *openshell.TLSConfig
	if strings.TrimSpace(tlsDir) != "" {
		caFile := filepath.Join(tlsDir, "ca.crt")
		certFile := filepath.Join(tlsDir, "tls.crt")
		keyFile := filepath.Join(tlsDir, "tls.key")
		if _, err := os.Stat(certFile); err == nil {
			tlsCfg = &openshell.TLSConfig{
				CAFile:   caFile,
				CertFile: certFile,
				KeyFile:  keyFile,
			}
		}
	}
	client, err := openshell.NewClient(openshell.Config{
		Address: address,
		TLS:     tlsCfg,
		Auth:    auth,
		Timeout: 60 * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("connect openshell gateway %s: %w", address, err)
	}
	if workspace == "" {
		workspace = "default"
	}
	return &OpenShellRuntime{
		client:       client,
		workspace:    workspace,
		defaultImage: defaultImage,
	}, nil
}

func (o *OpenShellRuntime) Driver() string { return "openshell" }

func (o *OpenShellRuntime) Create(ctx context.Context, spec SandboxSpec) (SandboxHandle, error) {
	ws := o.workspace
	if ws == "" {
		ws = "default"
	}
	cleanID := sanitizeK8sName(spec.RunID)
	if len(cleanID) > 15 {
		cleanID = cleanID[len(cleanID)-15:]
	}
	if cleanID == "" {
		cleanID = fmt.Sprintf("%d", time.Now().Unix()%100000000)
	}
	name := "p-" + cleanID
	img := spec.Image
	if img == "" {
		img = o.defaultImage
	}
	sbSpec := &openshell.SandboxSpec{
		Environment: spec.Env,
		Command:     []string{"sleep", "86400"},
		Policy: &openshell.SandboxPolicy{
			Version: 1,
			Filesystem: &openshell.FilesystemPolicy{
				IncludeWorkdir: true,
				ReadOnly:       []string{"/usr", "/lib", "/lib64", "/proc", "/etc", "/opt", "/bin", "/dev/urandom"},
				ReadWrite:      []string{"/sandbox", "/workspace", "/tmp", "/dev/null"},
			},
			Landlock: &openshell.LandlockPolicy{Compatibility: "best_effort"},
			Process:  &openshell.ProcessPolicy{RunAsUser: "10001", RunAsGroup: "10001"},
		},
		Template: &openshell.SandboxTemplate{
			Image: img,
		},
	}
	sb, err := o.client.Sandboxes().Create(ctx, ws, name, sbSpec)
	if err != nil {
		return SandboxHandle{}, fmt.Errorf("openshell create sandbox %s: %w", name, err)
	}
	if _, err := o.client.Sandboxes().WaitReady(ctx, ws, sb.Name); err != nil {
		_, _ = o.client.Sandboxes().Delete(context.Background(), ws, sb.Name)
		return SandboxHandle{}, fmt.Errorf("openshell wait ready %s: %w", sb.Name, err)
	}
	return SandboxHandle{
		ID:        sb.Name,
		Driver:    o.Driver(),
		Namespace: ws,
		PodName:   sb.Name,
		WorkDir:   "/workspace",
	}, nil
}

func (o *OpenShellRuntime) Exec(ctx context.Context, h SandboxHandle, cmd []string, opts ExecOpts) (ExecResult, error) {
	if len(cmd) == 0 {
		return ExecResult{}, fmt.Errorf("empty command")
	}
	if err := router.CheckCommand(strings.Join(cmd, " ")); err != nil {
		return ExecResult{ExitCode: 126, Stderr: err.Error()}, err
	}
	runCtx := ctx
	var cancel context.CancelFunc
	if opts.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}
	var stdinBytes []byte
	if opts.Stdin != nil {
		stdinBytes, _ = io.ReadAll(opts.Stdin)
	}
	start := time.Now()
	res, err := o.client.Exec().Run(runCtx, h.Namespace, h.ID, cmd, openshell.ExecOptions{
		WorkDir:      opts.WorkDir,
		NoLoginShell: true,
		Stdin:        stdinBytes,
	})
	if err != nil {
		return ExecResult{ExitCode: 1, Stderr: err.Error(), DurationMs: time.Since(start).Milliseconds()}, err
	}
	var runErr error
	if res.ExitCode != 0 {
		runErr = fmt.Errorf("openshell command exited with code %d", res.ExitCode)
	}
	return ExecResult{
		Stdout:     string(res.Stdout),
		Stderr:     string(res.Stderr),
		ExitCode:   res.ExitCode,
		DurationMs: time.Since(start).Milliseconds(),
	}, runErr
}

func (o *OpenShellRuntime) StreamExec(ctx context.Context, h SandboxHandle, cmd []string, out io.Writer) error {
	res, err := o.Exec(ctx, h, cmd, ExecOpts{})
	if out != nil {
		_, _ = io.WriteString(out, res.Stdout+res.Stderr)
	}
	return err
}

func (o *OpenShellRuntime) Destroy(ctx context.Context, h SandboxHandle) error {
	if h.ID == "" {
		return nil
	}
	_, err := o.client.Sandboxes().Delete(ctx, h.Namespace, h.ID)
	return err
}
