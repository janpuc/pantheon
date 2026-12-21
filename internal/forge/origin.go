// Package forge implements Pantheon's built-in Space Git repository origin,
// Smart-HTTP and SSH Git exec servers, living change graph operations,
// difftastic structural diffing, and SCIP/AST zero-grep symbol indexing.
package forge

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/brain"
)

const (
	maxHeadFileBytes = 256 * 1024
	maxHeadFiles     = 2000
)

// Manager coordinates native bare Git repositories, Forge change operations,
// Smart-HTTP and SSH Git transport, and Space symbol indexing.
type Manager struct {
	Store           *brain.Store
	ReposDir        string
	GitToken        string
	DefaultIdentity brain.GitIdentity
	Logger          *slog.Logger

	// MirrorEndpoint substitutes a local Git remote for mirror push and upstream sync in tests.
	MirrorEndpoint func(context.Context, string) (string, error)
	repoMu         sync.Mutex
	locks          map[string]*sync.Mutex
}

// NewManager creates a Forge Manager rooted at reposDir.
func NewManager(store *brain.Store, reposDir, gitToken string, logger *slog.Logger) *Manager {
	dir := strings.TrimSpace(reposDir)
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "pantheon-repos")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		Store:    store,
		ReposDir: filepath.Clean(dir),
		GitToken: strings.TrimSpace(gitToken),
		Logger:   logger,
		locks:    make(map[string]*sync.Mutex),
	}
}

func (m *Manager) lockSpace(spaceID string) func() {
	m.repoMu.Lock()
	if m.locks == nil {
		m.locks = make(map[string]*sync.Mutex)
	}
	mu, ok := m.locks[spaceID]
	if !ok {
		mu = &sync.Mutex{}
		m.locks[spaceID] = mu
	}
	m.repoMu.Unlock()

	mu.Lock()
	return mu.Unlock
}

