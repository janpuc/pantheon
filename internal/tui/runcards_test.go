package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
)

// runCardEvents is the conversation of one delivered run: the user asks, the run starts,
// a parallel agent joins with its own run and finishes, and the change is delivered.
func runCardEvents(t *testing.T) []StreamEventPayload {
	t.Helper()
	return []StreamEventPayload{
		storedEvent(t, "user_msg", `{"text":"Add the rate limit"}`),
		storedEvent(t, "run_card", `{"run_id":"run-1","space_id":"demo","state":"started","text":"Started work in demo.","model":"test/model-a","change_id":"ch-1","display_id":"#13"}`),
		storedEvent(t, "run_card", `{"run_id":"run-1","space_id":"demo","state":"forked","fork_kind":"parallel","related_run_id":"run-2","model":"test/model-b","text":"Another agent started a parallel build."}`),
		storedEvent(t, "run_card", `{"run_id":"run-2","space_id":"demo","state":"started","text":"Started work in demo.","model":"test/model-b"}`),
		storedEvent(t, "run_card", `{"run_id":"run-2","space_id":"demo","state":"failed","reason":"Lost the race"}`),
		storedEvent(t, "run_card", `{"run_id":"run-1","space_id":"demo","state":"delivered","text":"Delivered demo #13.","change_id":"ch-1","display_id":"#13","diff_stat":"4 files changed, +117/-18"}`),
	}
}

func runCardModel(t *testing.T, events []StreamEventPayload) Model {
	t.Helper()
	m := testModel(t, 120, 36)
	m.project = "demo"
	m.forgeChanges = []brain.ForgeChange{{ID: "ch-1", RunID: "run-1", SpaceID: "demo", Number: 13, Title: "Add the rate limit", Status: brain.ForgeStatusLanded}}
	m.items = m.mapEventsToChatItems(events)
	m.refreshViewportContent()
	return m
}

func renderedStream(m Model) string {
	return stripOSCAndCSI(strings.Join(m.streamDocLines, "\n"))
}

// TestRunCardsFoldIntoOneCardPerRun checks that the milestones of a run and of the run it
// forked become one card with one fork row.
func TestRunCardsFoldIntoOneCardPerRun(t *testing.T) {
	m := runCardModel(t, runCardEvents(t))
	if len(m.items) != 2 || m.items[1].RunCard == nil {
		t.Fatalf("expected the prompt and one card, got %+v", m.items)
	}
	card := m.items[1].RunCard
	if card.RunID != "run-1" || card.State != "delivered" || card.ChangeID != "ch-1" || card.DisplayID != "#13" {
		t.Fatalf("expected the delivered run-1 card, got %+v", card)
	}
	if len(card.Forks) != 1 || card.Forks[0].ID != "run-2" || card.Forks[0].Kind != "parallel" || card.Forks[0].State != "failed" {
		t.Fatalf("expected the parallel run as one failed fork row, got %+v", card.Forks)
	}
}

// TestDeliveredRunCardShowsTheOutcomeAndOffersUndo checks the collapsed card: the title,
// the end state in plain words, the fork row and the Undo key, and nothing technical.
func TestDeliveredRunCardShowsTheOutcomeAndOffersUndo(t *testing.T) {
	m := runCardModel(t, runCardEvents(t))
	plain := renderedStream(m)
	for _, want := range []string{"Add the rate limit", "Delivered #13, +117 -18, verified", "model-b", "parallel build", "failed", "u undo"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q on the card, got:\n%s", want, plain)
		}
	}
	for _, unwanted := range []string{"Forge", "Checks", "Diff", "Steps"} {
		if strings.Contains(plain, unwanted) {
			t.Fatalf("expected no %q on a collapsed card, got:\n%s", unwanted, plain)
		}
	}

	m.forgeChanges[0].Status = brain.ForgeStatusReady
	m.refreshViewportContent()
	if plain := renderedStream(m); strings.Contains(plain, "u undo") {
		t.Fatalf("expected no Undo once the change is no longer landed, got:\n%s", plain)
	}
}

