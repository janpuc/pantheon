package runtime

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
	ImageVolumes []ToolchainVolume
	BuildKitHost string
	UseLandlock  bool
}

// K8sJobDriver is an alias for K8sJobRuntime.
type K8sJobDriver = K8sJobRuntime

var _ WorkerRuntime = (*K8sJobRuntime)(nil)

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
	return &K8sJobRuntime{
		Client:       client,
		RESTConfig:   cfg,
		Namespace:    defaultStr(namespace, "default"),
		DefaultImage: defaultStr(defaultImage, "ghcr.io/janpuc/pantheon-worker:latest"),
	}, nil
}

func (k *K8sJobRuntime) Driver() string { return "k8s-job" }

// Create provisions a hardened non-root Kubernetes Job pod with emptyDir /workspace and waits until Running.
func (k *K8sJobRuntime) Create(ctx context.Context, spec SandboxSpec) (SandboxHandle, error) {
	ns := defaultStr(spec.Namespace, k.Namespace)
	jobName := sanitizeK8sName("pantheon-w-" + strings.ToLower(spec.RunID))
	job := k.buildWorkerJob(ns, jobName, spec)

	if _, err := k.Client.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{}); err != nil {
		return SandboxHandle{}, fmt.Errorf("create worker job %s: %w", jobName, err)
	}

	// Wait for the image pull and the Go cache seeding that gates readiness.
	podName, err := k.waitForJobPod(ctx, ns, jobName, 3*time.Minute)
	if err != nil {
		_ = k.Destroy(context.Background(), SandboxHandle{Namespace: ns, JobName: jobName})
		return SandboxHandle{}, err
	}

	return SandboxHandle{
		ID:             jobName,
		Driver:         k.Driver(),
		Namespace:      ns,
		JobName:        jobName,
		PodName:        podName,
		WorkDir:        "/workspace",
		LandlockActive: k.UseLandlock || spec.UseLandlock,
		HoldForPreview: spec.HoldForPreview,
	}, nil
}

