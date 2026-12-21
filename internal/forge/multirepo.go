package forge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

// RepoSyncResult summarizes syncing one attached repository inside a multi-repo Space.
type RepoSyncResult struct {
	Repo    string `json:"repo"`
	Commit  string `json:"commit,omitempty"`
	Remote  string `json:"remote,omitempty"`
	Updated bool   `json:"updated"`
	Error   string `json:"error,omitempty"`
}

// RepoPushResult summarizes pushing one attached repository inside a multi-repo Space.
type RepoPushResult struct {
	Repo   string `json:"repo"`
	Commit string `json:"commit,omitempty"`
	Remote string `json:"remote,omitempty"`
	Pushed bool   `json:"pushed"`
	Error  string `json:"error,omitempty"`
}

// SubRepoPath returns the bare repository path <ReposDir>/<spaceID>.repos/<alias>.git.
func (m *Manager) SubRepoPath(spaceID, alias string) (string, error) {
	if !ValidSpaceID(spaceID) {
		return "", fmt.Errorf("invalid space id: %q", spaceID)
	}
	if !ValidSpaceID(alias) {
		return "", fmt.Errorf("invalid repo alias: %q", alias)
	}
	baseDir := filepath.Clean(m.ReposDir)
	subDir := filepath.Join(baseDir, spaceID+".repos")
	fullPath := filepath.Clean(filepath.Join(subDir, alias+".git"))
	prefix := subDir + string(filepath.Separator)
	if !strings.HasPrefix(fullPath, prefix) {
		return "", fmt.Errorf("sub-repo path escapes repos dir: %s/%s", spaceID, alias)
	}
	return fullPath, nil
}

// EnsureSubRepo initializes <ReposDir>/<spaceID>.repos/<alias>.git with a synthetic seed commit if absent.
func (m *Manager) EnsureSubRepo(ctx context.Context, spaceID, alias string) (string, error) {
	repoPath, err := m.SubRepoPath(spaceID, alias)
	if err != nil {
		return "", err
	}
	unlock := m.lockSpace(spaceID)
	defer unlock()
	return m.ensureSubRepoUnlocked(ctx, spaceID, alias, repoPath)
}

func (m *Manager) ensureSubRepoUnlocked(ctx context.Context, spaceID, alias, repoPath string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(repoPath), 0o750); err != nil {
		return "", fmt.Errorf("create sub-repos dir: %w", err)
	}
	return m.ensureRepoUnlocked(ctx, spaceID+"/"+alias, repoPath)
}

// SpaceMultiRepos returns the attached repositories for spaceID and whether the Space runs in
// multi-repo mode (more than 1 repo in Manifest.Repos, or 1 attached sub-repo with empty RepoURL).
func (m *Manager) SpaceMultiRepos(ctx context.Context, spaceID string) ([]brain.ProjectRepo, bool, error) {
	if m == nil || m.Store == nil {
		return nil, false, nil
	}
	proj, err := m.Store.GetProject(ctx, spaceID)
	if err != nil || proj == nil {
		return nil, false, err
	}
	repos := make([]brain.ProjectRepo, 0, len(proj.Manifest.Repos))
	seen := map[string]bool{}
	for _, r := range proj.Manifest.Repos {
		u := strings.TrimSpace(r.URL)
		if u == "" {
			continue
		}
		alias := brain.NormalizeRepoAlias(r.Name, u)
		if seen[alias] {
			continue
		}
		seen[alias] = true
		r.Name = alias
		r.URL = u
		if strings.TrimSpace(r.DefaultBranch) == "" {
			r.DefaultBranch = "main"
		}
		repos = append(repos, r)
	}
	isMulti := len(repos) > 1 || (len(repos) == 1 && strings.TrimSpace(proj.RepoURL) == "")
	return repos, isMulti, nil
}

// PinSubRepoBase ensures an attached sub-repo is synced from upstream (best-effort) and returns its HEAD commit.
func (m *Manager) PinSubRepoBase(ctx context.Context, spaceID, alias, upstream, branch string) (string, error) {
	repoPath, err := m.SubRepoPath(spaceID, alias)
	if err != nil {
		return "", err
	}
	unlock := m.lockSpace(spaceID)
	defer unlock()

	if _, err := m.ensureSubRepoUnlocked(ctx, spaceID, alias, repoPath); err != nil {
		return "", err
	}
	head, err := m.headCommitUnlocked(ctx, repoPath)
	if err != nil {
		return "", err
	}
	upstream = strings.TrimSpace(upstream)
	if upstream == "" {
		return head, nil
	}
	seed := isSyntheticSeedCommit(ctx, repoPath, spaceID+"/"+alias, head)
	fetchCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	fetched, err := m.fetchWorkerUpstream(fetchCtx, repoPath, upstream, branch)
	if err != nil {
		m.Logger.Warn("sub-repo upstream sync failed; using local main", "space", spaceID, "repo", alias, "err", redactToken(err.Error(), m.GitToken))
		return head, nil
	}
	newHead, _, err := advanceWorkerMain(ctx, repoPath, head, fetched, seed)
	if err != nil {
		return head, nil
	}
	return newHead, nil
}