// TestLiveRunCardSaysWhatHappensInPlainWords checks that a working card names the phase
// in words and never the step name.
func TestLiveRunCardSaysWhatHappensInPlainWords(t *testing.T) {
	events := runCardEvents(t)[:2]
	m := runCardModel(t, events)
	m.forgeChanges[0].Status = brain.ForgeStatusForging
	m.status = &StatusPayload{ActiveRunSteps: map[string]brain.RunStep{"run-1": {RunID: "run-1", StepName: "agent_tools_1_3_1", Phase: "verify"}}}
	m.refreshViewportContent()
	plain := renderedStream(m)
	if !strings.Contains(plain, "Checking the change") {
		t.Fatalf("expected the phase in plain words, got:\n%s", plain)
	}
	if strings.Contains(plain, "agent_tools") || strings.Contains(plain, "u undo") {
		t.Fatalf("expected no step name and no Undo on a live card, got:\n%s", plain)
	}
	if !m.hasLiveRunCard() {
		t.Fatal("expected the card to count as live")
	}
}

// TestFailedRunCardEndsInOneSentence checks the failure line.
func TestFailedRunCardEndsInOneSentence(t *testing.T) {
	events := append(runCardEvents(t)[:2], storedEvent(t, "run_card", `{"run_id":"run-1","space_id":"demo","state":"failed","reason":"The tests did not pass","text":"Could not deliver the change: The tests did not pass."}`))
	m := runCardModel(t, events)
	m.forgeChanges[0].Status = brain.ForgeStatusFailed
	m.refreshViewportContent()
	if plain := renderedStream(m); !strings.Contains(plain, "Could not finish: The tests did not pass.") {
		t.Fatalf("expected the one sentence failure, got:\n%s", plain)
	}
}

// focusLastBlock puts the block cursor on the last item, the card.
func focusLastBlock(t *testing.T, m Model) Model {
	t.Helper()
	m.setTranscriptFocus(true)
	if m.focusedRunCard() == nil {
		t.Fatalf("expected the block cursor on the card, got item %d", m.blockIdx)
	}
	return m
}

// TestUndoKeyOnADeliveredCardUndoesTheChange checks u on the focused card.
func TestUndoKeyOnADeliveredCardUndoesTheChange(t *testing.T) {
	m := focusLastBlock(t, runCardModel(t, runCardEvents(t)))
	if hints := m.streamHints(); !hasHint(hints, "hint:block_undo") || !hasHint(hints, "hint:block_fold") {
		t.Fatalf("expected Undo and details in the key bar, got %+v", hints)
	}
	next, cmd := m.handleKeyMsgCore(runeKey('u'))
	m = next.(Model)
	if cmd == nil || !strings.Contains(m.forgeActionPending, "Undoing #13") {
		t.Fatalf("expected an Undo request, got pending %q", m.forgeActionPending)
	}
}

// TestReviewSpaceCardOffersDeliver checks the Deliver action on a ready card.
func TestReviewSpaceCardOffersDeliver(t *testing.T) {
	events := append(runCardEvents(t)[:2], storedEvent(t, "run_card", `{"run_id":"run-1","space_id":"demo","state":"ready","change_id":"ch-1","display_id":"#13","diff_stat":"1 files changed, +3/-1"}`))
	m := runCardModel(t, events)
	m.forgeChanges[0].Status = brain.ForgeStatusReady
	m.refreshViewportContent()
	plain := renderedStream(m)
	if !strings.Contains(plain, "Ready #13, +3 -1, verified") || !strings.Contains(plain, "D deliver") || strings.Contains(plain, "u undo") {
		t.Fatalf("expected a ready card with Deliver, got:\n%s", plain)
	}
	m = focusLastBlock(t, m)
	next, cmd := m.handleKeyMsgCore(runeKey('D'))
	m = next.(Model)
	if cmd == nil || !strings.Contains(m.forgeActionPending, "Delivering #13") {
		t.Fatalf("expected a Deliver request, got pending %q", m.forgeActionPending)
	}
}

