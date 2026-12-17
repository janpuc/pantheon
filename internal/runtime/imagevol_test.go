package runtime

import (
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestParseImageVolumes(t *testing.T) {
	if got := ParseImageVolumes("   "); got != nil {
		t.Fatalf("expected nil for empty input, got %+v", got)
	}

	jsonIn := `[{"name":"Go_1.24","reference":"ghcr.io/janpuc/tc-go:1.24","pull_policy":"Always"},{"name":"node","reference":"ghcr.io/janpuc/tc-node:22"},{"name":"go-1-24","reference":"ghcr.io/janpuc/dup:latest"}]`
	gotJSON := ParseImageVolumes(jsonIn)
	if len(gotJSON) != 2 {
		t.Fatalf("expected 2 deduplicated toolchains, got %d: %+v", len(gotJSON), gotJSON)
	}
	if gotJSON[0].Name != "go-1-24" || gotJSON[0].Reference != "ghcr.io/janpuc/tc-go:1.24" || gotJSON[0].PullPolicy != "Always" {
		t.Fatalf("unexpected first JSON toolchain: %+v", gotJSON[0])
	}
	if gotJSON[1].Name != "node" || gotJSON[1].Reference != "ghcr.io/janpuc/tc-node:22" {
		t.Fatalf("unexpected second JSON toolchain: %+v", gotJSON[1])
	}

	csvIn := "go=ghcr.io/janpuc/tc-go:1.24, Python_3.12 = ghcr.io/janpuc/tc-py:3.12 , malformed-entry"
	gotCSV := ParseImageVolumes(csvIn)
	if len(gotCSV) != 2 {
		t.Fatalf("expected 2 CSV toolchains, got %d: %+v", len(gotCSV), gotCSV)
	}
	if gotCSV[0].Name != "go" || gotCSV[0].Reference != "ghcr.io/janpuc/tc-go:1.24" {
		t.Fatalf("unexpected first CSV toolchain: %+v", gotCSV[0])
	}
	if gotCSV[1].Name != "python-3-12" || gotCSV[1].Reference != "ghcr.io/janpuc/tc-py:3.12" {
		t.Fatalf("unexpected second CSV toolchain: %+v", gotCSV[1])
	}
}

func TestSelectToolchains(t *testing.T) {
	global := []ToolchainVolume{
		{Name: "go", Reference: "ghcr.io/janpuc/tc-go:1.24"},
		{Name: "node", Reference: "ghcr.io/janpuc/tc-node:22"},
		{Name: "rust", Reference: "ghcr.io/janpuc/tc-rust:1.85"},
	}

	// Empty requested returns all global toolchains.
	all := SelectToolchains(global, nil)
	if len(all) != 3 {
		t.Fatalf("expected all 3 global toolchains, got %+v", all)
	}

	// Filter global + direct name=ref entry.
	selected := SelectToolchains(global, []string{"rust", "zig=ghcr.io/janpuc/tc-zig:0.14", "unknown", "rust"})
	if len(selected) != 2 {
		t.Fatalf("expected 2 selected toolchains, got %+v", selected)
	}
	if selected[0].Name != "rust" || selected[0].Reference != "ghcr.io/janpuc/tc-rust:1.85" {
		t.Fatalf("unexpected selected[0]: %+v", selected[0])
	}
	if selected[1].Name != "zig" || selected[1].Reference != "ghcr.io/janpuc/tc-zig:0.14" {
		t.Fatalf("unexpected selected[1]: %+v", selected[1])
	}
}

func TestBuildImageVolumes(t *testing.T) {
	specs := []ToolchainVolume{
		{Name: "go", Reference: "ghcr.io/janpuc/tc-go:1.24"},
		{Name: "Node_22", Reference: "ghcr.io/janpuc/tc-node:22", PullPolicy: "Always"},
	}

	vols, mounts, pathPrefix := BuildImageVolumes(specs)
	if len(vols) != 2 || len(mounts) != 2 {
		t.Fatalf("expected 2 volumes and 2 mounts, got %d vols, %d mounts", len(vols), len(mounts))
	}

	// Verify exact JSON serialization of KEP-4639 corev1.VolumeSource.Image.
	raw, err := json.Marshal(vols[0])
	if err != nil {
		t.Fatalf("marshal volume: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal volume json: %v", err)
	}
	if decoded["name"] != "tc-go" {
		t.Fatalf("expected volume name tc-go, got %v", decoded["name"])
	}
	imgObj, ok := decoded["image"].(map[string]any)
	if !ok {
		t.Fatalf("expected image object in serialized volume JSON: %s", string(raw))
	}
	if imgObj["reference"] != "ghcr.io/janpuc/tc-go:1.24" {
		t.Fatalf("expected image.reference ghcr.io/janpuc/tc-go:1.24, got %v", imgObj["reference"])
	}
	if imgObj["pullPolicy"] != string(corev1.PullIfNotPresent) {
		t.Fatalf("expected default image.pullPolicy IfNotPresent, got %v", imgObj["pullPolicy"])
	}

	if vols[1].Name != "tc-node-22" || vols[1].Image == nil || vols[1].Image.PullPolicy != corev1.PullAlways {
		t.Fatalf("unexpected second volume: %+v", vols[1])
	}

	if mounts[0].Name != "tc-go" || mounts[0].MountPath != "/opt/tc/go" || !mounts[0].ReadOnly {
		t.Fatalf("unexpected first mount: %+v", mounts[0])
	}
	if mounts[1].Name != "tc-node-22" || mounts[1].MountPath != "/opt/tc/node-22" || !mounts[1].ReadOnly {
		t.Fatalf("unexpected second mount: %+v", mounts[1])
	}

	wantPath := "/opt/tc/go/bin:/opt/tc/node-22/bin"
	if pathPrefix != wantPath {
		t.Fatalf("expected PATH prefix %q, got %q", wantPath, pathPrefix)
	}
}

func TestK8sJobBuildWorkerJobImageVolumesAndBuildKit(t *testing.T) {
	rt := &K8sJobRuntime{
		Namespace:    "ai",
		DefaultImage: "ghcr.io/janpuc/pantheon-worker:latest",
		BuildKitHost: "tcp://buildkitd.ai.svc:1234",
		ImageVolumes: []ToolchainVolume{
			{Name: "go", Reference: "ghcr.io/janpuc/tc-go:1.24"},
		},
	}

	job := rt.buildWorkerJob("ai", "pantheon-w-imgtest", SandboxSpec{
		RunID:     "imgtest",
		ProjectID: "demo",
	})
	podSpec := job.Spec.Template.Spec
	container := podSpec.Containers[0]

	foundImgVol := false
	for _, v := range podSpec.Volumes {
		if v.Name == "tc-go" && v.Image != nil && v.Image.Reference == "ghcr.io/janpuc/tc-go:1.24" && v.Image.PullPolicy == corev1.PullIfNotPresent {
			foundImgVol = true
		}
	}
	if !foundImgVol {
		t.Fatalf("expected tc-go ImageVolume in job pod spec")
	}

	foundImgMount := false
	for _, m := range container.VolumeMounts {
		if m.Name == "tc-go" && m.MountPath == "/opt/tc/go" && m.ReadOnly {
			foundImgMount = true
		}
	}
	if !foundImgMount {
		t.Fatalf("expected read-only /opt/tc/go mount in worker container")
	}

	envMap := make(map[string]string, len(container.Env))
	for _, e := range container.Env {
		envMap[e.Name] = e.Value
	}
	if !strings.HasPrefix(envMap["PATH"], "/opt/tc/go/bin:") {
		t.Fatalf("expected PATH to start with /opt/tc/go/bin:, got %q", envMap["PATH"])
	}
	if envMap["BUILDKIT_HOST"] != "tcp://buildkitd.ai.svc:1234" {
		t.Fatalf("expected BUILDKIT_HOST=tcp://buildkitd.ai.svc:1234, got %q", envMap["BUILDKIT_HOST"])
	}
}

func TestPreparePodExecCommandLandlock(t *testing.T) {
	baseCmd := []string{"go", "test", "./..."}

	gotPlain := preparePodExecCommand(baseCmd, "", false)
	if len(gotPlain) != 3 || gotPlain[0] != "go" {
		t.Fatalf("expected unmodified command without landlock/workdir, got %v", gotPlain)
	}

	gotLL := preparePodExecCommand(baseCmd, "/workspace", true)
	if len(gotLL) != 7 || gotLL[0] != "sh" || gotLL[1] != "-c" || gotLL[3] != "--" || gotLL[4] != "go" {
		t.Fatalf("unexpected landlock-wrapped command: %v", gotLL)
	}
	if !strings.Contains(gotLL[2], "pantheon-landlock --strict --rw /workspace --rw /tmp --") {
		t.Fatalf("expected strict pantheon-landlock invocation in wrapper script, got %q", gotLL[2])
	}
	if strings.Contains(gotLL[2], `else exec "$@"`) {
		t.Fatalf("landlock wrapper must never fall back to unconfined exec: %q", gotLL[2])
	}

	gotLLDir := preparePodExecCommand(baseCmd, "/workspace/sub", true)
	if !strings.Contains(gotLLDir[2], `cd "/workspace/sub"`) || !strings.Contains(gotLLDir[2], "pantheon-landlock --strict") {
		t.Fatalf("expected cd + strict pantheon-landlock wrapper, got %q", gotLLDir[2])
	}
}

func TestPreparePodExecCommandRefusesWhenLandlockBinaryMissing(t *testing.T) {
	emptyPath := t.TempDir()
	wrapped := preparePodExecCommand([]string{"echo", "should-not-run"}, "/workspace", true)
	cmd := exec.Command("sh", wrapped[1:]...)
	cmd.Env = []string{"PATH=" + emptyPath}
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 126 {
		t.Fatalf("expected exit 126 when pantheon-landlock is missing, got err=%v output=%q", err, string(out))
	}
	if !strings.Contains(string(out), "pantheon-landlock: binary missing, refusing unconfined execution") {
		t.Fatalf("expected refusal message, got %q", string(out))
	}
	if strings.Contains(string(out), "should-not-run") {
		t.Fatalf("unconfined command executed despite missing landlock binary: %q", string(out))
	}
}
