package forge

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
)

// LandResult summarizes an atomic Forge change landing onto refs/heads/main.
type LandResult struct {
	Change         *brain.ForgeChange `json:"change"`
	SymbolsIndexed int                `json:"symbols_indexed"`
	Mirrored       bool               `json:"mirrored"`
	MirrorError    string             `json:"mirror_error,omitempty"`
}

// LandChange atomically lands a ForgeChange onto refs/heads/main of the Space's
// native bare repository, refreshes Space symbols, and performs a best-effort
// mirror push if the Space configures an HTTPS RepoURL.
func (m *Manager) LandChange(ctx context.Context, changeID string) (*LandResult, error) {
	actor := codemode.ChangeActorFromContext(ctx)
	if actor == "" {
		actor = "user"
	}
	return m.landChange(ctx, changeID, actor, "", "")
}

// LandChangeAs lands a change with an explicit actor. Only human and jan actors
// may land changes that touch RSI protected paths.
func (m *Manager) LandChangeAs(ctx context.Context, changeID, actor string) (*LandResult, error) {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "user"
	}
	return m.landChange(ctx, changeID, actor, "", "")
}

// AutoLandChange uses the same publication checks and branch transition as manual landing.
func (m *Manager) AutoLandChange(ctx context.Context, changeID, repairOf, repairBase string) (*LandResult, error) {
	return m.landChange(ctx, changeID, "pantheon", repairOf, repairBase)
}

// DefaultRSIProtectedPaths are the sealed self-evolution files that automated RSI delivery may never edit or delete.
var DefaultRSIProtectedPaths = []string{
	"internal/router/guard.go",
	"internal/workflow/delivery.go",
	"internal/workflow/advisor.go",
}

func cleanProtectedRepoPath(filePath string) string {
	clean := strings.TrimSpace(strings.ReplaceAll(filePath, "\\", "/"))
	clean = strings.TrimPrefix(clean, "./")
	return path.Clean(clean)
}

// MatchesRSIProtectedPath reports whether filePath is one of the sealed RSI self-evolution paths.
func MatchesRSIProtectedPath(filePath string) bool {
	clean := cleanProtectedRepoPath(filePath)
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	for _, protected := range DefaultRSIProtectedPaths {
		target := cleanProtectedRepoPath(protected)
		if clean == target || strings.HasPrefix(clean, target+"/") {
			return true
		}
	}
	return false
}

// RSIProtectedChangedPaths returns the protected paths touched by a ForgeChange.
func RSIProtectedChangedPaths(ch *brain.ForgeChange) []string {
	if ch == nil {
		return nil
	}
	seen := map[string]bool{}
	var matched []string
	check := func(name string) {
		clean := cleanProtectedRepoPath(name)
		if clean == "" || seen[clean] || !MatchesRSIProtectedPath(clean) {
			return
		}
		seen[clean] = true
		matched = append(matched, clean)
	}
	for name := range ch.Files {
		check(name)
	}
	for _, name := range ch.DeletedFiles {
		check(name)
	}
	sort.Strings(matched)
	return matched
}

func humanProtectedLandActor(actor string) bool {
	switch strings.ToLower(strings.TrimSpace(actor)) {
	case "human", "jan":
		return true
	default:
		return false
	}
}

func humanStatusActor(actor string) bool {
	switch strings.ToLower(strings.TrimSpace(actor)) {
	case "human", "jan", "user":
		return true
	default:
		return false
	}
}

func (m *Manager) enforceRSILandLock(ctx context.Context, ch *brain.ForgeChange, actor string) error {
	if humanProtectedLandActor(actor) {
		return nil
	}
	matched := RSIProtectedChangedPaths(ch)
	if len(matched) == 0 {
		return nil
	}
	reason := "RSI protected path lock blocked landing: " + strings.Join(matched, ", ")
	prev := ch.Status
	now := time.Now().UTC()
	failed := *ch
	failed.PrevStatus = prev
	failed.Status = brain.ForgeStatusFailed
	failed.StatusReason = reason
	failed.StatusActor = actor
	failed.StatusChangedAt = &now
	if err := m.Store.SaveForgeChange(ctx, &failed, prev); err != nil {
		return fmt.Errorf("mark blocked landing failed: %w", err)
	}
	*ch = failed
	return fmt.Errorf("%s: %w", reason, brain.ErrStateChanged)
}

