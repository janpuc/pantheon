package runtime

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"
)

func TestK8sJobToolCachePodAffinity(t *testing.T) {
	rt := &K8sJobRuntime{
		Namespace:    "ai",
		DefaultImage: "ghcr.io/janpuc/pantheon-worker:v0.4.0",
		ToolCachePVC: "pantheon-worker-tool-cache",
	}
	job := rt.buildWorkerJob("ai", "pantheon-w-test1", SandboxSpec{
		RunID:     "test1",
		ProjectID: "demo",
	})
	podSpec := job.Spec.Template.Spec
	if podSpec.Affinity == nil || podSpec.Affinity.PodAffinity == nil {
		t.Fatalf("expected PodAffinity when ToolCachePVC is set")
	}
	terms := podSpec.Affinity.PodAffinity.PreferredDuringSchedulingIgnoredDuringExecution
	if len(terms) != 2 {
		t.Fatalf("expected 2 PodAffinity terms, got %d", len(terms))
	}
	if terms[0].PodAffinityTerm.TopologyKey != "kubernetes.io/hostname" {
		t.Fatalf("expected hostname topologyKey, got %q", terms[0].PodAffinityTerm.TopologyKey)
	}
	if got := terms[0].PodAffinityTerm.LabelSelector.MatchLabels["pantheon.io/tool-cache-pvc"]; got != "pantheon-worker-tool-cache" {
		t.Fatalf("unexpected cache label selector: %q", got)
	}
	if got := terms[1].PodAffinityTerm.LabelSelector.MatchLabels["app.kubernetes.io/component"]; got != "server" {
		t.Fatalf("unexpected server component selector: %q", got)
	}
	if got := job.Spec.Template.ObjectMeta.Labels["pantheon.io/tool-cache-pvc"]; got != "pantheon-worker-tool-cache" {
		t.Fatalf("expected pod template cache label, got %q", got)
	}

	foundPVC := false
	for _, v := range podSpec.Volumes {
		if v.Name == "tool-cache" && v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == "pantheon-worker-tool-cache" {
			foundPVC = true
		}
	}
	if !foundPVC {
		t.Fatalf("expected tool-cache PVC volume")
	}

	// Verify Affinity is nil when ToolCachePVC is empty.
	rtNoCache := &K8sJobRuntime{
		Namespace:    "ai",
		DefaultImage: "ghcr.io/janpuc/pantheon-worker:v0.4.0",
	}
	jobNoCache := rtNoCache.buildWorkerJob("ai", "pantheon-w-test2", SandboxSpec{
		RunID:     "test2",
		ProjectID: "demo",
	})
	if jobNoCache.Spec.Template.Spec.Affinity != nil {
		t.Fatalf("expected nil Affinity when ToolCachePVC is empty")
	}
}

func TestK8sJobSeedsWritableGoCachesBeforeReady(t *testing.T) {
	rt := &K8sJobRuntime{Namespace: "ai", DefaultImage: "ghcr.io/janpuc/pantheon-worker:test"}
	job := rt.buildWorkerJob("ai", "pantheon-w-warm", SandboxSpec{RunID: "warm", ProjectID: "demo"})
	worker := job.Spec.Template.Spec.Containers[0]
	script := worker.Command[len(worker.Command)-1]
	for _, want := range []string{"cp -r /opt/gomodcache/. /tmp/gomodcache/", "cp -r /opt/gocache/. /tmp/gocache/", "touch " + sandboxWarmMarker + " && exec sleep"} {
		if !strings.Contains(script, want) {
			t.Fatalf("startup script %q does not contain %q", script, want)
		}
	}
	if worker.ReadinessProbe == nil || worker.ReadinessProbe.Exec == nil || !slices.Equal(worker.ReadinessProbe.Exec.Command, []string{"test", "-f", sandboxWarmMarker}) {
		t.Fatalf("readiness probe = %+v, want the warm marker check", worker.ReadinessProbe)
	}
	env := map[string]string{}
	for _, e := range worker.Env {
		env[e.Name] = e.Value
	}
	if env["GOMODCACHE"] != "/tmp/gomodcache" || env["GOCACHE"] != "/tmp/gocache" || env["GOFLAGS"] != "-modcacherw" {
		t.Fatalf("Go cache env = %v", env)
	}
}

func TestK8sJobWaitsForReadyPod(t *testing.T) {
	client := kubefake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "seeding", Namespace: "ai", Labels: map[string]string{"pantheon.io/job": "job-a"}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	})
	rt := &K8sJobRuntime{Client: client, Namespace: "ai"}
	if _, err := rt.waitForJobPod(context.Background(), "ai", "job-a", 1500*time.Millisecond); err == nil {
		t.Fatal("expected a running pod without readiness to keep waiting")
	}
	pod, _ := client.CoreV1().Pods("ai").Get(context.Background(), "seeding", metav1.GetOptions{})
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if _, err := client.CoreV1().Pods("ai").UpdateStatus(context.Background(), pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if name, err := rt.waitForJobPod(context.Background(), "ai", "job-a", 3*time.Second); err != nil || name != "seeding" {
		t.Fatalf("waitForJobPod = %q, %v", name, err)
	}
}
