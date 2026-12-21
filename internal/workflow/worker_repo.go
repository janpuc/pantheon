package workflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/runtime"
)

// frontierMinProductFiles keeps small or newly seeded Spaces on their chosen model.
const frontierMinProductFiles = 40

type workerCheckout struct {
	Commit, Outline, ModulePath   string
	RepoURL, Branch, Detail       string
	Existing, Cloned, Unavailable bool
	TrackedProductFiles           int
	RepoCommits                   map[string]string
}

func (m *Manager) checkoutForgeMain(ctx context.Context, h runtime.SandboxHandle, in RunInput) (workerCheckout, error) {
	repo := workerCheckout{Commit: in.BaseCommit, RepoURL: in.RepoURL, Branch: in.Branch}
	if m.Forge == nil {
		repo.Unavailable = true
		return repo, nil
	}
	multiRepos, isMulti, _ := m.Forge.SpaceMultiRepos(ctx, in.ProjectID)
	pinURL := repo.RepoURL
	if isMulti {
		// In multi-repo Spaces, Space main holds Space-level files (notes, plans, mise.toml),
		// while each attached repo mounts into /workspace/<alias>/.
		pinURL = ""
	}
	commit, seed, err := m.Forge.PinWorkerBase(ctx, in.ProjectID, in.BaseCommit, pinURL, repo.Branch)
	if err != nil {
		repo.Detail, repo.Unavailable = err.Error(), in.BaseCommit == ""
		return repo, nil
	}
	repo.Commit = commit
	tracked, err := m.Forge.ListCommitFiles(ctx, in.ProjectID, repo.Commit)
	if err != nil {
		return repo, err
	}
	if err := m.installForgeTree(ctx, h, in.ProjectID, repo.Commit); err != nil {
		return repo, err
	}
	repo.Existing = len(tracked) > 0 && !seed
	if isMulti && len(multiRepos) > 0 {
		repo.RepoCommits = make(map[string]string, len(multiRepos))
		for _, sub := range multiRepos {
			subCommit, serr := m.Forge.PinSubRepoBase(ctx, in.ProjectID, sub.Name, sub.URL, sub.DefaultBranch)
			if serr != nil {
				return repo, fmt.Errorf("pin sub-repo %s/%s: %w", in.ProjectID, sub.Name, serr)
			}
			archive, aerr := m.Forge.SubRepoArchiveTar(ctx, in.ProjectID, sub.Name, subCommit)
			if aerr != nil {
				return repo, fmt.Errorf("archive sub-repo %s/%s: %w", in.ProjectID, sub.Name, aerr)
			}
			cmd := []string{"sh", "-c", `mkdir -p "$1" && tar -xf - -C "$1"`, "_", sub.Name}
			res, rerr := m.Runtime.Exec(ctx, h, cmd, runtime.ExecOpts{
				WorkDir: h.WorkDir,
				Timeout: 90 * time.Second,
				Stdin:   bytes.NewReader(archive),
			})
			if rerr != nil || res.ExitCode != 0 {
				return repo, fmt.Errorf("unpack sub-repo %s (exit %d): %v %s", sub.Name, res.ExitCode, rerr, res.Stderr)
			}
			repo.RepoCommits[sub.Name] = subCommit
			if subTracked, lerr := m.Forge.ListSubRepoCommitFiles(ctx, in.ProjectID, sub.Name, subCommit); lerr == nil {
				tracked = append(tracked, subTracked...)
				if len(subTracked) > 0 {
					repo.Existing = true
				}
			}
		}
	}
	files, err := m.Forge.ReadCommitPreviews(ctx, in.ProjectID, repo.Commit, outlineLimits(tracked, in.Brief))
	if err != nil {
		return repo, err
	}
	m.setWorkerOutline(ctx, h, &repo, tracked, files)
	return repo, nil
}

