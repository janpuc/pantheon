package sshserver

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	charmssh "github.com/charmbracelet/ssh"
	"golang.org/x/crypto/ssh"
)

const testReadyBanner = "PANTHEON_SSH_TUI_READY"

type testModel struct {
	user     string
	renderer *lipgloss.Renderer
}

func (m testModel) Init() tea.Cmd { return nil }

func (m testModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyMsg); ok {
		switch km.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m testModel) View() string {
	style := m.renderer.NewStyle().Bold(true)
	return style.Render(testReadyBanner+" user="+m.user) + "\n"
}

func testModelFactory(sess charmssh.Session, renderer *lipgloss.Renderer) tea.Model {
	return testModel{user: sess.User(), renderer: renderer}
}

func generateTestEd25519Key(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("new public key: %v", err)
	}
	return signer, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestParseAuthorizedKeys(t *testing.T) {
	_, key1 := generateTestEd25519Key(t)
	_, key2 := generateTestEd25519Key(t)

	raw := "\n# inline comment\n" + key1 + " alice@laptop\n\n"
	keyFile := filepath.Join(t.TempDir(), "authorized_keys")
	fileContent := "# file comment\n\n" + key2 + " bob@desktop\n"
	if err := os.WriteFile(keyFile, []byte(fileContent), 0o600); err != nil {
		t.Fatalf("write authorized_keys: %v", err)
	}

	keys, err := ParseAuthorizedKeys(raw, keyFile)
	if err != nil {
		t.Fatalf("ParseAuthorizedKeys failed: %v", err)
	}
	if len(keys) != 2 {
		t.Fatalf("expected 2 keys, got %d", len(keys))
	}

	emptyKeys, err := ParseAuthorizedKeys("  \n# only comments\n", "")
	if err != nil {
		t.Fatalf("ParseAuthorizedKeys empty failed: %v", err)
	}
	if len(emptyKeys) != 0 {
		t.Fatalf("expected 0 keys, got %d", len(emptyKeys))
	}

	if _, err := ParseAuthorizedKeys("not-a-valid-ssh-key", ""); err == nil {
		t.Fatalf("expected error for malformed authorized key")
	}
}

