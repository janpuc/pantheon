package protocol

import (
	"context"
	"fmt"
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