func (m *Manager) cloneWorkerRepo(ctx context.Context, h runtime.SandboxHandle, in RunInput) (workerCheckout, error) {
	repo := workerCheckout{RepoURL: in.RepoURL, Branch: firstNonEmpty(in.Branch, "main"), Cloned: true}
	base := []string{"git", "-c", "safe.directory=*", "-c", "core.symlinks=false", "clone", "--depth", "1"}
	opts := runtime.ExecOpts{WorkDir: "/tmp", Timeout: 90 * time.Second}
	res, err := m.Runtime.Exec(ctx, h, append(append([]string(nil), base...), "--branch", repo.Branch, "--", repo.RepoURL, h.WorkDir), opts)
	if err != nil || res.ExitCode != 0 {
		res, err = m.Runtime.Exec(ctx, h, append(base, "--", repo.RepoURL, h.WorkDir), opts)
		if err != nil || res.ExitCode != 0 {
			return repo, fmt.Errorf("Git clone failed (exit %d): %s", res.ExitCode, redact.RedactText(res.Stderr))
		}
	}
	m.prepareWarmWebDeps(ctx, h)
	head, err := m.Runtime.Exec(ctx, h, []string{"git", "-c", "safe.directory=*", "rev-parse", "--verify", "--quiet", "HEAD"}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second})
	if head.ExitCode == 1 && head.Stderr == "" {
		// An unborn branch has a symbolic HEAD but no commit to pin.
		if _, headErr := m.execWorkerGit(ctx, h, "symbolic-ref", "--quiet", "HEAD"); headErr == nil {
			return repo, nil
		}
	}
	if err != nil || head.ExitCode != 0 {
		return repo, fmt.Errorf("Could not read the pinned clone HEAD (exit %d): %v", head.ExitCode, err)
	}
	repo.Commit = strings.TrimSpace(head.Stdout)
	out, err := m.execWorkerGit(ctx, h, "ls-tree", "-r", "-l", "-z", repo.Commit)
	if err != nil {
		return repo, err
	}
	tracked := forge.ParseTrackedFiles(out)
	repo.Existing = len(tracked) > 0
	files, err := m.readCloneBlobs(ctx, h, repo.Commit, outlineLimits(tracked, in.Brief))
	if err != nil {
		return repo, err
	}
	m.setWorkerOutline(ctx, h, &repo, tracked, files)
	return repo, nil
}

var warmWebNodeModulesPath = "/opt/web/node_modules"

// warmWebDepsScript makes web/node_modules a real directory whose entries link into the
// read only warm dir. A single symlink to the warm dir breaks tools that write under
// node_modules, such as Vite's .vite-temp config bundle, with EROFS. Node follows each
// entry to its real path, so packages still resolve their siblings in the warm dir.
const warmWebDepsScript = `work="$1"
warm="$2"
web="$work/web"
if [ -L "$web/node_modules" ] && [ "$(readlink "$web/node_modules")" = "$warm" ]; then
  rm "$web/node_modules"
fi
if [ -f "$web/package.json" ] && [ ! -e "$web/node_modules" ] && [ ! -L "$web/node_modules" ] && [ -d "$warm" ]; then
  mkdir "$web/node_modules"
  for entry in "$warm"/* "$warm"/.[!.]*; do
    if [ -e "$entry" ] || [ -L "$entry" ]; then
      ln -s "$entry" "$web/node_modules/"
    fi
  done
fi
if [ -d "$work/.git" ]; then
  mkdir -p "$work/.git/info"
  grep -qxF 'web/node_modules' "$work/.git/info/exclude" 2>/dev/null || printf '%s\n' 'web/node_modules' >> "$work/.git/info/exclude"
fi
`

// prepareWarmWebDeps links prewarmed web dependencies into a checked out repo and keeps them out of git changes.
func (m *Manager) prepareWarmWebDeps(ctx context.Context, h runtime.SandboxHandle) {
	if m.Runtime == nil {
		return
	}
	res, err := m.Runtime.Exec(ctx, h, []string{"sh", "-c", warmWebDepsScript, "_", h.WorkDir, warmWebNodeModulesPath}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 15 * time.Second})
	if err != nil || res.ExitCode != 0 {
		if m.Logger != nil {
			m.Logger.Warn("prepare warm web deps failed", "workdir", h.WorkDir, "err", err, "stderr", res.Stderr)
		}
	}
}