// SubRepoArchiveTar returns a tar archive of the sub-repo tree at commit for mounting into /workspace/<alias>/.
func (m *Manager) SubRepoArchiveTar(ctx context.Context, spaceID, alias, commit string) ([]byte, error) {
	repoPath, err := m.SubRepoPath(spaceID, alias)
	if err != nil {
		return nil, err
	}
	if !isCommitID(commit) {
		return nil, fmt.Errorf("invalid commit id for %s/%s: %q", spaceID, alias, commit)
	}
	return runGit(ctx, "", nil, "--git-dir", repoPath, "archive", "--format=tar", commit)
}

// ListSubRepoCommitFiles lists tracked files in an attached sub-repo at commit, prefixed with "<alias>/".
func (m *Manager) ListSubRepoCommitFiles(ctx context.Context, spaceID, alias, commit string) ([]TrackedFile, error) {
	repoPath, err := m.SubRepoPath(spaceID, alias)
	if err != nil {
		return nil, err
	}
	if !isCommitID(commit) {
		return nil, fmt.Errorf("invalid commit id for %s/%s: %q", spaceID, alias, commit)
	}
	out, err := runGit(ctx, "", nil, "--git-dir", repoPath, "ls-tree", "-r", "-l", "-z", commit)
	if err != nil {
		return nil, err
	}
	files := ParseTrackedFiles(string(out))
	for i := range files {
		files[i].Path = alias + "/" + files[i].Path
	}
	return files, nil
}

// ReadSubRepoCommitPaths reads selected relative paths from an attached sub-repo at commit.
func (m *Manager) ReadSubRepoCommitPaths(ctx context.Context, spaceID, alias, commit string, relPaths []string) (map[string]string, error) {
	if len(relPaths) == 0 {
		return nil, nil
	}
	repoPath, err := m.SubRepoPath(spaceID, alias)
	if err != nil {
		return nil, err
	}
	if !isCommitID(commit) {
		return nil, fmt.Errorf("invalid commit id for %s/%s: %q", spaceID, alias, commit)
	}
	return m.readFilesAt(ctx, repoPath, commit, relPaths, nil)
}

// PartitionChangeByRepos splits workspace paths into Space-root paths and per-repo paths
// (stripping the "<alias>/" prefix for files belonging to an attached repository).
func PartitionChangeByRepos(repos []brain.ProjectRepo, files map[string]string, deleted []string) (
	spaceFiles map[string]string,
	spaceDeleted []string,
	repoFiles map[string]map[string]string,
	repoDeleted map[string][]string,
) {
	aliases := make(map[string]bool, len(repos))
	for _, r := range repos {
		a := brain.NormalizeRepoAlias(r.Name, r.URL)
		aliases[a] = true
	}
	spaceFiles = make(map[string]string)
	repoFiles = make(map[string]map[string]string)
	repoDeleted = make(map[string][]string)

	matchAlias := func(raw string) (alias, rel string, ok bool) {
		clean := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "./")
		head, rest, found := strings.Cut(clean, "/")
		if !found || rest == "" || !aliases[head] {
			return "", clean, false
		}
		return head, rest, true
	}

	for raw, body := range files {
		if alias, rel, ok := matchAlias(raw); ok {
			if repoFiles[alias] == nil {
				repoFiles[alias] = make(map[string]string)
			}
			repoFiles[alias][rel] = body
		} else {
			spaceFiles[raw] = body
		}
	}
	for _, raw := range deleted {
		if alias, rel, ok := matchAlias(raw); ok {
			repoDeleted[alias] = append(repoDeleted[alias], rel)
		} else {
			spaceDeleted = append(spaceDeleted, raw)
		}
	}
	return spaceFiles, spaceDeleted, repoFiles, repoDeleted
}

