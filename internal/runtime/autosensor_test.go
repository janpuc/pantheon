package runtime

import "testing"

func TestDetectAutoSensors(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string
		wantName string
	}{
		{
			name:     "go",
			files:    map[string]string{"go.mod": "module demo\n", "main.go": "package main\n"},
			wantName: "go-test",
		},
		{
			name:     "node-test",
			files:    map[string]string{"package.json": `{"scripts":{"test":"vitest run"}}`},
			wantName: "npm-test",
		},
		{
			name:     "node-build",
			files:    map[string]string{"package.json": `{"scripts":{"build":"vite build"}}`},
			wantName: "npm-build",
		},
		{
			name:     "python",
			files:    map[string]string{"pyproject.toml": "[project]\nname='demo'\n", "test_app.py": "def test_ok(): pass\n"},
			wantName: "python-test",
		},
		{
			name:     "rust",
			files:    map[string]string{"Cargo.toml": "[package]\nname='demo'\n"},
			wantName: "cargo-test",
		},
		{
			name:     "makefile",
			files:    map[string]string{"Makefile": "test:\n\techo ok\n"},
			wantName: "make-test",
		},
		{
			name:     "static-web",
			files:    map[string]string{"index.html": "<!doctype html><html><body>Hi</body></html>"},
			wantName: "web-bundle-check",
		},
		{
			name:     "helm-chart",
			files:    map[string]string{"Chart.yaml": "apiVersion: v2\nname: demo\n"},
			wantName: "helm-lint",
		},
		{
			name:     "mise-tasks",
			files:    map[string]string{"mise.toml": "[tasks.test]\nrun = 'echo ok'\n"},
			wantName: "mise-test",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sensors := DetectAutoSensors("/workspace", tc.files)
			if len(sensors) == 0 {
				t.Fatalf("expected at least 1 sensor")
			}
			if sensors[0].Name != tc.wantName {
				t.Fatalf("got sensor %q, want %q", sensors[0].Name, tc.wantName)
			}
		})
	}
}