func (m *Manager) landChange(ctx context.Context, changeID, actor, repairOf, repairBase string) (*LandResult, error) {
	if m.Store == nil {
		return nil, errors.New("forge store is not configured")
	}
	ch, err := m.Store.GetForgeChange(ctx, changeID)
	if err != nil {
		return nil, err
	}
	repoPath, err := m.RepoPath(ch.SpaceID)
	if err != nil {
		return nil, err
	}

	unlock := m.lockSpace(ch.SpaceID)
	defer unlock()
	var symbolsIndexed int
	landErr := func() error {
		ch, err = m.Store.GetForgeChange(ctx, ch.ID)
		if err != nil {
			return err
		}
		if actor == "pantheon" && ch.Status == brain.ForgeStatusLanded && ch.StatusActor == actor {
			return nil
		}
		if err := validateLand(ch); err != nil {
			return err
		}
		if err := m.enforceRSILandLock(ctx, ch, actor); err != nil {
			return err
		}
		if repairOf != "" {
			original, err := m.Store.GetForgeChange(ctx, repairOf)
			if err != nil {
				return err
			}
			if original.SpaceID != ch.SpaceID || original.Status != brain.ForgeStatusLanded || original.PostLandOpID != repairBase {
				return fmt.Errorf("The original delivery is no longer landed: %w", brain.ErrStateChanged)
			}
		}

		if _, err := m.ensureRepoUnlocked(ctx, ch.SpaceID, repoPath); err != nil {
			return err
		}
		preOpID, err := m.headCommitUnlocked(ctx, repoPath)
		if err != nil {
			return fmt.Errorf("read pre-land head: %w", err)
		}

		identity := m.resolveGitIdentity(ctx, ch.SpaceID)
		multiRepos, isMulti, _ := m.SpaceMultiRepos(ctx, ch.SpaceID)
		var postOpID string
		var repoOps map[string]brain.ForgeRepoOp
		var repoPaths map[string]string

		if isMulti && len(multiRepos) > 0 && (len(ch.Files) > 0 || len(ch.DeletedFiles) > 0) {
			spaceFiles, spaceDeleted, repoFiles, repoDeleted := PartitionChangeByRepos(multiRepos, ch.Files, ch.DeletedFiles)
			touchedAliases := make([]string, 0, len(repoFiles)+len(repoDeleted))
			seenAlias := map[string]bool{}
			for a := range repoFiles {
				if !seenAlias[a] {
					seenAlias[a] = true
					touchedAliases = append(touchedAliases, a)
				}
			}
			for a := range repoDeleted {
				if !seenAlias[a] {
					seenAlias[a] = true
					touchedAliases = append(touchedAliases, a)
				}
			}
			sort.Strings(touchedAliases)

			postOpID = preOpID
			if len(spaceFiles)+len(spaceDeleted) > 0 {
				spaceCh := *ch
				spaceCh.Files = spaceFiles
				spaceCh.DeletedFiles = spaceDeleted
				postOpID, err = commitChangeToMain(ctx, repoPath, preOpID, &spaceCh, identity)
				if err != nil {
					return err
				}
			}

			repoOps = make(map[string]brain.ForgeRepoOp, len(touchedAliases))
			repoPaths = make(map[string]string, len(touchedAliases))
			rollbackAll := func() {
				fixCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer stop()
				for alias, op := range repoOps {
					if p := repoPaths[alias]; p != "" && op.PreOpID != "" && op.PostOpID != "" && op.PreOpID != op.PostOpID {
						_, _ = runGit(fixCtx, "", nil, "--git-dir", p, "update-ref", "refs/heads/main", op.PreOpID, op.PostOpID)
					}
				}
				if postOpID != preOpID {
					_, _ = runGit(fixCtx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", preOpID, postOpID)
				}
			}
			for _, alias := range touchedAliases {
				subPath, perr := m.SubRepoPath(ch.SpaceID, alias)
				if perr != nil {
					rollbackAll()
					return perr
				}
				if _, eerr := m.ensureSubRepoUnlocked(ctx, ch.SpaceID, alias, subPath); eerr != nil {
					rollbackAll()
					return eerr
				}
				subPre, herr := m.headCommitUnlocked(ctx, subPath)
				if herr != nil {
					rollbackAll()
					return fmt.Errorf("read pre-land head for %s/%s: %w", ch.SpaceID, alias, herr)
				}
				subCh := *ch
				subCh.ParentIDs = nil // ParentIDs tracks Space main, not sub-repo main.
				subCh.Files = repoFiles[alias]
				subCh.DeletedFiles = repoDeleted[alias]
				subPost, cerr := commitChangeToMain(ctx, subPath, subPre, &subCh, identity)
				if cerr != nil {
					rollbackAll()
					return fmt.Errorf("land %s/%s: %w", ch.SpaceID, alias, cerr)
				}
				repoPaths[alias] = subPath
				repoOps[alias] = brain.ForgeRepoOp{PreOpID: subPre, PostOpID: subPost, CommitID: subPost}
			}
		} else {
			postOpID, err = commitChangeToMain(ctx, repoPath, preOpID, ch, identity)
			if err != nil {
				return err
			}
		}

		ch.CommitID = postOpID
		ch.PreLandOpID = preOpID
		ch.PostLandOpID = postOpID
		ch.RepoOps = repoOps
		now := time.Now().UTC()
		ch.Status, ch.StatusActor, ch.StatusChangedAt = brain.ForgeStatusLanded, actor, &now
		switch {
		case actor == "pantheon":
			ch.StatusReason = "Delivered by Pantheon."
		case humanStatusActor(actor):
			ch.StatusReason = "Landed by you."
		default:
			ch.StatusReason = "Landed by " + actor + "."
		}
		ch.HasConflict = false

		if err := m.persistMainTransition(ctx, repoPath, ch, brain.ForgeStatusReady, preOpID, postOpID); err != nil {
			fixCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer stop()
			for alias, op := range repoOps {
				if p := repoPaths[alias]; p != "" && op.PreOpID != "" && op.PostOpID != "" && op.PreOpID != op.PostOpID {
					_, _ = runGit(fixCtx, "", nil, "--git-dir", p, "update-ref", "refs/heads/main", op.PreOpID, op.PostOpID)
				}
			}
			return fmt.Errorf("persist landed change: %w", err)
		}

		files, err := m.readHeadFilesUnlocked(ctx, repoPath)
		if err != nil {
			m.Logger.Warn("read head files for symbol indexing failed", "space", ch.SpaceID, "err", err)
		} else {
			syms := IndexFiles(ch.SpaceID, files)
			if err := m.Store.ReplaceSpaceSymbols(ctx, ch.SpaceID, syms); err != nil {
				m.Logger.Warn("replace space symbols after land failed", "space", ch.SpaceID, "err", err)
			} else {
				symbolsIndexed = len(syms)
			}
		}
		return nil
	}()
	if landErr != nil {
		return nil, landErr
	}

	res := &LandResult{
		Change:         ch,
		SymbolsIndexed: symbolsIndexed,
	}
	_, _ = m.Store.ResolveTasksForForgeChange(ctx, ch.SpaceID, ch.RunID, "landed")

	// Auto-mirror to remote only when the Space explicitly uses publish or deploy delivery.
	// Ordinary land/auto Spaces accumulate verified commits locally on main until PushSpace is called.
	if proj, err := m.Store.GetProject(ctx, ch.SpaceID); err == nil && proj != nil {
		multiRepos, isMulti, _ := m.SpaceMultiRepos(ctx, ch.SpaceID)
		if isMulti && len(ch.RepoOps) > 0 {
			mode := proj.Delivery.Effective(true)
			if mode == brain.DeliveryPublish || mode == brain.DeliveryDeploy {
				byAlias := make(map[string]brain.ProjectRepo, len(multiRepos))
				for _, r := range multiRepos {
					byAlias[r.Name] = r
				}
				var errs []string
				pushedAny := false
				for alias, op := range ch.RepoOps {
					r, ok := byAlias[alias]
					if !ok || !strings.HasPrefix(r.URL, "https://") || op.PostOpID == "" {
						continue
					}
					subPath, perr := m.SubRepoPath(ch.SpaceID, alias)
					if perr != nil {
						errs = append(errs, alias+": "+perr.Error())
						continue
					}
					if err := m.mirrorPushMain(ctx, subPath, r.URL, op.PostOpID); err != nil {
						errs = append(errs, alias+": "+redactToken(err.Error(), m.GitToken))
					} else {
						pushedAny = true
					}
				}
				if len(errs) > 0 {
					res.MirrorError = strings.Join(errs, "; ")
					m.Logger.Warn("forge multi-repo mirror push failed", "space", ch.SpaceID, "err", res.MirrorError)
				} else if pushedAny {
					res.Mirrored = true
				}
			}
		} else {
			rawURL := strings.TrimSpace(proj.MirrorURL())
			mode := proj.Delivery.Effective(strings.HasPrefix(rawURL, "https://"))
			if (mode == brain.DeliveryPublish || mode == brain.DeliveryDeploy) && strings.HasPrefix(rawURL, "https://") {
				if err := m.mirrorPushMain(ctx, repoPath, rawURL, ch.PostLandOpID); err != nil {
					res.MirrorError = redactToken(err.Error(), m.GitToken)
					m.Logger.Warn("forge mirror push failed", "space", ch.SpaceID, "err", res.MirrorError)
				} else {
					res.Mirrored = true
				}
			}
		}
	}

	if humanStatusActor(actor) {
		m.postManualChangeCard(ctx, ch, "delivered", ch.PostLandOpID, res.MirrorError)
	}
	return res, nil
}

// PushResult summarizes an explicit push of a Space's main branch to its upstream remote.
type PushResult struct {
	SpaceID string           `json:"space_id"`
	Commit  string           `json:"commit,omitempty"`
	Remote  string           `json:"remote,omitempty"`
	Pushed  bool             `json:"pushed"`
	Repos   []RepoPushResult `json:"repos,omitempty"`
}

// PushSpace pushes the Space's current main HEAD to its configured upstream Git remote.
// The Space lock is held from reading HEAD through the exclude check and the push so
// nothing can land between the check and the push.
func (m *Manager) PushSpace(ctx context.Context, spaceID string) (*PushResult, error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return nil, fmt.Errorf("space_id is required")
	}
	proj, err := m.Store.GetProject(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	rawURL := strings.TrimSpace(proj.MirrorURL())
	if !strings.HasPrefix(rawURL, "https://") {
		return nil, fmt.Errorf("Space %q has no HTTPS upstream repo_url to push to", spaceID)
	}
	repoPath, err := m.EnsureRepo(ctx, spaceID)
	if err != nil {
		return nil, err
	}

	unlock := m.lockSpace(spaceID)
	defer unlock()

	head, err := m.headCommitUnlocked(ctx, repoPath)
	if err != nil {
		return nil, fmt.Errorf("read HEAD commit: %w", err)
	}
	if len(proj.DeliveryExcludePaths) > 0 {
		outgoing, err := m.outgoingChangedFiles(ctx, repoPath, rawURL, head)
		if err != nil {
			return nil, err
		}
		if blocked := excludedOutgoingPaths(proj.DeliveryExcludePaths, outgoing); len(blocked) > 0 {
			return nil, fmt.Errorf("push %s blocked by delivery exclude paths: %s", spaceID, strings.Join(blocked, ", "))
		}
	}
	if err := m.mirrorPushMain(ctx, repoPath, rawURL, head); err != nil {
		return nil, fmt.Errorf("push %s to remote: %s", spaceID, redactToken(err.Error(), m.GitToken))
	}
	return &PushResult{SpaceID: spaceID, Commit: head, Remote: rawURL, Pushed: true}, nil
}

// SyncResult summarizes a fast-forward of the Space's local main from its upstream remote.
type SyncResult struct {
	SpaceID string           `json:"space_id"`
	Commit  string           `json:"commit,omitempty"`
	Remote  string           `json:"remote,omitempty"`
	Updated bool             `json:"updated"`
	Repos   []RepoSyncResult `json:"repos,omitempty"`
}

// SyncSpace fast-forwards the Space's local main to the upstream main and reports
// whether it moved. A local main that diverged from upstream is reported instead of
// overwritten so that unpushed local commits are never lost.
func (m *Manager) SyncSpace(ctx context.Context, spaceID string) (*SyncResult, error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return nil, fmt.Errorf("space_id is required")
	}
	proj, err := m.Store.GetProject(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	rawURL := strings.TrimSpace(proj.MirrorURL())
	if !strings.HasPrefix(rawURL, "https://") {
		return nil, fmt.Errorf("Space %q has no HTTPS upstream repo_url to sync from", spaceID)
	}
	repoPath, err := m.EnsureRepo(ctx, spaceID)
	if err != nil {
		return nil, err
	}

	unlock := m.lockSpace(spaceID)
	defer unlock()

	head, err := m.headCommitUnlocked(ctx, repoPath)
	if err != nil {
		return nil, fmt.Errorf("read HEAD commit: %w", err)
	}
	fetched, err := m.fetchUpstreamMain(ctx, repoPath, rawURL)
	if err != nil {
		return nil, err
	}
	res := &SyncResult{SpaceID: spaceID, Commit: head, Remote: rawURL}
	if fetched == "" || fetched == head {
		return res, nil
	}
	if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "merge-base", "--is-ancestor", head, fetched); err != nil {
		// A Space that was just initialized only holds the synthetic seed commit, so
		// nothing local can be lost by replacing main with the upstream history.
		if !isSyntheticSeedCommit(ctx, repoPath, spaceID, head) {
			return nil, fmt.Errorf("local main %s of Space %q diverged from upstream main %s and holds commits that were never pushed, so sync stopped without moving main", head, spaceID, fetched)
		}
	}
	if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", fetched, head); err != nil {
		return nil, fmt.Errorf("fast-forward main to %s: %w", fetched, err)
	}
	res.Commit, res.Updated = fetched, true
	return res, nil
}

