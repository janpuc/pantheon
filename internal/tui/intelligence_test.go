package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/localai"
)

type stubLocalAIProvider struct {
	name      string
	deltas    []string
	nextStep  string
	risk      localai.CommandRisk
	triage    string
	tabTitle  string
	ocrText   string
	prewarmed bool
}

func (s *stubLocalAIProvider) Name() string {
	if s.name == "" {
		return "apple"
	}
	return s.name
}

func (s *stubLocalAIProvider) Status() localai.ProviderStatus {
	return localai.ProviderStatus{
		Requested:       "auto",
		Active:          s.Name(),
		Available:       true,
		NativeCompiled:  s.Name() == "apple",
		AppleAvailable:  s.Name() == "apple",
		VisionAvailable: s.Name() == "apple",
	}
}

func (s *stubLocalAIProvider) Prewarm(_ context.Context, _ localai.PrewarmRequest) {
	s.prewarmed = true
}

func (s *stubLocalAIProvider) StreamComplete(_ context.Context, _ localai.CompleteRequest, onDelta func(string)) (string, error) {
	var b strings.Builder
	for _, d := range s.deltas {
		b.WriteString(d)
		if onDelta != nil {
			onDelta(d)
		}
	}
	return b.String(), nil
}

func (s *stubLocalAIProvider) NextStep(_ context.Context, _ localai.NextStepRequest) (string, error) {
	return s.nextStep, nil
}

func (s *stubLocalAIProvider) ClassifyCommand(_ context.Context, _ localai.ClassifyCommandRequest) (localai.CommandRisk, error) {
	return s.risk, nil
}

func (s *stubLocalAIProvider) TriageOutput(_ context.Context, _ localai.TriageOutputRequest) (string, error) {
	return s.triage, nil
}

func (s *stubLocalAIProvider) SummarizeTitle(_ context.Context, _ localai.TabTitleRequest) (string, error) {
	return s.tabTitle, nil
}

func (s *stubLocalAIProvider) OCRImage(_ context.Context, _ string) (string, error) {
	return s.ocrText, nil
}

func TestNextStepChipEmptyComposerAndTabAccept(t *testing.T) {
	m := NewModel(nil, "")
	m.width = 100
	m.height = 30
	m.ready = true
	m.localAI = &stubLocalAIProvider{name: "apple", nextStep: "Run the unit tests"}

	m.nextStepSeq = 1
	nextModel, _ := m.Update(nextStepChipMsg{seq: 1, scope: "", chip: "Run the unit tests"})
	m = nextModel.(Model)

	if m.ghostSuffix != "Run the unit tests" {
		t.Fatalf("ghostSuffix = %q, want %q", m.ghostSuffix, "Run the unit tests")
	}
	dock := m.renderStreamBottomDock(100)
	if !strings.Contains(dock, "Run the unit tests") {
		t.Fatalf("empty composer dock should render next-step chip, got:\n%s", dock)
	}

	// Tab always accepts 1 word even on empty-composer next-step chips; Right Arrow / Shift+Tab accepts all.
	nextModel, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = nextModel.(Model)
	if m.composer.Value() != "Run" {
		t.Fatalf("Tab should accept 1 word from empty-composer chip, got %q", m.composer.Value())
	}
	if m.ghostSuffix != " the unit tests" {
		t.Fatalf("remaining ghostSuffix after 1-word Tab = %q, want %q", m.ghostSuffix, " the unit tests")
	}

	nextModel, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m = nextModel.(Model)
	if m.composer.Value() != "Run the unit tests" {
		t.Fatalf("Right Arrow should accept full remaining chip, got %q", m.composer.Value())
	}
	if m.ghostSuffix != "" {
		t.Fatalf("ghostSuffix should clear after accepting full chip, got %q", m.ghostSuffix)
	}
}

