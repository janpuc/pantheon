package runtime

import (
	"context"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func newFakeSandboxClients(objs ...k8sruntime.Object) (*kubefake.Clientset, *dynamicfake.FakeDynamicClient) {
	scheme := k8sruntime.NewScheme()
	listKinds := map[schema.GroupVersionResource]string{
		sandboxClaimGVR: "SandboxClaimList",
		sandboxGVR:      "SandboxList",
	}
	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds, objs...)
	kubeClient := kubefake.NewSimpleClientset()
	return kubeClient, dynClient
}

func TestAgentSandboxDriverClaimLifecycle(t *testing.T) {
	kubeClient, dynClient := newFakeSandboxClients()

	// Pre-provision the warm pod that the controller will bind to the claim.
	_, err := kubeClient.CoreV1().Pods("ai").Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "sb-warm-42",
			Namespace: "ai",
		},
		Status: readyPodStatus(),
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create fake pod: %v", err)
	}

	// Simulate the agent-sandbox controller marking the SandboxClaim Ready shortly after creation.
	var createdClaim *unstructured.Unstructured
	dynClient.PrependReactor("create", "sandboxclaims", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		ca := action.(k8stesting.CreateAction)
		obj := ca.GetObject().(*unstructured.Unstructured).DeepCopy()
		createdClaim = obj.DeepCopy()

		// Populate controller status asynchronously to exercise the poll loop.
		go func(name, ns string) {
			time.Sleep(25 * time.Millisecond)
			cur, gerr := dynClient.Resource(sandboxClaimGVR).Namespace(ns).Get(context.Background(), name, metav1.GetOptions{})
			if gerr != nil {
				return
			}
			_ = unstructured.SetNestedField(cur.Object, "sb-warm-42", "status", "sandbox", "name")
			_ = unstructured.SetNestedSlice(cur.Object, []any{
				map[string]any{"type": "Ready", "status": "True"},
			}, "status", "conditions")
			_, _ = dynClient.Resource(sandboxClaimGVR).Namespace(ns).Update(context.Background(), cur, metav1.UpdateOptions{})
		}(obj.GetName(), obj.GetNamespace())

		return false, nil, nil
	})

	drv := NewAgentSandboxDriverWithClients(kubeClient, dynClient, nil, AgentSandboxConfig{
		Namespace:    "ai",
		WarmPoolName: "pantheon-workers",
		UseLandlock:  true,
	})
	drv.pollInterval = 10 * time.Millisecond
	drv.claimTimeout = 5 * time.Second

	if drv.Driver() != "agent-sandbox" {
		t.Fatalf("expected driver agent-sandbox, got %q", drv.Driver())
	}

	h, err := drv.Create(context.Background(), SandboxSpec{
		RunID:     "run-123",
		ProjectID: "proj-alpha",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	if createdClaim == nil {
		t.Fatalf("expected SandboxClaim to be created")
	}
	if createdClaim.GetAPIVersion() != "extensions.agents.x-k8s.io/v1beta1" || createdClaim.GetKind() != "SandboxClaim" {
		t.Fatalf("unexpected claim GVK: %s %s", createdClaim.GetAPIVersion(), createdClaim.GetKind())
	}
	wpName, _, _ := unstructured.NestedString(createdClaim.Object, "spec", "warmPoolRef", "name")
	if wpName != "pantheon-workers" {
		t.Fatalf("expected spec.warmPoolRef.name=pantheon-workers, got %q", wpName)
	}
	shutdownPolicy, _, _ := unstructured.NestedString(createdClaim.Object, "spec", "lifecycle", "shutdownPolicy")
	if shutdownPolicy != "Delete" {
		t.Fatalf("expected spec.lifecycle.shutdownPolicy=Delete, got %q", shutdownPolicy)
	}
	ttl, _, _ := unstructured.NestedInt64(createdClaim.Object, "spec", "lifecycle", "ttlSecondsAfterFinished")
	if ttl != 60 {
		t.Fatalf("expected spec.lifecycle.ttlSecondsAfterFinished=60, got %d", ttl)
	}
	labels := createdClaim.GetLabels()
	if labels["pantheon.dev/run-id"] != "run-123" || labels["pantheon.dev/project-id"] != "proj-alpha" {
		t.Fatalf("unexpected claim labels: %+v", labels)
	}

	if h.Driver != "agent-sandbox" {
		t.Fatalf("expected handle driver agent-sandbox, got %q", h.Driver)
	}
	if h.ClaimName != "pantheon-c-run-123" || h.ID != "pantheon-c-run-123" {
		t.Fatalf("unexpected claim name/ID: %+v", h)
	}
	if h.SandboxName != "sb-warm-42" || h.PodName != "sb-warm-42" {
		t.Fatalf("unexpected sandbox/pod resolution: %+v", h)
	}
	if h.WorkDir != "/workspace" || !h.LandlockActive || h.ClaimMs < 0 {
		t.Fatalf("unexpected handle metadata: %+v", h)
	}

	if err := drv.Destroy(context.Background(), h); err != nil {
		t.Fatalf("Destroy failed: %v", err)
	}
	if _, err := dynClient.Resource(sandboxClaimGVR).Namespace("ai").Get(context.Background(), h.ClaimName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected claim to be deleted after Destroy, got err=%v", err)
	}
	// Destroying an already-deleted claim is idempotent.
	if err := drv.Destroy(context.Background(), h); err != nil {
		t.Fatalf("idempotent Destroy failed: %v", err)
	}
}

func TestAgentSandboxDriverPodResolutionViaSandboxSelector(t *testing.T) {
	kubeClient, dynClient := newFakeSandboxClients()

	sandboxObj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "agents.x-k8s.io/v1beta1",
			"kind":       "Sandbox",
			"metadata": map[string]any{
				"name":      "sb-sel-1",
				"namespace": "ai",
			},
			"status": map[string]any{
				"selector": "agents.x-k8s.io/sandbox-uid=uid-999",
			},
		},
	}
	if _, err := dynClient.Resource(sandboxGVR).Namespace("ai").Create(context.Background(), sandboxObj, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}

	_, err := kubeClient.CoreV1().Pods("ai").Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pool-pod-xyz",
			Namespace: "ai",
			Labels:    map[string]string{"agents.x-k8s.io/sandbox-uid": "uid-999"},
		},
		Status: readyPodStatus(),
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create pod: %v", err)
	}

	dynClient.PrependReactor("create", "sandboxclaims", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		ca := action.(k8stesting.CreateAction)
		obj := ca.GetObject().(*unstructured.Unstructured)
		_ = unstructured.SetNestedField(obj.Object, "sb-sel-1", "status", "sandbox", "name")
		_ = unstructured.SetNestedSlice(obj.Object, []any{
			map[string]any{"type": "Ready", "status": "True"},
		}, "status", "conditions")
		return false, nil, nil
	})

	drv := NewAgentSandboxDriverWithClients(kubeClient, dynClient, nil, AgentSandboxConfig{
		Namespace: "ai",
	})
	drv.pollInterval = 5 * time.Millisecond
	drv.claimTimeout = 2 * time.Second

	h, err := drv.Create(context.Background(), SandboxSpec{
		RunID:          "run-sel",
		ProjectID:      "proj",
		HoldForPreview: true,
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if h.PodName != "pool-pod-xyz" {
		t.Fatalf("expected pod resolved via Sandbox status.selector to be pool-pod-xyz, got %q", h.PodName)
	}
	if !h.HoldForPreview {
		t.Fatalf("expected HoldForPreview=true on handle")
	}

	// Destroy with HoldForPreview must NOT immediately delete the SandboxClaim.
	if err := drv.Destroy(context.Background(), h); err != nil {
		t.Fatalf("Destroy with HoldForPreview failed: %v", err)
	}
	if _, err := dynClient.Resource(sandboxClaimGVR).Namespace("ai").Get(context.Background(), h.ClaimName, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected claim to remain when HoldForPreview is true, got err=%v", err)
	}
}

func TestAgentSandboxDriverPodResolutionViaLabelFallback(t *testing.T) {
	kubeClient, dynClient := newFakeSandboxClients()

	_, err := kubeClient.CoreV1().Pods("ai").Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "warm-pod-label-1",
			Namespace: "ai",
			Labels:    map[string]string{"agents.x-k8s.io/sandbox-name": "sb-lbl-1"},
		},
		Status: readyPodStatus(),
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create pod: %v", err)
	}

	dynClient.PrependReactor("create", "sandboxclaims", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		ca := action.(k8stesting.CreateAction)
		obj := ca.GetObject().(*unstructured.Unstructured)
		_ = unstructured.SetNestedField(obj.Object, "sb-lbl-1", "status", "sandbox", "name")
		return false, nil, nil
	})

	drv := NewAgentSandboxDriverWithClients(kubeClient, dynClient, nil, AgentSandboxConfig{
		Namespace: "ai",
	})
	drv.pollInterval = 5 * time.Millisecond
	drv.claimTimeout = 2 * time.Second

	h, err := drv.Create(context.Background(), SandboxSpec{
		RunID:     "run-lbl",
		ProjectID: "proj",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if h.PodName != "warm-pod-label-1" {
		t.Fatalf("expected pod resolved via label fallback to be warm-pod-label-1, got %q", h.PodName)
	}
}

func TestAgentSandboxDriverFallbackToK8sJobOnMissingCRD(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{
			name: "api-not-found",
			err:  apierrors.NewNotFound(schema.GroupResource{Group: "extensions.agents.x-k8s.io", Resource: "sandboxclaims"}, "pantheon-c-fb"),
		},
		{
			name: "no-resource-match",
			err:  &meta.NoResourceMatchError{PartialResource: sandboxClaimGVR},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kubeClient, dynClient := newFakeSandboxClients()

			dynClient.PrependReactor("create", "sandboxclaims", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
				return true, nil, tc.err
			})

			// When K8sJobRuntime creates the fallback Job, materialize its Running pod asynchronously
			// (avoid re-entrant locking on fake client mutex inside reactor).
			kubeClient.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
				ca := action.(k8stesting.CreateAction)
				job := ca.GetObject().(*batchv1.Job)
				jobName, jobNS := job.Name, job.Namespace
				go func() {
					_, _ = kubeClient.CoreV1().Pods(jobNS).Create(context.Background(), &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      jobName + "-pod",
							Namespace: jobNS,
							Labels:    map[string]string{"pantheon.io/job": jobName},
						},
						Status: readyPodStatus(),
					}, metav1.CreateOptions{})
				}()
				return false, nil, nil
			})

			fallback := &K8sJobRuntime{
				Client:       kubeClient,
				Namespace:    "ai",
				DefaultImage: "ghcr.io/janpuc/pantheon-worker:test",
			}

			drv := NewAgentSandboxDriverWithClients(kubeClient, dynClient, nil, AgentSandboxConfig{
				Namespace:    "ai",
				WarmPoolName: "pantheon-workers",
				BuildKitHost: "tcp://buildkitd.ai.svc:1234",
				ImageVolumes: []ToolchainVolume{{Name: "go", Reference: "ghcr.io/janpuc/tc-go:1.24"}},
				Fallback:     fallback,
			})

			h, err := drv.Create(context.Background(), SandboxSpec{
				RunID:     "fb-run",
				ProjectID: "demo",
			})
			if err != nil {
				t.Fatalf("expected transparent fallback to K8sJobRuntime, got error: %v", err)
			}
			if h.Driver != "k8s-job" {
				t.Fatalf("expected fallback driver k8s-job, got %q", h.Driver)
			}
			if h.JobName != "pantheon-w-fb-run" || h.PodName != "pantheon-w-fb-run-pod" {
				t.Fatalf("unexpected fallback handle: %+v", h)
			}

			// Verify driver-level ImageVolumes + BuildKitHost propagated into fallback Job.
			job, err := kubeClient.BatchV1().Jobs("ai").Get(context.Background(), h.JobName, metav1.GetOptions{})
			if err != nil {
				t.Fatalf("get fallback job: %v", err)
			}
			foundTC := false
			for _, v := range job.Spec.Template.Spec.Volumes {
				if v.Name == "tc-go" && v.Image != nil && v.Image.Reference == "ghcr.io/janpuc/tc-go:1.24" {
					foundTC = true
				}
			}
			if !foundTC {
				t.Fatalf("expected ImageVolume tc-go to propagate into fallback job")
			}

			// Verify Destroy delegates to K8sJobRuntime and deletes the fallback Job.
			if err := drv.Destroy(context.Background(), h); err != nil {
				t.Fatalf("fallback Destroy failed: %v", err)
			}
			if _, err := kubeClient.BatchV1().Jobs("ai").Get(context.Background(), h.JobName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Fatalf("expected fallback job to be deleted, got err=%v", err)
			}
		})
	}
}