// isSyntheticSeedCommit reports whether commit is the root commit that seedMainBranch
// created when the Space repository was initialized, which carries no user work.
func isSyntheticSeedCommit(ctx context.Context, repoPath, spaceID, commit string) bool {
	commit = strings.TrimSpace(commit)
	if commit == "" {
		return false
	}
	parents, err := runGit(ctx, "", nil, "--git-dir", repoPath, "rev-list", "--parents", "-n", "1", commit)
	if err != nil {
		return false
	}
	if fields := strings.Fields(string(parents)); len(fields) != 1 {
		return false
	}
	body, err := runGit(ctx, "", nil, "--git-dir", repoPath, "log", "-1", "--format=%B", commit)
	if err != nil {
		return false
	}
	if strings.Contains(string(body), "Pantheon-Seed: true") {
		return true
	}
	author, err := runGit(ctx, "", nil, "--git-dir", repoPath, "log", "-1", "--format=%ae", commit)
	if err != nil || strings.TrimSpace(string(author)) != defaultForgeAuthorEmail {
		return false
	}
	subject, err := runGit(ctx, "", nil, "--git-dir", repoPath, "log", "-1", "--format=%s", commit)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(subject)) == "Initialize space "+spaceID
}

// fetchUpstreamMain fetches upstream main into FETCH_HEAD and returns the fetched commit.
func (m *Manager) fetchUpstreamMain(ctx context.Context, repoPath, rawURL string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	remote, args, err := m.mirrorRemoteArgs(ctx, repoPath, rawURL)
	if err != nil {
		return "", err
	}
	fetchArgs := append(append([]string(nil), args...), "fetch", "--no-tags", "--quiet", "--", remote, "refs/heads/main")
	if _, err := runGit(ctx, "", nil, fetchArgs...); err != nil {
		return "", fmt.Errorf("fetch upstream main: %s", redactToken(err.Error(), m.GitToken))
	}
	out, err := runGit(ctx, "", nil, "--git-dir", repoPath, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", fmt.Errorf("read fetched upstream main: %s", redactToken(err.Error(), m.GitToken))
	}
	return strings.TrimSpace(string(out)), nil
}

