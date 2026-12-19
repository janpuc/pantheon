package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/redact"
)

// askUser opens a Question for the user and returns at once. A Question never stops the
// work: the agent goes on with its default and gets the answer later as a steering note.
func (m *Manager) askUser(ctx context.Context, in RunInput, question string, options []string, def string) (string, error) {
	question = redact.RedactText(question)
	open, err := m.Brain.Store.ListOpenBlockedItems(ctx, in.ProjectID)
	if err != nil {
		return "", err
	}
	for _, b := range open {
		if b.IsQuestion() && b.AgentID == in.RunID && strings.EqualFold(b.Title, question) {
			return fmt.Sprintf("That question is already open. Continue with %q.", b.Default), nil
		}
	}
	item := &brain.BlockedItem{SpaceID: in.ProjectID, AgentID: in.RunID, Kind: brain.KindQuestion, Title: question, Options: options, Default: def}
	if err := m.Brain.Store.OpenBlockedItem(ctx, item); err != nil {
		return "", err
	}
	return fmt.Sprintf("Question sent. Continue with %q now. If the user answers you will get a steering note.", def), nil
}

// RelayAnswer delivers the answer to a Question to the agent that asked it, as a steering note.
func (m *Manager) RelayAnswer(ctx context.Context, item brain.BlockedItem, answer string) {
	if !item.IsQuestion() || item.AgentID == "" || strings.TrimSpace(answer) == "" {
		return
	}
	note := fmt.Sprintf("The user answered your question %q with: %s. Switch to that if you chose differently.", item.Title, answer)
	if _, err := m.SteerRun(ctx, item.AgentID, note); err != nil && m.Logger != nil {
		m.Logger.Warn("relay answer to agent", "agent", item.AgentID, "err", err)
	}
}

// AnswerBlocked closes an open Blocked item or Question with the user's answer. Approving an
// irreversible item needs a reason and grants a single use override instead of closing it.
// An answered Question is relayed to the agent that asked it.
func (m *Manager) AnswerBlocked(ctx context.Context, id string, answer json.RawMessage) (*brain.BlockedItem, error) {
	existing, err := m.Brain.Store.GetBlockedItem(ctx, id)
	if err != nil {
		return nil, err
	}
	closed := false
	if existing.Kind == "irreversible" && len(answer) > 0 {
		var decision struct {
			Approve bool   `json:"approve"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal(answer, &decision) == nil && decision.Approve {
			if strings.TrimSpace(decision.Reason) == "" {
				return nil, ErrNeedsReason
			}
			err, closed = m.Brain.Store.GrantGuardOverride(ctx, existing.SpaceID, existing.AgentID, existing.ID, existing.Command, existing.Rule, decision.Reason), true
		}
	}
	if !closed {
		err = m.Brain.Store.CloseBlockedItem(ctx, id, answer)
	}
	if err != nil {
		return nil, err
	}
	item, err := m.Brain.Store.GetBlockedItem(ctx, id)
	if err != nil {
		return nil, err
	}
	if item.IsQuestion() {
		var text string
		if json.Unmarshal(answer, &text) != nil {
			text = string(answer)
		}
		m.RelayAnswer(ctx, *item, text)
	}
	return item, nil
}

// ErrNeedsReason says that approving an irreversible item needs a reason.
var ErrNeedsReason = fmt.Errorf("approving an irreversible item requires a reason")