func TestCommandModeRiskBadgeAndApprovalRiskBadge(t *testing.T) {
	m := NewModel(nil, "")
	m.width = 110
	m.height = 30
	m.ready = true

	// 1. Enter ! Command Mode and type a destructive command -> instant 0ms badge.
	m.setComposerMode(modeCommand)
	m.composer.SetValue("rm -rf ./dist")
	m.scheduleCommandRiskCheck("rm -rf ./dist")
	if m.cmdRiskPreview == nil || m.cmdRiskPreview.Risk != localai.RiskDestructive {
		t.Fatalf("expected instant destructive risk preview, got %+v", m.cmdRiskPreview)
	}
	dock := m.renderStreamBottomDock(110)
	if !strings.Contains(dock, "destructive") {
		t.Fatalf("expected destructive badge under ! composer, got:\n%s", dock)
	}

	// 2. Bridge approval bar shows instant risk badge + gloss.
	ap := &LocalApprovalRequest{
		Kind:     "exec",
		Command:  "git status -sb",
		Cwd:      "/tmp/repo",
		Decision: make(chan bool, 1),
	}
	m.pendingApproval = ap
	m.startApprovalRiskCheck(ap)
	if m.approvalRisk == nil || m.approvalRisk.Risk != localai.RiskReadOnly {
		t.Fatalf("expected instant read-only risk on approval bar, got %+v", m.approvalRisk)
	}
	dock = m.renderStreamBottomDock(110)
	if !strings.Contains(dock, "read-only") || !strings.Contains(dock, "Enter/y Allow") || strings.Contains(dock, "[Run (y)]") {
		t.Fatalf("approval bar should render clean 2-row Platinum card without [Run (y)] brackets, got:\n%s", dock)
	}
}

func TestFailedLocalCmdTriageRenderedOnHeader(t *testing.T) {
	m := NewModel(nil, "")
	m.width = 110
	m.height = 30
	m.ready = true
	m.items = []ChatItem{
		{
			Role:     "local_cmd",
			Command:  "go test ./...",
			ExitCode: 1,
			Text:     "FAIL\nauth.go:42: nil pointer dereference\nline 3\nline 4\nline 5\nline 6\nline 7",
		},
	}

	nextModel, _ := m.Update(cmdTriageMsg{itemIdx: 0, summary: "nil pointer in auth.go:42"})
	m = nextModel.(Model)

	doc, _, _ := RenderStreamDocument(m.theme, m.items, StreamRenderOptions{Width: 110})
	if !strings.Contains(doc, "exit 1") || !strings.Contains(doc, "nil pointer in auth.go:42") {
		t.Fatalf("expected collapsed failed ! header to include triage summary, got:\n%s", doc)
	}
}

func TestSemanticTabTitleUpdateAndReset(t *testing.T) {
	m := NewModel(nil, "")
	m.activeTab = TabStream
	if got := m.terminalTitleContext(); got != "Φ Pantheon" {
		t.Fatalf("initial title = %q, want Φ Pantheon", got)
	}

	nextModel, _ := m.Update(semanticTitleMsg{scope: "", title: "Fix SQLite Lock"})
	m = nextModel.(Model)
	if got := m.terminalTitleContext(); got != "Φ Pantheon › Fix SQLite Lock" {
		t.Fatalf("semantic title = %q, want %q", got, "Φ Pantheon › Fix SQLite Lock")
	}

	// Legacy InboxOpenCount alone must NOT cause ghost waiting badges.
	m.status = &StatusPayload{InboxOpenCount: 2}
	if got := m.terminalTitleContext(); got != "Φ Pantheon › Fix SQLite Lock" {
		t.Fatalf("legacy InboxOpenCount should not trigger ghost badge, got %q", got)
	}

	// Open Forge ready/gate changes drive Φ (N).
	m.forgeChanges = []brain.ForgeChange{
		{ID: "c1", SpaceID: "api", Title: "Fix SQLite Lock", Status: brain.ForgeStatusReady},
		{ID: "c2", SpaceID: "web", Title: "Approve deploy", Status: brain.ForgeStatusGate},
	}
	if got := m.terminalTitleContext(); got != "Φ (2) Pantheon › Fix SQLite Lock" {
		t.Fatalf("semantic title with open Forge count = %q, want %q", got, "Φ (2) Pantheon › Fix SQLite Lock")
	}
	if strings.ContainsAny(m.terminalTitleContext(), "/·—–\"") {
		t.Fatalf("title must not contain slashes, middle dots, dashes, or quotes: %q", m.terminalTitleContext())
	}
}