// TagResult summarizes a version tag created on the Space's main commit and pushed upstream.
type TagResult struct {
	SpaceID string `json:"space_id"`
	Repo    string `json:"repo,omitempty"`
	Tag     string `json:"tag"`
	Commit  string `json:"commit"`
	Remote  string `json:"remote"`
	Pushed  bool   `json:"pushed"`
}

var versionTagPattern = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

// ValidVersionTag reports whether tag is a release version such as v1.2.3 or 1.2.3-rc.1.
func ValidVersionTag(tag string) bool {
	if tag == "" || tag != strings.TrimSpace(tag) || len(tag) > 128 || strings.Contains(tag, "..") {
		return false
	}
	return versionTagPattern.MatchString(tag)
}

// TagSpace pushes the Space's current main to its upstream remote, then creates and
// pushes an annotated version tag on that commit. The Space lock is held from reading
// HEAD through the exclude check, the main push and the tag push.
func (m *Manager) TagSpace(ctx context.Context, spaceID, tag, message string) (*TagResult, error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return nil, fmt.Errorf("space_id is required")
	}
	if !ValidVersionTag(tag) {
		return nil, fmt.Errorf("invalid version tag %q, expected a version such as v1.2.3", tag)
	}
	msg := strings.TrimSpace(message)
	if msg == "" {
		msg = tag
	}
	proj, err := m.Store.GetProject(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	rawURL := strings.TrimSpace(proj.MirrorURL())
	if !strings.HasPrefix(rawURL, "https://") {
		return nil, fmt.Errorf("Space %q has no HTTPS upstream repo_url to tag", spaceID)
	}
	repoPath, err := m.EnsureRepo(ctx, spaceID)
	if err != nil {
		return nil, err
	}

	unlock := m.lockSpace(spaceID)
	defer unlock()

	head, err := m.headCommitUnlocked(ctx, repoPath)
	if err != nil {
		return nil, fmt.Errorf("read HEAD commit: %w", err)
	}
	if len(proj.DeliveryExcludePaths) > 0 {
		outgoing, err := m.outgoingChangedFiles(ctx, repoPath, rawURL, head)
		if err != nil {
			return nil, err
		}
		if blocked := excludedOutgoingPaths(proj.DeliveryExcludePaths, outgoing); len(blocked) > 0 {
			return nil, fmt.Errorf("tag %s blocked by delivery exclude paths: %s", tag, strings.Join(blocked, ", "))
		}
	}
	if err := m.mirrorPushMain(ctx, repoPath, rawURL, head); err != nil {
		return nil, fmt.Errorf("push %s to remote: %s", spaceID, redactToken(err.Error(), m.GitToken))
	}
	identity := m.resolveGitIdentity(ctx, spaceID)
	if _, err := runGitWithIdentity(ctx, "", identity, nil, "--git-dir", repoPath, "tag", "-a", "-f", tag, "-m", msg, head); err != nil {
		return nil, fmt.Errorf("create tag %s: %s", tag, redactToken(err.Error(), m.GitToken))
	}
	if err := m.pushUpstreamTag(ctx, repoPath, rawURL, tag); err != nil {
		return nil, err
	}
	return &TagResult{SpaceID: spaceID, Tag: tag, Commit: head, Remote: rawURL, Pushed: true}, nil
}

// pushUpstreamTag pushes one local tag without force, so a published release tag is
// never overwritten on the remote.
func (m *Manager) pushUpstreamTag(ctx context.Context, repoPath, rawURL, tag string) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	remote, args, err := m.mirrorRemoteArgs(ctx, repoPath, rawURL)
	if err != nil {
		return err
	}
	ref := "refs/tags/" + tag
	pushArgs := append(append([]string(nil), args...), "push", "--", remote, ref+":"+ref)
	if _, err := runGit(ctx, "", nil, pushArgs...); err != nil {
		return fmt.Errorf("push tag %s: %s", tag, redactToken(err.Error(), m.GitToken))
	}
	return nil
}

func (m *Manager) postManualChangeCard(ctx context.Context, ch *brain.ForgeChange, state, commit, mirrorError string) {
	if ch.RunID == "" {
		return
	}
	run, err := m.Store.GetRun(ctx, ch.RunID)
	if err != nil || run.Origin == nil {
		return
	}
	card := brain.RunCard{RunID: run.ID, SpaceID: ch.SpaceID, State: state}
	card.SetChange(ch)
	if state == "delivered" {
		card.Text, card.DiffStat = "Delivered "+ch.QualifiedDisplayID()+".", ch.DiffStat()
		if mirrorError != "" {
			card.State, card.Reason = "failed", "Delivered locally but could not push to the remote."
			card.Text = card.Reason
		}
	} else {
		card.Text = "Undid " + ch.QualifiedDisplayID() + "."
	}
	if err := m.Store.AppendRunCard(ctx, run.Origin, state+"-"+commit, card); err != nil {
		m.Logger.Warn("could not post change to conversation", "change_id", ch.ID, "err", err)
	}
}

func validateLand(ch *brain.ForgeChange) error {
	if ch.Status != brain.ForgeStatusReady || ch.HasConflict {
		return fmt.Errorf("Only ready changes can land. This change is %s: %w", ch.Status, brain.ErrStateChanged)
	}
	return nil
}

