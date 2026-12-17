package sandboxsec

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	envLandlockHelper      = "GO_TEST_LANDLOCK_HELPER"
	envLandlockAllowedDir  = "GO_TEST_LANDLOCK_ALLOWED_DIR"
	envLandlockRODir       = "GO_TEST_LANDLOCK_RO_DIR"
	envLandlockDeniedDir   = "GO_TEST_LANDLOCK_DENIED_DIR"
	envLandlockAllowedFile = "GO_TEST_LANDLOCK_ALLOWED_FILE"
)

func TestDefaultWorkerPolicy(t *testing.T) {
	p := DefaultWorkerPolicy()
	wantRO := []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/etc", "/proc", "/dev", "/opt"}
	wantRW := []string{"/workspace", "/tmp", "/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom", "/dev/tty", "/dev/ptmx", "/dev/pts"}

	if len(p.ReadOnlyPaths) != len(wantRO) {
		t.Fatalf("ReadOnlyPaths len = %d, want %d (%v)", len(p.ReadOnlyPaths), len(wantRO), p.ReadOnlyPaths)
	}
	for i, want := range wantRO {
		if p.ReadOnlyPaths[i] != want {
			t.Errorf("ReadOnlyPaths[%d] = %q, want %q", i, p.ReadOnlyPaths[i], want)
		}
	}
	if len(p.ReadWritePaths) != len(wantRW) {
		t.Fatalf("ReadWritePaths len = %d, want %d (%v)", len(p.ReadWritePaths), len(wantRW), p.ReadWritePaths)
	}
	for i, want := range wantRW {
		if p.ReadWritePaths[i] != want {
			t.Errorf("ReadWritePaths[%d] = %q, want %q", i, p.ReadWritePaths[i], want)
		}
	}
	if p.Strict {
		t.Errorf("DefaultWorkerPolicy().Strict = true, want false")
	}
}

