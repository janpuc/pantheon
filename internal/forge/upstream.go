package forge

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/codemode"
)

// PinWorkerBase advances a Space mirror only from its seed or along a fast-forward.
// When the Space configures an upstream repository it syncs that remote before pinning main.
func (m *Manager) PinWorkerBase(ctx context.Context, spaceID, pinned, upstream, branch string) (commit string, seed bool, err error) {
	repo, err := m.RepoPath(spaceID)
	if err != nil {
		return "", false, err
	}
	unlock := m.lockSpace(spaceID)
	defer unlock()

	if _, err := m.ensureRepoUnlocked(ctx, spaceID, repo); err != nil {
		return "", false, err
	}
	upstream, branch = strings.TrimSpace(upstream), strings.TrimSpace(branch)
	if upstream == "" && pinned == "" && m.Store != nil {
		if project, perr := m.Store.GetProject(ctx, spaceID); perr == nil && project != nil {
			upstream = strings.TrimSpace(project.MirrorURL())
			if branch == "" {
				branch = strings.TrimSpace(project.DefaultBranch)
			}
		}
	}
	head := pinned
	if head == "" {
		head, err = m.headCommitUnlocked(ctx, repo)
		if err != nil {
			return "", false, err
		}
	} else if !isCommitID(head) {
		return "", false, errors.New("Invalid Forge base commit")
	}
	seed, err = isSeedCommit(ctx, repo, spaceID, head)
	if err != nil || upstream == "" || pinned != "" {
		return head, seed, err
	}

	fetchCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	fetched, err := m.fetchWorkerUpstream(fetchCtx, repo, upstream, branch)
	if err != nil {
		m.Logger.Warn("forge upstream sync failed; using local main", "space", spaceID, "upstream", upstream, "err", redactToken(err.Error(), m.GitToken))
		return head, seed, nil
	}
	newHead, newSeed, err := advanceWorkerMain(ctx, repo, head, fetched, seed)
	if err != nil {
		return head, seed, err
	}
	if newHead != head && m.Store != nil {
		if _, ierr := m.IndexSpaceSymbols(ctx, spaceID); ierr != nil {
			m.Logger.Warn("replace space symbols after upstream sync failed", "space", spaceID, "commit", newHead, "err", ierr)
		}
	}
	return newHead, newSeed, nil
}

func isSeedCommit(ctx context.Context, repo, spaceID, commit string) (bool, error) {
	out, err := runGit(ctx, "", nil, "--git-dir", repo, "log", "-1", "--format=%P%n%s", commit)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(string(out)) != "Initialize space "+spaceID {
		return false, nil
	}
	tree, err := runGit(ctx, "", nil, "--git-dir", repo, "ls-tree", "-r", "--name-only", commit)
	if err != nil || string(tree) != "README.md\n" {
		return false, err
	}
	data, err := runGit(ctx, "", nil, "--git-dir", repo, "show", commit+":README.md")
	return string(data) == "# "+spaceID+"\n", err
}

func (m *Manager) fetchWorkerUpstream(ctx context.Context, repo, upstream, branch string) (string, error) {
	if branch == "" {
		branch = "main"
	}
	ref := "refs/heads/" + branch
	if _, err := runGit(ctx, "", nil, "check-ref-format", ref); err != nil {
		return "", errors.New("Invalid upstream branch")
	}
	var err error
	if m.MirrorEndpoint != nil {
		var remote string
		remote, err = m.MirrorEndpoint(ctx, upstream)
		if err != nil {
			return "", err
		}
		_, err = runGit(ctx, "", nil, "--git-dir", repo, "fetch", "--no-tags", "--no-recurse-submodules", "--", remote, ref)
	} else {
		var u *url.URL
		var pin string
		u, pin, err = pinnedHTTPSRemote(ctx, upstream)
		if err != nil {
			return "", err
		}
		if m.GitToken != "" && strings.EqualFold(u.Host, "github.com") {
			u.User = url.UserPassword("x-access-token", m.GitToken)
		}
		_, err = runGit(ctx, "", nil, "--git-dir", repo, "-c", pin, "-c", "http.proxy=", "-c", "http.followRedirects=false",
			"-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "fetch", "--no-tags", "--no-recurse-submodules", "--", u.String(), ref)
	}
	if err != nil {
		return "", errors.New("The Forge mirror could not fetch the configured upstream branch")
	}
	out, err := runGit(ctx, "", nil, "--git-dir", repo, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	return strings.TrimSpace(string(out)), err
}

func pinnedHTTPSRemote(ctx context.Context, upstream string) (*url.URL, string, error) {
	u, err := url.Parse(upstream)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, "", errors.New("The Forge mirror requires a public HTTPS repository URL without credentials")
	}
	host := u.Hostname()
	ips, err := codemode.ResolvePublicIPs(ctx, host)
	if err != nil {
		return nil, "", errors.New("The Forge mirror could not resolve a public upstream")
	}
	cfg, err := runGit(ctx, "", nil, "help", "--config")
	if err != nil || !strings.Contains(string(cfg), "http.curloptResolve") {
		return nil, "", errors.New("The installed Git cannot pin the upstream address")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	addresses := make([]string, 0, len(ips))
	for _, ip := range ips {
		addr := ip.String()
		if ip.To4() == nil {
			addr = "[" + addr + "]"
		}
		addresses = append(addresses, addr)
	}
	return u, fmt.Sprintf("http.curloptResolve=%s:%s:%s", host, port, strings.Join(addresses, ",")), nil
}

func advanceWorkerMain(ctx context.Context, repo, head, fetched string, seed bool) (string, bool, error) {
	if fetched == head {
		return head, seed, nil
	}
	if !seed {
		if _, err := runGit(ctx, "", nil, "--git-dir", repo, "merge-base", "--is-ancestor", head, fetched); err != nil {
			// A locally advanced or divergent Forge main is the source of truth.
			return head, false, nil
		}
	}
	_, err := runGit(ctx, "", nil, "--git-dir", repo, "update-ref", "refs/heads/main", fetched, head)
	return fetched, false, err
}
