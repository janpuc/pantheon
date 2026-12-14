package runtime

import (
	"testing"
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