func TestLandlockConfinementSubprocess(t *testing.T) {
	if os.Getenv(envLandlockHelper) == "1" {
		runLandlockHelper(t)
		return
	}

	if runtime.GOOS != "linux" {
		abi, applied, err := ApplyLandlock(DefaultWorkerPolicy())
		if abi != 0 || applied || err != nil {
			t.Fatalf("non-linux ApplyLandlock = (%d, %v, %v), want (0, false, nil)", abi, applied, err)
		}
		_, _, err = ApplyLandlock(LandlockPolicy{Strict: true})
		if !errors.Is(err, ErrLandlockUnsupported) {
			t.Fatalf("non-linux strict ApplyLandlock err = %v, want ErrLandlockUnsupported", err)
		}
		return
	}

	abi, err := LandlockABIVersion()
	if err != nil || abi <= 0 {
		t.Skipf("kernel lacks Landlock LSM support (abi=%d, err=%v)", abi, err)
	}
	t.Logf("detected Linux Landlock ABI v%d", abi)

	allowedDir := t.TempDir()
	roDir := t.TempDir()
	deniedDir := t.TempDir()
	fileHostDir := t.TempDir()
	allowedFile := filepath.Join(fileHostDir, "single.txt")

	if err := os.WriteFile(filepath.Join(roDir, "readonly.txt"), []byte("read-only-ok"), 0o600); err != nil {
		t.Fatalf("seed ro file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(deniedDir, "secret.txt"), []byte("top-secret"), 0o600); err != nil {
		t.Fatalf("seed denied file: %v", err)
	}
	if err := os.WriteFile(allowedFile, []byte("initial"), 0o600); err != nil {
		t.Fatalf("seed single file: %v", err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	cmd := exec.Command(exe, "-test.run=^TestLandlockConfinementSubprocess$", "-test.v")
	cmd.Env = append(os.Environ(),
		envLandlockHelper+"=1",
		envLandlockAllowedDir+"="+allowedDir,
		envLandlockRODir+"="+roDir,
		envLandlockDeniedDir+"="+deniedDir,
		envLandlockAllowedFile+"="+allowedFile,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("landlock helper subprocess failed: %v\noutput:\n%s", err, string(out))
	}
}

func runLandlockHelper(t *testing.T) {
	t.Helper()

	allowedDir := os.Getenv(envLandlockAllowedDir)
	roDir := os.Getenv(envLandlockRODir)
	deniedDir := os.Getenv(envLandlockDeniedDir)
	allowedFile := os.Getenv(envLandlockAllowedFile)

	abi, applied, err := ApplyLandlock(LandlockPolicy{
		ReadOnlyPaths: []string{
			"/usr",
			"/bin",
			"/lib",
			"/lib64",
			"/etc",
			"/proc",
			"/dev",
			roDir,
			"/nonexistent-landlock-test-path",
		},
		ReadWritePaths: []string{
			allowedDir,
			allowedFile,
		},
		Strict: true,
	})
	if err != nil {
		t.Fatalf("ApplyLandlock failed: %v", err)
	}
	if abi <= 0 || !applied {
		t.Fatalf("ApplyLandlock returned abi=%d applied=%v, want abi>0 applied=true", abi, applied)
	}

	// 1. Reading and writing inside allowedDir must succeed.
	testFile := filepath.Join(allowedDir, "work.txt")
	if err := os.WriteFile(testFile, []byte("sandbox-ok"), 0o600); err != nil {
		t.Fatalf("write inside allowedDir failed: %v", err)
	}
	got, err := os.ReadFile(testFile)
	if err != nil {
		t.Fatalf("read inside allowedDir failed: %v", err)
	}
	if string(got) != "sandbox-ok" {
		t.Fatalf("allowedDir content = %q, want %q", string(got), "sandbox-ok")
	}

	// 2. Reading inside roDir must succeed, writing inside roDir must fail with EACCES.
	roGot, err := os.ReadFile(filepath.Join(roDir, "readonly.txt"))
	if err != nil {
		t.Fatalf("read inside roDir failed: %v", err)
	}
	if string(roGot) != "read-only-ok" {
		t.Fatalf("roDir content = %q, want %q", string(roGot), "read-only-ok")
	}
	if err := os.WriteFile(filepath.Join(roDir, "blocked.txt"), []byte("nope"), 0o600); !os.IsPermission(err) {
		t.Fatalf("write inside roDir err = %v, want permission error (EACCES)", err)
	}

	// 3. Reading and writing a single file-only RW rule must succeed.
	if err := os.WriteFile(allowedFile, []byte("updated"), 0o600); err != nil {
		t.Fatalf("write allowedFile failed: %v", err)
	}
	fileGot, err := os.ReadFile(allowedFile)
	if err != nil {
		t.Fatalf("read allowedFile failed: %v", err)
	}
	if string(fileGot) != "updated" {
		t.Fatalf("allowedFile content = %q, want %q", string(fileGot), "updated")
	}

	// 4. Reading deniedDir/secret.txt must fail with EACCES.
	_, err = os.ReadFile(filepath.Join(deniedDir, "secret.txt"))
	if err == nil {
		t.Fatalf("read deniedDir/secret.txt unexpectedly succeeded")
	}
	if !os.IsPermission(err) {
		t.Fatalf("read deniedDir/secret.txt err = %v, want permission error (EACCES)", err)
	}
}

func TestPantheonLandlockBinaryEndToEnd(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux-only end-to-end Landlock binary test")
	}
	abi, err := LandlockABIVersion()
	if err != nil || abi <= 0 {
		t.Skipf("kernel lacks Landlock LSM support (abi=%d, err=%v)", abi, err)
	}

	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "pantheon-landlock")

	buildCmd := exec.Command("go", "build", "-o", binPath, "../../cmd/pantheon-landlock")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build pantheon-landlock: %v\n%s", err, string(out))
	}

	allowedDir := t.TempDir()
	deniedDir := t.TempDir()
	secretPath := filepath.Join(deniedDir, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("classified"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	baseFlags := []string{
		"--no-defaults",
		"--ro", "/usr",
		"--ro", "/bin",
		"--ro", "/lib",
		"--ro", "/lib64",
		"--ro", "/etc",
		"--ro", "/proc",
		"--ro", "/dev",
		"--rw", allowedDir,
		"--strict",
		"--",
	}

	// Allowed read + write inside allowedDir succeeds.
	okFile := filepath.Join(allowedDir, "ok.txt")
	okArgs := append(append([]string{}, baseFlags...), "/bin/sh", "-c", fmt.Sprintf("printf 'hello-landlock' > %q && cat %q", okFile, okFile))
	okCmd := exec.Command(binPath, okArgs...)
	var okOut, okErr bytes.Buffer
	okCmd.Stdout = &okOut
	okCmd.Stderr = &okErr
	if err := okCmd.Run(); err != nil {
		t.Fatalf("allowed command failed: %v\nstdout: %s\nstderr: %s", err, okOut.String(), okErr.String())
	}
	if okOut.String() != "hello-landlock" {
		t.Fatalf("allowed stdout = %q, want %q", okOut.String(), "hello-landlock")
	}

	// Denied read outside allowedDir fails with permission denied.
	denyArgs := append(append([]string{}, baseFlags...), "/bin/cat", secretPath)
	denyCmd := exec.Command(binPath, denyArgs...)
	out, err := denyCmd.CombinedOutput()
	if err == nil {
		t.Fatalf("reading denied secret unexpectedly succeeded; output: %s", string(out))
	}
	if !strings.Contains(strings.ToLower(string(out)), "permission denied") {
		t.Fatalf("denied output = %q, want permission denied", string(out))
	}

	// Exit code from wrapped command is preserved via syscall.Exec.
	exitArgs := append(append([]string{}, baseFlags...), "/bin/sh", "-c", "exit 42")
	exitCmd := exec.Command(binPath, exitArgs...)
	err = exitCmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
		t.Fatalf("exit code test err = %v, want exit code 42", err)
	}
}
