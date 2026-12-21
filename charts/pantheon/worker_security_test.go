package pantheon

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestWorkerSandboxHasZeroSecrets audits the rendered SandboxTemplate to ensure
// worker pods never mount service account tokens, Kubernetes Secrets, or control-plane keys.
func TestWorkerSandboxHasZeroSecrets(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	raw, err := exec.CommandContext(t.Context(), helm, "template", "pantheon", ".", "--skip-schema-validation",
		"--set", "sandboxWarmPool.enabled=true,buildkit.enabled=true").CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, raw)
	}
	var found bool
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	for {
		var obj map[string]any
		if err := dec.Decode(&obj); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if obj == nil || obj["kind"] != "SandboxTemplate" {
			continue
		}
		found = true
		spec := obj["spec"].(map[string]any)["podTemplate"].(map[string]any)["spec"].(map[string]any)
		if auto, ok := spec["automountServiceAccountToken"].(bool); !ok || auto {
			t.Fatalf("SandboxTemplate must set automountServiceAccountToken: false, got %v", spec["automountServiceAccountToken"])
		}
		if vols, ok := spec["volumes"].([]any); ok {
			for _, v := range vols {
				vm, _ := v.(map[string]any)
				if _, hasSecret := vm["secret"]; hasSecret {
					t.Fatalf("SandboxTemplate must not mount Secret volumes: %+v", vm)
				}
			}
		}
		containers, _ := spec["containers"].([]any)
		for _, c := range containers {
			cm, _ := c.(map[string]any)
			if _, hasEnvFrom := cm["envFrom"]; hasEnvFrom {
				t.Fatalf("worker container must not use envFrom: %+v", cm["envFrom"])
			}
			envs, _ := cm["env"].([]any)
			for _, e := range envs {
				em, _ := e.(map[string]any)
				name := strings.ToUpper(em["name"].(string))
				if vf, hasVF := em["valueFrom"]; hasVF {
					t.Fatalf("worker env %q must not reference valueFrom/secretKeyRef: %+v", name, vf)
				}
				for _, bad := range []string{"SECRET", "TOKEN", "API_KEY", "PASSWORD", "DSN", "KUBECONFIG"} {
					if strings.Contains(name, bad) {
						t.Fatalf("worker env %q looks like a secret", name)
					}
				}
			}
		}
	}
	if !found {
		t.Fatal("expected SandboxTemplate in rendered chart")
	}
}
