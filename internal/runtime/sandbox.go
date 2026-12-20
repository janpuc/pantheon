package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/telemetry"
	"go.yaml.in/yaml/v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const (
	defaultWarmPoolName = "pantheon-workers"
	defaultClaimPoll    = 20 * time.Millisecond
	defaultClaimTimeout = 45 * time.Second
)

var (
	sandboxClaimGVR = schema.GroupVersionResource{
		Group:    "extensions.agents.x-k8s.io",
		Version:  "v1beta1",
		Resource: "sandboxclaims",
	}
	sandboxGVR = schema.GroupVersionResource{
		Group:    "agents.x-k8s.io",
		Version:  "v1beta1",
		Resource: "sandboxes",
	}
)

// AgentSandboxConfig configures the kubernetes-sigs/agent-sandbox v1beta1 runtime driver.
type AgentSandboxConfig struct {
	Namespace    string
	WarmPoolName string
	TemplateName string
	ImageVolumes []ToolchainVolume
	BuildKitHost string
	UseLandlock  bool
	Fallback     *K8sJobRuntime
}

// AgentSandboxDriver claims pre-warmed pods from a kubernetes-sigs/agent-sandbox SandboxWarmPool
// via SandboxClaim v1beta1, with transparent fallback to K8sJobRuntime when CRDs are absent.
type AgentSandboxDriver struct {
	client  kubernetes.Interface
	dyn     dynamic.Interface
	restCfg *rest.Config
	cfg     AgentSandboxConfig

	pollInterval time.Duration
	claimTimeout time.Duration
}

var _ WorkerRuntime = (*AgentSandboxDriver)(nil)

// NewAgentSandboxDriver initializes an AgentSandboxDriver using in-cluster or kubeconfig credentials.
func NewAgentSandboxDriver(cfg AgentSandboxConfig) (*AgentSandboxDriver, error) {
	restCfg, err := loadKubeRestConfig()
	if err != nil {
		return nil, fmt.Errorf("load kube config: %w", err)
	}
	client, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("create kube client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("create dynamic client: %w", err)
	}
	return NewAgentSandboxDriverWithClients(client, dyn, restCfg, cfg), nil
}

// NewAgentSandboxDriverWithClients constructs an AgentSandboxDriver with injected clients (ideal for unit tests).
func NewAgentSandboxDriverWithClients(
	client kubernetes.Interface,
	dyn dynamic.Interface,
	restCfg *rest.Config,
	cfg AgentSandboxConfig,
) *AgentSandboxDriver {
	cfg.Namespace = defaultStr(cfg.Namespace, "default")
	cfg.WarmPoolName = defaultStr(cfg.WarmPoolName, defaultWarmPoolName)
	return &AgentSandboxDriver{
		client:       client,
		dyn:          dyn,
		restCfg:      restCfg,
		cfg:          cfg,
		pollInterval: defaultClaimPoll,
		claimTimeout: defaultClaimTimeout,
	}
}

func (d *AgentSandboxDriver) Driver() string { return "agent-sandbox" }

