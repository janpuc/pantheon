package brain

import (
	"testing"
	"time"
)

// insertLegacyClaim writes a claim with a raw scope to simulate an older replica
// that still stores the bare Space id without the project prefix.
func insertLegacyClaim(t *testing.T, s *Store, id, scope, statement string) {
	t.Helper()
	now := time.Now().UTC()
	if err := s.execErr(t.Context(), s.rebind(`INSERT INTO claims (id, scope, layer, statement, provenance_json, status, superseded_by, confidence, verify_cmd, expires_at, embedding, created_at, updated_at)
		VALUES (?, ?, 'decision', ?, '{}', 'active', '', 0.8, '', NULL, NULL, ?, ?)`), id, scope, statement, now, now); err != nil {
		t.Fatal(err)
	}
}

func TestClaimScopeAliasRuleIsNarrow(t *testing.T) {
	if canonical, legacy := claimScopePair("demo"); canonical != "project:demo" || legacy != "demo" {
		t.Fatalf("bare scope pair = %q, %q", canonical, legacy)
	}
	if canonical, legacy := claimScopePair("project:demo"); canonical != "project:demo" || legacy != "demo" {
		t.Fatalf("prefixed scope pair = %q, %q", canonical, legacy)
	}
	if canonical, legacy := claimScopePair("team:ops"); canonical != "team:ops" || legacy != "team:ops" {
		t.Fatalf("custom scope pair = %q, %q", canonical, legacy)
	}
	if canonical, legacy := claimScopePair("global"); canonical != "global" || legacy != "global" {
		t.Fatalf("global scope pair = %q, %q", canonical, legacy)
	}
}

func TestClaimScopeDualReadsFindLateBareWrites(t *testing.T) {
	s := spaceTestStore(t)
	ctx := t.Context()
	insertLegacyClaim(t, s, "bare", "demo", "A late bare scope claim")
	if err := s.CreateClaim(ctx, &Claim{ID: "prefixed", Scope: "project:demo", Statement: "A prefixed claim", Layer: LayerDecision}); err != nil {
		t.Fatal(err)
	}
	insertLegacyClaim(t, s, "custom", "team:ops", "A custom scoped claim")

	for _, scope := range []string{"demo", "project:demo"} {
		claims, err := s.ListClaims(ctx, scope, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(claims) != 2 {
			t.Fatalf("scope %q returned %d claims, want 2", scope, len(claims))
		}
		for _, c := range claims {
			if c.ID == "custom" {
				t.Fatalf("scope %q leaked a custom scoped claim", scope)
			}
		}
	}
	custom, err := s.ListClaims(ctx, "team:ops", true)
	if err != nil || len(custom) != 1 || custom[0].ID != "custom" {
		t.Fatalf("custom scope read = %+v (%v)", custom, err)
	}
}

func TestClaimScopeSplitMovesBothForms(t *testing.T) {
	s := spaceTestStore(t)
	ctx := t.Context()
	if err := s.UpsertProject(ctx, &Project{ID: "demo", Name: "Demo"}); err != nil {
		t.Fatal(err)
	}
	insertLegacyClaim(t, s, "bare", "demo", "A late bare scope claim")
	if err := s.CreateClaim(ctx, &Claim{ID: "prefixed", Scope: "project:demo", Statement: "A prefixed claim", Layer: LayerDecision}); err != nil {
		t.Fatal(err)
	}
	res, err := s.SplitProject(ctx, "demo", SplitProjectRequest{NewProjectID: "split", NewName: "Split", ClaimIDs: []string{"bare", "prefixed"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.MovedClaims != 2 {
		t.Fatalf("moved claims = %d, want 2", res.MovedClaims)
	}
	for _, id := range []string{"bare", "prefixed"} {
		var scope string
		if err := s.queryRow(ctx, `SELECT scope FROM claims WHERE id = ?`, id).Scan(&scope); err != nil || scope != "project:split" {
			t.Fatalf("claim %s scope = %q (%v)", id, scope, err)
		}
	}
}

func TestClaimScopeDeleteRemovesBothForms(t *testing.T) {
	s := spaceTestStore(t)
	ctx := t.Context()
	if err := s.UpsertProject(ctx, &Project{ID: "demo", Name: "Demo"}); err != nil {
		t.Fatal(err)
	}
	insertLegacyClaim(t, s, "bare", "demo", "A late bare scope claim")
	if err := s.CreateClaim(ctx, &Claim{ID: "prefixed", Scope: "project:demo", Statement: "A prefixed claim", Layer: LayerDecision}); err != nil {
		t.Fatal(err)
	}
	insertLegacyClaim(t, s, "custom", "team:ops", "A custom scoped claim")
	if err := s.DeleteProject(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"bare", "prefixed"} {
		var scope string
		if err := s.queryRow(ctx, `SELECT scope FROM claims WHERE id = ?`, id).Scan(&scope); err == nil {
			t.Fatalf("claim %s survived the Space delete with scope %q", id, scope)
		}
	}
	custom, err := s.ListClaims(ctx, "team:ops", true)
	if err != nil || len(custom) != 1 {
		t.Fatalf("custom scoped claim was deleted: %+v (%v)", custom, err)
	}
}
