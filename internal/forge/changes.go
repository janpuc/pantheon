package forge

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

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
	if ch.Status == brain.ForgeStatusAbandoned {
		return nil, fmt.Errorf("cannot land abandoned change %s", ch.ID)
	}
	if ch.HasConflict || ch.Status == brain.ForgeStatusConflict {
		return nil, fmt.Errorf("change %s has unresolved conflicts; resolve before landing", ch.ID)
	}

	repoPath, err := m.RepoPath(ch.SpaceID)
	if err != nil {
		return nil, err
	}

	unlock := m.lockSpace(ch.SpaceID)
	var symbolsIndexed int
	landErr := func() error {
		defer unlock()

		if _, err := m.ensureRepoUnlocked(ctx, ch.SpaceID, repoPath); err != nil {
			return err
		}
		preOpID, err := m.headCommitUnlocked(ctx, repoPath)
		if err != nil {
			return fmt.Errorf("read pre-land head: %w", err)
		}

		if err := commitChangeToMain(ctx, repoPath, preOpID, ch); err != nil {
			return err
		}

		postOpID, err := m.headCommitUnlocked(ctx, repoPath)
		if err != nil {
			return fmt.Errorf("read post-land head: %w", err)
		}

		ch.CommitID = postOpID
		ch.PreLandOpID = preOpID
		ch.PostLandOpID = postOpID
		ch.Status = brain.ForgeStatusLanded
		ch.HasConflict = false

		if err := m.Store.UpsertForgeChange(ctx, ch); err != nil {
			// Roll back refs/heads/main if database update fails so git and store stay consistent.
			_, _ = runGit(ctx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", preOpID)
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

func commitChangeToMain(ctx context.Context, repoPath, preOpID string, ch *brain.ForgeChange) error {
	// Fast-forward path when change carries no inline file map and its CommitID already exists in bare repo.
	if len(ch.Files) == 0 && strings.TrimSpace(ch.CommitID) != "" {
		commitID := strings.TrimSpace(ch.CommitID)
		if out, err := runGit(ctx, "", nil, "--git-dir", repoPath, "cat-file", "-t", commitID); err == nil && strings.TrimSpace(string(out)) == "commit" {
			if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "merge-base", "--is-ancestor", preOpID, commitID); err == nil {
				if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", commitID, preOpID); err != nil {
					return fmt.Errorf("fast-forward main to %s: %w", commitID, err)
				}
				return nil
			}
		}
	}

	tmpDir, err := os.MkdirTemp("", "pantheon-land-*")
	if err != nil {
		return fmt.Errorf("create land temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	if _, err := runGit(ctx, "", nil, "clone", "--branch", "main", "--single-branch", repoPath, tmpDir); err != nil {
		return fmt.Errorf("clone bare repo for land: %w", err)
	}

	for rawPath, content := range ch.Files {
		rel, ok := sanitizeRelPath(rawPath)
		if !ok {
			return fmt.Errorf("invalid file path in forge change: %q", rawPath)
		}
		dst := filepath.Join(tmpDir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return fmt.Errorf("create parent dir for %s: %w", rel, err)
		}
		if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
			return fmt.Errorf("write file %s: %w", rel, err)
		}
	}

	if _, err := runGit(ctx, tmpDir, nil, "add", "-A"); err != nil {
		return fmt.Errorf("stage change files: %w", err)
	}

	msg := strings.TrimSpace(ch.Title)
	if msg == "" {
		msg = "Land forge change " + ch.ChangeID
	}
	if summary := strings.TrimSpace(ch.Summary); summary != "" {
		msg += "\n\n" + summary
	}

	if _, err := runGit(ctx, tmpDir, nil, "commit", "--allow-empty", "-m", msg); err != nil {
		return fmt.Errorf("commit change: %w", err)
	}
	if _, err := runGit(ctx, tmpDir, nil, "push", "origin", "refs/heads/main:refs/heads/main"); err != nil {
		return fmt.Errorf("push landed commit: %w", err)
	}
	return nil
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
		return nil, fmt.Errorf("cannot undo change %s with status %q", ch.ID, ch.Status)
	}
	if strings.TrimSpace(ch.PreLandOpID) == "" {
		return nil, fmt.Errorf("change %s has no pre-land commit recorded", ch.ID)
	}

	repoPath, err := m.RepoPath(ch.SpaceID)
	if err != nil {
		return nil, err
	}

	unlock := m.lockSpace(ch.SpaceID)
	defer unlock()

	if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", ch.PreLandOpID); err != nil {
		return nil, fmt.Errorf("reset main to %s: %w", ch.PreLandOpID, err)
	}

	ch.Status = brain.ForgeStatusReady
	ch.PostLandOpID = ""
	if err := m.Store.UpsertForgeChange(ctx, ch); err != nil {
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

// AbandonChange marks a ForgeChange as abandoned.
func (m *Manager) AbandonChange(ctx context.Context, changeID string) (*brain.ForgeChange, error) {
	if m.Store == nil {
		return nil, errors.New("forge store is not configured")
	}
	ch, err := m.Store.GetForgeChange(ctx, changeID)
	if err != nil {
		return nil, err
	}
	ch.Status = brain.ForgeStatusAbandoned
	if err := m.Store.UpsertForgeChange(ctx, ch); err != nil {
		return nil, err
	}
	_, _ = m.Store.ResolveTasksForForgeChange(ctx, ch.SpaceID, ch.RunID, "abandoned")
	return ch, nil
}

// ResolveChange clears conflicts/gates on a ForgeChange, marks it ready, and optionally appends notes.
func (m *Manager) ResolveChange(ctx context.Context, changeID, notes string) (*brain.ForgeChange, error) {
	if m.Store == nil {
		return nil, errors.New("forge store is not configured")
	}
	ch, err := m.Store.GetForgeChange(ctx, changeID)
	if err != nil {
		return nil, err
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

// SanitizeChangeTitle normalizes a Change title into a clean single-line heading (<= 72 chars),
// stripping markdown headings, backticks, bullets, and forbidden punctuation without mid-word chopping.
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
		line = strings.ReplaceAll(line, "…", "")
		line = strings.ReplaceAll(line, "·", " ")
		line = strings.Join(strings.Fields(line), " ")
		if line != "" {
			clean = line
			break
		}
	}
	if clean == "" {
		clean = strings.TrimSpace(fallback)
	}
	if clean == "" {
		return "Untitled change"
	}
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	cut := maxRunes
	for cut > maxRunes/2 && runes[cut] != ' ' {
		cut--
	}
	if cut <= maxRunes/2 {
		cut = maxRunes
	}
	out := strings.TrimSpace(string(runes[:cut]))
	out = strings.TrimRight(out, ",.;:-/(")
	if out == "" {
		return strings.TrimSpace(string(runes[:maxRunes]))
	}
	return out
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