// Create claims a warm sandbox from the configured SandboxWarmPool, falling back to K8sJobRuntime
// if the agent-sandbox CRDs are not installed in the cluster.
func (d *AgentSandboxDriver) Create(ctx context.Context, spec SandboxSpec) (SandboxHandle, error) {
	ctx, sp := telemetry.StartSpan(ctx, "sandbox.claim", map[string]any{
		"driver":   d.Driver(),
		"run_id":   spec.RunID,
		"space_id": spec.ProjectID,
	})
	start := time.Now()
	ns := defaultStr(spec.Namespace, d.cfg.Namespace)
	cleanID := sanitizeK8sName(spec.RunID)
	claimName := sanitizeK8sName("pantheon-c-" + cleanID)

	claim := d.buildSandboxClaim(ns, claimName, spec)
	if _, err := d.dyn.Resource(sandboxClaimGVR).Namespace(ns).Create(ctx, claim, metav1.CreateOptions{}); err != nil {
		if isCRDMissingError(err) && d.cfg.Fallback != nil {
			fbSpec := spec
			if len(fbSpec.ImageVolumes) == 0 && len(d.cfg.ImageVolumes) > 0 {
				fbSpec.ImageVolumes = d.cfg.ImageVolumes
			}
			if fbSpec.BuildKitHost == "" && d.cfg.BuildKitHost != "" {
				fbSpec.BuildKitHost = d.cfg.BuildKitHost
			}
			if !fbSpec.UseLandlock && d.cfg.UseLandlock {
				fbSpec.UseLandlock = true
			}
			sp.SetAttr("fallback", "k8s-job")
			h, fbErr := d.cfg.Fallback.Create(ctx, fbSpec)
			sp.End(fbErr)
			return h, fbErr
		}
		err = fmt.Errorf("create sandbox claim %s: %w", claimName, err)
		sp.End(err)
		return SandboxHandle{}, err
	}

	sandboxName, podName, err := d.waitForClaimReady(ctx, ns, claimName)
	if err != nil {
		_ = d.deleteClaim(context.Background(), ns, claimName)
		sp.End(err)
		return SandboxHandle{}, err
	}

	// Best-effort ensure /workspace exists in live pods before handing off the sandbox.
	if d.restCfg != nil {
		_, _ = execInPod(
			ctx,
			d.client,
			d.restCfg,
			ns,
			podName,
			"worker",
			[]string{"sh", "-c", "mkdir -p /workspace"},
			ExecOpts{Timeout: 5 * time.Second},
			false,
		)
	}

	claimMs := time.Since(start).Milliseconds()
	sp.SetAttr("pod", podName)
	sp.SetAttr("claim_ms", claimMs)
	sp.End(nil)
	return SandboxHandle{
		ID:             claimName,
		Driver:         d.Driver(),
		Namespace:      ns,
		ClaimName:      claimName,
		SandboxName:    sandboxName,
		PodName:        podName,
		WorkDir:        "/workspace",
		ClaimMs:        claimMs,
		LandlockActive: d.cfg.UseLandlock || spec.UseLandlock,
		HoldForPreview: spec.HoldForPreview,
	}, nil
}

func (d *AgentSandboxDriver) buildSandboxClaim(ns, claimName string, spec SandboxSpec) *unstructured.Unstructured {
	ttl := int64(60)
	if spec.TTLSeconds > 0 {
		ttl = int64(spec.TTLSeconds)
	}
	metadata := map[string]any{
		"name":      claimName,
		"namespace": ns,
		"labels": map[string]any{
			"app.kubernetes.io/managed-by": "pantheon",
			"pantheon.dev/run-id":          sanitizeK8sName(spec.RunID),
			"pantheon.dev/project-id":      sanitizeK8sName(spec.ProjectID),
		},
	}
	if d.cfg.TemplateName != "" {
		metadata["annotations"] = map[string]any{
			"pantheon.dev/template": d.cfg.TemplateName,
		}
	}
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "extensions.agents.x-k8s.io/v1beta1",
			"kind":       "SandboxClaim",
			"metadata":   metadata,
			"spec": map[string]any{
				"warmPoolRef": map[string]any{
					"name": d.cfg.WarmPoolName,
				},
				"lifecycle": map[string]any{
					"shutdownPolicy":          "Delete",
					"ttlSecondsAfterFinished": ttl,
				},
			},
		},
	}
}

