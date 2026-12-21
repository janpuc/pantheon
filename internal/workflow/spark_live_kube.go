package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/auth"
	"go.yaml.in/yaml/v3"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
)

const (
	livePort         = 8080
	liveOwnerLabel   = "pantheon.io/space"
	liveSecretKey    = "credential"
	liveFieldManager = "pantheon"
)

var (
	validAppSlug    = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,39}[a-z0-9])?$`)
	liveDeployments = appsv1.SchemeGroupVersion.WithResource("deployments")
	liveServices    = corev1.SchemeGroupVersion.WithResource("services")
	liveClaims      = corev1.SchemeGroupVersion.WithResource("persistentvolumeclaims")
	liveSecrets     = corev1.SchemeGroupVersion.WithResource("secrets")
	liveRoutes      = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
)

type liveObject struct {
	resource schema.GroupVersionResource
	object   *unstructured.Unstructured
}

func liveOwner(spaceID string) string {
	sum := sha256.Sum256([]byte(spaceID))
	return hex.EncodeToString(sum[:16])
}

// liveContainer keeps the Go caches on the data claim so a restart does not
// rebuild from a cold cache. The ephemeral storage limit covers the sized
// emptyDir volumes because the kubelet counts them against the pod.
func liveContainer(image, name, cpuRequest, memoryRequest, cpuLimit, memoryLimit string) corev1.Container {
	return corev1.Container{
		Name: name, Image: image, ImagePullPolicy: corev1.PullIfNotPresent,
		Env: []corev1.EnvVar{
			{Name: "PORT", Value: "8080"}, {Name: "DATA_DIR", Value: "/data"}, {Name: "HOME", Value: "/tmp"},
			{Name: "GOCACHE", Value: "/data/.cache/go/build"}, {Name: "GOPATH", Value: "/tmp/gopath"},
			{Name: "GOMODCACHE", Value: "/data/.cache/go/mod"}, {Name: "NPM_CONFIG_CACHE", Value: "/tmp/.npm"},
		},
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false), ReadOnlyRootFilesystem: new(true),
			Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse(cpuRequest), corev1.ResourceMemory: resource.MustParse(memoryRequest),
				corev1.ResourceEphemeralStorage: resource.MustParse("256Mi"),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse(cpuLimit), corev1.ResourceMemory: resource.MustParse(memoryLimit),
				corev1.ResourceEphemeralStorage: resource.MustParse("4Gi"),
			},
		},
		VolumeMounts: []corev1.VolumeMount{{Name: "app", MountPath: "/app"}, {Name: "tmp", MountPath: "/tmp"}, {Name: "data", MountPath: "/data"}},
	}
}

const liveCloneScript = `source_dir=$(mktemp -d /tmp/pantheon-source.XXXXXX)
export GIT_TERMINAL_PROMPT=0
export GIT_CONFIG_COUNT=2
export GIT_CONFIG_KEY_0=http.followRedirects
export GIT_CONFIG_VALUE_0=false
export GIT_CONFIG_KEY_1=http.extraHeader
GIT_CONFIG_VALUE_1="Authorization: Basic $(printf '%s:%s' "$LIVE_GIT_USER" "$LIVE_GIT_CREDENTIAL" | base64 | tr -d '\n')" \
  git clone --no-checkout --single-branch --branch main -- "$LIVE_GIT_URL" "$source_dir"
