package runtime

import (
	"context"
	"encoding/json"
	"maps"
	"path"
	"path/filepath"
	"slices"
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
		add("go-vet", 120, "go", "vet", "./...")
		add("go-test", 120, "go", "test", "-json", "./...")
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
	return sensors
}

var probeContentFiles = map[string]bool{
	"package.json": true,
	"Makefile":     true,
	"mise.toml":    true,
}

// DetectWorkspaceAutoSensors probes a cloned sandbox directory when generated files do not include root manifests.
// In multi-repo Spaces, it also probes touched top-level subdirectories (<alias>/) so each modified repo gets
// scoped verification sensors (e.g. "<alias>:go-test", "<alias>:npm-build") rooted in /workspace/<alias>.
func DetectWorkspaceAutoSensors(ctx context.Context, rt WorkerRuntime, h SandboxHandle, files map[string]string) []brain.SensorSpec {
	merged := maps.Clone(files)
	if merged == nil {
		merged = make(map[string]string, 8)
	}
	probeDir := func(dir string, seed map[string]string) []brain.SensorSpec {
		local := maps.Clone(seed)
		if local == nil {
			local = make(map[string]string, 8)
		}
		if rt != nil {
			probeCmd := []string{"sh", "-c", `for f in go.mod package.json pyproject.toml Cargo.toml Chart.yaml mise.toml Makefile index.html; do if [ -f "$f" ]; then echo "FILE:$f"; fi; done`}
			if res, err := rt.Exec(ctx, h, probeCmd, ExecOpts{WorkDir: dir, Timeout: 10 * time.Second}); err == nil {
				for _, line := range strings.Split(res.Stdout, "\n") {
					name, ok := strings.CutPrefix(strings.TrimSpace(line), "FILE:")
					if !ok || name == "" {
						continue
					}
					if _, exists := local[name]; exists {
						continue
					}
					if probeContentFiles[name] {
						if contentRes, cerr := rt.Exec(ctx, h, []string{"head", "-c", "8192", name}, ExecOpts{WorkDir: dir, Timeout: 5 * time.Second}); cerr == nil {
							local[name] = contentRes.Stdout
							continue
						}
					}
					local[name] = "present"
				}
			}
		}
		return DetectAutoSensors(dir, local)
	}

	rootSensors := probeDir(h.WorkDir, merged)

	// Detect touched top-level subdirectories (multi-repo Spaces mount repos at /workspace/<alias>/).
	touchedSubs := make(map[string]map[string]string)
	for rawPath, body := range files {
		clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(rawPath, `\`, "/"), "./"))
		head, rest, ok := strings.Cut(clean, "/")
		if !ok || rest == "" || head == "" || head == "." || head == ".." || strings.HasPrefix(head, ".") {
			continue
		}
		if touchedSubs[head] == nil {
			touchedSubs[head] = make(map[string]string)
		}
		touchedSubs[head][rest] = body
	}
	if len(touchedSubs) == 0 || rt == nil {
		return rootSensors
	}
	subNames := make([]string, 0, len(touchedSubs))
	for name := range touchedSubs {
		subNames = append(subNames, name)
	}
	slices.Sort(subNames)

	for _, sub := range subNames {
		subDir := path.Join(defaultStr(h.WorkDir, "/workspace"), sub)
		// Only treat sub as an independent repo root if it has a root manifest file of its own.
		checkCmd := []string{"sh", "-c", `for f in go.mod package.json pyproject.toml Cargo.toml Chart.yaml mise.toml; do if [ -f "$f" ]; then echo "YES"; exit 0; fi; done`}
		res, err := rt.Exec(ctx, h, checkCmd, ExecOpts{WorkDir: subDir, Timeout: 5 * time.Second})
		if err != nil || !strings.Contains(res.Stdout, "YES") {
			continue
		}
		for _, s := range probeDir(subDir, touchedSubs[sub]) {
			s.Name = sub + ":" + s.Name
			rootSensors = append(rootSensors, s)
		}
	}
	return rootSensors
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

// Scoped Go sensors run on a 2 GiB sandbox. Two parallel compile and link
// jobs keep peak memory of a large module such as Pantheon under that limit.
const (
	scopedGoTimeout     = 300
	scopedGoParallelism = "2"
)

// goFmtScript fails when gofmt would reformat any of its file arguments.
const goFmtScript = `out=$(gofmt -l -- "$@") || exit 1
if [ -n "$out" ]; then
	printf 'gofmt would reformat:\n%s\n' "$out"
	exit 1
fi`

// ScopeGoSensors narrows the repository wide Go sensors of an existing checkout
// to the change. changed lists the paths that differ from the base commit,
// including deletions. workspace lists the current .go and go.mod paths.
// go-fmt checks the changed Go files, go-vet still covers ./... because
// importers of a changed package can break, and go-test runs only the packages
// of changed Go files. go-test falls back to ./... when go.mod or go.sum
// changed or when no package can be derived.
func ScopeGoSensors(sensors []brain.SensorSpec, changed, workspace []string) []brain.SensorSpec {
	vetAt := slices.IndexFunc(sensors, func(s brain.SensorSpec) bool { return s.Name == "go-vet" })
	if vetAt < 0 {
		return sensors
	}
	workDir := sensors[vetAt].Workdir
	present := make(map[string]bool, len(workspace))
	goDirs := make(map[string]bool)
	var moduleDirs []string
	for _, p := range workspace {
		present[p] = true
		switch dir := path.Dir(p); {
		case path.Base(p) == "go.mod" && dir != ".":
			moduleDirs = append(moduleDirs, dir)
		case strings.HasSuffix(p, ".go"):
			goDirs[dir] = true
		}
	}
	var fmtFiles []string
	pkgSet := make(map[string]bool)
	wholeModule := false
	for _, p := range changed {
		if p == "go.mod" || p == "go.sum" {
			wholeModule = true
			continue
		}
		if !strings.HasSuffix(p, ".go") {
			continue
		}
		if present[p] {
			fmtFiles = append(fmtFiles, p)
		}
		dir := path.Dir(p)
		if !buildablePackageDir(dir) || slices.ContainsFunc(moduleDirs, func(m string) bool { return dir == m || strings.HasPrefix(dir, m+"/") }) {
			wholeModule = true
			continue
		}
		// A package whose last Go file was deleted has nothing left to test.
		// go-vet on ./... still reports its broken importers.
		if goDirs[dir] {
			pkgSet[dir] = true
		}
	}
	pkgs := []string{"./..."}
	if !wholeModule && len(pkgSet) > 0 {
		pkgs = pkgs[:0]
		for dir := range pkgSet {
			if dir == "." {
				pkgs = append(pkgs, ".")
			} else {
				pkgs = append(pkgs, "./"+dir)
			}
		}
		slices.Sort(pkgs)
	}
	slices.Sort(fmtFiles)

	var goSensors []brain.SensorSpec
	if len(fmtFiles) > 0 {
		goSensors = append(goSensors, brain.SensorSpec{
			Name:    "go-fmt",
			Command: append([]string{"sh", "-c", goFmtScript, "go-fmt"}, fmtFiles...),
			Workdir: workDir,
			Timeout: 60,
		})
	}
	goSensors = append(goSensors,
		brain.SensorSpec{Name: "go-vet", Command: []string{"go", "vet", "-p", scopedGoParallelism, "./..."}, Workdir: workDir, Timeout: scopedGoTimeout},
		brain.SensorSpec{Name: "go-test", Command: append([]string{"go", "test", "-json", "-p", scopedGoParallelism}, pkgs...), Workdir: workDir, Timeout: scopedGoTimeout},
	)
	out := make([]brain.SensorSpec, 0, len(sensors)+1)
	for i, s := range sensors {
		switch {
		case i == vetAt:
			out = append(out, goSensors...)
		case s.Name == "go-test" || s.Name == "go-test-race":
		default:
			out = append(out, s)
		}
	}
	return out
}

// buildablePackageDir reports whether ./... matches a package in dir. The go
// command skips testdata and directories that start with a dot or underscore.
func buildablePackageDir(dir string) bool {
	if dir == "." {
		return true
	}
	for part := range strings.SplitSeq(dir, "/") {
		if part == "testdata" || strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") {
			return false
		}
	}
	return true
}
