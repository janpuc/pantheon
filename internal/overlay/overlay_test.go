// Package overlay guards the Go build overlay that drops the Bubble Tea
// background colour probe. The guard fails as soon as the pinned Bubble Tea
// version no longer matches build/overlay/bubbletea_tea_init.go, so a
// dependency bump can not silently drop the fix.
package overlay

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	bubbleTeaModule = "github.com/charmbracelet/bubbletea"
	probeCall       = "HasDarkBackground"
	probeFile       = "tea_init.go"
	stubPath        = "build/overlay/bubbletea_tea_init.go"
	scriptPath      = "scripts/go-overlay.sh"
)

// repoRoot returns the repository root that holds this test.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve the path of the test source file")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// bubbleTeaDir returns the directory of the pinned Bubble Tea module. The work
// argument is the Go workspace file to use, or off for the module cache.
func bubbleTeaDir(t *testing.T, root, work string) string {
	t.Helper()
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", bubbleTeaModule)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK="+work)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -m %s: %v", bubbleTeaModule, err)
	}
	return strings.TrimSpace(string(out))
}

// TestPinnedBubbleTeaStillHasTheProbe fails when the pinned Bubble Tea version
// drops or moves the probe file that the overlay replaces.
func TestPinnedBubbleTeaStillHasTheProbe(t *testing.T) {
	root := repoRoot(t)
	module := bubbleTeaDir(t, root, "off")
	if module == "" {
		t.Fatalf("the pinned %s module has no directory", bubbleTeaModule)
	}
	probe := filepath.Join(module, probeFile)
	source, err := os.ReadFile(probe)
	if err != nil {
		t.Fatalf("the pinned %s version has no %s file to overlay: %v", bubbleTeaModule, probeFile, err)
	}
	if !strings.Contains(string(source), probeCall) {
		t.Fatalf("%s no longer calls %s, the overlay has nothing to remove", probe, probeCall)
	}
	entries, err := os.ReadDir(module)
	if err != nil {
		t.Fatalf("read %s: %v", module, err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || entry.Name() == probeFile {
			continue
		}
		other, err := os.ReadFile(filepath.Join(module, entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		if strings.Contains(string(other), probeCall) {
			t.Fatalf("%s calls %s as well, the overlay would leave the probe in place", entry.Name(), probeCall)
		}
	}
}

// TestOverlayStubIsAnEmptyTeaPackage fails when the stand-in stops being an
// empty file in the tea package.
func TestOverlayStubIsAnEmptyTeaPackage(t *testing.T) {
	root := repoRoot(t)
	stub := filepath.Join(root, stubPath)
	file, err := parser.ParseFile(token.NewFileSet(), stub, nil, parser.PackageClauseOnly)
	if err != nil {
		t.Fatalf("parse %s: %v", stub, err)
	}
	if file.Name.Name != "tea" {
		t.Fatalf("%s declares package %s, the overlay needs package tea", stub, file.Name.Name)
	}
	full, err := parser.ParseFile(token.NewFileSet(), stub, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", stub, err)
	}
	if len(full.Decls) != 0 {
		t.Fatalf("%s declares %d declarations, the overlay needs an empty file", stub, len(full.Decls))
	}
}

// TestOverlayScriptTargetsThePinnedModule runs the overlay script and checks
// that the generated overlay replaces the probe file of the pinned module.
func TestOverlayScriptTargetsThePinnedModule(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	root := repoRoot(t)
	cmd := exec.Command(bash, filepath.Join(root, scriptPath))
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v", scriptPath, err)
	}
	overlayPath := strings.TrimSpace(string(out))
	if overlayPath == "" {
		t.Fatalf("%s printed no overlay path", scriptPath)
	}
	raw, err := os.ReadFile(overlayPath)
	if err != nil {
		t.Fatalf("read %s: %v", overlayPath, err)
	}
	var overlay struct {
		Replace map[string]string `json:"Replace"`
	}
	if err := json.Unmarshal(raw, &overlay); err != nil {
		t.Fatalf("parse %s: %v", overlayPath, err)
	}
	if len(overlay.Replace) != 1 {
		t.Fatalf("%s holds %d replacements, the overlay needs exactly one", overlayPath, len(overlay.Replace))
	}
	stub, err := filepath.Abs(filepath.Join(root, stubPath))
	if err != nil {
		t.Fatalf("resolve %s: %v", stubPath, err)
	}
	for target, replacement := range overlay.Replace {
		if replacement != stub {
			t.Fatalf("%s replaces %s with %s, the overlay needs %s", overlayPath, target, replacement, stub)
		}
		work := filepath.Join(filepath.Dir(overlayPath), "go.work")
		if _, err := os.Stat(work); err != nil {
			t.Fatalf("the overlay needs the workspace file %s: %v", work, err)
		}
		module := bubbleTeaDir(t, root, work)
		if want := filepath.Join(module, probeFile); target != want {
			t.Fatalf("%s replaces %s, the overlay needs %s", overlayPath, target, want)
		}
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("the overlay target %s is missing: %v", target, err)
		}
	}
}
