// Package sshserver embeds a fail-closed Charm Wish SSH server that serves
// Pantheon's interactive Bubble Tea TUI directly over SSH with zero client install.
package sshserver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/ssh"
	"github.com/charmbracelet/wish"
	"github.com/charmbracelet/wish/activeterm"
	wishbubbletea "github.com/charmbracelet/wish/bubbletea"
	"github.com/charmbracelet/wish/logging"
)

const (
	// DefaultAddr is the default listen address for the embedded SSH server.
	DefaultAddr = ":2222"
	// DefaultHostKeyPath is the default Ed25519 host key location.
	DefaultHostKeyPath = "/data/ssh_host_ed25519_key"
)

// Config configures the embedded Wish SSH server.
type Config struct {
	Addr               string
	HostKeyPath        string // default /data/ssh_host_ed25519_key (auto-generated 0600 if absent)
	AuthorizedKeys     string // newline-separated OpenSSH public keys
	AuthorizedKeysFile string // optional path to authorized_keys file
	Logger             *slog.Logger
	ModelFactory       func(sess ssh.Session, renderer *lipgloss.Renderer) tea.Model
	GitHandler         func(sess ssh.Session, service, repoPath string) error
}

// ParseAuthorizedKeys parses OpenSSH public keys from both inline raw content
// (skipping blank lines and # comments) and an optional authorized_keys file.
func ParseAuthorizedKeys(raw, filePath string) ([]ssh.PublicKey, error) {
	var keys []ssh.PublicKey

	if strings.TrimSpace(raw) != "" {
		parsed, err := parseAuthorizedKeyLines(raw, "inline")
		if err != nil {
			return nil, err
		}
		keys = append(keys, parsed...)
	}

	if path := strings.TrimSpace(filePath); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read authorized keys file %q: %w", path, err)
		}
		parsed, err := parseAuthorizedKeyLines(string(data), path)
		if err != nil {
			return nil, err
		}
		keys = append(keys, parsed...)
	}

	return keys, nil
}

func parseAuthorizedKeyLines(content, source string) ([]ssh.PublicKey, error) {
	var keys []ssh.PublicKey
	scanner := bufio.NewScanner(strings.NewReader(content))
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return nil, fmt.Errorf("parse authorized key (%s:%d): %w", source, lineNum, err)
		}
		keys = append(keys, pub)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan authorized keys (%s): %w", source, err)
	}
	return keys, nil
}

// Server wraps a Wish SSH server with deterministic bind/start/shutdown lifecycle.
type Server struct {
	srv        *ssh.Server
	addr       string
	hostKey    string
	logger     *slog.Logger
	baseCtx    context.Context
	baseCancel context.CancelFunc

	mu        sync.Mutex
	ln        net.Listener
	started   bool
	serveDone chan struct{}
}

