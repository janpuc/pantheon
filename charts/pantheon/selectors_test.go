package pantheon

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"reflect"
	"testing"

	"go.yaml.in/yaml/v3"
)

type labels map[string]string

type manifest struct {
	Kind     string
	Metadata struct {
		Name      string
		Namespace string
		Labels    labels
	}
	Subjects []struct {
		Kind      string
		Name      string
		Namespace string
	}
	Spec struct {
		Selector struct {
			MatchLabels labels `yaml:"matchLabels"`
			Name        string `yaml:"app.kubernetes.io/name"`
			Instance    string `yaml:"app.kubernetes.io/instance"`
			Component   string `yaml:"app.kubernetes.io/component"`
		}
		Template struct {
			Metadata struct{ Labels labels }
		}
	}
}

// renderChart renders the chart with the given extra values and returns the
// parsed objects by kind and name.
func renderChart(t *testing.T, extra ...string) map[string]manifest {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	// The values schema is checked by helm lint in CI. This test only looks at
	// the rendered selectors.
	args := []string{"template", "pantheon", ".", "--skip-schema-validation", "--set",
		"subscriptionRunner.enabled=true,buildkit.enabled=true,restate.enabled=true,sandboxWarmPool.enabled=true,serviceMonitor.enabled=true,ssh.enabled=true,ssh.serviceType=NodePort"}
	for _, value := range extra {
		args = append(args, "--set", value)
	}
	raw, err := exec.CommandContext(t.Context(), helm, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, raw)
	}
	objects := make(map[string]manifest)
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	for {
		var object manifest
		if err := dec.Decode(&object); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		objects[object.Kind+"/"+object.Metadata.Name] = object
	}
	return objects
}

func TestLiveAppsNamespaceAndRBAC(t *testing.T) {
	off := renderChart(t)
	if _, ok := off["Role/pantheon-live-apps"]; ok {
		t.Fatal("disabled live apps granted app permissions")
	}
	on := renderChart(t, "liveApps.enabled=true,liveApps.appsDomain=apps.example.org")
	if _, ok := on["Namespace/pantheon-apps"]; !ok {
		t.Fatal("live apps namespace missing")
	}
	binding := on["RoleBinding/pantheon-live-apps"]
	if on["Role/pantheon-live-apps"].Metadata.Namespace != "pantheon-apps" || binding.Metadata.Namespace != "pantheon-apps" ||
		len(binding.Subjects) != 1 || binding.Subjects[0].Kind != "ServiceAccount" || binding.Subjects[0].Name != "pantheon" || binding.Subjects[0].Namespace != "default" {
		t.Fatalf("unexpected live apps RBAC: %+v", binding)
	}
	custom := renderChart(t, "liveApps.enabled=true,liveApps.appsDomain=apps.example.org,liveApps.namespace=existing-apps,liveApps.createNamespace=false")
	if _, ok := custom["Namespace/existing-apps"]; ok || custom["Role/pantheon-live-apps"].Metadata.Namespace != "existing-apps" {
		t.Fatal("existing apps namespace was not reused")
	}
}

func TestServerSelectorsPreserveExistingDeploymentAndIsolateServices(t *testing.T) {
	objects := renderChart(t)
	name, instance, component := "app.kubernetes.io/name", "app.kubernetes.io/instance", "app.kubernetes.io/component"
	legacy := labels{name: "pantheon", instance: "pantheon"}
	deployment := objects["Deployment/pantheon"]
	if !reflect.DeepEqual(deployment.Spec.Selector.MatchLabels, legacy) || deployment.Metadata.Labels[component] != "server" || deployment.Spec.Template.Metadata.Labels[component] != "server" {
		t.Fatalf("server metadata, pod labels, or the immutable selector is wrong: %+v", deployment)
	}
	for _, suffix := range []string{"restate", "sub-runner", "buildkit"} {
		workload := objects["Deployment/pantheon-"+suffix]
		if workload.Spec.Template.Metadata.Labels[component] != suffix || workload.Spec.Selector.MatchLabels[component] != suffix {
			t.Fatalf("%s is not uniquely labeled: %+v", suffix, workload)
		}
	}
	for _, suffix := range []string{"", "-ssh"} {
		svc := objects["Service/pantheon"+suffix]
		if svc.Metadata.Labels[component] != "server" || svc.Spec.Selector.Component != "server" || svc.Spec.Selector.Name != "pantheon" || svc.Spec.Selector.Instance != "pantheon" {
			t.Fatalf("service selector overlaps other workloads: %+v", svc)
		}
	}
	for suffix, want := range map[string]string{"": "server", "-sub-runner": "sub-runner"} {
		monitor := objects["ServiceMonitor/pantheon"+suffix]
		if monitor.Spec.Selector.MatchLabels[component] != want {
			t.Fatalf("monitor selector overlaps other services: %+v", monitor)
		}
	}
}

func TestServerSelectorComponentFlag(t *testing.T) {
	name, instance, component := "app.kubernetes.io/name", "app.kubernetes.io/instance", "app.kubernetes.io/component"
	legacy := labels{name: "pantheon", instance: "pantheon"}
	off := renderChart(t, "selectorIncludesComponent=false")["Deployment/pantheon"]
	if !reflect.DeepEqual(off.Spec.Selector.MatchLabels, legacy) {
		t.Fatalf("the default selector changed: %+v", off.Spec.Selector.MatchLabels)
	}
	on := renderChart(t, "selectorIncludesComponent=true")["Deployment/pantheon"]
	want := labels{name: "pantheon", instance: "pantheon", component: "server"}
	if !reflect.DeepEqual(on.Spec.Selector.MatchLabels, want) {
		t.Fatalf("the component is missing from the selector: %+v", on.Spec.Selector.MatchLabels)
	}
	if on.Spec.Template.Metadata.Labels[component] != "server" {
		t.Fatalf("the pod template does not carry the component label: %+v", on.Spec.Template.Metadata.Labels)
	}
}
