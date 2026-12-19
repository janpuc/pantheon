package pantheon

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func renderLiveAppsObjects(t *testing.T, values string) map[string]map[string]any {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	raw, err := exec.CommandContext(t.Context(), helm, "template", "pantheon", ".", "--set", values).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, raw)
	}
	out := map[string]map[string]any{}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	for {
		var obj map[string]any
		if err := dec.Decode(&obj); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if obj == nil {
			continue
		}
		meta, _ := obj["metadata"].(map[string]any)
		out[obj["kind"].(string)+"/"+meta["name"].(string)] = obj
	}
	return out
}

func TestLiveAppsRequireDomain(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	raw, err := exec.CommandContext(t.Context(), helm, "template", "pantheon", ".", "--set", "liveApps.enabled=true").CombinedOutput()
	if err == nil || !strings.Contains(string(raw), "liveApps.appsDomain is required") {
		t.Fatalf("enabled live apps without a domain must fail: %v\n%s", err, raw)
	}
}

func TestLiveAppsRoleNamespaceAndNetworkPolicy(t *testing.T) {
	objs := renderLiveAppsObjects(t, "liveApps.enabled=true,liveApps.appsDomain=apps.example.org")
	ns := objs["Namespace/pantheon-apps"]
	if ns == nil || ns["metadata"].(map[string]any)["labels"].(map[string]any)["pod-security.kubernetes.io/enforce"] != "restricted" {
		t.Fatalf("namespace must enforce the restricted Pod Security level: %+v", ns)
	}
	role := objs["Role/pantheon-live-apps"]
	if role == nil {
		t.Fatal("Role missing")
	}
	granted := map[string][]string{}
	for _, r := range role["rules"].([]any) {
		rule := r.(map[string]any)
		for _, res := range rule["resources"].([]any) {
			for _, verb := range rule["verbs"].([]any) {
				granted[res.(string)] = append(granted[res.(string)], verb.(string))
			}
		}
	}
	for _, res := range []string{"deployments", "services", "persistentvolumeclaims", "secrets", "httproutes"} {
		for _, verb := range []string{"get", "create", "patch", "delete"} {
			if !slices.Contains(granted[res], verb) {
				t.Errorf("Role lacks %s on %s: %v", verb, res, granted[res])
			}
		}
	}
	np := objs["NetworkPolicy/pantheon-live-apps"]
	if np == nil {
		t.Fatal("NetworkPolicy missing")
	}
	text, _ := yaml.Marshal(np)
	for _, want := range []string{"app.kubernetes.io/managed-by: pantheon", "kubernetes.io/metadata.name: network", "k8s-app: kube-dns", "10.0.0.0/8", "192.168.0.0/16", "port: 443"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("NetworkPolicy lacks %q", want)
		}
	}
	if strings.Contains(string(text), "9080") || strings.Contains(string(text), "9070") {
		t.Error("NetworkPolicy must not open Restate ports")
	}
	off := renderLiveAppsObjects(t, "liveApps.enabled=true,liveApps.appsDomain=apps.example.org,liveApps.networkPolicy.enabled=false")
	if off["NetworkPolicy/pantheon-live-apps"] != nil {
		t.Error("networkPolicy.enabled=false still rendered the policy")
	}
}
