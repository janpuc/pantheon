package runtime

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/router"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

// K8sJobRuntime runs isolated ephemeral Kubernetes Job pods with readOnlyRootFilesystem,
// non-root UID, emptyDir workspace, and deterministic verification sensor execution.
type K8sJobRuntime struct {
	Client       kubernetes.Interface
	RESTConfig   *rest.Config
	Namespace    string
	DefaultImage string
	ToolCachePVC string
}

// NewK8sJobRuntime initializes a k8s-job runtime using in-cluster config.
func NewK8sJobRuntime(namespace, defaultImage string) (*K8sJobRuntime, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("in-cluster kube config: %w", err)
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create kube client: %w", err)
	}
	if namespace == "" {
		namespace = "default"
	}
	if defaultImage == "" {
		defaultImage = "ghcr.io/janpuc/pantheon-worker:latest"
	}
	return &K8sJobRuntime{
		Client:       client,
		RESTConfig:   cfg,
		Namespace:    namespace,
		DefaultImage: defaultImage,
	}, nil
}

func (k *K8sJobRuntime) Driver() string { return "k8s-job" }

// Create provisions a hardened non-root Kubernetes Job pod with emptyDir /workspace and waits until Running.
func (k *K8sJobRuntime) Create(ctx context.Context, spec SandboxSpec) (SandboxHandle, error) {
	ns := spec.Namespace
	if ns == "" {
		ns = k.Namespace
	}
	jobName := sanitizeK8sName("pantheon-w-" + strings.ToLower(spec.RunID))
	job := k.buildWorkerJob(ns, jobName, spec)

	if _, err := k.Client.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{}); err != nil {
		return SandboxHandle{}, fmt.Errorf("create worker job %s: %w", jobName, err)
	}

	// Wait up to 90s for the Job's pod to enter Running.
	podName, err := k.waitForJobPod(ctx, ns, jobName, 90*time.Second)
	if err != nil {
		_ = k.Destroy(context.Background(), SandboxHandle{Namespace: ns, JobName: jobName})
		return SandboxHandle{}, err
	}

	return SandboxHandle{
		ID:        jobName,
		Driver:    k.Driver(),
		Namespace: ns,
		JobName:   jobName,
		PodName:   podName,
		WorkDir:   "/workspace",
	}, nil
}

