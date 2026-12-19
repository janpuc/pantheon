package protocol

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

func (s *Server) mouthForgeContext(ctx context.Context, spaceID string) string {
	if s.Forge == nil || spaceID == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	var state strings.Builder
	if log, err := s.Forge.GitLog(ctx, spaceID, 1); err == nil {
		if commit, subject, ok := strings.Cut(strings.TrimSpace(log), "\t"); ok {
			fmt.Fprintf(&state, "main HEAD %s %q\n", commit, truncateUTF8Bytes(subject, 160))
		}
	}
	if changes, err := s.Brain.Store.RecentForgeChanges(ctx, spaceID, 8); err == nil {
		for _, ch := range changes {
			title := truncateUTF8Bytes(router.RedactSecrets(ch.Title), 96)
			age := max(0, time.Since(ch.UpdatedAt)).Round(time.Second)
			fmt.Fprintf(&state, "%s %q %s %s ago\n", brain.ForgeDisplayID(ch.Number), title, ch.Status, age)
		}
	}
	if state.Len() == 0 {
		return ""
	}
	return "<space_forge_state>\n" + state.String() + "</space_forge_state>"
}

// spacesOverview gives the global chat one line per Space: its stage, the work in it and what
// waits on you. A Space's own conversation stays in that Space.
func (s *Server) spacesOverview(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	projects, err := s.listProjectsWithNextAction(ctx)
	if err != nil || len(projects) == 0 {
		return ""
	}
	slices.SortFunc(projects, func(a, b brain.Project) int { return b.LastTouchedAt.Compare(a.LastTouchedAt) })
	var out strings.Builder
	for _, p := range projects[:min(len(projects), 20)] {
		parts := []string{p.StageLabel}
		if changes, err := s.Brain.Store.RecentForgeChanges(ctx, p.ID, 4); err == nil {
			for _, ch := range changes {
				title := truncateUTF8Bytes(router.RedactSecrets(ch.Title), 80)
				parts = append(parts, fmt.Sprintf("%s %q %s", brain.ForgeDisplayID(ch.Number), title, ch.Status))
			}
		}
		if blocked, err := s.Brain.Store.ListOpenBlockedItems(ctx, p.ID); err == nil && len(blocked) > 0 {
			parts = append(parts, fmt.Sprintf("%d waiting on the user", len(blocked)))
		}
		fmt.Fprintf(&out, "- %s: %s\n", p.ID, strings.Join(parts, ", "))
	}
	return "<spaces>\n" + out.String() + "</spaces>"
}
