package forge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/brain"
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
	if m.Store == nil {
		return nil, errors.New("forge store is not configured")
	}
	ch, err := m.Store.GetForgeChange(ctx, changeID)
	if err != nil {
		return nil, err
	}
	if err := validateLand(ch); err != nil {
		return nil, err
	}

	repoPath, err := m.RepoPath(ch.SpaceID)
	if err != nil {
		return nil, err
	}

	unlock := m.lockSpace(ch.SpaceID)
	var symbolsIndexed int
	landErr := func() error {
		defer unlock()
		ch, err = m.Store.GetForgeChange(ctx, ch.ID)
		if err != nil {
			return err
		}
		if err := validateLand(ch); err != nil {
			return err
		}

		if _, err := m.ensureRepoUnlocked(ctx, ch.SpaceID, repoPath); err != nil {
			return err
		}
		preOpID, err := m.headCommitUnlocked(ctx, repoPath)
		if err != nil {
			return fmt.Errorf("read pre-land head: %w", err)
		}

		postOpID, err := commitChangeToMain(ctx, repoPath, preOpID, ch)
		if err != nil {
			return err
		}

		ch.CommitID = postOpID
		ch.PreLandOpID = preOpID
		ch.PostLandOpID = postOpID
		now := time.Now().UTC()
		ch.Status, ch.StatusActor, ch.StatusChangedAt = brain.ForgeStatusLanded, "user", &now
		ch.StatusReason = "Landed by you."
		ch.HasConflict = false

		if err := m.persistMainTransition(ctx, repoPath, ch, brain.ForgeStatusReady, preOpID, postOpID); err != nil {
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

	// Best-effort bidirectional remote mirror push (never fails the local Land).
	if proj, err := m.Store.GetProject(ctx, ch.SpaceID); err == nil && proj != nil {
		rawURL := strings.TrimSpace(proj.RepoURL)
		if strings.HasPrefix(rawURL, "https://") {
			if err := m.mirrorPushMain(ctx, repoPath, rawURL); err != nil {
				res.MirrorError = redactToken(err.Error(), m.GitToken)
				m.Logger.Warn("forge mirror push failed", "space", ch.SpaceID, "err", res.MirrorError)
			} else {
				res.Mirrored = true
			}
		}
	}

	return res, nil
}

func validateLand(ch *brain.ForgeChange) error {
	if ch.Status != brain.ForgeStatusReady || ch.HasConflict {
		return fmt.Errorf("Only ready changes can land. This change is %s: %w", ch.Status, brain.ErrStateChanged)
	}
	return nil
}

func commitChangeToMain(ctx context.Context, repoPath, preOpID string, ch *brain.ForgeChange) (string, error) {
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

	if _, err := runGit(ctx, tmpDir, nil, "add", "-A"); err != nil {
		return "", fmt.Errorf("stage change files: %w", err)
	}

	msg := SanitizeChangeTitle(ch.Title, "Land Forge change "+ch.DisplayID)
	if summary := strings.TrimSpace(ch.Summary); summary != "" {
		msg += "\n\n" + summary
	}

	msg += "\n\nForge-Change: " + ch.QualifiedDisplayID()
	if _, err := runGit(ctx, tmpDir, nil, "commit", "--allow-empty", "-m", msg); err != nil {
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

func (m *Manager) mirrorPushMain(ctx context.Context, repoPath, rawURL string) error {
	pushURL := rawURL
	if m.GitToken != "" {
		parsed, err := url.Parse(rawURL)
		if err != nil {
			return fmt.Errorf("parse mirror repo url: %w", err)
		}
		if parsed.User == nil {
			parsed.User = url.UserPassword("x-access-token", m.GitToken)
		}
		pushURL = parsed.String()
	}
	_, err := runGit(ctx, "", nil, "--git-dir", repoPath, "push", pushURL, "refs/heads/main:refs/heads/main")
	return err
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

// UndoChange atomically rolls refs/heads/main back to the change's PreLandOpID,
// restores the change status to ready, and refreshes indexed Space symbols.
func (m *Manager) UndoChange(ctx context.Context, changeID string) (*brain.ForgeChange, error) {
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

	if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", ch.PreLandOpID, ch.PostLandOpID); err != nil {
		return nil, fmt.Errorf("reset main to %s: %w", ch.PreLandOpID, err)
	}

	now := time.Now().UTC()
	ch.Status, ch.StatusActor, ch.StatusChangedAt = brain.ForgeStatusReady, "user", &now
	ch.StatusReason = "Landing undone by you."
	postLand := ch.PostLandOpID
	ch.PostLandOpID = ""
	if err := m.persistMainTransition(ctx, repoPath, ch, brain.ForgeStatusLanded, postLand, ch.PreLandOpID); err != nil {
		return nil, fmt.Errorf("persist undone change: %w", err)
	}

	if files, err := m.readHeadFilesUnlocked(ctx, repoPath); err == nil {
		syms := IndexFiles(ch.SpaceID, files)
		if err := m.Store.ReplaceSpaceSymbols(ctx, ch.SpaceID, syms); err != nil {
			m.Logger.Warn("replace space symbols after undo failed", "space", ch.SpaceID, "err", err)
		}
	}
	return ch, nil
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
		case ".git", ".jj", ".pantheon", "forge_change.md", "forge_review.md":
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

// SanitizeChangeTitle bounds a heading without splitting a word.
func SanitizeChangeTitle(raw, fallback string) string {
	const maxRunes = 48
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
		if size+len(kept) > maxRunes || len(kept) == 8 {
			break
		}
		kept = append(kept, word)
	}
	out := strings.TrimRightFunc(strings.Join(kept, " "), func(r rune) bool {
		return unicode.IsPunct(r) || unicode.IsSymbol(r) || unicode.IsSpace(r)
	})
	if out != "" {
		return out
	}
	if fallback != "" {
		return SanitizeChangeTitle(fallback, "")
	}
	return "Untitled change"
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