func commitChangeToMain(ctx context.Context, repoPath, preOpID string, ch *brain.ForgeChange, identity brain.GitIdentity) (string, error) {
	// Fast-forward path when change carries no inline file map and its CommitID already exists in bare repo.
	if len(ch.Files) == 0 && len(ch.DeletedFiles) == 0 && strings.TrimSpace(ch.CommitID) != "" {
		commitID := strings.TrimSpace(ch.CommitID)
		if out, err := runGit(ctx, "", nil, "--git-dir", repoPath, "cat-file", "-t", commitID); err == nil && strings.TrimSpace(string(out)) == "commit" {
			if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "merge-base", "--is-ancestor", preOpID, commitID); err == nil {
				changed, err := runGit(ctx, "", nil, "--git-dir", repoPath, "diff", "--name-only", "--no-renames", "--diff-filter=ACMRT", "-z", preOpID, commitID, "--")
				if err != nil {
					return "", err
				}
				for path := range strings.SplitSeq(string(changed), "\x00") {
					if IsProcessFile(path) {
						return "", fmt.Errorf("This change contains a Forge process file and cannot land: %w", brain.ErrStateChanged)
					}
				}
				if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", commitID, preOpID); err != nil {
					return "", fmt.Errorf("fast-forward main to %s: %w", commitID, err)
				}
				return commitID, nil
			}
		}
	}

	files := make(map[string]string, len(ch.Files))
	for raw, content := range ch.Files {
		if IsProcessFile(raw) {
			continue
		}
		rel, ok := ProductPath(raw)
		if !ok {
			return "", fmt.Errorf("invalid file path in forge change: %q", raw)
		}
		if _, exists := files[rel]; exists {
			return "", fmt.Errorf("Two change entries target %q", rel)
		}
		files[rel] = content
	}
	deleted := make(map[string]bool, len(ch.DeletedFiles))
	for _, raw := range ch.DeletedFiles {
		rel, ok := ProductPath(raw)
		if !ok {
			return "", fmt.Errorf("invalid deleted file path in Forge change: %q", raw)
		}
		if _, exists := files[rel]; exists || deleted[rel] {
			return "", fmt.Errorf("Two change entries target %q", rel)
		}
		deleted[rel] = true
	}
	if len(files)+len(deleted) > 0 && len(ch.ParentIDs) == 1 && isCommitID(ch.ParentIDs[0]) && preOpID != ch.ParentIDs[0] {
		args := []string{"--git-dir", repoPath, "--literal-pathspecs", "diff", "--name-only", ch.ParentIDs[0], preOpID, "--"}
		for path := range files {
			args = append(args, path)
		}
		for path := range deleted {
			args = append(args, path)
		}
		diff, err := runGit(ctx, "", nil, args...)
		if err != nil {
			return "", fmt.Errorf("Compare the change base with main: %w", err)
		}
		if len(diff) > 0 {
			return "", fmt.Errorf("Main changed the same files after this build started. Abandon and retry the change against main: %w", brain.ErrStateChanged)
		}
	}
	if len(ch.Files) > 0 && len(files)+len(deleted) == 0 {
		return "", fmt.Errorf("This change has no product files to land: %w", brain.ErrStateChanged)
	}

	tmpDir, err := os.MkdirTemp("", "pantheon-land-*")
	if err != nil {
		return "", fmt.Errorf("create land temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	if _, err := runGit(ctx, "", nil, "clone", "--no-checkout", "--branch", "main", "--single-branch", repoPath, tmpDir); err != nil {
		return "", fmt.Errorf("clone bare repo for land: %w", err)
	}
	if _, err := runGit(ctx, tmpDir, nil, "checkout", "--detach", preOpID); err != nil {
		return "", fmt.Errorf("check out the pre-land commit: %w", err)
	}

	for rel := range deleted {
		dst, err := landFilePath(tmpDir, rel)
		if err != nil {
			return "", err
		}
		info, err := os.Lstat(dst)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("Cannot delete a non-regular change file: %q", rel)
		}
		if err := os.Remove(dst); err != nil {
			return "", fmt.Errorf("delete file %s: %w", rel, err)
		}
		for dir := filepath.Dir(dst); dir != tmpDir; dir = filepath.Dir(dir) {
			if err := os.Remove(dir); err != nil {
				break
			}
		}
	}
	for rel, content := range files {
		dst, err := landFilePath(tmpDir, rel)
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return "", fmt.Errorf("create parent dir for %s: %w", rel, err)
		}
		if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
			return "", fmt.Errorf("write file %s: %w", rel, err)
		}
	}

	if _, err := runGit(ctx, tmpDir, nil, "-c", "core.excludesFile=/dev/null", "add", "-A"); err != nil {
		return "", fmt.Errorf("stage change files: %w", err)
	}

	msg := SanitizeChangeTitle(ch.Title, "Land Forge change "+ch.DisplayID)
	if summary := strings.TrimSpace(ch.Summary); summary != "" {
		msg += "\n\n" + summary
	}

	msg += "\n\nForge-Change: " + ch.QualifiedDisplayID()
	if _, err := runGitWithIdentity(ctx, tmpDir, identity, nil, "commit", "--allow-empty", "-m", msg); err != nil {
		return "", fmt.Errorf("commit change: %w", err)
	}
	commit, err := runGit(ctx, tmpDir, nil, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read the landed commit: %w", err)
	}
	if _, err := runGit(ctx, tmpDir, nil, "push", "origin", "HEAD:refs/heads/main"); err != nil {
		return "", fmt.Errorf("push landed commit: %w", err)
	}
	return strings.TrimSpace(string(commit)), nil
}

func landFilePath(root, rel string) (string, error) {
	dst := filepath.Join(root, rel)
	for path := dst; path != root; path = filepath.Dir(path) {
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("Cannot apply change through a symbolic link: %q", rel)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return dst, nil
}

func (m *Manager) mirrorRemoteArgs(ctx context.Context, repoPath, rawURL string) (string, []string, error) {
	args := []string{"--git-dir", repoPath}
	if m.MirrorEndpoint != nil {
		remote, err := m.MirrorEndpoint(ctx, rawURL)
		if err != nil {
			return "", nil, err
		}
		return remote, args, nil
	}
	u, pin, err := pinnedHTTPSRemote(ctx, rawURL)
	if err != nil {
		return "", nil, err
	}
	if m.GitToken != "" && strings.EqualFold(u.Host, "github.com") {
		u.User = url.UserPassword("x-access-token", m.GitToken)
	}
	args = append(args, "-c", pin, "-c", "http.proxy=", "-c", "http.followRedirects=false", "-c", "protocol.allow=never", "-c", "protocol.https.allow=always")
	return u.String(), args, nil
}

func (m *Manager) mirrorPushMain(ctx context.Context, repoPath, rawURL, commit string) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	remote, args, err := m.mirrorRemoteArgs(ctx, repoPath, rawURL)
	if err != nil {
		return err
	}
	_, err = runGit(ctx, "", nil, append(args, "push", "--", remote, commit+":refs/heads/main")...)
	return err
}

// outgoingChangedFiles returns the files main has that the upstream remote does not.
func (m *Manager) outgoingChangedFiles(ctx context.Context, repoPath, rawURL, head string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	remote, baseArgs, err := m.mirrorRemoteArgs(ctx, repoPath, rawURL)
	if err != nil {
		return nil, err
	}
	out, err := runGit(ctx, "", nil, append(append([]string(nil), baseArgs...), "ls-remote", "--heads", remote, "refs/heads/main")...)
	if err != nil {
		return nil, fmt.Errorf("list remote main: %s", redactToken(err.Error(), m.GitToken))
	}
	remoteHead := ""
	if fields := strings.Fields(string(out)); len(fields) > 0 {
		remoteHead = fields[0]
		if remoteHead == head {
			return nil, nil
		}
		if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "cat-file", "-e", remoteHead+"^{commit}"); err != nil {
			args := append(append([]string(nil), baseArgs...), "fetch", "--no-tags", "--quiet", remote, "refs/heads/main")
			if _, err := runGit(ctx, "", nil, args...); err != nil {
				return nil, fmt.Errorf("fetch remote main: %s", redactToken(err.Error(), m.GitToken))
			}
			if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "cat-file", "-e", remoteHead+"^{commit}"); err != nil {
				remoteHead = ""
			}
		}
	}
	if remoteHead == "" {
		out, err := runGit(ctx, "", nil, "--git-dir", repoPath, "ls-tree", "-r", "--name-only", "-z", head)
		if err != nil {
			return nil, fmt.Errorf("list outgoing files: %w", err)
		}
		return splitNulPaths(out), nil
	}
	changed, err := runGit(ctx, "", nil, "--git-dir", repoPath, "diff", "--name-only", "--no-renames", "--diff-filter=ACMRT", "-z", remoteHead, head, "--")
	if err != nil {
		return nil, fmt.Errorf("compare outgoing files: %w", err)
	}
	return splitNulPaths(changed), nil
}