func (k *K8sJobRuntime) buildWorkerJob(ns, jobName string, spec SandboxSpec) *batchv1.Job {
	img := defaultStr(spec.Image, k.DefaultImage)
	ttl := spec.TTLSeconds
	if ttl <= 0 {
		ttl = 300
	}
	deadline := spec.MaxWallSec
	if deadline <= 0 {
		deadline = 900
	}

	// Seed the writable Go caches from the image before the readiness probe
	// passes, so the first command already sees warm module and build caches.
	cacheBase := "/tmp"
	startupScript := fmt.Sprintf("mkdir -p /tmp/gomodcache /tmp/gocache /tmp/mise && cp -r /opt/gomodcache/. /tmp/gomodcache/ && cp -r /opt/gocache/. /tmp/gocache/ && touch %s && exec sleep %d", sandboxWarmMarker, deadline)
	if k.ToolCachePVC != "" {
		cacheBase = "/opt/tool-cache"
		startupScript = fmt.Sprintf("mkdir -p /opt/tool-cache/gomodcache /opt/tool-cache/gocache /opt/tool-cache/mise && if [ ! -f /opt/tool-cache/.pantheon-seeded ] && mkdir /opt/tool-cache/.seed-lock 2>/dev/null; then cp -rn /opt/gomodcache/. /opt/tool-cache/gomodcache/ && cp -rn /opt/gocache/. /opt/tool-cache/gocache/ && touch /opt/tool-cache/.pantheon-seeded; rmdir /opt/tool-cache/.seed-lock 2>/dev/null || true; fi; touch %s && exec sleep %d", sandboxWarmMarker, deadline)
	}

	tcSpecs := spec.ImageVolumes
	if len(tcSpecs) == 0 {
		tcSpecs = k.ImageVolumes
	}
	imgVols, imgMounts, pathPrefix := BuildImageVolumes(tcSpecs)

	envVars := []corev1.EnvVar{
		{Name: "HOME", Value: "/tmp"},
		{Name: "GOCACHE", Value: cacheBase + "/gocache"},
		{Name: "GOPATH", Value: "/tmp/gopath"},
		{Name: "GOMODCACHE", Value: cacheBase + "/gomodcache"},
		{Name: "GOFLAGS", Value: "-modcacherw"},
		{Name: "MISE_DATA_DIR", Value: cacheBase + "/mise"},
		{Name: "MISE_CACHE_DIR", Value: cacheBase + "/mise/cache"},
		{Name: "TMPDIR", Value: "/tmp"},
	}

	buildKitHost := strings.TrimSpace(defaultStr(spec.BuildKitHost, k.BuildKitHost))
	if buildKitHost != "" {
		if _, overridden := spec.Env["BUILDKIT_HOST"]; !overridden {
			envVars = append(envVars, corev1.EnvVar{Name: "BUILDKIT_HOST", Value: buildKitHost})
		}
	}
	if pathPrefix != "" {
		basePath := defaultWorkerPATH
		if customPath := strings.TrimSpace(spec.Env["PATH"]); customPath != "" {
			basePath = customPath
		}
		envVars = append(envVars, corev1.EnvVar{Name: "PATH", Value: pathPrefix + ":" + basePath})
	}

	if len(spec.Env) > 0 {
		keys := make([]string, 0, len(spec.Env))
		for ek := range spec.Env {
			if ek == "PATH" && pathPrefix != "" {
				continue
			}
			if isForbiddenWorkerEnv(ek) {
				continue
			}
			keys = append(keys, ek)
		}
		sort.Strings(keys)
		for _, ek := range keys {
			envVars = append(envVars, corev1.EnvVar{Name: ek, Value: spec.Env[ek]})
		}
	}

	podLabels := map[string]string{
		"app.kubernetes.io/name": "pantheon-worker",
		"pantheon.io/job":        jobName,
	}
	vms := []corev1.VolumeMount{
		{Name: "workspace", MountPath: "/workspace"},
		{Name: "tmp", MountPath: "/tmp"},
	}
	vols := []corev1.Volume{
		emptyDirVolume("workspace", "1Gi"),
		// The seeded Go module and build caches need about 2 GiB before any work.
		emptyDirVolume("tmp", "6Gi"),
	}
	vms = append(vms, imgMounts...)
	vols = append(vols, imgVols...)
	var affinity *corev1.Affinity
	if k.ToolCachePVC != "" {
		cacheLabel := sanitizeK8sName(k.ToolCachePVC)
		podLabels["pantheon.io/tool-cache-pvc"] = cacheLabel
		affinity = &corev1.Affinity{
			PodAffinity: &corev1.PodAffinity{
				PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{
					podAffinityTerm(100, map[string]string{"pantheon.io/tool-cache-pvc": cacheLabel}),
					podAffinityTerm(80, map[string]string{"app.kubernetes.io/name": "pantheon", "app.kubernetes.io/component": "server"}),
				},
			},
		}
		vms = append(vms, corev1.VolumeMount{Name: "tool-cache", MountPath: "/opt/tool-cache", ReadOnly: false})
		vols = append(vols, corev1.Volume{
			Name: "tool-cache",
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: k.ToolCachePVC},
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
			BackoffLimit:            ptr(int32(0)),
			TTLSecondsAfterFinished: &ttl,
			ActiveDeadlineSeconds:   &deadline,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: podLabels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptr(false),
					Affinity:                     affinity,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   ptr(true),
						RunAsUser:      ptr(int64(1000)),
						RunAsGroup:     ptr(int64(1000)),
						FSGroup:        ptr(int64(1000)),
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{
						{
							Name:            "worker",
							Image:           img,
							ImagePullPolicy: corev1.PullIfNotPresent,
							Command:         []string{"/sbin/tini", "--", "sh", "-c", startupScript},
							WorkingDir:      "/workspace",
							Env:             envVars,
							ReadinessProbe:  sandboxWarmProbe(),
							SecurityContext: &corev1.SecurityContext{
								AllowPrivilegeEscalation: ptr(false),
								ReadOnlyRootFilesystem:   ptr(true),
								Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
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
				if podReady(&pod) {
					return pod.Name, nil
				}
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
	return execInPod(
		ctx,
		k.Client,
		k.RESTConfig,
		defaultStr(h.Namespace, k.Namespace),
		h.PodName,
		"worker",
		cmd,
		opts,
		h.LandlockActive || k.UseLandlock,
	)
}

func (k *K8sJobRuntime) StreamExec(ctx context.Context, h SandboxHandle, cmd []string, out io.Writer) error {
	return streamExec(ctx, k, h, cmd, out)
}

func (k *K8sJobRuntime) DestroyRun(ctx context.Context, namespace, id string) error {
	return k.Destroy(ctx, SandboxHandle{Namespace: namespace, JobName: sanitizeK8sName("pantheon-w-" + strings.ToLower(id))})
}

// PodIP resolves the running pod IP for a sandbox handle.
func (k *K8sJobRuntime) PodIP(ctx context.Context, h SandboxHandle) (string, error) {
	if strings.TrimSpace(h.PodName) == "" {
		return "", fmt.Errorf("sandbox handle has no pod name")
	}
	pod, err := k.Client.CoreV1().Pods(defaultStr(h.Namespace, k.Namespace)).Get(ctx, h.PodName, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(pod.Status.PodIP) == "" {
		return "", fmt.Errorf("pod %s has no IP yet", h.PodName)
	}
	return pod.Status.PodIP, nil
}

// Destroy deletes the ephemeral Kubernetes Job and its Pod cleanly.
func (k *K8sJobRuntime) Destroy(ctx context.Context, h SandboxHandle) error {
	if h.HoldForPreview || h.JobName == "" {
		return nil
	}
	err := k.Client.BatchV1().Jobs(defaultStr(h.Namespace, k.Namespace)).Delete(ctx, h.JobName, metav1.DeleteOptions{
		PropagationPolicy: ptr(metav1.DeletePropagationBackground),
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// preparePodExecCommand applies optional workDir changes and strict Landlock wrapping safely via sh positional args.
// Landlock fails closed. A missing pantheon-landlock binary refuses execution with exit 126.
func preparePodExecCommand(cmd []string, workDir string, useLandlock bool) []string {
	hasCustomWorkDir := workDir != "" && workDir != "/workspace"
	if !useLandlock && !hasCustomWorkDir {
		return cmd
	}
	const landlockGuard = `if command -v pantheon-landlock >/dev/null 2>&1; then exec pantheon-landlock --strict --rw /workspace --rw /tmp -- "$@"; else echo "pantheon-landlock: binary missing, refusing unconfined execution" >&2; exit 126; fi`
	var script string
	switch {
	case useLandlock && hasCustomWorkDir:
		script = fmt.Sprintf(`cd %q && %s`, workDir, landlockGuard)
	case useLandlock:
		script = landlockGuard
	default:
		script = fmt.Sprintf(`cd %q && exec "$@"`, workDir)
	}
	return append([]string{"sh", "-c", script, "--"}, cmd...)
}

// execInPod executes a command inside a pod container via SPDY remotecommand.
func execInPod(
	ctx context.Context,
	client kubernetes.Interface,
	restCfg *rest.Config,
	ns, podName, container string,
	cmd []string,
	opts ExecOpts,
	useLandlock bool,
) (ExecResult, error) {
	if res, err := validateExecCmd(ctx, cmd); err != nil {
		return res, err
	}
	if podName == "" {
		return ExecResult{ExitCode: 1}, fmt.Errorf("empty pod name for exec")
	}

	execCmd := preparePodExecCommand(cmd, opts.WorkDir, useLandlock)
	runCtx, cancel := withOptionalTimeout(ctx, opts.Timeout)
	defer cancel()

	start := time.Now()
	req := client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(ns).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: defaultStr(container, "worker"),
			Command:   execCmd,
			Stdin:     opts.Stdin != nil,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)

	execer, err := remotecommand.NewSPDYExecutor(restCfg, "POST", req.URL())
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

func sanitizeK8sName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 52 {
		out = strings.TrimRight(out[:52], "-")
	}
	return defaultStr(out, "worker")
}

func ptr[T any](v T) *T { return &v }

// sandboxWarmMarker is created by the worker startup command after the Go
// caches are seeded. The readiness probe keeps the pod unready until then.
const sandboxWarmMarker = "/tmp/.pantheon-warm"

func sandboxWarmProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler:     corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"test", "-f", sandboxWarmMarker}}},
		PeriodSeconds:    2,
		FailureThreshold: 1,
	}
}

func podReady(pod *corev1.Pod) bool {
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

func emptyDirVolume(name, sizeLimit string) corev1.Volume {
	return corev1.Volume{
		Name: name,
		VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: ptr(resource.MustParse(sizeLimit))},
		},
	}
}

func podAffinityTerm(weight int32, labels map[string]string) corev1.WeightedPodAffinityTerm {
	return corev1.WeightedPodAffinityTerm{
		Weight: weight,
		PodAffinityTerm: corev1.PodAffinityTerm{
			TopologyKey:   "kubernetes.io/hostname",
			LabelSelector: &metav1.LabelSelector{MatchLabels: labels},
		},
	}
}