func (d *AgentSandboxDriver) waitForClaimReady(ctx context.Context, ns, claimName string) (string, string, error) {
	timeout := d.claimTimeout
	if timeout <= 0 {
		timeout = defaultClaimTimeout
	}
	poll := d.pollInterval
	if poll <= 0 {
		poll = defaultClaimPoll
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(poll)
	defer ticker.Stop()

	for {
		cur, err := d.dyn.Resource(sandboxClaimGVR).Namespace(ns).Get(waitCtx, claimName, metav1.GetOptions{})
		if err == nil && cur != nil {
			sandboxName, _, _ := unstructured.NestedString(cur.Object, "status", "sandbox", "name")
			if sandboxName != "" {
				ready := isClaimReady(cur)
				pod, podErr := d.resolveSandboxPod(waitCtx, ns, sandboxName)
				if podErr == nil && pod != nil {
					if pod.Status.Phase == corev1.PodFailed {
						return "", "", fmt.Errorf("claimed sandbox pod %s failed: %s", pod.Name, pod.Status.Message)
					}
					if ready || pod.Status.Phase == corev1.PodRunning && podReady(pod) {
						return sandboxName, pod.Name, nil
					}
				}
			}
		}

		select {
		case <-waitCtx.Done():
			return "", "", fmt.Errorf("timed out waiting for sandbox claim %s to become ready", claimName)
		case <-ticker.C:
		}
	}
}

func (d *AgentSandboxDriver) resolveSandboxPod(ctx context.Context, ns, sandboxName string) (*corev1.Pod, error) {
	// 1. Direct pod lookup by Sandbox name.
	if pod, err := d.client.CoreV1().Pods(ns).Get(ctx, sandboxName, metav1.GetOptions{}); err == nil && pod != nil {
		return pod, nil
	}

	// 2. Fetch Sandbox (agents.x-k8s.io/v1beta1) status.selector and list matching pods.
	if sb, err := d.dyn.Resource(sandboxGVR).Namespace(ns).Get(ctx, sandboxName, metav1.GetOptions{}); err == nil && sb != nil {
		if selector, _, _ := unstructured.NestedString(sb.Object, "status", "selector"); strings.TrimSpace(selector) != "" {
			if pod := d.findPodBySelector(ctx, ns, selector); pod != nil {
				return pod, nil
			}
		}
	}

	// 3. Fallback label selectors commonly set by agent-sandbox controllers.
	for _, selector := range []string{
		"agents.x-k8s.io/sandbox-name=" + sandboxName,
		"sandbox=" + sandboxName,
	} {
		if pod := d.findPodBySelector(ctx, ns, selector); pod != nil {
			return pod, nil
		}
	}
	return nil, nil
}

func (d *AgentSandboxDriver) findPodBySelector(ctx context.Context, ns, selector string) *corev1.Pod {
	pods, err := d.client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil || len(pods.Items) == 0 {
		return nil
	}
	for i := range pods.Items {
		if pods.Items[i].Status.Phase == corev1.PodRunning {
			return &pods.Items[i]
		}
	}
	return &pods.Items[0]
}

func isClaimReady(claim *unstructured.Unstructured) bool {
	conds, found, err := unstructured.NestedSlice(claim.Object, "status", "conditions")
	if err != nil || !found {
		return false
	}
	for _, raw := range conds {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := m["type"].(string)
		status, _ := m["status"].(string)
		if typ == "Ready" && strings.EqualFold(status, "True") {
			return true
		}
	}
	return false
}

// Exec runs a command inside the claimed sandbox pod via SPDY pod exec,
// delegating to the K8sJobRuntime fallback when the handle was created via fallback.
func (d *AgentSandboxDriver) Exec(ctx context.Context, h SandboxHandle, cmd []string, opts ExecOpts) (ExecResult, error) {
	if h.Driver == "k8s-job" && d.cfg.Fallback != nil {
		return d.cfg.Fallback.Exec(ctx, h, cmd, opts)
	}
	cmdSummary := redact.RedactText(strings.Join(cmd, " "))
	if len(cmdSummary) > 160 {
		cmdSummary = cmdSummary[:160]
	}
	ctx, sp := telemetry.StartSpan(ctx, "sandbox.exec", map[string]any{
		"driver": d.Driver(),
		"pod":    h.PodName,
		"cmd":    cmdSummary,
	})
	start := time.Now()
	ns := defaultStr(h.Namespace, d.cfg.Namespace)
	res, err := execInPod(
		ctx,
		d.client,
		d.restCfg,
		ns,
		h.PodName,
		"worker",
		cmd,
		opts,
		h.LandlockActive || d.cfg.UseLandlock,
	)
	durMs := time.Since(start).Milliseconds()
	sp.SetAttr("exit_code", res.ExitCode)
	sp.SetAttr("duration_ms", durMs)
	sp.End(err)

	// Mirror a compact structured JSON lifecycle line to PID 1 stdout inside the warm sandbox pod
	// so kubectl logs and VictoriaLogs capture every worker command (silently ignored if unwritable).
	if d.restCfg != nil && strings.TrimSpace(h.PodName) != "" {
		tc, _ := telemetry.FromContext(ctx)
		level := "INFO"
		if err != nil || res.ExitCode != 0 {
			level = "WARN"
		}
		logLine, mErr := json.Marshal(map[string]any{
			"time":        time.Now().UTC().Format(time.RFC3339Nano),
			"level":       level,
			"msg":         "worker_exec",
			"trace_id":    tc.TraceID,
			"run_id":      defaultStr(tc.RunID, h.ClaimName),
			"cmd":         cmdSummary,
			"exit_code":   res.ExitCode,
			"duration_ms": durMs,
		})
		if mErr == nil {
			mirrorCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = execInPod(
				mirrorCtx,
				d.client,
				d.restCfg,
				ns,
				h.PodName,
				"worker",
				[]string{"sh", "-c", `printf '%s\n' "$1" >> /proc/1/fd/1 2>/dev/null || true`, "_", string(logLine)},
				ExecOpts{Timeout: 2 * time.Second},
				false,
			)
			cancel()
		}
	}
	return res, err
}

func (d *AgentSandboxDriver) StreamExec(ctx context.Context, h SandboxHandle, cmd []string, out io.Writer) error {
	if h.Driver == "k8s-job" && d.cfg.Fallback != nil {
		return d.cfg.Fallback.StreamExec(ctx, h, cmd, out)
	}
	return streamExec(ctx, d, h, cmd, out)
}

func (d *AgentSandboxDriver) DestroyRun(ctx context.Context, namespace, id string) error {
	claimName := sanitizeK8sName("pantheon-c-" + sanitizeK8sName(id))
	err := d.deleteClaim(ctx, defaultStr(namespace, d.cfg.Namespace), claimName)
	if isCRDMissingError(err) {
		err = nil
	}
	if d.cfg.Fallback != nil {
		err = errors.Join(err, d.cfg.Fallback.DestroyRun(ctx, namespace, id))
	}
	return err
}

// PodIP resolves the claimed sandbox pod IP, following the K8sJobRuntime fallback when active.
func (d *AgentSandboxDriver) PodIP(ctx context.Context, h SandboxHandle) (string, error) {
	if h.Driver == "k8s-job" && d.cfg.Fallback != nil {
		return d.cfg.Fallback.PodIP(ctx, h)
	}
	if strings.TrimSpace(h.PodName) == "" {
		return "", fmt.Errorf("sandbox handle has no pod name")
	}
	pod, err := d.client.CoreV1().Pods(defaultStr(h.Namespace, d.cfg.Namespace)).Get(ctx, h.PodName, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(pod.Status.PodIP) == "" {
		return "", fmt.Errorf("pod %s has no IP yet", h.PodName)
	}
	return pod.Status.PodIP, nil
}

// Destroy deletes the SandboxClaim unless HoldForPreview is set, or delegates to K8sJobRuntime fallback.
func (d *AgentSandboxDriver) Destroy(ctx context.Context, h SandboxHandle) error {
	if h.Driver == "k8s-job" && d.cfg.Fallback != nil {
		return d.cfg.Fallback.Destroy(ctx, h)
	}
	if h.HoldForPreview {
		return nil
	}
	claimName := defaultStr(h.ClaimName, h.ID)
	if claimName == "" {
		return nil
	}
	return d.deleteClaim(ctx, defaultStr(h.Namespace, d.cfg.Namespace), claimName)
}

func (d *AgentSandboxDriver) deleteClaim(ctx context.Context, ns, claimName string) error {
	err := d.dyn.Resource(sandboxClaimGVR).Namespace(ns).Delete(ctx, claimName, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// SweepOrphanClaims deletes SandboxClaims whose pantheon.dev/run-id label is not in
// activeRunIDs and which are at least minAge old. It returns the number of claims
// deleted plus any joined deletion errors.
func (d *AgentSandboxDriver) SweepOrphanClaims(ctx context.Context, activeRunIDs map[string]bool, minAge time.Duration) (int, error) {
	if d.dyn == nil {
		return 0, nil
	}
	ns := defaultStr(d.cfg.Namespace, "default")
	list, err := d.dyn.Resource(sandboxClaimGVR).Namespace(ns).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/managed-by=pantheon",
	})
	if err != nil {
		if isCRDMissingError(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("list sandbox claims in %s: %w", ns, err)
	}

	// Normalize both sides so "Run/123" and its stored k8s form "run-123" match.
	active := make(map[string]bool, len(activeRunIDs)*2)
	for id, isActive := range activeRunIDs {
		if !isActive {
			continue
		}
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		active[trimmed] = true
		active[sanitizeK8sName(trimmed)] = true
	}

	now := time.Now()
	deleted := 0
	var errs []error
	for _, claim := range list.Items {
		runID := strings.TrimSpace(claim.GetLabels()["pantheon.dev/run-id"])
		if active[runID] || active[sanitizeK8sName(runID)] {
			continue
		}
		if minAge > 0 {
			if created := claim.GetCreationTimestamp().Time; !created.IsZero() && now.Sub(created) < minAge {
				continue
			}
		}
		claimNS := defaultStr(claim.GetNamespace(), ns)
		if delErr := d.deleteClaim(ctx, claimNS, claim.GetName()); delErr != nil {
			errs = append(errs, fmt.Errorf("delete sandbox claim %s/%s: %w", claimNS, claim.GetName(), delErr))
			continue
		}
		deleted++
	}
	return deleted, errors.Join(errs...)
}

func isCRDMissingError(err error) bool {
	if err == nil {
		return false
	}
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "could not find the requested resource")
}

func loadKubeRestConfig() (*rest.Config, error) {
	if cfg, err := rest.InClusterConfig(); err == nil {
		return cfg, nil
	}
	return loadKubeconfigFromFile()
}

type kubeconfigFile struct {
	CurrentContext string `yaml:"current-context"`
	Contexts       []struct {
		Name    string `yaml:"name"`
		Context struct {
			Cluster string `yaml:"cluster"`
			User    string `yaml:"user"`
		} `yaml:"context"`
	} `yaml:"contexts"`
	Clusters []struct {
		Name    string `yaml:"name"`
		Cluster struct {
			Server                   string `yaml:"server"`
			CertificateAuthority     string `yaml:"certificate-authority"`
			CertificateAuthorityData string `yaml:"certificate-authority-data"`
			InsecureSkipTLSVerify    bool   `yaml:"insecure-skip-tls-verify"`
		} `yaml:"cluster"`
	} `yaml:"clusters"`
	Users []struct {
		Name string `yaml:"name"`
		User struct {
			Token                 string `yaml:"token"`
			Username              string `yaml:"username"`
			Password              string `yaml:"password"`
			ClientCertificate     string `yaml:"client-certificate"`
			ClientCertificateData string `yaml:"client-certificate-data"`
			ClientKey             string `yaml:"client-key"`
			ClientKeyData         string `yaml:"client-key-data"`
		} `yaml:"user"`
	} `yaml:"users"`
}

func loadKubeconfigFromFile() (*rest.Config, error) {
	var kubePath string
	if env := strings.TrimSpace(os.Getenv("KUBECONFIG")); env != "" {
		for _, p := range filepath.SplitList(env) {
			if p = strings.TrimSpace(p); p != "" {
				kubePath = p
				break
			}
		}
	}
	if kubePath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve home dir for kubeconfig: %w", err)
		}
		kubePath = filepath.Join(home, ".kube", "config")
	}

	raw, err := os.ReadFile(kubePath)
	if err != nil {
		return nil, fmt.Errorf("read kubeconfig %s: %w", kubePath, err)
	}
	var kc kubeconfigFile
	if err := yaml.Unmarshal(raw, &kc); err != nil {
		return nil, fmt.Errorf("parse kubeconfig %s: %w", kubePath, err)
	}

	var clusterName, userName string
	for _, c := range kc.Contexts {
		if c.Name == kc.CurrentContext || (kc.CurrentContext == "" && clusterName == "") {
			clusterName = c.Context.Cluster
			userName = c.Context.User
			if c.Name == kc.CurrentContext {
				break
			}
		}
	}

	cfg := &rest.Config{}
	for _, cl := range kc.Clusters {
		if cl.Name == clusterName || (clusterName == "" && cfg.Host == "") {
			cfg.Host = cl.Cluster.Server
			cfg.TLSClientConfig.Insecure = cl.Cluster.InsecureSkipTLSVerify
			cfg.TLSClientConfig.CAFile = cl.Cluster.CertificateAuthority
			if cl.Cluster.CertificateAuthorityData != "" {
				ca, err := base64.StdEncoding.DecodeString(cl.Cluster.CertificateAuthorityData)
				if err != nil {
					return nil, fmt.Errorf("decode certificate-authority-data: %w", err)
				}
				cfg.TLSClientConfig.CAData = ca
			}
			if cl.Name == clusterName {
				break
			}
		}
	}
	if cfg.Host == "" {
		return nil, fmt.Errorf("no cluster server found in kubeconfig %s", kubePath)
	}

	for _, u := range kc.Users {
		if u.Name == userName {
			cfg.BearerToken = u.User.Token
			cfg.Username = u.User.Username
			cfg.Password = u.User.Password
			cfg.TLSClientConfig.CertFile = u.User.ClientCertificate
			cfg.TLSClientConfig.KeyFile = u.User.ClientKey
			if u.User.ClientCertificateData != "" {
				cert, err := base64.StdEncoding.DecodeString(u.User.ClientCertificateData)
				if err != nil {
					return nil, fmt.Errorf("decode client-certificate-data: %w", err)
				}
				cfg.TLSClientConfig.CertData = cert
			}
			if u.User.ClientKeyData != "" {
				key, err := base64.StdEncoding.DecodeString(u.User.ClientKeyData)
				if err != nil {
					return nil, fmt.Errorf("decode client-key-data: %w", err)
				}
				cfg.TLSClientConfig.KeyData = key
			}
			break
		}
	}
	return cfg, nil
}
