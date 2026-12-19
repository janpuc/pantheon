package brain

import (
	"context"
	"strings"
)

// The message board is the memory seen as notes between runs. A note belongs to the Space
// it was left in, may be addressed to other Spaces, and is read when a later run starts
// there. Agents do not talk live and nothing is woken. The board only gives context.

const boardLimit = 12

// cleanAbout canonicalizes the Spaces a note is addressed to and drops its own scope and repeats.
func cleanAbout(about []string, own string) []string {
	var out []string
	seen := map[string]bool{own: true}
	for _, a := range about {
		a = canonicalClaimScope(a)
		if a != "" && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

// ListBoard returns the newest notes other Spaces addressed to scope, and global notes
// that name it. The notes of the scope itself come from ListClaims.
func (s *Store) ListBoard(ctx context.Context, scope string, limit int) ([]Claim, error) {
	canonical := canonicalClaimScope(scope)
	if canonical == "" || canonical == "global" {
		return nil, nil
	}
	if limit <= 0 {
		limit = boardLimit
	}
	return queryAll(ctx, s, `SELECT `+claimCols+` FROM claims WHERE status = 'active' AND scope <> ? AND about_json LIKE ? ORDER BY updated_at DESC LIMIT ?`,
		scanClaim, canonical, `%"`+strings.NewReplacer(`\`, ``, `"`, ``).Replace(canonical)+`"%`, limit)
}

// Line renders a claim for a prompt. A note that came from another Space or an author
// says so, so a run knows who left it.
func (c Claim) Line(forScope string) string {
	from := ""
	if c.Scope != canonicalClaimScope(forScope) && c.Scope != "global" {
		from = strings.TrimPrefix(c.Scope, "project:")
	}
	switch {
	case from != "" && c.Author != "":
		return "[from " + from + ", " + c.Author + "] " + c.Statement
	case from != "":
		return "[from " + from + "] " + c.Statement
	case c.Author != "":
		return "[" + c.Author + "] " + c.Statement
	}
	return c.Statement
}
