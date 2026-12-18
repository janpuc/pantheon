package forge

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	charmssh "github.com/charmbracelet/ssh"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/sshserver"
	"golang.org/x/crypto/ssh"
)

func newTestForge(t *testing.T) (*Manager, *brain.Store) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "pantheon.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := NewManager(store, filepath.Join(tmp, "repos"), "", logger)
	return mgr, store
}

func TestAdvanceWorkerMainBootstrapsAndPreservesLocalHistory(t *testing.T) {
	m, _ := newTestForge(t)
	ctx := t.Context()
	repo, err := m.EnsureRepo(ctx, "repo-space")
	if err != nil {
		t.Fatal(err)
	}
	seed, err := m.HeadCommit(ctx, "repo-space")
	if err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := runGit(ctx, dir, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	git(source, "init", "--initial-branch=main")
	for _, commit := range []string{"Upstream root", "Upstream advances"} {
		git(source, "commit", "--allow-empty", "-m", commit)
		git("", "--git-dir", repo, "fetch", "--", source, "refs/heads/main")
		upstream := git("", "--git-dir", repo, "rev-parse", "FETCH_HEAD")
		pinned, _, err := m.PinWorkerBase(ctx, "repo-space", "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := advanceWorkerMain(ctx, repo, pinned, upstream, pinned == seed)
		if err != nil || got != upstream {
			t.Fatalf("could not advance the mirror: %s %v", got, err)
		}
	}
	head, err := m.HeadCommit(ctx, "repo-space")
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := advanceWorkerMain(ctx, repo, head, seed, false)
	if err != nil || got != head {
		t.Fatalf("divergent upstream replaced Forge main: %s %v", got, err)
	}
	if actual, err := m.HeadCommit(ctx, "repo-space"); err != nil || actual != head {
		t.Fatalf("Forge main changed: %s %v", actual, err)
	}
}

func TestReadCommitPathsAndLandUseThePinnedBase(t *testing.T) {
	m, store := newTestForge(t)
	ctx := t.Context()
	const space = "pinned-base"
	body := strings.Repeat("sample source line\n", maxHeadFileBytes/10)
	land := func(id, parent string, files map[string]string) *LandResult {
		t.Helper()
		ch := &brain.ForgeChange{ID: id, SpaceID: space, Title: id, Status: brain.ForgeStatusReady, Files: files}
		if parent != "" {
			ch.ParentIDs = []string{parent}
		}
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
		result, err := m.LandChange(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	base := land("initial", "", map[string]string{"sample.txt": body, "other.txt": "original\n"}).Change.CommitID
	old, err := m.ReadCommitPaths(ctx, space, base, []string{"sample.txt"})
	if err != nil || len(old) != 1 || old["sample.txt"] != body {
		t.Fatalf("pinned comparison lost its base content: paths=%d bytes=%d error=%v", len(old), len(old["sample.txt"]), err)
	}
	updated := land("newer", base, map[string]string{"sample.txt": "newer copy\n"})
	spaced := land("unrelated", base, map[string]string{"other.txt": "independent edit\n"})
	if spaced.Change.PreLandOpID != updated.Change.CommitID {
		t.Fatalf("unrelated landed change did not preserve the current parent: %+v", spaced.Change)
	}
	stale := &brain.ForgeChange{ID: "stale", SpaceID: space, ParentIDs: []string{base}, Status: brain.ForgeStatusReady, Files: map[string]string{"sample.txt": "stale edit\n"}}
	if err := store.UpsertForgeChange(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LandChange(ctx, stale.ID); !errors.Is(err, brain.ErrStateChanged) {
		t.Fatalf("stale concurrent edit was not rejected: %v", err)
	}
	head, err := m.HeadCommit(ctx, space)
	if err != nil || head != spaced.Change.CommitID {
		t.Fatalf("unsafe change moved main: %q %v", head, err)
	}
}

func TestValidSpaceIDAndRepoPath(t *testing.T) {
	mgr, _ := newTestForge(t)

	for _, valid := range []string{"demo", "alpha-1", "my_space", "v1.2"} {
		if !ValidSpaceID(valid) {
			t.Errorf("expected ValidSpaceID(%q) = true", valid)
		}
		p, err := mgr.RepoPath(valid)
		if err != nil {
			t.Errorf("RepoPath(%q) unexpected error: %v", valid, err)
		}
		if !strings.HasSuffix(p, string(filepath.Separator)+valid+".git") {
			t.Errorf("unexpected RepoPath(%q) = %q", valid, p)
		}
	}

	for _, invalid := range []string{"", "..", "../etc", "a/b", `a\b`, ".hidden", "-dash", "space id", "foo..bar"} {
		if ValidSpaceID(invalid) {
			t.Errorf("expected ValidSpaceID(%q) = false", invalid)
		}
		if _, err := mgr.RepoPath(invalid); err == nil {
			t.Errorf("expected RepoPath(%q) to fail", invalid)
		}
	}
}

func TestEnsureRepoReadHeadAndDelete(t *testing.T) {
	ctx := context.Background()
	mgr, _ := newTestForge(t)

	repoPath, err := mgr.EnsureRepo(ctx, "demo-space")
	if err != nil {
		t.Fatalf("EnsureRepo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoPath, "HEAD")); err != nil {
		t.Fatalf("expected bare repo HEAD to exist: %v", err)
	}

	sha, err := mgr.HeadCommit(ctx, "demo-space")
	if err != nil || len(sha) != 40 {
		t.Fatalf("expected 40-char HeadCommit SHA, got %q err=%v", sha, err)
	}

	// Idempotent second call preserves the same seed commit.
	if _, err := mgr.EnsureRepo(ctx, "demo-space"); err != nil {
		t.Fatalf("second EnsureRepo: %v", err)
	}
	sha2, err := mgr.HeadCommit(ctx, "demo-space")
	if err != nil || sha2 != sha {
		t.Fatalf("expected stable HeadCommit %s, got %s err=%v", sha, sha2, err)
	}

	files, err := mgr.ReadHeadFiles(ctx, "demo-space")
	if err != nil {
		t.Fatalf("ReadHeadFiles: %v", err)
	}
	if got := files["README.md"]; got != "# demo-space\n" {
		t.Fatalf("expected seed README.md, got %q", got)
	}

	if err := mgr.DeleteRepo("demo-space"); err != nil {
		t.Fatalf("DeleteRepo: %v", err)
	}
	if _, err := os.Stat(repoPath); !os.IsNotExist(err) {
		t.Fatalf("expected bare repo to be removed, stat err=%v", err)
	}
}

func TestSmartHTTPInfoRefsCloneAndPush(t *testing.T) {
	ctx := context.Background()
	mgr, store := newTestForge(t)

	ts := httptest.NewServer(mgr.SmartHTTPHandler())
	defer ts.Close()

	// 1. Verify GET /git/<space>.git/info/refs?service=git-upload-pack returns proper pkt-line header.
	resp, err := http.Get(ts.URL + "/git/http-demo.git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatalf("GET info/refs: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d (%s)", resp.StatusCode, string(body))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-git-upload-pack-advertisement" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if !strings.HasPrefix(string(body), "001e# service=git-upload-pack\n0000") {
		t.Fatalf("missing pkt-line prefix in advertisement: %q", string(body))
	}

	// Reject unsupported service and traversal attempts.
	badResp, err := http.Get(ts.URL + "/git/http-demo.git/info/refs?service=git-evil")
	if err != nil {
		t.Fatalf("GET invalid service: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unsupported service, got %d", badResp.StatusCode)
	}

	// 2. End-to-end real git clone over Smart-HTTP.
	cloneDir := filepath.Join(t.TempDir(), "cloned")
	if _, err := runGit(ctx, "", nil, "clone", ts.URL+"/git/http-demo.git", cloneDir); err != nil {
		t.Fatalf("git clone over Smart-HTTP failed: %v", err)
	}
	readmeBytes, err := os.ReadFile(filepath.Join(cloneDir, "README.md"))
	if err != nil || string(readmeBytes) != "# http-demo\n" {
		t.Fatalf("unexpected cloned README.md: %q err=%v", string(readmeBytes), err)
	}

	// 3. Push a new Go file over Smart-HTTP and verify space_symbols are refreshed automatically.
	goSrc := "package demo\n\nfunc ComputeMetric(n int) int {\n\treturn n * 2\n}\n"
	if err := os.WriteFile(filepath.Join(cloneDir, "metric.go"), []byte(goSrc), 0o644); err != nil {
		t.Fatalf("write metric.go: %v", err)
	}
	if _, err := runGit(ctx, cloneDir, nil, "add", "metric.go"); err != nil {
		t.Fatalf("git add: %v", err)
	}
	if _, err := runGit(ctx, cloneDir, nil, "commit", "-m", "Add ComputeMetric"); err != nil {
		t.Fatalf("git commit: %v", err)
	}
	if _, err := runGit(ctx, cloneDir, nil, "push", "origin", "main"); err != nil {
		t.Fatalf("git push over Smart-HTTP failed: %v", err)
	}

	syms, err := store.SearchSpaceSymbols(ctx, "http-demo", "ComputeMetric", 10)
	if err != nil {
		t.Fatalf("SearchSpaceSymbols: %v", err)
	}
	if len(syms) == 0 || syms[0].SymbolName != "ComputeMetric" {
		t.Fatalf("expected ComputeMetric indexed after Smart-HTTP push, got %+v", syms)
	}
}

func TestLandUndoConflictResolveAndSync(t *testing.T) {
	ctx := context.Background()
	mgr, store := newTestForge(t)

	// Missing change returns sql.ErrNoRows.
	if _, err := mgr.LandChange(ctx, "nonexistent"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows for missing change, got %v", err)
	}

	// SyncChange computes structural diff and stores change.
	ch := &brain.ForgeChange{
		SpaceID: "forge-ops",
		Title:   "Add greeting handler",
		Summary: "Adds Greet function and caller",
		Status:  brain.ForgeStatusReady,
		Files: map[string]string{
			"greet.go": "package ops\n\nfunc Greet(name string) string {\n\treturn \"hi \" + name\n}\n",
			"main.go":  "package ops\n\nfunc Run() string {\n\treturn Greet(\"pantheon\")\n}\n",
		},
	}
	synced, err := mgr.SyncChange(ctx, ch)
	if err != nil {
		t.Fatalf("SyncChange: %v", err)
	}
	if !synced.BehaviorChanged || synced.Additions == 0 || synced.DiffAST == "" {
		t.Fatalf("expected structural diff populated by SyncChange, got %+v", synced)
	}

	preHead, err := mgr.HeadCommit(ctx, "forge-ops")
	if err != nil {
		t.Fatalf("HeadCommit before land: %v", err)
	}

	// LandChange commits files atomically onto main and indexes symbols.
	landRes, err := mgr.LandChange(ctx, synced.SpaceID+synced.DisplayID)
	if err != nil {
		t.Fatalf("LandChange: %v", err)
	}
	if landRes.Change.Status != brain.ForgeStatusLanded {
		t.Fatalf("expected landed status, got %q", landRes.Change.Status)
	}
	landedAt := landRes.Change.StatusChangedAt
	if landRes.Change.StatusActor != "user" || landedAt == nil {
		t.Fatalf("land did not record status metadata: %+v", landRes.Change)
	}
	if landRes.Change.PreLandOpID != preHead {
		t.Fatalf("expected PreLandOpID=%s, got %s", preHead, landRes.Change.PreLandOpID)
	}
	if landRes.Change.PostLandOpID == "" || landRes.Change.PostLandOpID == preHead {
		t.Fatalf("expected new PostLandOpID distinct from %s, got %s", preHead, landRes.Change.PostLandOpID)
	}
	if landRes.SymbolsIndexed < 2 {
		t.Fatalf("expected at least 2 symbols indexed, got %d", landRes.SymbolsIndexed)
	}

	headAfterLand, err := mgr.HeadCommit(ctx, "forge-ops")
	if err != nil || headAfterLand != landRes.Change.PostLandOpID {
		t.Fatalf("expected main at %s, got %s err=%v", landRes.Change.PostLandOpID, headAfterLand, err)
	}
	repoPath, err := mgr.RepoPath(synced.SpaceID)
	if err != nil {
		t.Fatal(err)
	}
	message, err := runGit(ctx, "", nil, "--git-dir", repoPath, "log", "-1", "--format=%B", headAfterLand)
	if err != nil || !strings.Contains(string(message), "\nForge-Change: forge-ops #1\n") {
		t.Fatalf("landed commit did not record its Forge change: %q, %v", message, err)
	}
	headFiles, err := mgr.ReadHeadFiles(ctx, "forge-ops")
	if err != nil || !strings.Contains(headFiles["greet.go"], "func Greet") {
		t.Fatalf("expected greet.go on main, got %+v err=%v", headFiles, err)
	}

	// UndoChange atomically rolls main back to PreLandOpID and refreshes symbols.
	undone, err := mgr.UndoChange(ctx, synced.ID)
	if err != nil {
		t.Fatalf("UndoChange: %v", err)
	}
	if undone.Status != brain.ForgeStatusReady || undone.PostLandOpID != "" {
		t.Fatalf("expected ready status with empty PostLandOpID after undo, got %+v", undone)
	}
	stored, err := store.GetForgeChange(ctx, undone.ID)
	if err != nil || stored.StatusActor != "user" || stored.StatusChangedAt == nil || !stored.StatusChangedAt.After(*landedAt) {
		t.Fatalf("undo did not persist fresh status metadata: %+v %v", stored, err)
	}
	headAfterUndo, err := mgr.HeadCommit(ctx, "forge-ops")
	if err != nil || headAfterUndo != preHead {
		t.Fatalf("expected main restored to %s, got %s err=%v", preHead, headAfterUndo, err)
	}
	symsAfterUndo, err := store.SearchSpaceSymbols(ctx, "forge-ops", "Greet", 10)
	if err != nil {
		t.Fatalf("SearchSpaceSymbols after undo: %v", err)
	}
	if len(symsAfterUndo) != 0 {
		t.Fatalf("expected Greet symbol removed after undo, got %+v", symsAfterUndo)
	}

	// Conflict change cannot be landed until ResolveChange is called.
	conflictCh := &brain.ForgeChange{
		SpaceID:     "forge-ops",
		Title:       "Conflicting patch",
		Status:      brain.ForgeStatusConflict,
		HasConflict: true,
		Files:       map[string]string{"note.txt": "resolved content\n"},
	}
	if err := store.UpsertForgeChange(ctx, conflictCh); err != nil {
		t.Fatalf("UpsertForgeChange conflict: %v", err)
	}
	if _, err := mgr.LandChange(ctx, conflictCh.ID); err == nil {
		t.Fatalf("expected LandChange to reject conflicting change")
	}

	resolved, err := mgr.ResolveChange(ctx, conflictCh.ID, "Merged both sides cleanly")
	if err != nil {
		t.Fatalf("ResolveChange: %v", err)
	}
	if resolved.HasConflict || resolved.Status != brain.ForgeStatusReady {
		t.Fatalf("expected conflict cleared and ready status, got %+v", resolved)
	}
	if !strings.Contains(resolved.Summary, "Merged both sides cleanly") {
		t.Fatalf("expected resolve notes in summary, got %q", resolved.Summary)
	}

	if _, err := mgr.LandChange(ctx, resolved.ID); err != nil {
		t.Fatalf("LandChange after ResolveChange failed: %v", err)
	}

	// Abandoned change cannot be landed.
	abandonedCh := &brain.ForgeChange{
		SpaceID: "forge-ops",
		Title:   "Old experiment",
		Status:  brain.ForgeStatusReady,
	}
	if err := store.UpsertForgeChange(ctx, abandonedCh); err != nil {
		t.Fatalf("UpsertForgeChange abandoned: %v", err)
	}
	ab, err := mgr.AbandonChange(ctx, abandonedCh.ID)
	if err != nil || ab.Status != brain.ForgeStatusAbandoned {
		t.Fatalf("AbandonChange: %+v err=%v", ab, err)
	}
	if _, err := mgr.LandChange(ctx, ab.ID); err == nil {
		t.Fatalf("expected LandChange to reject abandoned change")
	}
}

func TestComputeStructuralDiffBehaviorVsWhitespace(t *testing.T) {
	ctx := context.Background()

	before := map[string]string{
		"calc.go": "package calc\n\nfunc Add(a int, b int) int {\n\treturn a + b\n}\n",
	}
	whitespaceOnly := map[string]string{
		"calc.go": "package calc\n\n\nfunc Add(a int,   b int) int {\n    return a + b\n}\n",
	}
	behavioral := map[string]string{
		"calc.go": "package calc\n\nfunc Add(a int, b int) int {\n\treturn a + b + 1\n}\n",
	}

	wsRes := ComputeStructuralDiff(ctx, before, whitespaceOnly)
	if wsRes.BehaviorChanged {
		t.Fatalf("expected whitespace-only change to have BehaviorChanged=false, got true (DiffAST=%q)", wsRes.DiffAST)
	}
	if wsRes.Additions == 0 || wsRes.Deletions == 0 || wsRes.DiffText == "" {
		t.Fatalf("expected non-empty unified diff stats for whitespace edit, got %+v", wsRes)
	}

	behRes := ComputeStructuralDiff(ctx, before, behavioral)
	if !behRes.BehaviorChanged {
		t.Fatalf("expected logic edit to have BehaviorChanged=true, got false (DiffAST=%q)", behRes.DiffAST)
	}
	if behRes.Additions != 1 || behRes.Deletions != 1 {
		t.Fatalf("expected 1 addition and 1 deletion, got +%d -%d", behRes.Additions, behRes.Deletions)
	}
	if behRes.DiffAST == "" {
		t.Fatalf("expected non-empty DiffAST")
	}

	// Directly verify pure-Go structural fallback behavior as well.
	pureWS, _ := computePureGoStructuralDiff([]string{"calc.go"}, before, whitespaceOnly)
	if pureWS {
		t.Fatalf("expected pure-Go fallback to detect whitespace-only change as non-behavioral")
	}
	pureBeh, pureAST := computePureGoStructuralDiff([]string{"calc.go"}, before, behavioral)
	if !pureBeh || pureAST == "" {
		t.Fatalf("expected pure-Go fallback to detect logic change as behavioral, got changed=%v ast=%q", pureBeh, pureAST)
	}
}

func TestIndexFilesSearchLatencyAndSymbolContext(t *testing.T) {
	ctx := context.Background()
	_, store := newTestForge(t)

	files := map[string]string{
		"internal/service.go": strings.Join([]string{
			"package service",
			"",
			"const DefaultTimeout = 30",
			"",
			"type OrderService struct {",
			"\tName string",
			"}",
			"",
			"func (s *OrderService) ProcessOrder(id string) error {",
			"\treturn validateOrder(id)",
			"}",
			"",
			"func validateOrder(id string) error {",
			"\treturn nil",
			"}",
		}, "\n"),
		"cmd/main.go": strings.Join([]string{
			"package main",
			"",
			"func main() {",
			"\tvar svc OrderService",
			"\t_ = svc.ProcessOrder(\"ord-1\")",
			"}",
		}, "\n"),
		"web/client.ts": strings.Join([]string{
			"export interface OrderPayload { id: string; }",
			"export async function fetchOrder(id: string): Promise<OrderPayload> {",
			"  return { id };",
			"}",
		}, "\n"),
		"scripts/worker.py": strings.Join([]string{
			"class QueueRunner:",
			"    def dispatch_job(self, job_id):",
			"        return job_id",
		}, "\n"),
		"crates/core.rs": strings.Join([]string{
			"pub struct LedgerEntry { pub id: u64 }",
			"pub fn verify_ledger(entry: &LedgerEntry) -> bool { entry.id > 0 }",
		}, "\n"),
		"index.scip.json": `{
			"documents": [{
				"relative_path": "proto/billing.go",
				"symbols": [{
					"symbol": "scip-go gomod example.com/app v0.0.0 proto/ChargeInvoice().",
					"display_name": "ChargeInvoice",
					"kind": "func",
					"signature_documentation": {"text": "func ChargeInvoice(invID string) error"}
				}],
				"occurrences": [
					{"range": [9, 5, 18], "symbol": "scip-go gomod example.com/app v0.0.0 proto/ChargeInvoice().", "symbol_roles": 1},
					{"range": [24, 2, 15], "symbol": "scip-go gomod example.com/app v0.0.0 proto/ChargeInvoice().", "symbol_roles": 0}
				]
			}]
		}`,
	}

	var symbols []brain.SpaceSymbol
	if elapsed := bestOfLatency(func() { symbols = IndexFiles("codeintel-demo", files) }); elapsed > 200*time.Millisecond {
		t.Fatalf("IndexFiles took too long: %v", elapsed)
	}
	if len(symbols) < 8 {
		t.Fatalf("expected at least 8 symbols across SCIP/Go/TS/Py/Rust, got %d", len(symbols))
	}

	byName := make(map[string]brain.SpaceSymbol, len(symbols))
	for _, s := range symbols {
		byName[s.SymbolName] = s
	}

	proc, ok := byName["ProcessOrder"]
	if !ok || proc.Kind != "method" || proc.Line != 9 {
		t.Fatalf("expected ProcessOrder method at line 9, got %+v", proc)
	}
	if !strings.Contains(strings.Join(proc.Callers, ","), "cmd/main.go:5") {
		t.Fatalf("expected cmd/main.go:5 in ProcessOrder callers, got %+v", proc.Callers)
	}

	if scipSym, ok := byName["ChargeInvoice"]; !ok || scipSym.Line != 10 || !strings.Contains(strings.Join(scipSym.Callers, ","), "proto/billing.go:25") {
		t.Fatalf("expected SCIP ChargeInvoice at line 10 with caller proto/billing.go:25, got %+v", scipSym)
	}
	if _, ok := byName["fetchOrder"]; !ok {
		t.Fatalf("expected TypeScript fetchOrder symbol")
	}
	if _, ok := byName["dispatch_job"]; !ok {
		t.Fatalf("expected Python dispatch_job symbol")
	}
	if _, ok := byName["verify_ledger"]; !ok {
		t.Fatalf("expected Rust verify_ledger symbol")
	}

	if err := store.ReplaceSpaceSymbols(ctx, "codeintel-demo", symbols); err != nil {
		t.Fatalf("ReplaceSpaceSymbols: %v", err)
	}

	var hits []brain.SpaceSymbol
	var err error
	searchElapsed := bestOfLatency(func() { hits, err = store.SearchSpaceSymbols(ctx, "codeintel-demo", "ProcessOrder", 10) })
	if err != nil {
		t.Fatalf("SearchSpaceSymbols: %v", err)
	}
	if len(hits) == 0 || hits[0].SymbolName != "ProcessOrder" {
		t.Fatalf("expected ProcessOrder hit, got %+v", hits)
	}
	if searchElapsed > 30*time.Millisecond {
		t.Fatalf("expected SearchSpaceSymbols <30ms, took %v", searchElapsed)
	}

	var md string
	ctxElapsed := bestOfLatency(func() {
		md = BuildSymbolContext(ctx, store, "codeintel-demo", "How does ProcessOrder call validateOrder or ChargeInvoice?", 8)
	})
	if ctxElapsed > 30*time.Millisecond {
		t.Fatalf("expected BuildSymbolContext <30ms, took %v", ctxElapsed)
	}
	if !strings.Contains(md, "ProcessOrder") || !strings.Contains(md, "validateOrder") || !strings.Contains(md, "ChargeInvoice") {
		t.Fatalf("expected BuildSymbolContext markdown to include matched symbols, got:\n%s", md)
	}
}

func TestSmartHTTPGzipRequestAndServeSSHGit(t *testing.T) {
	ctx := context.Background()
	mgr, _ := newTestForge(t)

	// 1. Verify Smart-HTTP handles Content-Encoding: gzip cleanly (empty flush packet 0000).
	ts := httptest.NewServer(mgr.SmartHTTPHandler())
	defer ts.Close()

	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write([]byte("0000"))
	_ = gz.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/git/gzip-demo.git/git-upload-pack", &gzBuf)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST gzip upload-pack: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK for gzipped upload-pack, got %d", resp.StatusCode)
	}

	// 2. Verify ServeSSHGit wired into sshserver handles real git-upload-pack over SSH.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("new public key: %v", err)
	}

	srv, err := sshserver.New(sshserver.Config{
		Addr:           "127.0.0.1:0",
		HostKeyPath:    filepath.Join(t.TempDir(), "ssh_host_ed25519_key"),
		AuthorizedKeys: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " dev@pantheon\n",
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		GitHandler: func(sess charmssh.Session, service, repoPath string) error {
			return mgr.ServeSSHGit(sess.Context(), sess, service, repoPath)
		},
	})
	if err != nil {
		t.Fatalf("sshserver.New: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("sshserver.Start: %v", err)
	}
	defer func() {
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}()

	client, err := ssh.Dial("tcp", srv.Addr(), &ssh.ClientConfig{
		User:            "dev",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("ssh.Dial: %v", err)
	}
	defer client.Close()

	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer sess.Close()

	// Send git flush packet "0000" so git-upload-pack advertises refs and exits cleanly.
	sess.Stdin = strings.NewReader("0000")
	out, err := sess.CombinedOutput("git-upload-pack '/git/ssh-demo.git'")
	if err != nil {
		t.Fatalf("ssh git-upload-pack failed: %v (out=%q)", err, string(out))
	}
	if !strings.Contains(string(out), "refs/heads/main") {
		t.Fatalf("expected refs/heads/main advertisement from ServeSSHGit, got %q", string(out))
	}

	// Reject traversal paths over SSH.
	badSess, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession bad: %v", err)
	}
	defer badSess.Close()
	if out, err := badSess.CombinedOutput("git-upload-pack '../../etc/passwd'"); err == nil {
		t.Fatalf("expected traversal rejection, got output %q", string(out))
	}
}

func TestLandEmptyCommitAndBestEffortMirrorRedaction(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "pantheon.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	secretToken := "ghp_super_secret_token_987654"
	mgr := NewManager(store, filepath.Join(tmp, "repos"), secretToken, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// Configure a Space with an unreachable HTTPS mirror URL; local Land must still succeed
	// and never leak the token into MirrorError.
	if err := store.UpsertProject(ctx, &brain.Project{
		ID:      "mirror-space",
		Name:    "Mirror Space",
		RepoURL: "https://127.0.0.1:1/nonexistent/repo.git",
	}); err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}

	ch := &brain.ForgeChange{
		SpaceID: "mirror-space",
		Title:   "Empty metadata land",
		Summary: "Records a checkpoint commit with no file payload",
		Status:  brain.ForgeStatusReady,
	}
	if err := store.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatalf("UpsertForgeChange: %v", err)
	}

	res, err := mgr.LandChange(ctx, ch.ID)
	if err != nil {
		t.Fatalf("LandChange with failing mirror must succeed locally, got err=%v", err)
	}
	if res.Change.Status != brain.ForgeStatusLanded || res.Change.PostLandOpID == "" {
		t.Fatalf("expected landed change with commit sha, got %+v", res.Change)
	}
	if res.Mirrored {
		t.Fatalf("expected Mirrored=false for unreachable mirror")
	}
	if res.MirrorError == "" {
		t.Fatalf("expected MirrorError populated for unreachable mirror")
	}
	if strings.Contains(res.MirrorError, secretToken) {
		t.Fatalf("MirrorError leaked GitToken: %q", res.MirrorError)
	}
}

func TestTitleIsRefusalOrChatter(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{"I can't complete this task as specified because I don't have access to", true},
		{"I'm sorry but I cannot do that", true},
		{"I fixed the tests and updated the docs", true},
		{"Sorry, this request needs more context", true},
		{"As an AI language model I cannot edit files", true},
		{"The worker is unable to connect to the repository", true},
		{"Add edit support to existing todo app", false},
		{"Update the sensor fallback behavior", false},
		{"I/O scheduler latency improvements", false},
		{"", false},
	} {
		if got := TitleIsRefusalOrChatter(tc.raw); got != tc.want {
			t.Errorf("TitleIsRefusalOrChatter(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestSanitizeChangeTitleAndLandClosesLegacyInbox(t *testing.T) {
	got := SanitizeChangeTitle("# `todo-go` — Build SQLite CLI\nRequirements:\n- Add list command", "fallback")
	if got != "todo-go - Build SQLite CLI" {
		t.Fatalf("unexpected sanitized single-line title: %q", got)
	}
	long := "Implement a comprehensive distributed SQLite CLI application with Requirements and multi-line output"
	trunc := SanitizeChangeTitle(long, "fallback")
	if trunc != "Implement a comprehensive distributed SQLite CLI application with" {
		t.Fatalf("must keep whole words within 72 characters: %q", trunc)
	}
	if got := SanitizeChangeTitle("Add a new todo edit command?\tExtra requirements. Do not include those.", "fallback"); got != "Add a new todo edit command" {
		t.Fatalf("must stop at the first sentence: %q", got)
	}

	brief := "In package strx (strx/strx.go), add an exported function:\n\n  func Count(s, sub string) int"
	if got := SanitizeChangeTitle(brief, "fallback"); got != "In package strx (strx/strx.go), add an exported function" {
		t.Fatalf("must keep the whole first sentence: %q", got)
	}

	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "pantheon.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	_ = store.UpsertProject(ctx, &brain.Project{ID: "todo-go", Name: "todo-go"})
	runID := "run-close-inbox-1"
	if err := store.CreateTask(ctx, &brain.Task{
		ProjectID:      "todo-go",
		Title:          "Review build",
		Kind:           brain.TaskKindHumanGate,
		Status:         brain.TaskStatusWaitingHuman,
		ClaimedByRunID: runID,
		Card:           &brain.InboxCard{RunID: runID, Summary: "ready"},
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	mgr := NewManager(store, filepath.Join(tmp, "repos"), "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	ch, err := mgr.SyncChange(ctx, &brain.ForgeChange{
		SpaceID: "todo-go",
		RunID:   runID,
		Title:   "## `todo-go` Build MVP\nExtra prompt lines ignored",
		Status:  brain.ForgeStatusReady,
		Files:   map[string]string{"main.go": "package main\nfunc main() {}\n"},
	})
	if err != nil {
		t.Fatalf("SyncChange: %v", err)
	}
	if strings.Contains(ch.Title, "\n") || strings.Contains(ch.Title, "`") {
		t.Fatalf("SyncChange did not sanitize title: %q", ch.Title)
	}

	if _, err := mgr.LandChange(ctx, ch.ID); err != nil {
		t.Fatalf("LandChange: %v", err)
	}
	openTasks, err := store.ListTasks(ctx, "todo-go", brain.TaskStatusWaitingHuman)
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(openTasks) != 0 {
		t.Fatalf("expected LandChange to close legacy waiting_human tasks, still found %d", len(openTasks))
	}
}

func TestIsSecretPathCoversCredentialPatterns(t *testing.T) {
	for _, path := range []string{
		".env", ".env.local", ".env.production", "config/.env.staging",
		"certs/server.pem", "certs/tls.key", "id_rsa", "id_rsa.pub", "home/id_rsa_old",
		"cert.p12", "cert.pfx", ".netrc", ".npmrc", "kubeconfig", "kubeconfig.yaml",
		"terraform.tfstate", "deploy/secrets.yaml", "secrets.json", ".git/config", ".git/objects/ab/cd",
	} {
		if !IsSecretPath(path) {
			t.Errorf("%q was not treated as a secret path", path)
		}
	}
	for _, path := range []string{
		"main.go", "app.env.example", "keys.go", "publickey.go", "README.md",
		"config/app.yaml", "secretsmanager.go", "docs/notes.txt",
	} {
		if IsSecretPath(path) {
			t.Errorf("%q was treated as a secret path", path)
		}
	}
}

// bestOfLatency returns the fastest of five runs. A single sample fails under the race
// detector when the whole suite runs in parallel on a small worker, while the best of
// five still catches a real slowdown because every sample would exceed the budget.
func bestOfLatency(fn func()) time.Duration {
	best := time.Duration(1<<63 - 1)
	for range 5 {
		start := time.Now()
		fn()
		best = min(best, time.Since(start))
	}
	return best
}