func TestAttachmentSecretGuardPauseAndDrop(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "leak.env")
	if err := os.WriteFile(secretFile, []byte("GITHUB_TOKEN=ghp_1234567890abcdef1234567890abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := NewModel(nil, "")
	m.width = 110
	m.height = 30
	m.ready = true

	cmd := m.cmdScanAndUploadFilesCtx(context.Background(), []string{secretFile})
	if cmd == nil {
		t.Fatalf("expected scan command")
	}
	msg := cmd()
	nextModel, _ := m.Update(msg)
	m = nextModel.(Model)

	if m.pendingSecret == nil {
		t.Fatalf("expected secret guard to pause upload before attaching")
	}
	dock := m.renderStreamBottomDock(110)
	if !strings.Contains(dock, "Possible secret in") || !strings.Contains(dock, "GitHub token") || !strings.Contains(dock, "[Drop (n)]") {
		t.Fatalf("expected amber secret confirmation bar, got:\n%s", dock)
	}

	// Pressing n drops the flagged attachment cleanly.
	nextModel, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = nextModel.(Model)
	if m.pendingSecret != nil {
		t.Fatalf("expected pendingSecret to clear after pressing n")
	}
	if !strings.Contains(m.notice, "dropped leak.env") {
		t.Fatalf("expected dropped notice, got %q", m.notice)
	}
}

func TestIntelligenceSlashCommandPersistsConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")

	m := NewModel(nil, "")
	m.width = 100
	m.height = 30
	m.configPath = cfgPath

	nextModel, _ := m.submitComposerText("/intelligence provider off")
	m = nextModel.(Model)
	if m.effectiveLocalAI().Name() != "off" {
		t.Fatalf("expected active provider off, got %q", m.effectiveLocalAI().Name())
	}

	loaded := config.LoadFromDir(dir)
	if loaded.Intelligence.EffectiveProvider() != "off" {
		t.Fatalf("persisted intelligence.provider = %q, want off", loaded.Intelligence.EffectiveProvider())
	}

	nextModel, _ = m.submitComposerText("/intelligence command_risk false")
	m = nextModel.(Model)
	loaded = config.LoadFromDir(dir)
	if loaded.Intelligence.CommandRiskEnabled() {
		t.Fatalf("expected persisted intelligence.command_risk = false")
	}
}

func TestSingleLetterGhostDebounceAndSanitizedClear(t *testing.T) {
	m := NewModel(nil, "")
	m.width = 100
	m.height = 30
	m.ready = true
	m.autocompleteEnabled = true
	m.localAI = &stubLocalAIProvider{name: "apple"}

	// Single-letter input must continue triggering ghost-text debounce.
	m.composer.SetValue("T")
	m.composer.CursorEnd()
	cmd := m.scheduleGhostDebounce("T", 0)
	if cmd == nil {
		t.Fatalf("expected single-letter prefix 'T' to schedule ghost debounce")
	}

	// Valid single-letter completion renders cleanly.
	nextModel, _ := m.Update(ghostStreamDeltaMsg{
		seq:    m.ghostSeq,
		scope:  m.project,
		mode:   modeNormal,
		prefix: "T",
		done:   true,
		full:   "ell me what changed",
	})
	m = nextModel.(Model)
	if m.ghostSuffix != "ell me what changed" {
		t.Fatalf("ghostSuffix = %q, want %q", m.ghostSuffix, "ell me what changed")
	}

	// Rejected completion (done=true, full="") must clear any tentative ghostSuffix.
	nextModel, _ = m.Update(ghostStreamDeltaMsg{
		seq:    m.ghostSeq,
		scope:  m.project,
		mode:   modeNormal,
		prefix: "T",
		done:   true,
		full:   "",
	})
	m = nextModel.(Model)
	if m.ghostSuffix != "" {
		t.Fatalf("expected empty done message to clear ghostSuffix, got %q", m.ghostSuffix)
	}
}