func (k *K8sJobRuntime) buildWorkerJob(ns, jobName string, spec SandboxSpec) *batchv1.Job {
	img := spec.Image
	if img == "" {
		img = k.DefaultImage
	}
	ttl := spec.TTLSeconds
	if ttl <= 0 {
		ttl = 300
	}
	deadline := spec.MaxWallSec
	if deadline <= 0 {
		deadline = 900
	}
	backoff := int32(0)
	runAsNonRoot := true
	runAsUser := int64(1000)
	runAsGroup := int64(1000)
	readOnlyRoot := true
	allowPrivEsc := false

	goModCache := "/tmp/gomodcache"
	goCache := "/tmp/gocache"
	miseDataDir := "/tmp/mise"
	startupScript := fmt.Sprintf("mkdir -p /tmp/gomodcache /tmp/gocache /tmp/mise && cp -rn /opt/gomodcache/. /tmp/gomodcache/ 2>/dev/null || true; sleep %d", deadline)
	if k.ToolCachePVC != "" {
		goModCache = "/opt/tool-cache/gomodcache"
		goCache = "/opt/tool-cache/gocache"
		miseDataDir = "/opt/tool-cache/mise"
		startupScript = fmt.Sprintf("mkdir -p /opt/tool-cache/gomodcache /opt/tool-cache/gocache /opt/tool-cache/mise && if [ ! -f /opt/tool-cache/.seeded ] && mkdir /opt/tool-cache/.seed-lock 2>/dev/null; then cp -rn /opt/gomodcache/. /opt/tool-cache/gomodcache/ 2>/dev/null || true; touch /opt/tool-cache/.seeded; rmdir /opt/tool-cache/.seed-lock 2>/dev/null || true; fi; sleep %d", deadline)
	}

	envVars := []corev1.EnvVar{
		{Name: "HOME", Value: "/tmp"},
		{Name: "GOCACHE", Value: goCache},
		{Name: "GOPATH", Value: "/tmp/gopath"},
		{Name: "GOMODCACHE", Value: goModCache},
		{Name: "MISE_DATA_DIR", Value: miseDataDir},
		{Name: "MISE_CACHE_DIR", Value: miseDataDir + "/cache"},
		{Name: "TMPDIR", Value: "/tmp"},
	}
	for ek, ev := range spec.Env {
		envVars = append(envVars, corev1.EnvVar{Name: ek, Value: ev})
	}

	podLabels := map[string]string{
		"app.kubernetes.io/name": "pantheon-worker",
		"pantheon.io/job":        jobName,
	}
	var affinity *corev1.Affinity
	if k.ToolCachePVC != "" {
		cacheLabel := sanitizeK8sName(k.ToolCachePVC)
		podLabels["pantheon.io/tool-cache-pvc"] = cacheLabel
		affinity = &corev1.Affinity{
			PodAffinity: &corev1.PodAffinity{
				PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{
					{
						Weight: 100,
						PodAffinityTerm: corev1.PodAffinityTerm{
							TopologyKey: "kubernetes.io/hostname",
							LabelSelector: &metav1.LabelSelector{
								MatchLabels: map[string]string{
									"pantheon.io/tool-cache-pvc": cacheLabel,
								},
							},
						},
					},
					{
						Weight: 80,
						PodAffinityTerm: corev1.PodAffinityTerm{
							TopologyKey: "kubernetes.io/hostname",
							LabelSelector: &metav1.LabelSelector{
								MatchLabels: map[string]string{
									"app.kubernetes.io/name":      "pantheon",
									"app.kubernetes.io/component": "server",
								},
							},
						},
					},
				},
			},
		}
	}

	vms := []corev1.VolumeMount{
		{Name: "workspace", MountPath: "/workspace"},
		{Name: "tmp", MountPath: "/tmp"},
	}
	vols := []corev1.Volume{
		{
			Name: "workspace",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{
					SizeLimit: resourcePtr("1Gi"),
				},
			},
		},
		{
			Name: "tmp",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{
					SizeLimit: resourcePtr("1Gi"),
				},
			},
		},
	}
	if k.ToolCachePVC != "" {
		vms = append(vms, corev1.VolumeMount{Name: "tool-cache", MountPath: "/opt/tool-cache", ReadOnly: false})
		vols = append(vols, corev1.Volume{
			Name: "tool-cache",
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: k.ToolCachePVC,
					ReadOnly:  false,
				},
			},
		})
	}

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: ns,
			Labels: map[string]string{
				"app.kubernetes.io/name":       "pantheon-worker",
				"app.kubernetes.io/managed-by": "pantheon",
				"pantheon.io/run-id":           sanitizeK8sName(spec.RunID),
				"pantheon.io/project":          sanitizeK8sName(spec.ProjectID),
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			TTLSecondsAfterFinished: &ttl,
			ActiveDeadlineSeconds:   &deadline,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: podLabels,
				},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: boolPtr(false),
					Affinity:                     affinity,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &runAsNonRoot,
						RunAsUser:    &runAsUser,
						RunAsGroup:   &runAsGroup,
						FSGroup:      &runAsGroup,
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					Containers: []corev1.Container{
						{
							Name:            "worker",
							Image:           img,
							ImagePullPolicy: corev1.PullIfNotPresent,
							Command:         []string{"sh", "-c", startupScript},
							WorkingDir:      "/workspace",
							Env:             envVars,
							SecurityContext: &corev1.SecurityContext{
								AllowPrivilegeEscalation: &allowPrivEsc,
								ReadOnlyRootFilesystem:   &readOnlyRoot,
								Capabilities: &corev1.Capabilities{
									Drop: []corev1.Capability{"ALL"},
								},
							},
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("100m"),
									corev1.ResourceMemory: resource.MustParse("256Mi"),
								},
								Limits: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("1536Mi"),
								},
							},
							VolumeMounts: vms,
						},
					},
					Volumes: vols,
				},
			},
		},
	}
}