unset GIT_CONFIG_COUNT GIT_CONFIG_KEY_0 GIT_CONFIG_VALUE_0 GIT_CONFIG_KEY_1 LIVE_GIT_CREDENTIAL
git -C "$source_dir" --work-tree=/app checkout --force --detach "$LIVE_COMMIT"
rm -rf "$source_dir"
exec sh -ec "$LIVE_BUILD"
`

func renderLiveApp(cfg LiveAppsConfig, in MakeLiveInput, image string, source liveSource) ([]liveObject, *MakeLiveResult, error) {
	if cfg.AppsDomain == "" {
		return nil, nil, errors.New("live apps require an apps domain")
	}
	host := in.Slug + "." + cfg.AppsDomain
	if len(validation.IsDNS1123Subdomain(host)) != 0 || !strings.Contains(cfg.AppsDomain, ".") {
		return nil, nil, errors.New("live apps domain must be a DNS subdomain")
	}
	if len(validation.IsDNS1123Label(cfg.Namespace)) != 0 || len(validation.IsDNS1123Label(cfg.GatewayNamespace)) != 0 || len(validation.IsDNS1123Subdomain(cfg.GatewayName)) != 0 ||
		(cfg.GatewaySectionName != "" && len(validation.IsDNS1123Subdomain(cfg.GatewaySectionName)) != 0) {
		return nil, nil, errors.New("invalid live apps namespace or Gateway reference")
	}
	qty, err := resource.ParseQuantity(cfg.StorageSize)
	if err != nil || qty.Sign() <= 0 {
		return nil, nil, errors.New("live apps storage size must be a positive Kubernetes quantity")
	}
	if image == "" {
		return nil, nil, errors.New("live apps require the configured worker image")
	}
	gitBase, err := url.Parse(cfg.GitBaseURL)
	if err != nil || gitBase.Host == "" || (gitBase.Scheme != "http" && gitBase.Scheme != "https") || gitBase.User != nil || gitBase.RawQuery != "" || gitBase.Fragment != "" {
		return nil, nil, errors.New("live apps require the in-cluster Pantheon HTTP service URL")
	}
	gitURL := gitBase.JoinPath("git", in.SpaceID+".git").String()
	owner := liveOwner(in.SpaceID)
	selector := map[string]string{"app.kubernetes.io/name": in.Slug, liveOwnerLabel: owner}
	appLabels := map[string]string{"app.kubernetes.io/name": in.Slug, "app.kubernetes.io/managed-by": "pantheon", liveOwnerLabel: owner}
	meta := metav1.ObjectMeta{Name: in.Slug, Namespace: cfg.Namespace, Labels: appLabels}

	init := liveContainer(image, "source", "100m", "256Mi", "2", "2Gi")
	init.WorkingDir, init.Command = "/app", []string{"sh", "-ec", liveCloneScript}
	init.Env = append(init.Env,
		corev1.EnvVar{Name: "LIVE_GIT_URL", Value: gitURL}, corev1.EnvVar{Name: "LIVE_COMMIT", Value: source.commit},
		corev1.EnvVar{Name: "LIVE_GIT_USER", Value: auth.DeployGitUser}, corev1.EnvVar{Name: "LIVE_BUILD", Value: source.build},
		corev1.EnvVar{Name: "LIVE_GIT_CREDENTIAL", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: in.Slug}, Key: liveSecretKey,
		}}},
	)
	app := liveContainer(image, "app", "25m", "64Mi", "1", "512Mi")
	app.WorkingDir, app.Command = source.workDir, source.command
	app.Ports = []corev1.ContainerPort{{Name: "http", ContainerPort: livePort, Protocol: corev1.ProtocolTCP}}
	tcpProbe := corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt(livePort)}}
	app.StartupProbe = &corev1.Probe{ProbeHandler: tcpProbe, PeriodSeconds: 5, FailureThreshold: 60}
	app.ReadinessProbe = &corev1.Probe{ProbeHandler: tcpProbe, PeriodSeconds: 5}
	app.LivenessProbe = &corev1.Probe{ProbeHandler: tcpProbe, PeriodSeconds: 10}
	deployment := &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}, ObjectMeta: meta,
		Spec: appsv1.DeploymentSpec{
			Replicas: new(int32(1)), Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Selector: &metav1.LabelSelector{MatchLabels: selector}, Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: appLabels},
				Spec: corev1.PodSpec{
					AutomountServiceAccountToken: new(false), EnableServiceLinks: new(false),
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: new(true), RunAsUser: new(int64(1000)), RunAsGroup: new(int64(1000)), FSGroup: new(int64(1000)),
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					InitContainers: []corev1.Container{init}, Containers: []corev1.Container{app},
					Volumes: []corev1.Volume{
						{Name: "app", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: new(resource.MustParse("2Gi"))}}},
						{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: new(resource.MustParse("1Gi"))}}},
						{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: in.Slug}}},
					},
				},
			},
		},
	}
	service := &corev1.Service{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"}, ObjectMeta: meta,
		Spec: corev1.ServiceSpec{Selector: selector, Ports: []corev1.ServicePort{{Name: "http", Port: 80, TargetPort: intstr.FromString("http"), Protocol: corev1.ProtocolTCP}}},
	}
	claim := &corev1.PersistentVolumeClaim{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeClaim"}, ObjectMeta: meta,
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: qty}},
		},
	}
	if cfg.StorageClass != "" {
		claim.Spec.StorageClassName = &cfg.StorageClass
	}
	parentRef := map[string]any{"name": cfg.GatewayName, "namespace": cfg.GatewayNamespace}
	if cfg.GatewaySectionName != "" {
		parentRef["sectionName"] = cfg.GatewaySectionName
	}
	route := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": liveRoutes.GroupVersion().String(), "kind": "HTTPRoute",
		"spec": map[string]any{
			"parentRefs": []any{parentRef},
			"hostnames":  []any{host},
			"rules":      []any{map[string]any{"backendRefs": []any{map[string]any{"name": in.Slug, "port": int64(80)}}}},
		},
	}}
	route.SetName(in.Slug)
	route.SetNamespace(cfg.Namespace)
	route.SetLabels(appLabels)

	result := &MakeLiveResult{
		SpaceID: in.SpaceID, Slug: in.Slug, URL: "https://" + host, Image: image, DeployPath: liveDeployPath,
		SourceCommit: source.commit, Manifests: make(map[string]string), DryRun: in.DryRun,
	}
	var objects []liveObject
	for _, entry := range []struct {
		filename string
		resource schema.GroupVersionResource
		object   runtime.Object
	}{
		{"pvc.yaml", liveClaims, claim}, {"service.yaml", liveServices, service},
		{"deployment.yaml", liveDeployments, deployment}, {"httproute.yaml", liveRoutes, route},
	} {
		fields, err := runtime.DefaultUnstructuredConverter.ToUnstructured(entry.object)
		if err != nil {
			return nil, nil, err
		}
		delete(fields, "status")
		unstructured.RemoveNestedField(fields, "metadata", "creationTimestamp")
		unstructured.RemoveNestedField(fields, "spec", "template", "metadata", "creationTimestamp")
		raw, err := yaml.Marshal(fields)
		if err != nil {
			return nil, nil, err
		}
		result.Manifests[entry.filename] = string(raw)
		objects = append(objects, liveObject{entry.resource, &unstructured.Unstructured{Object: fields}})
	}
	return objects, result, nil
}

func (cfg LiveAppsConfig) applyLiveApp(ctx context.Context, in MakeLiveInput, objects []liveObject) (int64, error) {
	owner := liveOwner(in.SpaceID)
	for _, obj := range objects {
		existing, err := cfg.Client.Resource(obj.resource).Namespace(cfg.Namespace).Get(ctx, in.Slug, metav1.GetOptions{})
		if err == nil && existing.GetLabels()[liveOwnerLabel] != owner {
			return 0, fmt.Errorf("live apps slug %q is already in use by another owner", in.Slug)
		}
		if err != nil && !apierrors.IsNotFound(err) {
			return 0, fmt.Errorf("inspect live app %s: %w", obj.object.GetKind(), err)
		}
	}

	secret := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
	}}
	secret.SetName(in.Slug)
	secret.SetNamespace(cfg.Namespace)
	secret.SetLabels(map[string]string{liveOwnerLabel: owner, "app.kubernetes.io/managed-by": "pantheon"})
	secret.Object["data"] = map[string]any{liveSecretKey: base64.StdEncoding.EncodeToString([]byte(cfg.Credentials.ForSpace(in.SpaceID)))}
	secrets := cfg.Client.Resource(liveSecrets).Namespace(cfg.Namespace)
	// Creating the Secret claims the slug before any applies can change a workload.
	existing, err := secrets.Create(ctx, secret, metav1.CreateOptions{FieldManager: liveFieldManager})
	if apierrors.IsAlreadyExists(err) {
		existing, err = secrets.Get(ctx, in.Slug, metav1.GetOptions{})
	}
	if err != nil {
		return 0, fmt.Errorf("prepare live app deploy Secret: %s", apierrors.ReasonForError(err))
	}
	if existing.GetLabels()[liveOwnerLabel] != owner {
		return 0, fmt.Errorf("live apps slug %q is already in use by another owner", in.Slug)
	}
	// Pantheon is the sole owner of these objects, so Force takes back fields
	// another manager touched, for example a manual kubectl scale.
	applyOptions := metav1.ApplyOptions{FieldManager: liveFieldManager, Force: true}
	if _, err := secrets.Apply(ctx, in.Slug, secret, applyOptions); err != nil {
		return 0, fmt.Errorf("apply live app deploy Secret: %s", apierrors.ReasonForError(err))
	}
	var generation int64
	for _, obj := range objects {
		client := cfg.Client.Resource(obj.resource).Namespace(cfg.Namespace)
		if obj.resource == liveClaims {
			// Claim storage class and size are immutable or cannot shrink, so the
			// claim is created once and later config changes leave it alone.
			if _, err := client.Create(ctx, obj.object, metav1.CreateOptions{FieldManager: liveFieldManager}); err != nil && !apierrors.IsAlreadyExists(err) {
				return 0, fmt.Errorf("create live app %s: %w", obj.object.GetKind(), err)
			}
			continue
		}
		applied, err := client.Apply(ctx, in.Slug, obj.object, applyOptions)
		if err != nil {
			return 0, fmt.Errorf("apply live app %s: %w", obj.object.GetKind(), err)
		}
		if obj.resource == liveDeployments {
			generation = applied.GetGeneration()
		}
	}
	return generation, nil
}

func (cfg LiveAppsConfig) waitForLiveDeployment(ctx context.Context, slug string, generation int64) error {
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, cfg.waitTimeout, true, func(ctx context.Context) (bool, error) {
		obj, err := cfg.Client.Resource(liveDeployments).Namespace(cfg.Namespace).Get(ctx, slug, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		var deployment appsv1.Deployment
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &deployment); err != nil {
			return false, err
		}
		if deployment.Generation != generation {
			return false, errors.New("Deployment changed while waiting for availability")
		}
		if deployment.Status.ObservedGeneration < generation || deployment.Status.UpdatedReplicas != 1 || deployment.Status.AvailableReplicas != 1 {
			return false, nil
		}
		for _, condition := range deployment.Status.Conditions {
			if condition.Type == appsv1.DeploymentAvailable && condition.Status == corev1.ConditionTrue {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("wait for Deployment %s/%s to be Available: %w", cfg.Namespace, slug, err)
	}
	return nil
}

// checkLiveURLSettled checks the in-cluster URL of an app that just became Available. The
// Service endpoints can lag the ready pod by a few seconds, so a connection error is tried
// again within the settle window. An HTTP answer is final, whatever its status.
func (cfg LiveAppsConfig) checkLiveURLSettled(ctx context.Context, target string, rejectStatus int) error {
	deadline := time.Now().Add(cfg.settleWindow)
	for {
		err := cfg.checkLiveURL(ctx, target, rejectStatus)
		var status liveStatusError
		if err == nil || errors.As(err, &status) || time.Now().Add(cfg.settleEvery).After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(cfg.settleEvery):
		}
	}
}

// liveStatusError is an HTTP answer the check rejects, as opposed to no answer at all.
type liveStatusError struct {
	target string
	code   int
}

func (e liveStatusError) Error() string { return fmt.Sprintf("%s returned HTTP %d", e.target, e.code) }

func (cfg LiveAppsConfig) checkLiveURL(ctx context.Context, target string, rejectStatus int) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	resp, err := cfg.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= rejectStatus {
		return liveStatusError{target: target, code: resp.StatusCode}
	}
	return nil
}

func (cfg LiveAppsConfig) deleteLiveApp(ctx context.Context, spaceID string) error {
	if cfg.Client == nil {
		return errors.New("live apps require a Kubernetes client")
	}
	selector := labels.Set{liveOwnerLabel: liveOwner(spaceID), "app.kubernetes.io/managed-by": "pantheon"}.String()
	for _, gvr := range []schema.GroupVersionResource{liveRoutes, liveServices, liveDeployments, liveSecrets, liveClaims} {
		client := cfg.Client.Resource(gvr).Namespace(cfg.Namespace)
		items, err := client.List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return fmt.Errorf("list live app %s: %s", gvr.Resource, apierrors.ReasonForError(err))
		}
		for _, obj := range items.Items {
			uid := obj.GetUID()
			if err := client.Delete(ctx, obj.GetName(), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete live app %s: %s", gvr.Resource, apierrors.ReasonForError(err))
			}
		}
	}
	return nil
}

// unmarshalKubeYAML converts YAML to JSON and unmarshals into a Kubernetes struct
// so json struct tags on k8s.io/api types are respected without sigs.k8s.io/yaml.
func unmarshalKubeYAML(raw []byte, dst any, strict bool) error {
	var generic any
	if err := yaml.Unmarshal(raw, &generic); err != nil {
		return err
	}
	jb, err := json.Marshal(generic)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(jb)))
	if strict {
		dec.DisallowUnknownFields()
	}
	return dec.Decode(dst)
}

// recordedLiveCommit returns the source commit recorded in a committed
// Deployment manifest, or an empty string when none can be read.
func recordedLiveCommit(manifest string) string {
	var deployment appsv1.Deployment
	if manifest == "" || unmarshalKubeYAML([]byte(manifest), &deployment, false) != nil {
		return ""
	}
	for _, container := range deployment.Spec.Template.Spec.InitContainers {
		for _, env := range container.Env {
			if container.Name == "source" && env.Name == "LIVE_COMMIT" {
				return env.Value
			}
		}
	}
	return ""
}