// New initializes a fail-closed Wish SSH server.
// Password authentication is never enabled; when zero authorized keys are
// configured, all connections are rejected and a startup warning is logged.
func New(cfg Config) (*Server, error) {
	if cfg.ModelFactory == nil && cfg.GitHandler == nil {
		return nil, errors.New("sshserver: ModelFactory is required")
	}

	addr := strings.TrimSpace(cfg.Addr)
	if addr == "" {
		addr = DefaultAddr
	}
	hostKeyPath := strings.TrimSpace(cfg.HostKeyPath)
	if hostKeyPath == "" {
		hostKeyPath = DefaultHostKeyPath
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	authorizedKeys, err := ParseAuthorizedKeys(cfg.AuthorizedKeys, cfg.AuthorizedKeysFile)
	if err != nil {
		return nil, err
	}
	if len(authorizedKeys) == 0 {
		logger.Warn("ssh server configured with zero authorized keys; rejecting all SSH connections (fail-closed)", "addr", addr)
	} else {
		logger.Info("ssh server loaded authorized keys", "count", len(authorizedKeys), "addr", addr)
	}

	if err := ensureHostKeyDir(hostKeyPath); err != nil {
		return nil, err
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	handler := func(sess ssh.Session) (tea.Model, []tea.ProgramOption) {
		if cfg.ModelFactory == nil {
			return nil, nil
		}
		renderer := wishbubbletea.MakeRenderer(sess)
		model := cfg.ModelFactory(sess, renderer)
		if model == nil {
			return nil, nil
		}
		return model, []tea.ProgramOption{
			tea.WithAltScreen(),
			tea.WithMouseAllMotion(),
			tea.WithContext(baseCtx),
		}
	}

	srv, err := wish.NewServer(
		wish.WithAddress(addr),
		wish.WithHostKeyPath(hostKeyPath),
		wish.WithPublicKeyAuth(func(_ ssh.Context, key ssh.PublicKey) bool {
			if key == nil || len(authorizedKeys) == 0 {
				return false
			}
			for _, allowed := range authorizedKeys {
				if ssh.KeysEqual(key, allowed) {
					return true
				}
			}
			return false
		}),
		// Wish composes middlewares first-to-last, so the last middleware runs first (outermost).
		// Execution order: logging -> gitMiddleware -> activeterm -> wishbubbletea.
		wish.WithMiddleware(
			wishbubbletea.Middleware(handler),
			activeterm.Middleware(),
			gitMiddleware(cfg.GitHandler, logger),
			logging.Middleware(),
		),
	)
	if err != nil {
		baseCancel()
		return nil, fmt.Errorf("init wish ssh server: %w", err)
	}

	if err := verifyHostKeyPerms(hostKeyPath); err != nil {
		baseCancel()
		return nil, err
	}

	return &Server{
		srv:        srv,
		addr:       addr,
		hostKey:    hostKeyPath,
		logger:     logger,
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
	}, nil
}

// Start binds the TCP listener synchronously and serves SSH connections in the background.
// After Start returns nil, Addr() returns the concrete bound address (useful for :0 in tests).
func (s *Server) Start() error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("sshserver: already started")
	}
	rawLn, err := net.Listen("tcp", s.addr)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("listen ssh %q: %w", s.addr, err)
	}
	ln := &onceCloseListener{Listener: rawLn}
	done := make(chan struct{})
	s.ln = ln
	s.serveDone = done
	s.started = true
	boundAddr := ln.Addr().String()
	s.mu.Unlock()

	s.logger.Info("ssh server listening", "addr", boundAddr, "host_key", s.hostKey)

	go func() {
		defer close(done)
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, ssh.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			s.logger.Error("ssh server stopped unexpectedly", "addr", boundAddr, "err", err)
		}
	}()
	return nil
}

// Addr returns the bound listener address once started, or the configured address beforehand.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		return s.ln.Addr().String()
	}
	return s.addr
}

// Shutdown cancels active Bubble Tea sessions and gracefully stops the SSH server.
func (s *Server) Shutdown(ctx context.Context) error {
	s.baseCancel()

	s.mu.Lock()
	ln := s.ln
	done := s.serveDone
	s.mu.Unlock()

	err := s.srv.Shutdown(ctx)
	if ln != nil {
		_ = ln.Close()
	}
	if err != nil {
		_ = s.srv.Close()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			if err == nil {
				err = ctx.Err()
			}
		}
	}
	return err
}

func gitMiddleware(gitHandler func(sess ssh.Session, service, repoPath string) error, logger *slog.Logger) wish.Middleware {
	return func(next ssh.Handler) ssh.Handler {
		return func(sess ssh.Session) {
			cmd := sess.Command()
			if len(cmd) >= 2 && (cmd[0] == "git-upload-pack" || cmd[0] == "git-receive-pack") {
				if gitHandler == nil {
					_, _ = fmt.Fprintln(sess.Stderr(), "git over ssh is not enabled on this server")
					_ = sess.Exit(1)
					return
				}
				if err := gitHandler(sess, cmd[0], cmd[1]); err != nil {
					logger.Warn("ssh git exec failed", "service", cmd[0], "repo", cmd[1], "user", sess.User(), "err", err)
					_, _ = fmt.Fprintf(sess.Stderr(), "git error: %v\n", err)
					_ = sess.Exit(1)
					return
				}
				_ = sess.Exit(0)
				return
			}
			next(sess)
		}
	}
}

func ensureHostKeyDir(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat host key %q: %w", path, err)
	}
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create host key directory %q: %w", dir, err)
	}
	return nil
}

func verifyHostKeyPerms(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat host key %q: %w", path, err)
	}
	perm := info.Mode().Perm()
	if perm&0o177 != 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			return fmt.Errorf("enforce 0600 permissions on host key %q (was %04o): %w", path, perm, err)
		}
	}
	return nil
}

type onceCloseListener struct {
	net.Listener
	once sync.Once
	err  error
}

func (l *onceCloseListener) Close() error {
	l.once.Do(func() {
		l.err = l.Listener.Close()
	})
	return l.err
}
