package agenttools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPolicyRefusalPrefixCoversConfinementAndPublishChecks(t *testing.T) {
	tools, dir := localToolset(t, Options{CheckPublish: PublishContentError})
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"read_file", map[string]any{"path": "../x"}},
		{"read_file", map[string]any{"path": ".git/config"}},
		{"read_file", map[string]any{"path": "outside/x"}},
		{"write_file", map[string]any{"path": "go.mod", "content": "module changed.example\n"}},
		{"write_file", map[string]any{"path": "secret.go", "content": "var token = \"" + sampleToken() + "\"\n"}},
	} {
		if tc.name == "write_file" && tc.args["path"] == "go.mod" {
			callTool(t, tools, "write_file", map[string]any{"path": "go.mod", "content": "module example.com/original\n\ngo 1.24\n"}, false, "Wrote")
			tc.args = map[string]any{"path": "go.mod", "content": "module example.com/changed\n\ngo 1.24\n"}
		}
		out := callTool(t, tools, tc.name, tc.args, true, "Pantheon policy")
		if !strings.HasPrefix(out, PolicyRefusalPrefix) {
			t.Fatalf("%s refusal does not start with the shared prefix: %q", tc.name, out)
		}
	}
}

func TestPolicyRefusalPrefixCoversRunGuard(t *testing.T) {
	tools, _ := localToolset(t, Options{})
	out := callTool(t, tools, "run", map[string]any{"command": "kubectl delete namespace example"}, true, "hard-deny")
	if !strings.HasPrefix(out, PolicyRefusalPrefix) {
		t.Fatalf("run guard refusal does not start with the shared prefix: %q", out)
	}
}