// SyncSpaceRepo fast-forwards one attached repo, all attached repos in a multi-repo Space,
// or the single primary Space repo when repoAlias is empty and the Space is single-repo.
func (m *Manager) SyncSpaceRepo(ctx context.Context, spaceID, repoAlias string) (*SyncResult, error) {
	spaceID = strings.TrimSpace(spaceID)
	repoAlias = strings.TrimSpace(repoAlias)
	repos, isMulti, err := m.SpaceMultiRepos(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	if repoAlias == "" && !isMulti {
		return m.SyncSpace(ctx, spaceID)
	}
	targets := repos
	if repoAlias != "" {
		var matched []brain.ProjectRepo
		for _, r := range repos {
			if strings.EqualFold(r.Name, repoAlias) {
				matched = append(matched, r)
				break
			}
		}
		if len(matched) == 0 {
			return nil, fmt.Errorf("repo %q is not attached to Space %q", repoAlias, spaceID)
		}
		targets = matched
	}

	unlock := m.lockSpace(spaceID)
	defer unlock()

	out := &SyncResult{SpaceID: spaceID, Repos: make([]RepoSyncResult, 0, len(targets))}
	for _, r := range targets {
		res := RepoSyncResult{Repo: r.Name, Remote: r.URL}
		repoPath, perr := m.SubRepoPath(spaceID, r.Name)
		if perr != nil {
			res.Error = perr.Error()
			out.Repos = append(out.Repos, res)
			continue
		}
		if _, err := m.ensureSubRepoUnlocked(ctx, spaceID, r.Name, repoPath); err != nil {
			res.Error = err.Error()
			out.Repos = append(out.Repos, res)
			continue
		}
		head, err := m.headCommitUnlocked(ctx, repoPath)
		if err != nil {
			res.Error = err.Error()
			out.Repos = append(out.Repos, res)
			continue
		}
		res.Commit = head
		fetched, err := m.fetchUpstreamMain(ctx, repoPath, r.URL)
		if err != nil {
			res.Error = err.Error()
			out.Repos = append(out.Repos, res)
			continue
		}
		if fetched != "" && fetched != head {
			if _, ancErr := runGit(ctx, "", nil, "--git-dir", repoPath, "merge-base", "--is-ancestor", head, fetched); ancErr != nil {
				if !isSyntheticSeedCommit(ctx, repoPath, spaceID+"/"+r.Name, head) {
					res.Error = fmt.Sprintf("local main %s diverged from upstream %s", head, fetched)
					out.Repos = append(out.Repos, res)
					continue
				}
			}
			if _, uerr := runGit(ctx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", fetched, head); uerr != nil {
				res.Error = uerr.Error()
				out.Repos = append(out.Repos, res)
				continue
			}
			res.Commit, res.Updated = fetched, true
			out.Updated = true
		}
		if len(targets) == 1 {
			out.Commit, out.Remote = res.Commit, res.Remote
		}
		out.Repos = append(out.Repos, res)
	}
	if len(targets) == 1 && out.Repos[0].Error != "" {
		return nil, fmt.Errorf("sync %s/%s: %s", spaceID, targets[0].Name, out.Repos[0].Error)
	}
	return out, nil
}

// PushSpaceRepo pushes one attached repo, all attached repos in a multi-repo Space,
// or the single primary Space repo when repoAlias is empty and the Space is single-repo.
func (m *Manager) PushSpaceRepo(ctx context.Context, spaceID, repoAlias string) (*PushResult, error) {
	spaceID = strings.TrimSpace(spaceID)
	repoAlias = strings.TrimSpace(repoAlias)
	repos, isMulti, err := m.SpaceMultiRepos(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	if repoAlias == "" && !isMulti {
		return m.PushSpace(ctx, spaceID)
	}
	proj, err := m.Store.GetProject(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	targets := repos
	if repoAlias != "" {
		var matched []brain.ProjectRepo
		for _, r := range repos {
			if strings.EqualFold(r.Name, repoAlias) {
				matched = append(matched, r)
				break
			}
		}
		if len(matched) == 0 {
			return nil, fmt.Errorf("repo %q is not attached to Space %q", repoAlias, spaceID)
		}
		targets = matched
	}

	unlock := m.lockSpace(spaceID)
	defer unlock()

	out := &PushResult{SpaceID: spaceID, Repos: make([]RepoPushResult, 0, len(targets))}
	for _, r := range targets {
		res := RepoPushResult{Repo: r.Name, Remote: r.URL}
		repoPath, perr := m.SubRepoPath(spaceID, r.Name)
		if perr != nil {
			res.Error = perr.Error()
			out.Repos = append(out.Repos, res)
			continue
		}
		if _, err := m.ensureSubRepoUnlocked(ctx, spaceID, r.Name, repoPath); err != nil {
			res.Error = err.Error()
			out.Repos = append(out.Repos, res)
			continue
		}
		head, err := m.headCommitUnlocked(ctx, repoPath)
		if err != nil {
			res.Error = err.Error()
			out.Repos = append(out.Repos, res)
			continue
		}
		res.Commit = head
		if isSyntheticSeedCommit(ctx, repoPath, spaceID+"/"+r.Name, head) {
			out.Repos = append(out.Repos, res)
			continue
		}
		if len(proj.DeliveryExcludePaths) > 0 {
			outgoing, oerr := m.outgoingChangedFiles(ctx, repoPath, r.URL, head)
			if oerr != nil {
				res.Error = oerr.Error()
				out.Repos = append(out.Repos, res)
				continue
			}
			if blocked := excludedOutgoingPaths(proj.DeliveryExcludePaths, outgoing); len(blocked) > 0 {
				res.Error = fmt.Sprintf("blocked by exclude paths: %s", strings.Join(blocked, ", "))
				out.Repos = append(out.Repos, res)
				continue
			}
		}
		if err := m.mirrorPushMain(ctx, repoPath, r.URL, head); err != nil {
			res.Error = redactToken(err.Error(), m.GitToken)
			out.Repos = append(out.Repos, res)
			continue
		}
		res.Pushed = true
		out.Pushed = true
		if len(targets) == 1 {
			out.Commit, out.Remote = res.Commit, res.Remote
		}
		out.Repos = append(out.Repos, res)
	}
	if len(targets) == 1 && out.Repos[0].Error != "" {
		return nil, fmt.Errorf("push %s/%s: %s", spaceID, targets[0].Name, out.Repos[0].Error)
	}
	return out, nil
}

// TagSpaceRepo pushes main and an annotated tag on one attached repo (or primary repo for single-repo Space).
func (m *Manager) TagSpaceRepo(ctx context.Context, spaceID, repoAlias, tag, message string) (*TagResult, error) {
	spaceID = strings.TrimSpace(spaceID)
	repoAlias = strings.TrimSpace(repoAlias)
	repos, isMulti, err := m.SpaceMultiRepos(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	if repoAlias == "" && !isMulti {
		return m.TagSpace(ctx, spaceID, tag, message)
	}
	if repoAlias == "" && len(repos) > 1 {
		return nil, fmt.Errorf("Space %q has multiple repositories; specify repo alias to tag", spaceID)
	}
	if repoAlias == "" && len(repos) == 1 {
		repoAlias = repos[0].Name
	}
	if !ValidVersionTag(tag) {
		return nil, fmt.Errorf("invalid version tag %q, expected a version such as v1.2.3", tag)
	}
	var target *brain.ProjectRepo
	for i := range repos {
		if strings.EqualFold(repos[i].Name, repoAlias) {
			target = &repos[i]
			break
		}
	}
	if target == nil {
		return nil, fmt.Errorf("repo %q is not attached to Space %q", repoAlias, spaceID)
	}
	msg := strings.TrimSpace(message)
	if msg == "" {
		msg = tag
	}
	repoPath, err := m.SubRepoPath(spaceID, target.Name)
	if err != nil {
		return nil, err
	}
	unlock := m.lockSpace(spaceID)
	defer unlock()
	if _, err := m.ensureSubRepoUnlocked(ctx, spaceID, target.Name, repoPath); err != nil {
		return nil, err
	}
	head, err := m.headCommitUnlocked(ctx, repoPath)
	if err != nil {
		return nil, err
	}
	if err := m.mirrorPushMain(ctx, repoPath, target.URL, head); err != nil {
		return nil, fmt.Errorf("push %s/%s to remote: %s", spaceID, target.Name, redactToken(err.Error(), m.GitToken))
	}
	identity := m.resolveGitIdentity(ctx, spaceID)
	if _, err := runGitWithIdentity(ctx, "", identity, nil, "--git-dir", repoPath, "tag", "-a", "-f", tag, "-m", msg, head); err != nil {
		return nil, fmt.Errorf("create tag %s: %s", tag, redactToken(err.Error(), m.GitToken))
	}
	if err := m.pushUpstreamTag(ctx, repoPath, target.URL, tag); err != nil {
		return nil, err
	}
	return &TagResult{SpaceID: spaceID, Repo: target.Name, Tag: tag, Commit: head, Remote: target.URL, Pushed: true}, nil
}
