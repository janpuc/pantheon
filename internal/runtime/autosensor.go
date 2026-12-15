package runtime

import (
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

// DetectAutoSensors inspects a generated file map (and optional sandbox workspace) to pick
// deterministic verification sensors when the caller did not pass explicit sensors.
func DetectAutoSensors(workDir string, files map[string]string) []brain.SensorSpec {
	workDir = defaultStr(workDir, "/workspace")
	has := func(name string) bool { _, ok := findFile(files, name); return ok }
	hasSuffix := func(ext string) bool {
		for k := range files {
			if strings.HasSuffix(strings.ToLower(k), ext) {
				return true
			}
		}
		return false
	}

	var sensors []brain.SensorSpec
	add := func(name string, timeout int, cmd ...string) {
		sensors = append(sensors, brain.SensorSpec{
			Name:    name,
			Command: cmd,
			Workdir: workDir,
			Timeout: timeout,
		})
	}

	if has("go.mod") || hasSuffix(".go") {
		add("go-test", 120, "go", "test", "-v", "./...")
	}
	if pkgRaw, ok := findFile(files, "package.json"); ok {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		_ = json.Unmarshal([]byte(pkgRaw), &pkg)
		if _, ok := pkg.Scripts["test"]; ok {
			add("npm-test", 120, "sh", "-c", "npm test --if-present")
		} else if _, ok := pkg.Scripts["build"]; ok {
			add("npm-build", 120, "sh", "-c", "npm run build")
		}
	}
	if has("pyproject.toml") || has("pytest.ini") || hasSuffix("_test.py") || hasSuffix("test_.py") || hasPrefixFile(files, "test_") {
		add("python-test", 120, "sh", "-c", "if command -v pytest >/dev/null 2>&1; then pytest -q; else python3 -m unittest discover -v; fi")
	}
	if has("Cargo.toml") {
		add("cargo-test", 180, "cargo", "test")
	}
	if has("Chart.yaml") {
		add("helm-lint", 60, "helm", "lint", ".")
	}
	if miseRaw, ok := findFile(files, "mise.toml"); ok && (strings.Contains(miseRaw, "[tasks.test]") || strings.Contains(miseRaw, "test =")) {
		add("mise-test", 120, "mise", "run", "test")
	}

	// Fallback sensors only when no language/framework sensor matched.
	if len(sensors) == 0 {
		if mk, ok := findFile(files, "Makefile"); ok && (strings.Contains(mk, "\ntest:") || strings.HasPrefix(mk, "test:")) {
			add("make-test", 120, "make", "test")
		}
	}
	if len(sensors) == 0 && has("index.html") {
		add("web-bundle-check", 30, "sh", "-c", "test -s index.html && grep -qi '<html\\|<!doctype' index.html")
	}
	if len(sensors) == 0 {
		add("go-test", 120, "go", "test", "-v", "./...")
	}
	return sensors
}

var probeContentFiles = map[string]bool{
	"package.json": true,
	"Makefile":     true,
	"mise.toml":    true,
}

// DetectWorkspaceAutoSensors probes a cloned sandbox directory when generated files do not include root manifests.
func DetectWorkspaceAutoSensors(ctx context.Context, rt WorkerRuntime, h SandboxHandle, files map[string]string) []brain.SensorSpec {
	merged := maps.Clone(files)
	if merged == nil {
		merged = make(map[string]string, 8)
	}
	if rt != nil {
		probeCmd := []string{"sh", "-c", `for f in go.mod package.json pyproject.toml Cargo.toml Chart.yaml mise.toml Makefile index.html; do if [ -f "$f" ]; then echo "FILE:$f"; fi; done`}
		if res, err := rt.Exec(ctx, h, probeCmd, ExecOpts{WorkDir: h.WorkDir, Timeout: 10 * time.Second}); err == nil {
			for _, line := range strings.Split(res.Stdout, "\n") {
				name, ok := strings.CutPrefix(strings.TrimSpace(line), "FILE:")
				if !ok || name == "" {
					continue
				}
				if _, exists := merged[name]; exists {
					continue
				}
				if probeContentFiles[name] {
					if contentRes, cerr := rt.Exec(ctx, h, []string{"head", "-c", "8192", name}, ExecOpts{WorkDir: h.WorkDir, Timeout: 5 * time.Second}); cerr == nil {
						merged[name] = contentRes.Stdout
						continue
					}
				}
				merged[name] = "present"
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