func (k *K8sJobRuntime) waitForJobPod(ctx context.Context, ns, jobName string, timeout time.Duration) (string, error) {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		pods, err := k.Client.CoreV1().Pods(ns).List(waitCtx, metav1.ListOptions{
			LabelSelector: "pantheon.io/job=" + jobName,
		})
		if err == nil && len(pods.Items) > 0 {
			pod := pods.Items[0]
			switch pod.Status.Phase {
			case corev1.PodRunning:
				return pod.Name, nil
			case corev1.PodFailed:
				return "", fmt.Errorf("worker pod %s failed to start: %s", pod.Name, pod.Status.Message)
			}
		}
		select {
		case <-waitCtx.Done():
			return "", fmt.Errorf("timed out waiting for worker job %s pod to start", jobName)
		case <-ticker.C:
		}
	}
}

// Exec runs a command inside the isolated Job pod via Kubernetes Pod exec.
func (k *K8sJobRuntime) Exec(ctx context.Context, h SandboxHandle, cmd []string, opts ExecOpts) (ExecResult, error) {
	if len(cmd) == 0 {
		return ExecResult{}, fmt.Errorf("empty command")
	}
	if err := router.CheckCommand(strings.Join(cmd, " ")); err != nil {
		return ExecResult{ExitCode: 126, Stderr: err.Error()}, err
	}

	execCmd := cmd
	if opts.WorkDir != "" && opts.WorkDir != "/workspace" {
		execCmd = []string{"sh", "-c", fmt.Sprintf("cd %q && exec \"$@\"", opts.WorkDir), "--"}
		execCmd = append(execCmd, cmd...)
	}

	runCtx := ctx
	var cancel context.CancelFunc
	if opts.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	start := time.Now()
	req := k.Client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(h.PodName).
		Namespace(h.Namespace).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: "worker",
			Command:   execCmd,
			Stdin:     opts.Stdin != nil,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)

	execer, err := remotecommand.NewSPDYExecutor(k.RESTConfig, "POST", req.URL())
	if err != nil {
		return ExecResult{ExitCode: 1}, fmt.Errorf("init pod exec: %w", err)
	}

	var stdout, stderr bytes.Buffer
	err = execer.StreamWithContext(runCtx, remotecommand.StreamOptions{
		Stdin:  opts.Stdin,
		Stdout: &stdout,
		Stderr: &stderr,
	})
	code := 0
	if err != nil {
		code = 1
		if exitErr, ok := err.(interface{ ExitStatus() int }); ok {
			code = exitErr.ExitStatus()
		}
	}
	return ExecResult{
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		ExitCode:   code,
		DurationMs: time.Since(start).Milliseconds(),
	}, err
}

func (k *K8sJobRuntime) StreamExec(ctx context.Context, h SandboxHandle, cmd []string, out io.Writer) error {
	res, err := k.Exec(ctx, h, cmd, ExecOpts{})
	if out != nil {
		_, _ = io.WriteString(out, res.Stdout+res.Stderr)
	}
	return err
}

// Destroy deletes the ephemeral Kubernetes Job and its Pod cleanly.
func (k *K8sJobRuntime) Destroy(ctx context.Context, h SandboxHandle) error {
	if h.JobName == "" {
		return nil
	}
	ns := h.Namespace
	if ns == "" {
		ns = k.Namespace
	}
	policy := metav1.DeletePropagationBackground
	return k.Client.BatchV1().Jobs(ns).Delete(ctx, h.JobName, metav1.DeleteOptions{
		PropagationPolicy: &policy,
	})
}

func sanitizeK8sName(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 52 {
		out = out[:52]
		out = strings.TrimRight(out, "-")
	}
	if out == "" {
		return "worker"
	}
	return out
}

func boolPtr(v bool) *bool { return &v }

func resourcePtr(s string) *resource.Quantity {
	q := resource.MustParse(s)
	return &q
}
