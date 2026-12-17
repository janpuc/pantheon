package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/redact"
)

func (m *Manager) recordRunFork(ctx context.Context, in RunInput, kind string, attempt int, related string) error {
	text := "Another agent is trying the change."
	switch kind {
	case "subscription":
		text = "An agent joined the build."
	case "ci_repair":
		text = "An agent is repairing the failed CI checks."
	case "parallel":
		text = "Two agents are trying the change in parallel."
	}
	return m.Brain.Store.AppendRunCard(ctx, in.Origin, fmt.Sprintf("%s-%d-%s", kind, attempt, related), brain.RunCard{
		RunID: in.RunID, SpaceID: in.ProjectID, State: "forked", Text: text, Model: in.Model,
		ForkKind: kind, Attempt: attempt, RelatedRunID: related,
	})
}

func (m *Manager) recordRunOutcome(ctx context.Context, in RunInput, ch *brain.ForgeChange, state, diff, reason string) error {
	if in.Origin == nil {
		return nil
	}
	card := brain.RunCard{RunID: in.RunID, SpaceID: in.ProjectID, State: state, DiffStat: strings.TrimSpace(diff)}
	card.SetChange(ch)
	switch state {
	case "delivered":
		card.Text = fmt.Sprintf("Delivered %s %s.", card.SpaceID, card.DisplayID)
	case "ready":
		card.Text = fmt.Sprintf("%s %s is ready for review.", card.SpaceID, card.DisplayID)
	case "reverted":
		card.Text = fmt.Sprintf("Reverted %s %s because CI still failed.", card.SpaceID, card.DisplayID)
	default:
		reason = strings.Join(strings.Fields(redact.RedactText(reason)), " ")
		end := len(reason)
		for _, stop := range []string{". ", "! ", "? "} {
			if i := strings.Index(reason, stop); i >= 0 {
				end = min(end, i)
			}
		}
		card.Reason = firstNonEmpty(strings.TrimRight(reason[:end], ".!?"), "The build could not finish")
		card.Text = "Could not deliver the change: " + card.Reason + "."
	}
	return m.Brain.Store.AppendRunCard(ctx, in.Origin, state, card)
}

func (m *Manager) recordRunStart(ctx context.Context, in RunInput) error {
	if in.Origin == nil {
		return nil
	}
	card := brain.RunCard{RunID: in.RunID, SpaceID: in.ProjectID, State: "started", Text: "Started work in " + in.ProjectID + ".", Model: in.Model}
	if ch, err := m.Brain.Store.GetForgeChangeByRun(ctx, in.RunID); err == nil {
		card.SetChange(ch)
	}
	return m.Brain.Store.AppendRunCard(ctx, in.Origin, "started", card)
}