func isWarmWebDepsPath(raw string) bool {
	clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(raw, `\`, "/"), "./"))
	return clean == "web/node_modules" || strings.HasPrefix(clean, "web/node_modules/")
}

func (m *Manager) execWorkerGit(ctx context.Context, h runtime.SandboxHandle, args ...string) (string, error) {
	res, err := m.Runtime.Exec(ctx, h, append([]string{"git", "-c", "safe.directory=*"}, args...), runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second})
	if err != nil || res.ExitCode != 0 {
		return "", fmt.Errorf("Could not read the pinned clone (exit %d): %v", res.ExitCode, err)
	}
	return res.Stdout, nil
}

func (m *Manager) readCloneBlobs(ctx context.Context, h runtime.SandboxHandle, commit string, limits map[string]int64) (map[string]string, error) {
	if len(limits) == 0 {
		return nil, nil
	}
	paths := mapKeys(limits)
	cmd := []string{"sh", "-c", `commit=$1
shift
while [ "$#" -gt 0 ]; do
  git -c safe.directory='*' cat-file -e "$commit:$2" || exit 1
  git -c safe.directory='*' cat-file blob "$commit:$2" | head -c "$1" | base64 | tr -d '\n'
  printf '\n'
  shift 2
done`, "_", commit}
	for _, path := range paths {
		cmd = append(cmd, strconv.FormatInt(limits[path], 10), path)
	}
	res, err := m.Runtime.Exec(ctx, h, cmd, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second})
	lines := strings.Split(strings.TrimSuffix(res.Stdout, "\n"), "\n")
	if err != nil || res.ExitCode != 0 || len(lines) != len(paths) {
		return nil, fmt.Errorf("Could not read source from the pinned clone (exit %d): %v", res.ExitCode, err)
	}
	files := make(map[string]string, len(paths))
	for i, line := range lines {
		body, err := base64.StdEncoding.DecodeString(line)
		if err != nil || int64(len(body)) != limits[paths[i]] {
			return nil, fmt.Errorf("Could not read the requested bytes of %q from the pinned clone", paths[i])
		}
		files[paths[i]] = string(body)
	}
	return files, nil
}

func (m *Manager) readWorkerBase(ctx context.Context, h runtime.SandboxHandle, spaceID string, repo workerCheckout, paths []string) (map[string]string, error) {
	if repo.Commit == "" || len(paths) == 0 {
		return nil, nil
	}
	if !repo.Cloned {
		if len(repo.RepoCommits) == 0 {
			return m.Forge.ReadCommitPaths(ctx, spaceID, repo.Commit, paths)
		}
		var spacePaths []string
		subPaths := make(map[string][]string)
		for _, p := range paths {
			head, rest, ok := strings.Cut(strings.TrimPrefix(p, "./"), "/")
			if ok && rest != "" && repo.RepoCommits[head] != "" {
				subPaths[head] = append(subPaths[head], rest)
			} else {
				spacePaths = append(spacePaths, p)
			}
		}
		out := make(map[string]string, len(paths))
		if len(spacePaths) > 0 {
			base, err := m.Forge.ReadCommitPaths(ctx, spaceID, repo.Commit, spacePaths)
			if err != nil {
				return nil, err
			}
			maps.Copy(out, base)
		}
		for alias, rels := range subPaths {
			subBase, err := m.Forge.ReadSubRepoCommitPaths(ctx, spaceID, alias, repo.RepoCommits[alias], rels)
			if err != nil {
				return nil, err
			}
			for rel, body := range subBase {
				out[alias+"/"+rel] = body
			}
		}
		return out, nil
	}
	args := append([]string{"--literal-pathspecs", "ls-tree", "-r", "-l", "-z", repo.Commit, "--"}, paths...)
	out, err := m.execWorkerGit(ctx, h, args...)
	if err != nil {
		return nil, err
	}
	limits, total := make(map[string]int64), int64(0)
	for _, f := range forge.ParseTrackedFiles(out) {
		if f.Size >= 0 {
			total += f.Size
			if total > 16<<20 {
				return nil, fmt.Errorf("The pinned clone files are too large to compare with the generated change")
			}
			limits[f.Path] = f.Size
		}
	}
	return m.readCloneBlobs(ctx, h, repo.Commit, limits)
}

func outlineLimits(tracked []forge.TrackedFile, brief string) map[string]int64 {
	const namedLimit = 32 << 10
	smallBudget := int64(16 << 10)
	limits := make(map[string]int64)
	for _, f := range tracked {
		if f.Size < 0 || forge.IsProcessFile(f.Path) || forge.IsSecretPath(f.Path) {
			continue
		}
		switch {
		case f.Path == "go.mod":
			limits[f.Path] = f.Size
		case briefMentionsPath(brief, f.Path):
			limits[f.Path] = min(f.Size, namedLimit)
		default:
			if cost := f.Size + int64(len(f.Path)) + 20; cost <= smallBudget {
				limits[f.Path], smallBudget = f.Size, smallBudget-cost
			}
		}
	}
	return limits
}

func (m *Manager) setWorkerOutline(ctx context.Context, h runtime.SandboxHandle, repo *workerCheckout, tracked []forge.TrackedFile, files map[string]string) {
	for _, f := range tracked {
		if f.Size >= 0 && !forge.IsProcessFile(f.Path) && !isRootReadme(f.Path) {
			repo.TrackedProductFiles++
		}
	}
	var outline strings.Builder
	label := "Forge main"
	if repo.Cloned {
		label = "Cloned repository"
	}
	fmt.Fprintf(&outline, "%s at %s\nTracked files (paths only):\n", label, repo.Commit)
	const pathLimit = 60 << 10
	start := outline.Len()
	var omitted []string
	for _, f := range tracked {
		name := redact.RedactText(f.Path)
		if outline.Len()-start+len(name)+1 > pathLimit {
			outline.WriteString("Tracked file list capped at 60 KiB.\n")
			break
		}
		fmt.Fprintln(&outline, name)
		if forge.IsSecretPath(f.Path) {
			omitted = append(omitted, name)
		}
	}
	if data, ok := files["go.mod"]; ok {
		module := moduleDirective(data)
		if fields := strings.Fields(module); len(fields) > 1 {
			repo.ModulePath = redact.RedactText(fields[1])
		}
	}
	for _, path := range mapKeys(files) {
		body := files[path]
		if strings.ContainsRune(body, 0) {
			continue
		}
		// Prefix limits may end inside a rune. Trim only that incomplete suffix.
		for i := 0; i < utf8.UTFMax-1 && len(body) > 0 && !utf8.ValidString(body); i++ {
			body = body[:len(body)-1]
		}
		if utf8.ValidString(body) {
			fmt.Fprintf(&outline, "\nFile %s:\n%s\n", redact.RedactText(path), redact.RedactText(body))
		}
	}
	for _, name := range omitted {
		fmt.Fprintf(&outline, "\n- %s: omitted, may hold secrets", name)
	}
	if res, err := m.Runtime.Exec(ctx, h, []string{"code-intel", "outline"}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second}); err == nil && res.ExitCode == 0 {
		fmt.Fprintf(&outline, "\n\nSymbols:\n%s", redact.RedactText(strings.TrimSpace(res.Stdout[:min(2400, len(res.Stdout))])))
	}
	repo.Outline = outline.String()
}

func briefMentionsPath(brief, path string) bool {
	isPathByte := func(b byte) bool {
		return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.ContainsRune("/._-", rune(b))
	}
	for i := strings.Index(brief, path); i >= 0; i = strings.Index(brief, path) {
		left := i
		if left >= 2 && brief[left-2:left] == "./" {
			left -= 2
		}
		end := i + len(path)
		right := end
		if right < len(brief) && brief[right] == '.' && (right+1 == len(brief) || !isPathByte(brief[right+1])) {
			right++
		}
		if (left == 0 || !isPathByte(brief[left-1])) && (right == len(brief) || !isPathByte(brief[right])) {
			return true
		}
		brief = brief[end:]
	}
	return false
}

func moduleDirective(body string) string {
	for line := range strings.SplitSeq(body, "\n") {
		if fields := strings.Fields(line); len(fields) > 1 && fields[0] == "module" {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func validateProtectedPaths(brief string, base, generated map[string]string) error {
	for _, path := range mapKeys(generated) {
		prior, exists := base[path]
		next := generated[path]
		if !exists || next == prior {
			continue
		}
		if path == "go.mod" && moduleDirective(prior) != moduleDirective(next) {
			return fmt.Errorf("%w: go.mod changes the existing module line", errInvalidBundle)
		}
		if strings.TrimSpace(next) == "" {
			return fmt.Errorf("%w: %q would replace an existing file with empty content", errInvalidBundle, path)
		}
		if !briefMentionsPath(brief, path) && removedMostLines(prior, next) {
			return fmt.Errorf("%w: %q would remove more than half of the lines of a file not named in the brief", errInvalidBundle, path)
		}
	}
	return nil
}

func removedMostLines(prior, next string) bool {
	prior = strings.TrimSuffix(prior, "\n")
	if strings.Count(prior, "\n") < 4 {
		return false
	}
	counts := make(map[string]int)
	for line := range strings.SplitSeq(strings.TrimSuffix(next, "\n"), "\n") {
		counts[strings.TrimSuffix(line, "\r")]++
	}
	removed, total := 0, 0
	for line := range strings.SplitSeq(prior, "\n") {
		line = strings.TrimSuffix(line, "\r")
		total++
		if counts[line] == 0 {
			removed++
		} else {
			counts[line]--
		}
	}
	return removed > total/2
}
