package runtime

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

// DetectAutoSensors inspects a generated file map (and optional sandbox workspace) to pick
// deterministic verification sensors when the caller did not pass explicit sensors.
func DetectAutoSensors(workDir string, files map[string]string) []brain.SensorSpec {
	if workDir == "" {
		workDir = "/workspace"
	}
	has := func(name string) bool {
		for k := range files {
			clean := filepath.Clean(strings.TrimPrefix(k, "/"))
			if clean == name {
				return true
			}
		}
		return false
	}
	hasSuffix := func(ext string) bool {
		for k := range files {
			if strings.HasSuffix(strings.ToLower(k), ext) {
				return true
			}
		}
		return false
	}

	var sensors []brain.SensorSpec

	// 1. Go project
	if has("go.mod") || hasSuffix(".go") {
		sensors = append(sensors, brain.SensorSpec{
			Name:    "go-test",
			Command: []string{"go", "test", "-v", "./..."},
			Workdir: workDir,
			Timeout: 120,
		})
	}

	// 2. Node / TypeScript project
	if pkgRaw, ok := findFile(files, "package.json"); ok {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		_ = json.Unmarshal([]byte(pkgRaw), &pkg)
		if _, ok := pkg.Scripts["test"]; ok {
			sensors = append(sensors, brain.SensorSpec{
				Name:    "npm-test",
				Command: []string{"sh", "-c", "npm test --if-present"},
				Workdir: workDir,
				Timeout: 120,
			})
		} else if _, ok := pkg.Scripts["build"]; ok {
			sensors = append(sensors, brain.SensorSpec{
				Name:    "npm-build",
				Command: []string{"sh", "-c", "npm run build"},
				Workdir: workDir,
				Timeout: 120,
			})
		}
	}

	// 3. Python project
	if has("pyproject.toml") || has("pytest.ini") || hasSuffix("_test.py") || hasSuffix("test_.py") || hasPrefixFile(files, "test_") {
		sensors = append(sensors, brain.SensorSpec{
			Name:    "python-test",
			Command: []string{"sh", "-c", "if command -v pytest >/dev/null 2>&1; then pytest -q; else python3 -m unittest discover -v; fi"},
			Workdir: workDir,
			Timeout: 120,
		})
	}

	// 4. Rust project
	if has("Cargo.toml") {
		sensors = append(sensors, brain.SensorSpec{
			Name:    "cargo-test",
			Command: []string{"cargo", "test"},
			Workdir: workDir,
			Timeout: 180,
		})
	}

	// 4b. Helm chart
	if has("Chart.yaml") {
		sensors = append(sensors, brain.SensorSpec{
			Name:    "helm-lint",
			Command: []string{"helm", "lint", "."},
			Workdir: workDir,
			Timeout: 60,
		})
	}

	// 4c. mise.toml declarative tasks (if test task declared)
	if miseRaw, ok := findFile(files, "mise.toml"); ok && (strings.Contains(miseRaw, "[tasks.test]") || strings.Contains(miseRaw, "test =")) {
		sensors = append(sensors, brain.SensorSpec{
			Name:    "mise-test",
			Command: []string{"mise", "run", "test"},
			Workdir: workDir,
			Timeout: 120,
		})
	}

	// 5. Makefile with test target (only if no language sensor matched yet)
	if len(sensors) == 0 {
		if mk, ok := findFile(files, "Makefile"); ok && strings.Contains(mk, "\ntest:") || strings.HasPrefix(mk, "test:") {
			sensors = append(sensors, brain.SensorSpec{
				Name:    "make-test",
				Command: []string{"make", "test"},
				Workdir: workDir,
				Timeout: 120,
			})
		}
	}

	// 6. Static web bundle check (index.html without build tool)
	if len(sensors) == 0 && has("index.html") {
		sensors = append(sensors, brain.SensorSpec{
			Name:    "web-bundle-check",
			Command: []string{"sh", "-c", "test -s index.html && grep -qi '<html\\|<!doctype' index.html"},
			Workdir: workDir,
			Timeout: 30,
		})
	}

	// Default fallback for Go-first sandboxes
	if len(sensors) == 0 {
		sensors = []brain.SensorSpec{
			{Name: "go-test", Command: []string{"go", "test", "-v", "./..."}, Workdir: workDir, Timeout: 120},
		}
	}
	return sensors
}

// DetectWorkspaceAutoSensors probes a cloned sandbox directory when generated files do not include root manifests.
func DetectWorkspaceAutoSensors(ctx context.Context, rt WorkerRuntime, h SandboxHandle, files map[string]string) []brain.SensorSpec {
	merged := make(map[string]string, len(files)+8)
	for k, v := range files {
		merged[k] = v
	}
	if rt != nil {
		probeCmd := []string{"sh", "-c", `for f in go.mod package.json pyproject.toml Cargo.toml Chart.yaml mise.toml Makefile index.html; do if [ -f "$f" ]; then echo "FILE:$f"; fi; done`}
		if res, err := rt.Exec(ctx, h, probeCmd, ExecOpts{WorkDir: h.WorkDir, Timeout: 10 * time.Second}); err == nil {
			for _, line := range strings.Split(res.Stdout, "\n") {
				if name, ok := strings.CutPrefix(strings.TrimSpace(line), "FILE:"); ok && name != "" {
					if _, exists := merged[name]; !exists {
						if name == "package.json" || name == "Makefile" || name == "mise.toml" {
							if contentRes, cerr := rt.Exec(ctx, h, []string{"head", "-c", "8192", name}, ExecOpts{WorkDir: h.WorkDir, Timeout: 5 * time.Second}); cerr == nil {
								merged[name] = contentRes.Stdout
								continue
							}
						}
						merged[name] = "present"
					}
				}
			}
		}
	}
	return DetectAutoSensors(h.WorkDir, merged)
}

func findFile(files map[string]string, target string) (string, bool) {
	for k, v := range files {
		if filepath.Clean(strings.TrimPrefix(k, "/")) == target {
			return v, true
		}
	}
	return "", false
}

func hasPrefixFile(files map[string]string, prefix string) bool {
	for k := range files {
		base := filepath.Base(k)
		if strings.HasPrefix(base, prefix) && strings.HasSuffix(base, ".py") {
			return true
		}
	}
	return false
}