// ValidSpaceID validates a Space identifier slug, blocking path separators and traversal.
func ValidSpaceID(spaceID string) bool {
	if spaceID == "" || len(spaceID) > 128 {
		return false
	}
	if strings.Contains(spaceID, "..") || strings.ContainsAny(spaceID, `/\`) {
		return false
	}
	for i := 0; i < len(spaceID); i++ {
		c := spaceID[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isAlphaNum {
				return false
			}
			continue
		}
		if !isAlphaNum && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

// RepoPath returns the bare Git repository path <ReposDir>/<spaceID>.git after strict slug validation.
func (m *Manager) RepoPath(spaceID string) (string, error) {
	if !ValidSpaceID(spaceID) {
		return "", fmt.Errorf("invalid space id: %q", spaceID)
	}
	baseDir := filepath.Clean(m.ReposDir)
	fullPath := filepath.Clean(filepath.Join(baseDir, spaceID+".git"))
	prefix := baseDir + string(filepath.Separator)
	if !strings.HasPrefix(fullPath, prefix) {
		return "", fmt.Errorf("space repo path escapes repos dir: %q", spaceID)
	}
	return fullPath, nil
}

// EnsureRepo creates a bare Git repository at <ReposDir>/<spaceID>.git with an
// initial seed commit on refs/heads/main if absent or missing a main ref.
func (m *Manager) EnsureRepo(ctx context.Context, spaceID string) (string, error) {
	repoPath, err := m.RepoPath(spaceID)
	if err != nil {
		return "", err
	}
	unlock := m.lockSpace(spaceID)
	defer unlock()

	return m.ensureRepoUnlocked(ctx, spaceID, repoPath)
}

func (m *Manager) ensureRepoUnlocked(ctx context.Context, spaceID, repoPath string) (string, error) {
	if err := os.MkdirAll(m.ReposDir, 0o750); err != nil {
		return "", fmt.Errorf("create repos dir: %w", err)
	}

	if _, err := os.Stat(filepath.Join(repoPath, "HEAD")); errors.Is(err, os.ErrNotExist) {
		if _, err := runGit(ctx, "", nil, "init", "--bare", "--initial-branch=main", repoPath); err != nil {
			// Fallback for older git versions without --initial-branch.
			if _, err2 := runGit(ctx, "", nil, "init", "--bare", repoPath); err2 != nil {
				return "", fmt.Errorf("init bare repo %s: %w", spaceID, err)
			}
			if _, err2 := runGit(ctx, "", nil, "--git-dir", repoPath, "symbolic-ref", "HEAD", "refs/heads/main"); err2 != nil {
				return "", fmt.Errorf("set HEAD main for %s: %w", spaceID, err2)
			}
		}
		_, _ = runGit(ctx, "", nil, "--git-dir", repoPath, "config", "http.receivepack", "true")
	} else if err != nil {
		return "", fmt.Errorf("stat bare repo %s: %w", spaceID, err)
	}

	// Ensure refs/heads/main exists with a seed commit.
	if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "rev-parse", "--verify", "refs/heads/main"); err != nil {
		if err := seedMainBranch(ctx, spaceID, repoPath); err != nil {
			return "", fmt.Errorf("seed main branch for %s: %w", spaceID, err)
		}
		_, _ = runGit(ctx, "", nil, "--git-dir", repoPath, "symbolic-ref", "HEAD", "refs/heads/main")
	}

	return repoPath, nil
}

func seedMainBranch(ctx context.Context, spaceID, repoPath string) error {
	tmpDir, err := os.MkdirTemp("", "pantheon-seed-*")
	if err != nil {
		return fmt.Errorf("create seed temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	if _, err := runGit(ctx, tmpDir, nil, "init", "--initial-branch=main"); err != nil {
		if _, err2 := runGit(ctx, tmpDir, nil, "init"); err2 != nil {
			return fmt.Errorf("git init seed worktree: %w", err)
		}
		if _, err2 := runGit(ctx, tmpDir, nil, "symbolic-ref", "HEAD", "refs/heads/main"); err2 != nil {
			return fmt.Errorf("git symbolic-ref seed HEAD: %w", err2)
		}
	}

	readmePath := filepath.Join(tmpDir, "README.md")
	if err := os.WriteFile(readmePath, []byte("# "+spaceID+"\n"), 0o644); err != nil {
		return fmt.Errorf("write seed README.md: %w", err)
	}
	if _, err := runGit(ctx, tmpDir, nil, "add", "README.md"); err != nil {
		return fmt.Errorf("git add seed README.md: %w", err)
	}
	if _, err := runGit(ctx, tmpDir, nil, "commit", "-m", "Initialize space "+spaceID+"\n\nPantheon-Seed: true"); err != nil {
		return fmt.Errorf("git commit seed README.md: %w", err)
	}
	if _, err := runGit(ctx, tmpDir, nil, "push", repoPath, "refs/heads/main:refs/heads/main"); err != nil {
		return fmt.Errorf("git push seed commit: %w", err)
	}
	return nil
}

// DeleteRepo removes the bare repository and any attached sub-repos for spaceID if they exist.
func (m *Manager) DeleteRepo(spaceID string) error {
	repoPath, err := m.RepoPath(spaceID)
	if err != nil {
		return err
	}
	unlock := m.lockSpace(spaceID)
	defer unlock()

	if err := os.RemoveAll(repoPath); err != nil {
		return fmt.Errorf("delete bare repo %s: %w", spaceID, err)
	}
	subDir := filepath.Join(filepath.Clean(m.ReposDir), spaceID+".repos")
	_ = os.RemoveAll(subDir)
	return nil
}

// HeadCommit returns the current commit SHA of refs/heads/main for spaceID.
func (m *Manager) HeadCommit(ctx context.Context, spaceID string) (string, error) {
	repoPath, err := m.RepoPath(spaceID)
	if err != nil {
		return "", err
	}
	return m.headCommitUnlocked(ctx, repoPath)
}

func (m *Manager) headCommitUnlocked(ctx context.Context, repoPath string) (string, error) {
	out, err := runGit(ctx, "", nil, "--git-dir", repoPath, "rev-parse", "refs/heads/main")
	if err != nil {
		return "", fmt.Errorf("rev-parse main: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// ReadHeadFiles lists and reads text files from refs/heads/main of the Space bare repo,
// capping at 256 KiB per file and 400 files while skipping binary content.
func (m *Manager) ReadHeadFiles(ctx context.Context, spaceID string) (map[string]string, error) {
	repoPath, err := m.RepoPath(spaceID)
	if err != nil {
		return nil, err
	}
	return m.readHeadFilesUnlocked(ctx, repoPath)
}

// ReadHeadPaths reads only the requested paths from refs/heads/main.
func (m *Manager) ReadHeadPaths(ctx context.Context, spaceID string, paths []string) (map[string]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	repoPath, err := m.RepoPath(spaceID)
	if err != nil {
		return nil, err
	}
	return m.readFilesAt(ctx, repoPath, "refs/heads/main", paths, nil)
}

func (m *Manager) readHeadFilesUnlocked(ctx context.Context, repoPath string) (map[string]string, error) {
	return m.readFilesAt(ctx, repoPath, "refs/heads/main", nil, nil)
}

type TrackedFile struct {
	Path string
	Size int64 // Negative for entries that are not regular files.
}

// ParseTrackedFiles decodes the path and size fields of git ls-tree -r -l -z.
func ParseTrackedFiles(out string) []TrackedFile {
	var files []TrackedFile
	for record := range strings.SplitSeq(out, "\x00") {
		header, path, ok := strings.Cut(record, "\t")
		if !ok || path == "" {
			continue
		}
		size := int64(-1)
		fields := strings.Fields(header)
		if len(fields) == 4 && fields[1] == "blob" && fields[0] != "120000" {
			if n, err := strconv.ParseInt(fields[3], 10, 64); err == nil {
				size = n
			}
		}
		files = append(files, TrackedFile{Path: path, Size: size})
	}
	return files
}

// ListCommitFiles includes tracked paths even when their bodies are unsuitable for prompts.
func (m *Manager) ListCommitFiles(ctx context.Context, spaceID, commit string) ([]TrackedFile, error) {
	repo, err := m.RepoPath(spaceID)
	if err != nil {
		return nil, err
	}
	if !isCommitID(commit) {
		return nil, errors.New("Invalid Forge base commit")
	}
	out, err := runGit(ctx, "", nil, "--git-dir", repo, "ls-tree", "-r", "-l", "-z", commit)
	return ParseTrackedFiles(string(out)), err
}

// TreesEqualOutside reports whether two commits have identical content outside dir.
func (m *Manager) TreesEqualOutside(ctx context.Context, spaceID, from, to, dir string) (bool, error) {
	repo, err := m.RepoPath(spaceID)
	if err != nil {
		return false, err
	}
	dir, ok := sanitizeRelPath(dir)
	if !isCommitID(from) || !isCommitID(to) || !ok {
		return false, errors.New("Invalid Forge commit or path")
	}
	out, err := runGit(ctx, "", nil, "--git-dir", repo, "diff", "--name-only", "-z", "--no-renames", from, to, "--", ":(top,exclude)"+dir)
	if err != nil {
		return false, err
	}
	return len(out) == 0, nil
}

// ReadCommitFiles reads a bounded snapshot of the worker base for the model prompt.
func (m *Manager) ReadCommitFiles(ctx context.Context, spaceID, commit string) (map[string]string, error) {
	return m.readCommitFiles(ctx, spaceID, commit, nil)
}

// ReadCommitPaths reads the actual base entries for changed paths, independent of the prompt limit.
func (m *Manager) ReadCommitPaths(ctx context.Context, spaceID, commit string, paths []string) (map[string]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	return m.readCommitFiles(ctx, spaceID, commit, paths)
}

// ReadCommitPreviews reads selected source prefixes without loading the complete blobs.
func (m *Manager) ReadCommitPreviews(ctx context.Context, spaceID, commit string, limits map[string]int64) (map[string]string, error) {
	if len(limits) == 0 {
		return nil, nil
	}
	paths := make([]string, 0, len(limits))
	for path := range limits {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return m.readCommitFilesWithLimits(ctx, spaceID, commit, paths, limits)
}

func (m *Manager) readCommitFiles(ctx context.Context, spaceID, commit string, paths []string) (map[string]string, error) {
	return m.readCommitFilesWithLimits(ctx, spaceID, commit, paths, nil)
}

func (m *Manager) readCommitFilesWithLimits(ctx context.Context, spaceID, commit string, paths []string, limits map[string]int64) (map[string]string, error) {
	repoPath, err := m.RepoPath(spaceID)
	if err != nil {
		return nil, err
	}
	if !isCommitID(commit) {
		return nil, errors.New("Invalid Forge base commit")
	}
	return m.readFilesAt(ctx, repoPath, commit, paths, limits)
}

func isCommitID(commit string) bool {
	return (len(commit) == 40 || len(commit) == 64) && strings.IndexFunc(commit, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) < 0
}

// WriteWorkerBasePack streams the pinned commit and its tree without repository history.
func (m *Manager) WriteWorkerBasePack(ctx context.Context, spaceID, commit string, dst io.Writer) error {
	repoPath, err := m.RepoPath(spaceID)
	if err != nil {
		return err
	}
	if !isCommitID(commit) {
		return errors.New("Invalid Forge base commit")
	}
	objects, err := runGit(ctx, "", nil, "--git-dir", repoPath, "rev-list", "--objects", "--no-object-names", "--max-count=1", commit)
	if err != nil {
		return err
	}
	cmd := gitCommand(ctx, "", "--git-dir", repoPath, "pack-objects", "--stdout")
	cmd.Stdin, cmd.Stdout = bytes.NewReader(objects), dst
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Pack of the Forge base failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// WriteWorkerTree streams the pinned Git tree while excluding process files and links.
func (m *Manager) WriteWorkerTree(ctx context.Context, spaceID, commit string, dst io.Writer) error {
	repoPath, err := m.RepoPath(spaceID)
	if err != nil {
		return err
	}
	if !isCommitID(commit) {
		return errors.New("Invalid Forge base commit")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := gitCommand(ctx, "", "--git-dir", repoPath, "archive", "--format=tar", commit)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	err = copyWorkerTree(stdout, dst)
	if err == nil {
		_, err = io.Copy(io.Discard, stdout)
	}
	if err != nil {
		cancel()
	}
	if waitErr := cmd.Wait(); waitErr != nil && err == nil {
		return fmt.Errorf("Archive of the Forge base failed: %w: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	return err
}

func copyWorkerTree(src io.Reader, dst io.Writer) error {
	r, w := tar.NewReader(src), tar.NewWriter(dst)
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return w.Close()
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir || IsProcessFile(h.Name) {
			continue
		}
		if _, ok := sanitizeRelPath(h.Name); !ok {
			return fmt.Errorf("Invalid path in the Forge base: %q", h.Name)
		}
		if err := w.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(w, r); err != nil {
			return err
		}
	}
}

func (m *Manager) readFilesAt(ctx context.Context, repoPath, ref string, paths []string, limits map[string]int64) (map[string]string, error) {
	args := []string{"--git-dir", repoPath, "--literal-pathspecs", "ls-tree", "-r", "-l", "-z", ref, "--"}
	args = append(args, paths...)
	out, err := runGit(ctx, "", nil, args...)
	if err != nil {
		return nil, fmt.Errorf("ls-tree main: %w", err)
	}

	type blobEntry struct {
		sha  string
		path string
		size int64
	}
	var entries []blobEntry
	var selectedBytes int64
	const maxSelectedBytes = 16 << 20
	selected := make(map[string]bool, len(paths))
	for _, path := range paths {
		selected[path] = true
	}

	records := bytes.Split(out, []byte{0})
	for _, rec := range records {
		if len(rec) == 0 || len(paths) == 0 && len(entries) >= maxHeadFiles {
			continue
		}
		tabIdx := bytes.IndexByte(rec, '\t')
		if tabIdx <= 0 || tabIdx >= len(rec)-1 {
			continue
		}
		meta := strings.Fields(string(rec[:tabIdx]))
		if len(meta) < 4 || meta[1] != "blob" || meta[0] == "120000" {
			continue
		}
		size, err := strconv.ParseInt(meta[3], 10, 64)
		if err != nil || size < 0 {
			continue
		}
		filePath := string(rec[tabIdx+1:])
		if len(paths) == 0 {
			if size > maxHeadFileBytes || isLikelyBinaryPath(filePath) {
				continue
			}
		} else {
			if !selected[filePath] {
				continue
			}
			if limits == nil {
				if size > maxSelectedBytes-selectedBytes {
					return nil, errors.New("The Forge base files are too large to compare with the generated change")
				}
				selectedBytes += size
			}
		}
		entries = append(entries, blobEntry{sha: meta[2], path: filePath, size: size})
	}

	files := make(map[string]string, len(entries))
	if len(entries) == 0 {
		return files, nil
	}

	var batchIn bytes.Buffer
	for _, e := range entries {
		batchIn.WriteString(e.sha)
		batchIn.WriteByte('\n')
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := gitCommand(ctx, "", "--git-dir", repoPath, "cat-file", "--batch")
	cmd.Stdin = &batchIn
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("cat-file stdout pipe: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start cat-file: %w", err)
	}

	reader := bufio.NewReaderSize(stdout, 64*1024)
	for _, e := range entries {
		limit := e.size
		if limits != nil {
			limit = max(0, min(limit, limits[e.path]))
		}
		buf, err := readBatchBlob(reader, e.sha, e.size, limit)
		if err != nil {
			cancel()
			_ = cmd.Wait()
			return nil, fmt.Errorf("read source file %q from Git: %w", e.path, err)
		}
		if len(paths) == 0 && (bytes.IndexByte(buf, 0) >= 0 || !utf8.Valid(buf)) {
			continue
		}
		files[e.path] = string(buf)
	}

	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("git cat-file --batch: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return files, nil
}

func readBatchBlob(reader *bufio.Reader, sha string, size, limit int64) ([]byte, error) {
	header, err := reader.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if header != fmt.Sprintf("%s blob %d\n", sha, size) {
		return nil, errors.New("Unexpected Git blob header")
	}
	buf := make([]byte, limit)
	if _, err := io.ReadFull(reader, buf); err != nil {
		return nil, err
	}
	if _, err := io.CopyN(io.Discard, reader, size-limit); err != nil {
		return nil, err
	}
	if delim, err := reader.ReadByte(); err != nil || delim != '\n' {
		return nil, errors.New("Missing Git blob delimiter")
	}
	return buf, nil
}

// IndexSpaceSymbols reads refs/heads/main, indexes symbols, and persists them in Store.
func (m *Manager) IndexSpaceSymbols(ctx context.Context, spaceID string) (int, error) {
	if m.Store == nil {
		return 0, nil
	}
	files, err := m.ReadHeadFiles(ctx, spaceID)
	if err != nil {
		return 0, err
	}
	symbols := IndexFiles(spaceID, files)
	if err := m.Store.ReplaceSpaceSymbols(ctx, spaceID, symbols); err != nil {
		return 0, err
	}
	return len(symbols), nil
}

// RefreshSymbols refreshes the indexed SCIP and AST symbols for a Space.
func (m *Manager) RefreshSymbols(ctx context.Context, spaceID string) (int, error) {
	return m.IndexSpaceSymbols(ctx, spaceID)
}

// SmartHTTPHandler returns an http.Handler serving Git Smart HTTP endpoints:
//   - GET  /git/<space>.git/info/refs?service=git-upload-pack|git-receive-pack
//   - POST /git/<space>.git/git-upload-pack
//   - POST /git/<space>.git/git-receive-pack
//   - GET/POST /git/<space>/<alias>.git/... for attached sub-repos in a multi-repo Space
func (m *Manager) SmartHTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spaceID, repoAlias, endpoint, ok := parseSmartHTTPPath(r.URL.Path)
		if !ok {
			http.Error(w, "invalid git repository path", http.StatusBadRequest)
			return
		}

		var (
			repoPath string
			err      error
		)
		if repoAlias != "" {
			repoPath, err = m.EnsureSubRepo(r.Context(), spaceID, repoAlias)
		} else {
			repoPath, err = m.EnsureRepo(r.Context(), spaceID)
		}
		if err != nil {
			m.Logger.Warn("smart-http ensure repo failed", "space", spaceID, "repo", repoAlias, "err", err)
			http.Error(w, "failed to prepare repository", http.StatusInternalServerError)
			return
		}

		switch endpoint {
		case "info/refs":
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			service := r.URL.Query().Get("service")
			subcmd, valid := gitServiceSubcommand(service)
			if !valid {
				http.Error(w, "unsupported git service", http.StatusForbidden)
				return
			}
			out, err := runGit(r.Context(), "", nil, subcmd, "--stateless-rpc", "--advertise-refs", repoPath)
			if err != nil {
				m.Logger.Warn("smart-http advertise-refs failed", "space", spaceID, "service", service, "err", err)
				http.Error(w, "git advertise-refs failed", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodHead {
				return
			}
			_, _ = io.WriteString(w, pktLine("# service="+service+"\n")+"0000")
			_, _ = w.Write(out)

		case "git-upload-pack", "git-receive-pack":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			subcmd, _ := gitServiceSubcommand(endpoint)
			var body io.Reader = r.Body
			if strings.EqualFold(strings.TrimSpace(r.Header.Get("Content-Encoding")), "gzip") {
				gz, err := gzip.NewReader(r.Body)
				if err != nil {
					http.Error(w, "invalid gzip request body", http.StatusBadRequest)
					return
				}
				defer gz.Close()
				body = gz
			}

			cmd := gitCommand(r.Context(), "", subcmd, "--stateless-rpc", repoPath)
			cmd.Stdin = body
			var stderr bytes.Buffer
			cmd.Stderr = &stderr

			w.Header().Set("Content-Type", "application/x-"+endpoint+"-result")
			w.Header().Set("Cache-Control", "no-cache")
			cmd.Stdout = w

			if err := cmd.Run(); err != nil {
				m.Logger.Warn("smart-http rpc failed", "space", spaceID, "service", endpoint, "err", err, "stderr", strings.TrimSpace(stderr.String()))
				return
			}
			if endpoint == "git-receive-pack" {
				if _, err := m.RefreshSymbols(r.Context(), spaceID); err != nil {
					m.Logger.Warn("smart-http symbol refresh failed", "space", spaceID, "err", err)
				}
			}

		default:
			http.NotFound(w, r)
		}
	})
}

func parseSmartHTTPPath(urlPath string) (spaceID, repoAlias, endpoint string, ok bool) {
	p := strings.TrimPrefix(urlPath, "/git/")
	if p == urlPath {
		p = strings.TrimPrefix(urlPath, "/")
	}
	if p == "" {
		return "", "", "", false
	}

	var rawRepo string
	for _, ep := range []string{"/info/refs", "/git-upload-pack", "/git-receive-pack"} {
		if strings.HasSuffix(p, ep) {
			rawRepo = strings.TrimSuffix(p, ep)
			endpoint = strings.TrimPrefix(ep, "/")
			break
		}
	}
	if rawRepo == "" || endpoint == "" {
		return "", "", "", false
	}
	if strings.ContainsRune(rawRepo, '\\') {
		return "", "", "", false
	}
	parts := strings.Split(rawRepo, "/")
	switch len(parts) {
	case 1:
		spaceID = strings.TrimSuffix(parts[0], ".git")
		if !ValidSpaceID(spaceID) {
			return "", "", "", false
		}
		return spaceID, "", endpoint, true
	case 2:
		spaceID = parts[0]
		repoAlias = strings.TrimSuffix(parts[1], ".git")
		if !ValidSpaceID(spaceID) || !ValidSpaceID(repoAlias) {
			return "", "", "", false
		}
		return spaceID, repoAlias, endpoint, true
	default:
		return "", "", "", false
	}
}

func parseRepoSlug(rawRepo string) (string, bool) {
	s := strings.TrimSpace(rawRepo)
	s = strings.Trim(s, `"'`)
	s = strings.TrimPrefix(s, "/")
	s = strings.TrimPrefix(s, "git/")
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	if !ValidSpaceID(s) {
		return "", false
	}
	return s, true
}

func gitServiceSubcommand(service string) (string, bool) {
	switch service {
	case "git-upload-pack":
		return "upload-pack", true
	case "git-receive-pack":
		return "receive-pack", true
	default:
		return "", false
	}
}

func pktLine(s string) string {
	return fmt.Sprintf("%04x%s", len(s)+4, s)
}

const (
	defaultForgeAuthorName  = "Pantheon Forge"
	defaultForgeAuthorEmail = "forge@pantheon.local"
)

// resolveGitIdentity returns the effective Git author and committer identity for spaceID:
// per-Space override (app or custom) -> Manager.DefaultIdentity -> Pantheon Forge fallback.
func (m *Manager) resolveGitIdentity(ctx context.Context, spaceID string) brain.GitIdentity {
	var id brain.GitIdentity
	if m != nil && m.Store != nil && strings.TrimSpace(spaceID) != "" {
		if proj, err := m.Store.GetProject(ctx, spaceID); err == nil && proj != nil && proj.Manifest.GitIdentity != nil {
			gi := proj.Manifest.GitIdentity
			switch strings.ToLower(strings.TrimSpace(gi.Mode)) {
			case "app":
				return brain.GitIdentity{
					Mode:           "app",
					AuthorName:     defaultForgeAuthorName,
					AuthorEmail:    defaultForgeAuthorEmail,
					CommitterName:  defaultForgeAuthorName,
					CommitterEmail: defaultForgeAuthorEmail,
				}
			case "custom", "":
				if strings.TrimSpace(gi.AuthorName) != "" || strings.TrimSpace(gi.AuthorEmail) != "" {
					id = *gi
				}
			}
		}
	}
	if strings.TrimSpace(id.AuthorName) == "" && m != nil {
		id.AuthorName = strings.TrimSpace(m.DefaultIdentity.AuthorName)
	}
	if strings.TrimSpace(id.AuthorEmail) == "" && m != nil {
		id.AuthorEmail = strings.TrimSpace(m.DefaultIdentity.AuthorEmail)
	}
	if strings.TrimSpace(id.CommitterName) == "" && m != nil {
		id.CommitterName = strings.TrimSpace(m.DefaultIdentity.CommitterName)
	}
	if strings.TrimSpace(id.CommitterEmail) == "" && m != nil {
		id.CommitterEmail = strings.TrimSpace(m.DefaultIdentity.CommitterEmail)
	}
	if id.AuthorName == "" {
		id.AuthorName = defaultForgeAuthorName
	}
	if id.AuthorEmail == "" {
		id.AuthorEmail = defaultForgeAuthorEmail
	}
	if id.CommitterName == "" {
		id.CommitterName = id.AuthorName
	}
	if id.CommitterEmail == "" {
		id.CommitterEmail = id.AuthorEmail
	}
	return id
}

func gitEnv() []string {
	return gitEnvWithIdentity(brain.GitIdentity{})
}

func gitEnvWithIdentity(id brain.GitIdentity) []string {
	authorName := strings.TrimSpace(id.AuthorName)
	if authorName == "" {
		authorName = defaultForgeAuthorName
	}
	authorEmail := strings.TrimSpace(id.AuthorEmail)
	if authorEmail == "" {
		authorEmail = defaultForgeAuthorEmail
	}
	committerName := strings.TrimSpace(id.CommitterName)
	if committerName == "" {
		committerName = authorName
	}
	committerEmail := strings.TrimSpace(id.CommitterEmail)
	if committerEmail == "" {
		committerEmail = authorEmail
	}
	env := os.Environ()
	filtered := make([]string, 0, len(env)+8)
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_DIR=") ||
			strings.HasPrefix(kv, "GIT_WORK_TREE=") ||
			strings.HasPrefix(kv, "GIT_INDEX_FILE=") ||
			strings.HasPrefix(kv, "GIT_CONFIG_GLOBAL=") ||
			strings.HasPrefix(kv, "GIT_CONFIG_NOSYSTEM=") ||
			strings.HasPrefix(kv, "GIT_AUTHOR_NAME=") ||
			strings.HasPrefix(kv, "GIT_AUTHOR_EMAIL=") ||
			strings.HasPrefix(kv, "GIT_COMMITTER_NAME=") ||
			strings.HasPrefix(kv, "GIT_COMMITTER_EMAIL=") {
			continue
		}
		filtered = append(filtered, kv)
	}
	return append(filtered,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME="+authorName,
		"GIT_AUTHOR_EMAIL="+authorEmail,
		"GIT_COMMITTER_NAME="+committerName,
		"GIT_COMMITTER_EMAIL="+committerEmail,
		"GIT_TERMINAL_PROMPT=0",
	)
}

func gitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	return gitCommandWithIdentity(ctx, dir, brain.GitIdentity{}, args...)
}

func gitCommandWithIdentity(ctx context.Context, dir string, id brain.GitIdentity, args ...string) *exec.Cmd {
	fullArgs := append([]string{"-c", "core.excludesFile=/dev/null"}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = gitEnvWithIdentity(id)
	return cmd
}

func runGit(ctx context.Context, dir string, stdin io.Reader, args ...string) ([]byte, error) {
	return runGitWithIdentity(ctx, dir, brain.GitIdentity{}, stdin, args...)
}

func runGitWithIdentity(ctx context.Context, dir string, id brain.GitIdentity, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := gitCommandWithIdentity(ctx, dir, id, args...)
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return stdout.Bytes(), fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

func isLikelyBinaryPath(p string) bool {
	ext := strings.ToLower(filepath.Ext(p))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".ico", ".svgz",
		".pdf", ".zip", ".gz", ".tgz", ".bz2", ".xz", ".tar", ".7z", ".rar",
		".wasm", ".exe", ".dll", ".so", ".dylib", ".bin", ".o", ".a",
		".woff", ".woff2", ".ttf", ".otf", ".eot",
		".mp3", ".mp4", ".mov", ".avi", ".wav", ".ogg", ".flac",
		".sqlite", ".db", ".pyc", ".class":
		return true
	default:
		return false
	}
}