// TestEnterExpandsTheCardInline checks that the details show only once expanded.
func TestEnterExpandsTheCardInline(t *testing.T) {
	m := focusLastBlock(t, runCardModel(t, runCardEvents(t)))
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if !m.expandedRunCards["run-1"] {
		t.Fatalf("expected the card to expand, got %v", m.expandedRunCards)
	}
	plain := renderedStream(m)
	for _, want := range []string{"Checks", "Diff", "Steps"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected the %s section once expanded, got:\n%s", want, plain)
		}
	}
	updated, _ := m.Update(deliveryEventsMsg{changeID: "ch-1", events: []brain.DeliveryEvent{{ChangeID: "ch-1", Kind: "ci_passed", CreatedAt: time.Now()}}})
	m = updated.(Model)
	if plain := renderedStream(m); !strings.Contains(plain, "CI passed") {
		t.Fatalf("expected the CI result in the checks, got:\n%s", plain)
	}
	next, _ = m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if plain := renderedStream(m); strings.Contains(plain, "Checks") {
		t.Fatalf("expected the card to fold again, got:\n%s", plain)
	}
}

// TestDispatchRowGivesWayToItsCard checks that the immediate dispatch row and the card do
// not show the same run twice.
func TestDispatchRowGivesWayToItsCard(t *testing.T) {
	events := runCardEvents(t)
	events = append([]StreamEventPayload{events[0], storedEvent(t, "assistant_msg", `{"text":"On it.","dispatches":[{"run_id":"run-1","change_id":"ch-1","title":"Add the rate limit"}]}`)}, events[1:]...)
	m := runCardModel(t, events)
	if plain := renderedStream(m); strings.Contains(plain, "Started") {
		t.Fatalf("expected the dispatch row to give way to the card, got:\n%s", plain)
	}
}

func hasHint(hints []keyHint, id string) bool {
	for _, h := range hints {
		if h.id == id {
			return true
		}
	}
	return false
}

// TestRunCardRendersBelowTheReplyOfItsTurn checks that a card written while the Mouth turn
// still ran renders behind the reply, with its later states in the same card.
func TestRunCardRendersBelowTheReplyOfItsTurn(t *testing.T) {
	for name, reply := range map[string]string{
		"reply with a turn ID": `{"text":"On it","turn_id":"t-1"}`,
		"older stored reply":   `{"text":"On it"}`,
	} {
		events := []StreamEventPayload{
			storedEvent(t, "user_msg", `{"text":"Add the rate limit"}`),
			storedEvent(t, "run_card", `{"run_id":"run-1","space_id":"demo","turn_id":"t-1","state":"started"}`),
			storedEvent(t, "assistant_msg", reply),
			storedEvent(t, "user_msg", `{"text":"Thanks"}`),
			storedEvent(t, "assistant_msg", `{"text":"Welcome","turn_id":"t-2"}`),
			storedEvent(t, "run_card", `{"run_id":"run-1","space_id":"demo","turn_id":"t-1","state":"delivered"}`),
		}
		m := runCardModel(t, events)
		var roles []string
		for _, it := range m.items {
			roles = append(roles, it.Role)
		}
		if got := strings.Join(roles, " "); got != "user assistant run_card user assistant" {
			t.Fatalf("%s: unexpected order %q", name, got)
		}
		if state := m.items[2].RunCard.State; state != "delivered" {
			t.Fatalf("%s: expected the later state on the one card, got %q", name, state)
		}
	}
}

// TestUndoKeepsTheCardBelowTheReply checks that undoing a turn drops its prompt and reply
// although its card is the last item.
func TestUndoKeepsTheCardBelowTheReply(t *testing.T) {
	m := runCardModel(t, []StreamEventPayload{
		storedEvent(t, "user_msg", `{"text":"Add the rate limit"}`),
		storedEvent(t, "run_card", `{"run_id":"run-1","space_id":"demo","turn_id":"t-1","state":"started"}`),
		storedEvent(t, "assistant_msg", `{"text":"On it","turn_id":"t-1"}`),
	})
	m.popLastTurnLocally()
	if len(m.items) != 1 || m.items[0].RunCard == nil {
		t.Fatalf("expected only the card to remain, got %+v", m.items)
	}
}