func newSweepClaim(name, ns, runID string, created time.Time, managed bool) *unstructured.Unstructured {
	labels := map[string]any{}
	if managed {
		labels["app.kubernetes.io/managed-by"] = "pantheon"
		labels["pantheon.dev/run-id"] = runID
	}
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "extensions.agents.x-k8s.io/v1beta1",
			"kind":       "SandboxClaim",
			"metadata": map[string]any{
				"name":              name,
				"namespace":         ns,
				"labels":            labels,
				"creationTimestamp": created.UTC().Format(time.RFC3339),
			},
		},
	}
}

func TestAgentSandboxDriverSweepOrphanClaims(t *testing.T) {
	now := time.Now()
	_, dynClient := newFakeSandboxClients(
		newSweepClaim("pantheon-c-run-active", "ai", "run-active", now.Add(-2*time.Hour), true),
		newSweepClaim("pantheon-c-run-young", "ai", "run-young", now.Add(-5*time.Second), true),
		newSweepClaim("pantheon-c-run-orphan-a", "ai", "run-orphan-a", now.Add(-2*time.Hour), true),
		newSweepClaim("pantheon-c-run-orphan-b", "ai", "run-orphan-b", now.Add(-3*time.Hour), true),
		newSweepClaim("claim-not-managed", "ai", "run-unmanaged", now.Add(-2*time.Hour), false),
	)

	drv := NewAgentSandboxDriverWithClients(nil, dynClient, nil, AgentSandboxConfig{Namespace: "ai"})

	// The active run ID is passed in raw form and matched against its sanitized label value.
	// Only the two old orphan claims are removed: the active one and the young one stay,
	// and the unmanaged claim is never listed.
	deleted, err := drv.SweepOrphanClaims(context.Background(), map[string]bool{"Run/Active": true}, time.Minute)
	if err != nil {
		t.Fatalf("SweepOrphanClaims failed: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("expected 2 deleted claims, got %d", deleted)
	}

	remaining := map[string]bool{}
	list, err := dynClient.Resource(sandboxClaimGVR).Namespace("ai").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list remaining claims: %v", err)
	}
	for _, item := range list.Items {
		remaining[item.GetName()] = true
	}
	for _, want := range []string{"pantheon-c-run-active", "pantheon-c-run-young", "claim-not-managed"} {
		if !remaining[want] {
			t.Fatalf("expected claim %s to be kept, remaining: %v", want, remaining)
		}
	}
	for _, gone := range []string{"pantheon-c-run-orphan-a", "pantheon-c-run-orphan-b"} {
		if remaining[gone] {
			t.Fatalf("expected claim %s to be deleted", gone)
		}
	}

	// A second sweep with the same inputs finds nothing left to delete.
	deleted, err = drv.SweepOrphanClaims(context.Background(), map[string]bool{"run-active": true}, time.Minute)
	if err != nil {
		t.Fatalf("second SweepOrphanClaims failed: %v", err)
	}
	if deleted != 0 {
		t.Fatalf("expected no further deletions, got %d", deleted)
	}

	// A driver without a dynamic client is a no-op.
	nilDriver := NewAgentSandboxDriverWithClients(nil, nil, nil, AgentSandboxConfig{Namespace: "ai"})
	if deleted, err := nilDriver.SweepOrphanClaims(context.Background(), nil, 0); err != nil || deleted != 0 {
		t.Fatalf("expected nil-client sweep to be a no-op, got deleted=%d err=%v", deleted, err)
	}
}

func TestAgentSandboxDriverSweepOrphanClaimsMissingCRD(t *testing.T) {
	_, dynClient := newFakeSandboxClients()
	dynClient.PrependReactor("list", "sandboxclaims", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, &meta.NoResourceMatchError{PartialResource: sandboxClaimGVR}
	})

	drv := NewAgentSandboxDriverWithClients(nil, dynClient, nil, AgentSandboxConfig{Namespace: "ai"})
	deleted, err := drv.SweepOrphanClaims(context.Background(), map[string]bool{"run-a": true}, time.Minute)
	if err != nil {
		t.Fatalf("expected missing CRD to be ignored, got error: %v", err)
	}
	if deleted != 0 {
		t.Fatalf("expected 0 deletions when the CRD is missing, got %d", deleted)
	}
}

func readyPodStatus() corev1.PodStatus {
	return corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}
}