func splitNulPaths(out []byte) []string {
	var files []string
	for name := range strings.SplitSeq(string(out), "\x00") {
		if name = strings.TrimSpace(name); name != "" {
			files = append(files, name)
		}
	}
	sort.Strings(files)
	return files
}

// matchesDeliveryExcludePath reports whether name matches one exclude pattern.
// A bare name such as "dist" and a trailing slash such as "dist/" cover the directory.
func matchesDeliveryExcludePath(pattern, name string) bool {
	pattern = strings.TrimSpace(strings.TrimPrefix(strings.ReplaceAll(pattern, "\\", "/"), "./"))
	name = strings.TrimSpace(strings.TrimPrefix(strings.ReplaceAll(name, "\\", "/"), "./"))
	if pattern == "" || name == "" {
		return false
	}
	if pattern == "." {
		return true
	}
	pattern = strings.TrimSuffix(pattern, "/")
	if ok, err := filepath.Match(pattern, name); err == nil && ok {
		return true
	}
	return name == pattern || strings.HasPrefix(name, pattern+"/")
}

// excludedOutgoingPaths returns the outgoing files that match the project exclude policy.
func excludedOutgoingPaths(patterns, outgoing []string) []string {
	var blocked []string
	for _, name := range outgoing {
		for _, pattern := range patterns {
			if matchesDeliveryExcludePath(pattern, name) {
				blocked = append(blocked, name)
				break
			}
		}
	}
	sort.Strings(blocked)
	return blocked
}

func redactToken(msg, token string) string {
	if token == "" {
		return msg
	}
	escaped := url.QueryEscape(token)
	msg = strings.ReplaceAll(msg, token, "[REDACTED]")
	if escaped != token {
		msg = strings.ReplaceAll(msg, escaped, "[REDACTED]")
	}
	return msg
}

// UndoChange resets local-only main or pushes a new revert for a mirrored Space.
func (m *Manager) UndoChange(ctx context.Context, changeID string) (*brain.ForgeChange, error) {
	return m.undoChange(ctx, changeID, "user", "Landing undone by you.")
}

func (m *Manager) UndoFailedDelivery(ctx context.Context, changeID string) (*brain.ForgeChange, error) {
	return m.undoChange(ctx, changeID, "pantheon", "Delivery reverted after CI failed.")
}

func (m *Manager) undoChange(ctx context.Context, changeID, actor, reason string) (*brain.ForgeChange, error) {
	if m.Store == nil {
		return nil, errors.New("forge store is not configured")
	}
	ch, err := m.Store.GetForgeChange(ctx, changeID)
	if err != nil {
		return nil, err
	}
	if ch.Status != brain.ForgeStatusLanded {
		return nil, fmt.Errorf("cannot undo change %s with status %q", ch.QualifiedDisplayID(), ch.Status)
	}
	if strings.TrimSpace(ch.PreLandOpID) == "" {
		return nil, fmt.Errorf("change %s has no pre-land commit recorded", ch.QualifiedDisplayID())
	}

	repoPath, err := m.RepoPath(ch.SpaceID)
	if err != nil {
		return nil, err
	}

	unlock := m.lockSpace(ch.SpaceID)
	defer unlock()

	ch, err = m.Store.GetForgeChange(ctx, changeID)
	if err != nil {
		return nil, err
	}
	if ch.Status != brain.ForgeStatusLanded {
		return nil, fmt.Errorf("change %s is no longer landed: %w", ch.QualifiedDisplayID(), brain.ErrStateChanged)
	}
	project, err := m.Store.GetProject(ctx, ch.SpaceID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	// Only publish and deploy Spaces carry the revert upstream. Local delivery (land and
	// auto) reverts main locally and leaves the remote untouched until PushSpace.
	remote := ""
	multiRepos, isMulti, _ := m.SpaceMultiRepos(ctx, ch.SpaceID)
	publishMode := false
	if project != nil {
		rawURL := strings.TrimSpace(project.MirrorURL())
		https := strings.HasPrefix(rawURL, "https://")
		switch project.Delivery.Effective(https || isMulti) {
		case brain.DeliveryPublish, brain.DeliveryDeploy:
			publishMode = true
			if https && !isMulti {
				remote = rawURL
			}
		}
	}
	before, after := ch.PostLandOpID, ch.PreLandOpID
	identity := m.resolveGitIdentity(ctx, ch.SpaceID)
	if len(ch.RepoOps) > 0 {
		byAlias := make(map[string]brain.ProjectRepo, len(multiRepos))
		for _, r := range multiRepos {
			byAlias[r.Name] = r
		}
		aliases := make([]string, 0, len(ch.RepoOps))
		for alias := range ch.RepoOps {
			aliases = append(aliases, alias)
		}
		sort.Strings(aliases)
		for _, alias := range aliases {
			op := ch.RepoOps[alias]
			if op.PreOpID == "" || op.PostOpID == "" || op.PreOpID == op.PostOpID {
				continue
			}
			subPath, perr := m.SubRepoPath(ch.SpaceID, alias)
			if perr != nil {
				return nil, perr
			}
			r, hasRepo := byAlias[alias]
			if publishMode && hasRepo && strings.HasPrefix(r.URL, "https://") {
				subHead, herr := m.headCommitUnlocked(ctx, subPath)
				if herr != nil {
					return nil, herr
				}
				subCh := *ch
				subCh.PreLandOpID = op.PreOpID
				subCh.PostLandOpID = op.PostOpID
				revCommit, rerr := revertChange(ctx, subPath, subHead, &subCh, identity)
				if rerr != nil {
					return nil, fmt.Errorf("revert %s/%s: %w", ch.SpaceID, alias, rerr)
				}
				if perr := m.mirrorPushMain(ctx, subPath, r.URL, revCommit); perr != nil {
					return nil, fmt.Errorf("push revert %s/%s: %s", ch.SpaceID, alias, redactToken(perr.Error(), m.GitToken))
				}
			} else if _, rerr := runGit(ctx, "", nil, "--git-dir", subPath, "update-ref", "refs/heads/main", op.PreOpID, op.PostOpID); rerr != nil {
				return nil, fmt.Errorf("reset %s/%s main to %s: %w", ch.SpaceID, alias, op.PreOpID, rerr)
			}
		}
		if before != "" && after != "" && before != after {
			if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", after, before); err != nil {
				return nil, fmt.Errorf("reset space main to %s: %w", after, err)
			}
		}
	} else if remote != "" {
		before, err = m.headCommitUnlocked(ctx, repoPath)
		if err != nil {
			return nil, err
		}
		after, err = revertChange(ctx, repoPath, before, ch, identity)
		if err != nil {
			return nil, err
		}
		if err := m.mirrorPushMain(ctx, repoPath, remote, after); err != nil {
			// A lost response can mean the remote already has the revert.
			// Leave local main forward and reuse the revert on retry.
			return nil, fmt.Errorf("push revert: %s", redactToken(err.Error(), m.GitToken))
		}
	} else if before != after {
		if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", after, before); err != nil {
			return nil, fmt.Errorf("reset main to %s: %w", after, err)
		}
	}

	now := time.Now().UTC()
	ch.Status, ch.StatusActor, ch.StatusChangedAt = brain.ForgeStatusReady, actor, &now
	ch.StatusReason = reason
	ch.PostLandOpID = ""
	ch.RepoOps = nil
	if remote != "" || (publishMode && len(multiRepos) > 0) {
		// Once public, the revert must not be compensated by resetting main.
		err = m.Store.SaveForgeChange(ctx, ch, brain.ForgeStatusLanded)
	} else {
		err = m.persistMainTransition(ctx, repoPath, ch, brain.ForgeStatusLanded, before, after)
	}
	if err != nil {
		return nil, fmt.Errorf("persist undone change: %w", err)
	}

	if files, err := m.readHeadFilesUnlocked(ctx, repoPath); err == nil {
		syms := IndexFiles(ch.SpaceID, files)
		if err := m.Store.ReplaceSpaceSymbols(ctx, ch.SpaceID, syms); err != nil {
			m.Logger.Warn("replace space symbols after undo failed", "space", ch.SpaceID, "err", err)
		}
	}
	if actor == "user" {
		m.postManualChangeCard(ctx, ch, "undone", before, "")
	}
	return ch, nil
}

