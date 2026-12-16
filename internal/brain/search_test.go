package brain

import (
	"context"
	"testing"
)

func TestSearchClaimsRRFAndTypoRecall(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(ctx, DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	if engines := store.SearchEngines(); len(engines) == 0 {
		t.Fatalf("expected non-empty search engines")
	}

	claims := []*Claim{
		{Scope: "project:demo", Layer: LayerWorldFact, Statement: "Kubernetes SandboxWarmPool claims pre-warmed worker pods in under 100ms.", Confidence: 0.9, Embedding: []float32{0.9, 0.1, 0.0}},
		{Scope: "project:demo", Layer: LayerWorldFact, Statement: "PostgreSQL LISTEN and NOTIFY delivers realtime state pulses with zero polling.", Confidence: 0.9, Embedding: []float32{0.1, 0.9, 0.0}},
		{Scope: "project:demo", Layer: LayerWorldFact, Statement: "Unrelated bakery recipe for sourdough bread hydration.", Confidence: 0.9, Embedding: []float32{0.0, 0.0, 1.0}},
	}
	for _, c := range claims {
		if err := store.CreateClaim(ctx, c); err != nil {
			t.Fatalf("create claim: %v", err)
		}
	}

	// Typo query ("Kubernets SandbxWarmPol") should still rank the Kubernetes claim #1 via trigram + BM25 RRF.
	hits, err := store.SearchClaims(ctx, "project:demo", "Kubernets SandbxWarmPol", nil, 3)
	if err != nil || len(hits) == 0 {
		t.Fatalf("search failed: %v", err)
	}
	if hits[0].ID != claims[0].ID {
		t.Fatalf("expected Kubernetes claim #1 on typo query, got %q", hits[0].Statement)
	}

	// Dense vector query aligned with PostgreSQL claim should fuse cleanly and rank it #1.
	hits2, err := store.SearchClaims(ctx, "project:demo", "realtime pulses", []float32{0.05, 0.95, 0.0}, 3)
	if err != nil || len(hits2) == 0 {
		t.Fatalf("hybrid search failed: %v", err)
	}
	if hits2[0].ID != claims[1].ID {
		t.Fatalf("expected PostgreSQL claim #1 on hybrid RRF query, got %q", hits2[0].Statement)
	}
}

func TestCheckpointsAndPasskeysCRUD(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(ctx, DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	cp := &ForgeCheckpoint{
		ChangeID: "chg-1", RunID: "run-1", StepNum: 2, Kind: "workspace",
		Blake3Hash: "abc123", JJOpID: "op-1", CommitID: "deadbeef", StateJSON: `{"files":{"a.go":"package a"}}`, SizeBytes: 42,
	}
	if err := store.CreateForgeCheckpoint(ctx, cp); err != nil {
		t.Fatalf("create checkpoint: %v", err)
	}
	latest, err := store.GetLatestForgeCheckpoint(ctx, "chg-1")
	if err != nil || latest.Blake3Hash != "abc123" || latest.StepNum != 2 {
		t.Fatalf("unexpected latest checkpoint: %+v err=%v", latest, err)
	}

	pk := &PasskeyCredential{
		UserID: "operator", CredentialID: "cred-xyz", PublicKeyCOSE: []byte{0xa5, 0x01, 0x02},
		SignCount: 1, Name: "MacBook TouchID", PRFSupported: true,
	}
	if err := store.CreatePasskeyCredential(ctx, pk); err != nil {
		t.Fatalf("create passkey: %v", err)
	}
	got, err := store.GetPasskeyCredentialByCredID(ctx, "cred-xyz")
	if err != nil || !got.PRFSupported || got.Name != "MacBook TouchID" {
		t.Fatalf("unexpected passkey: %+v err=%v", got, err)
	}
	if err := store.UpdatePasskeyUsage(ctx, got.ID, 5); err != nil {
		t.Fatalf("update passkey usage: %v", err)
	}
	if err := store.DeletePasskeyCredential(ctx, got.ID); err != nil {
		t.Fatalf("delete passkey: %v", err)
	}
}