func TestServerFailClosedZeroKeys(t *testing.T) {
	clientSigner, _ := generateTestEd25519Key(t)
	hostKeyPath := filepath.Join(t.TempDir(), "nested", "ssh_host_ed25519_key")

	srv, err := New(Config{
		Addr:         "127.0.0.1:0",
		HostKeyPath:  hostKeyPath,
		Logger:       discardLogger(),
		ModelFactory: testModelFactory,
	})
	if err != nil {
		t.Fatalf("New server: %v", err)
	}

	// Verify auto-generated host key has strict 0600 permissions and parent dir 0700.
	info, err := os.Stat(hostKeyPath)
	if err != nil {
		t.Fatalf("stat generated host key: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected host key mode 0600, got %04o", perm)
	}
	dirInfo, err := os.Stat(filepath.Dir(hostKeyPath))
	if err != nil {
		t.Fatalf("stat host key dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("expected host key parent dir mode 0700, got %04o", perm)
	}

	if err := srv.Start(); err != nil {
		t.Fatalf("Start server: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	}()

	// Public key handshake must fail closed when zero authorized keys are configured.
	clientCfg := &ssh.ClientConfig{
		User:            "pantheon",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(clientSigner)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         3 * time.Second,
	}
	if conn, err := ssh.Dial("tcp", srv.Addr(), clientCfg); err == nil {
		_ = conn.Close()
		t.Fatalf("expected fail-closed rejection when zero authorized keys configured")
	}

	// Password auth must never be accepted.
	pwCfg := &ssh.ClientConfig{
		User:            "pantheon",
		Auth:            []ssh.AuthMethod{ssh.Password("anything")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         3 * time.Second,
	}
	if conn, err := ssh.Dial("tcp", srv.Addr(), pwCfg); err == nil {
		_ = conn.Close()
		t.Fatalf("expected password auth rejection")
	}
}

func TestServerRejectsUnauthorizedKey(t *testing.T) {
	_, authorizedPub := generateTestEd25519Key(t)
	unauthorizedSigner, _ := generateTestEd25519Key(t)
	hostKeyPath := filepath.Join(t.TempDir(), "ssh_host_ed25519_key")

	srv, err := New(Config{
		Addr:           "127.0.0.1:0",
		HostKeyPath:    hostKeyPath,
		AuthorizedKeys: authorizedPub + " allowed@pantheon\n",
		Logger:         discardLogger(),
		ModelFactory:   testModelFactory,
	})
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("Start server: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	}()

	clientCfg := &ssh.ClientConfig{
		User:            "intruder",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(unauthorizedSigner)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         3 * time.Second,
	}
	if conn, err := ssh.Dial("tcp", srv.Addr(), clientCfg); err == nil {
		_ = conn.Close()
		t.Fatalf("expected unauthorized Ed25519 key to be rejected")
	}
}

func TestServerAuthorizedKeyPTYAndGracefulShutdown(t *testing.T) {
	authorizedSigner, authorizedPub := generateTestEd25519Key(t)
	hostKeyPath := filepath.Join(t.TempDir(), "ssh_host_ed25519_key")

	srv, err := New(Config{
		Addr:           "127.0.0.1:0",
		HostKeyPath:    hostKeyPath,
		AuthorizedKeys: "# authorized operators\n" + authorizedPub + " operator@pantheon\n",
		Logger:         discardLogger(),
		ModelFactory:   testModelFactory,
	})
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("Start server: %v", err)
	}

	clientCfg := &ssh.ClientConfig{
		User:            "operator",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(authorizedSigner)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	}
	client, err := ssh.Dial("tcp", srv.Addr(), clientCfg)
	if err != nil {
		t.Fatalf("authorized ssh.Dial failed: %v", err)
	}

	session, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		t.Fatalf("NewSession failed: %v", err)
	}

	stdout, err := session.StdoutPipe()
	if err != nil {
		_ = session.Close()
		_ = client.Close()
		t.Fatalf("StdoutPipe failed: %v", err)
	}

	modes := ssh.TerminalModes{
		ssh.ECHO:          0,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := session.RequestPty("xterm-256color", 24, 80, modes); err != nil {
		_ = session.Close()
		_ = client.Close()
		t.Fatalf("RequestPty failed: %v", err)
	}
	if err := session.Shell(); err != nil {
		_ = session.Close()
		_ = client.Close()
		t.Fatalf("Shell failed: %v", err)
	}

	foundCh := make(chan string, 1)
	readErrCh := make(chan error, 1)
	go func() {
		var buf bytes.Buffer
		tmp := make([]byte, 4096)
		for {
			n, rerr := stdout.Read(tmp)
			if n > 0 {
				buf.Write(tmp[:n])
				if strings.Contains(buf.String(), testReadyBanner) {
					foundCh <- buf.String()
					return
				}
			}
			if rerr != nil {
				readErrCh <- rerr
				return
			}
		}
	}()

	select {
	case out := <-foundCh:
		if !strings.Contains(out, "user=operator") {
			t.Fatalf("expected rendered output to contain user=operator, got %q", out)
		}
	case rerr := <-readErrCh:
		t.Fatalf("stdout closed before rendered output arrived: %v", rerr)
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Bubble Tea output over SSH PTY")
	}

	// Trigger graceful server shutdown while the SSH session is live and verify
	// the session exits cleanly and Shutdown completes without error.
	waitDone := make(chan error, 1)
	go func() {
		werr := session.Wait()
		_ = session.Close()
		_ = client.Close()
		waitDone <- werr
	}()

	shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shCtx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}

	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("SSH client session did not close after server Shutdown")
	}
}

func TestServerGitExecNonPTY(t *testing.T) {
	authorizedSigner, authorizedPub := generateTestEd25519Key(t)
	hostKeyPath := filepath.Join(t.TempDir(), "ssh_host_ed25519_key")

	var mu sync.Mutex
	var gotService, gotRepo string
	var tuiCalled bool

	srv, err := New(Config{
		Addr:           "127.0.0.1:0",
		HostKeyPath:    hostKeyPath,
		AuthorizedKeys: authorizedPub + " dev@pantheon\n",
		Logger:         discardLogger(),
		ModelFactory: func(sess charmssh.Session, renderer *lipgloss.Renderer) tea.Model {
			mu.Lock()
			tuiCalled = true
			mu.Unlock()
			return testModelFactory(sess, renderer)
		},
		GitHandler: func(sess charmssh.Session, service, repoPath string) error {
			mu.Lock()
			gotService = service
			gotRepo = repoPath
			mu.Unlock()
			_, err := io.WriteString(sess, "GIT_EXEC_OK "+service+" "+repoPath+"\n")
			return err
		},
	})
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("Start server: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	}()

	clientCfg := &ssh.ClientConfig{
		User:            "dev",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(authorizedSigner)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	}
	client, err := ssh.Dial("tcp", srv.Addr(), clientCfg)
	if err != nil {
		t.Fatalf("authorized ssh.Dial failed: %v", err)
	}
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer session.Close()

	// Execute non-PTY git-upload-pack command without requesting a PTY.
	out, err := session.CombinedOutput("git-upload-pack '/demo.git'")
	if err != nil {
		t.Fatalf("git-upload-pack exec failed: %v (output=%q)", err, string(out))
	}

	mu.Lock()
	svc, repo, tui := gotService, gotRepo, tuiCalled
	mu.Unlock()

	if svc != "git-upload-pack" {
		t.Fatalf("expected service git-upload-pack, got %q", svc)
	}
	if repo != "/demo.git" {
		t.Fatalf("expected repoPath /demo.git, got %q", repo)
	}
	if tui {
		t.Fatalf("expected Bubble Tea ModelFactory not to be invoked for git exec")
	}
	if !strings.Contains(string(out), "GIT_EXEC_OK git-upload-pack /demo.git") {
		t.Fatalf("unexpected git exec output: %q", string(out))
	}
}

func TestServerGitExecDisabledReturnsError(t *testing.T) {
	authorizedSigner, authorizedPub := generateTestEd25519Key(t)
	hostKeyPath := filepath.Join(t.TempDir(), "ssh_host_ed25519_key")

	srv, err := New(Config{
		Addr:           "127.0.0.1:0",
		HostKeyPath:    hostKeyPath,
		AuthorizedKeys: authorizedPub + " dev@pantheon\n",
		Logger:         discardLogger(),
		ModelFactory:   testModelFactory,
	})
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("Start server: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	}()

	clientCfg := &ssh.ClientConfig{
		User:            "dev",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(authorizedSigner)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	}
	client, err := ssh.Dial("tcp", srv.Addr(), clientCfg)
	if err != nil {
		t.Fatalf("authorized ssh.Dial failed: %v", err)
	}
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer session.Close()

	out, err := session.CombinedOutput("git-receive-pack '/demo.git'")
	if err == nil {
		t.Fatalf("expected non-zero exit when GitHandler is nil, got output %q", string(out))
	}
	if !strings.Contains(string(out), "not enabled") {
		t.Fatalf("expected clean stderr message, got %q", string(out))
	}
}