// revertChange reverses the complete landed range, including fast-forwards
// that contained more than one commit. A conflicting later edit stops the undo.
func revertChange(ctx context.Context, repoPath, head string, ch *brain.ForgeChange, identity brain.GitIdentity) (string, error) {
	if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "merge-base", "--is-ancestor", ch.PostLandOpID, head); err != nil {
		return "", fmt.Errorf("landed commit is not on main: %w", err)
	}
	marker := "Revert Forge landing " + ch.PostLandOpID
	if out, err := runGit(ctx, "", nil, "--git-dir", repoPath, "log", "-1", "--format=%s", head); err == nil && strings.TrimSpace(string(out)) == marker {
		return head, nil
	}
	dir, err := os.MkdirTemp("", "pantheon-revert-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if _, err := runGit(ctx, "", nil, "clone", "--branch", "main", "--single-branch", repoPath, dir); err != nil {
		return "", err
	}
	patch, err := runGit(ctx, "", nil, "--git-dir", repoPath, "diff", "--binary", ch.PostLandOpID, ch.PreLandOpID, "--")
	if err != nil {
		return "", err
	}
	if len(patch) != 0 {
		if _, err := runGit(ctx, dir, bytes.NewReader(patch), "apply", "--3way", "--index", "-"); err != nil {
			return "", fmt.Errorf("apply revert: %w", err)
		}
	}
	if _, err := runGitWithIdentity(ctx, dir, identity, nil, "commit", "--allow-empty", "-m", marker, "-m", "This reverts "+ch.QualifiedDisplayID()+"."); err != nil {
		return "", err
	}
	commit, err := runGit(ctx, dir, nil, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if _, err := runGit(ctx, dir, nil, "push", "origin", "HEAD:refs/heads/main"); err != nil {
		return "", err
	}
	return strings.TrimSpace(string(commit)), nil
}

