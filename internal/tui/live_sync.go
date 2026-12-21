package tui

import (
	"encoding/json"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/engine"
)

type liveStreamPulse struct {
	TurnID       string          `json:"turn_id"`
	ClientTurnID string          `json:"client_turn_id,omitempty"`
	ProjectID    string          `json:"project_id"`
	Event        string          `json:"event"`
	UserText     string          `json:"user_text,omitempty"`
	Text         string          `json:"text,omitempty"`
	Model        string          `json:"model,omitempty"`
	Role         string          `json:"role,omitempty"`
	ToolCallID   string          `json:"tool_call_id,omitempty"`
	ToolName     string          `json:"tool_name,omitempty"`
	Args         json.RawMessage `json:"args,omitempty"`
	Result       string          `json:"result,omitempty"`
	Error        string          `json:"error,omitempty"`
}

// applyRemoteLiveTurn renders live chat turns initiated from Web/iOS or another TUI
// directly inside the current Space transcript, ignoring echoes of this pane's own turn.
func (m *Model) applyRemoteLiveTurn(raw json.RawMessage) tea.Cmd {
	if len(raw) == 0 {
		return nil
	}
	var ev liveStreamPulse
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil
	}
	if ev.TurnID == "" || ev.ProjectID != m.project {
		return nil
	}
	if ev.ClientTurnID != "" && ev.ClientTurnID == m.activeClientTurnID {
		return nil
	}
	remoteID := "live-" + ev.TurnID
	findIdx := func() int {
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].ID == remoteID {
				return i
			}
		}
		return -1
	}

	switch ev.Event {
	case "start":
		if findIdx() < 0 {
			if strings.TrimSpace(ev.UserText) != "" {
				m.items = append(m.items, ChatItem{
					ID:        "live-u-" + ev.TurnID,
					Role:      "user",
					Text:      ev.UserText,
					ProjectID: ev.ProjectID,
					CreatedAt: time.Now(),
				})
			}
			m.items = append(m.items, ChatItem{
				ID:        remoteID,
				Role:      "assistant",
				WorkRole:  ev.Role,
				Model:     ev.Model,
				ProjectID: ev.ProjectID,
				Streaming: true,
				StartedAt: time.Now(),
			})
		}
	case "thought":
		idx := findIdx()
		if idx < 0 {
			m.items = append(m.items, ChatItem{ID: remoteID, Role: "assistant", Model: ev.Model, ProjectID: ev.ProjectID, Streaming: true, StartedAt: time.Now()})
			idx = len(m.items) - 1
		}
		m.items[idx].Thinking += ev.Text
	case "delta":
		idx := findIdx()
		if idx < 0 {
			m.items = append(m.items, ChatItem{ID: remoteID, Role: "assistant", Model: ev.Model, ProjectID: ev.ProjectID, Streaming: true, StartedAt: time.Now()})
			idx = len(m.items) - 1
		}
		m.items[idx].Text += ev.Text
	case "tool_start":
		idx := findIdx()
		if idx < 0 {
			m.items = append(m.items, ChatItem{ID: remoteID, Role: "assistant", Model: ev.Model, ProjectID: ev.ProjectID, Streaming: true, StartedAt: time.Now()})
			idx = len(m.items) - 1
		}
		m.items[idx].ToolTraces = append(m.items[idx].ToolTraces, engine.ToolTrace{
			Name:      ev.ToolName,
			Arguments: ev.Args,
		})
		m.items[idx].ToolStarts = append(m.items[idx].ToolStarts, time.Now())
	case "tool_result":
		if idx := findIdx(); idx >= 0 {
			for ti := len(m.items[idx].ToolTraces) - 1; ti >= 0; ti-- {
				if m.items[idx].ToolTraces[ti].Name == ev.ToolName && m.items[idx].ToolTraces[ti].Output == "" {
					m.items[idx].ToolTraces[ti].Output = ev.Result
					break
				}
			}
		}
	case "done", "error":
		if idx := findIdx(); idx >= 0 {
			m.items[idx].Streaming = false
			if ev.Event == "error" && ev.Error != "" && strings.TrimSpace(m.items[idx].Text) == "" {
				m.items[idx].Text = ev.Error
			}
		}
		m.refreshViewportContent()
		return m.cmdFetchEvents()
	default:
		return nil
	}

	m.refreshViewportContent()
	if m.autoScroll {
		m.viewport.GotoBottom()
	}
	return m.ensureAnimTick()
}