// persistMainTransition compensates a failed write only when it can confirm the database state.
func (m *Manager) persistMainTransition(ctx context.Context, repoPath string, ch *brain.ForgeChange, expected brain.ForgeChangeStatus, before, after string) error {
	writeErr := m.Store.SaveForgeChange(ctx, ch, expected)
	if writeErr == nil {
		return nil
	}
	fixCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	actual, err := m.Store.GetForgeChange(fixCtx, ch.ID)
	if err == nil && actual.Status == ch.Status && actual.CommitID == ch.CommitID && actual.PreLandOpID == ch.PreLandOpID && actual.PostLandOpID == ch.PostLandOpID {
		*ch = *actual
		m.Logger.Warn("confirmed Forge state after ambiguous database write", "change_id", ch.ID, "err", writeErr)
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		m.Logger.Error("could not determine whether to restore Forge main", "change_id", ch.ID, "before", before, "after", after, "err", err)
		return errors.Join(writeErr, fmt.Errorf("verify persisted Forge state: %w", err))
	}
	_, refErr := runGit(fixCtx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", before, after)
	head, verifyErr := m.headCommitUnlocked(fixCtx, repoPath)
	if verifyErr != nil || head != before {
		err := errors.Join(refErr, verifyErr, fmt.Errorf("expected Forge main at %s, found %s", before, head))
		m.Logger.Error("could not restore Forge main", "change_id", ch.ID, "err", err)
		return errors.Join(writeErr, err)
	}
	m.Logger.Warn("restored Forge main after database write failure", "change_id", ch.ID, "head", head, "err", writeErr)
	return writeErr
}

// AbandonChange marks a ForgeChange as abandoned.
func (m *Manager) AbandonChange(ctx context.Context, changeID string) (*brain.ForgeChange, error) {
	if m.Store == nil {
		return nil, errors.New("forge store is not configured")
	}
	ch, err := m.Store.GetForgeChange(ctx, changeID)
	if err != nil {
		return nil, err
	}
	if ch.Status == brain.ForgeStatusAbandoned {
		return ch, nil
	}
	if ch.Status == brain.ForgeStatusLanded {
		return nil, fmt.Errorf("Undo the landing before abandoning this change: %w", brain.ErrStateChanged)
	}
	prior := *ch
	now := time.Now().UTC()
	ch.PrevStatus, ch.Status = ch.Status, brain.ForgeStatusAbandoned
	ch.StatusReason, ch.StatusActor, ch.StatusChangedAt = "Abandoned by you.", "user", &now
	if err := m.Store.AbandonForgeChange(ctx, ch); err != nil {
		return nil, err
	}
	if prior.Status == brain.ForgeStatusGate {
		if err := m.Store.RecordForgeDecisionWait(ctx, &prior, now); err != nil {
			m.Logger.Warn("could not save Forge decision wait", "change_id", ch.ID, "err", err)
		}
	}
	return ch, nil
}

// ResolveChange clears a conflict, marks the change ready, and optionally appends notes.
func (m *Manager) ResolveChange(ctx context.Context, changeID, notes string) (*brain.ForgeChange, error) {
	if m.Store == nil {
		return nil, errors.New("forge store is not configured")
	}
	ch, err := m.Store.GetForgeChange(ctx, changeID)
	if err != nil {
		return nil, err
	}
	if ch.Status != brain.ForgeStatusConflict {
		return nil, fmt.Errorf("Only a conflicted change can be resolved: %w", brain.ErrStateChanged)
	}
	ch.HasConflict = false
	ch.Status = brain.ForgeStatusReady
	if trimmed := strings.TrimSpace(notes); trimmed != "" {
		if strings.TrimSpace(ch.Summary) == "" {
			ch.Summary = trimmed
		} else {
			ch.Summary = strings.TrimSpace(ch.Summary) + "\n" + trimmed
		}
	}
	if err := m.Store.UpsertForgeChange(ctx, ch); err != nil {
		return nil, err
	}
	_, _ = m.Store.ResolveTasksForForgeChange(ctx, ch.SpaceID, ch.RunID, "resolved")
	return ch, nil
}

// ProductPath normalizes a change file path shared by checkout comparison and Land.
func ProductPath(rawPath string) (string, bool) {
	if IsProcessFile(rawPath) {
		return "", false
	}
	return sanitizeRelPath(rawPath)
}

// IsProcessFile identifies worker metadata that must not become Space code.
func IsProcessFile(rawPath string) bool {
	for _, part := range strings.Split(filepath.ToSlash(filepath.Clean(strings.ReplaceAll(rawPath, `\`, "/"))), "/") {
		switch strings.ToLower(part) {
		case ".git", ".pantheon", "forge_change.md", "forge_review.md":
			return true
		}
	}
	return false
}

// IsSecretPath identifies repository paths that look like credentials. Their bodies stay
// inside the Space and never reach a model prompt or a journal entry.
func IsSecretPath(rawPath string) bool {
	clean := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(rawPath, `\`, "/")))
	parts := strings.Split(strings.Trim(clean, "/"), "/")
	for _, part := range parts {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}
	base := strings.ToLower(parts[len(parts)-1])
	switch {
	case base == ".env" || strings.HasPrefix(base, ".env."):
		return true
	case base == ".netrc" || base == ".npmrc":
		return true
	case base == "kubeconfig" || strings.HasPrefix(base, "kubeconfig."):
		return true
	case strings.HasPrefix(base, "id_rsa"):
		return true
	case strings.HasPrefix(base, "secrets."):
		return true
	}
	switch filepath.Ext(base) {
	case ".pem", ".key", ".p12", ".pfx", ".tfstate":
		return true
	}
	return false
}

// SanitizeChangeTitle keeps the first sentence of a heading, bounded without splitting a word.
func SanitizeChangeTitle(raw, fallback string) string {
	const maxRunes = 72
	clean := ""
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "```") {
			continue
		}
		for {
			trimmed := strings.TrimLeft(line, "#>*-\t ")
			if trimmed == line {
				break
			}
			line = trimmed
		}
		line = strings.ReplaceAll(line, "`", "")
		line = strings.ReplaceAll(line, "**", "")
		line = strings.ReplaceAll(line, "__", "")
		line = strings.ReplaceAll(line, "—", " - ")
		line = strings.ReplaceAll(line, "–", " - ")
		line = strings.NewReplacer("…", " ", "...", " ", ";", " ", "→", " ", "·", " ").Replace(line)
		line = strings.Join(strings.Fields(line), " ")
		end := len(line)
		for _, stop := range []string{". ", "! ", "? "} {
			if i := strings.Index(line, stop); i >= 0 {
				end = min(end, i)
			}
		}
		line = line[:end]
		if line != "" {
			clean = line
			break
		}
	}
	var kept []string
	size := 0
	for _, word := range strings.Fields(clean) {
		size += utf8.RuneCountInString(word)
		if size+len(kept) > maxRunes {
			break
		}
		kept = append(kept, word)
	}
	out := strings.TrimRightFunc(strings.Join(kept, " "), func(r rune) bool {
		return r != ')' && r != ']' && (unicode.IsPunct(r) || unicode.IsSymbol(r) || unicode.IsSpace(r))
	})
	if out != "" {
		return out
	}
	if fallback != "" {
		return SanitizeChangeTitle(fallback, "")
	}
	return "Untitled change"
}

// TitleIsRefusalOrChatter reports whether a model title reply reads as a refusal or chatter instead of a change title.
func TitleIsRefusalOrChatter(raw string) bool {
	clean := strings.ToLower(strings.Join(strings.Fields(strings.NewReplacer("’", "'").Replace(raw)), " "))
	if clean == "" {
		return false
	}
	first := clean
	if i := strings.IndexByte(clean, ' '); i >= 0 {
		first = clean[:i]
	}
	first = strings.Trim(first, "\"'`.,:!?()")
	if first == "i" || strings.HasPrefix(first, "i'") || first == "sorry" || clean == "as an" || strings.HasPrefix(clean, "as an ") {
		return true
	}
	for _, phrase := range []string{"can't", "cannot", "unable to", "don't have access", "as an ai"} {
		if strings.Contains(clean, phrase) {
			return true
		}
	}
	return false
}

// SyncChange ensures the Space repository exists, computes a structural diff when
// file contents are present and DiffAST is empty, and upserts the ForgeChange.
func (m *Manager) SyncChange(ctx context.Context, ch *brain.ForgeChange) (*brain.ForgeChange, error) {
	if m.Store == nil {
		return nil, errors.New("forge store is not configured")
	}
	if ch == nil {
		return nil, errors.New("forge change is required")
	}
	for name := range ch.Files {
		if IsProcessFile(name) {
			delete(ch.Files, name)
			ch.DiffAST, ch.DiffText = "", ""
		}
	}
	if strings.TrimSpace(ch.SpaceID) == "" {
		return nil, errors.New("space_id is required")
	}
	ch.Title = SanitizeChangeTitle(ch.Title, "Change for "+ch.SpaceID)
	if _, err := m.EnsureRepo(ctx, ch.SpaceID); err != nil {
		return nil, err
	}

	if len(ch.Files) > 0 && strings.TrimSpace(ch.DiffAST) == "" {
		headFiles, _ := m.ReadHeadFiles(ctx, ch.SpaceID)
		beforeSubset := make(map[string]string, len(ch.Files))
		for path := range ch.Files {
			if existing, ok := headFiles[path]; ok {
				beforeSubset[path] = existing
			}
		}
		diff := ComputeStructuralDiff(ctx, beforeSubset, ch.Files)
		ch.BehaviorChanged = diff.BehaviorChanged
		ch.DiffAST = diff.DiffAST
		ch.DiffText = diff.DiffText
		ch.Additions = diff.Additions
		ch.Deletions = diff.Deletions
	}

	if err := m.Store.UpsertForgeChange(ctx, ch); err != nil {
		return nil, err
	}
	return ch, nil
}
