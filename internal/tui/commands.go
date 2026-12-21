package tui

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/usage"
)

func (m Model) runAppAction(action, rest string) (tea.Model, tea.Cmd) {
	switch action {
	case "in":
		if rest == "" {
			return m.openPicker(false), nil
		}
		if ag := m.agentByRef(rest); ag != nil {
			return m.diveAgent(*ag)
		}
		return m.mountProject(rest)
	case "out":
		return m.mountProject("")
	case "model":
		if rest == "" {
			return m.openPicker(true), nil
		}
		return m.setPaneModel(rest)
	case "quotas":
		m.openOverlay("usage")
	case "keys":
		m.keysContext = m.keyContext()
		m.openOverlay("keys")
	case "quit":
		return m, tea.Quit
	}
	return m, nil
}

func slashAction(name string) string {
	name = strings.TrimPrefix(name, "/")
	for _, b := range (config.KeyMap{}).Bindings() {
		if b.Command && b.Action == name {
			return name
		}
	}
	return ""
}

type modelSelectResultMsg struct {
	model   string
	spaceID string
	err     error
}

// setPaneModel persists the chat model for the current Space (or global Stream when outside a Space)
// so Web, iOS, and TUI stay in sync across restarts.
func (m Model) setPaneModel(model string) (tea.Model, tea.Cmd) {
	chosen := strings.TrimSpace(model)
	m.paneModel = chosen
	if m.status != nil {
		if m.project != "" {
			if m.status.SpaceModels == nil {
				m.status.SpaceModels = map[string]string{}
			}
			if chosen == "" {
				delete(m.status.SpaceModels, m.project)
			} else {
				m.status.SpaceModels[m.project] = chosen
			}
		} else if chosen != "" {
			m.status.ForegroundModel = chosen
			m.status.GlobalForegroundModel = chosen
		}
	}
	m.syncProgramStatus()
	target := "Stream"
	if m.project != "" {
		target = m.project
	}
	notice := m.setNotice(target+" talks to "+m.displayModelName(chosen), noticeTTL)
	if m.client == nil || chosen == "" {
		return m, notice
	}
	spaceID := m.project
	persist := withTimeoutCmd(8*time.Second, func(ctx context.Context) tea.Msg {
		err := m.client.SelectModel(ctx, chosen, spaceID, false)
		return modelSelectResultMsg{model: chosen, spaceID: spaceID, err: err}
	})
	return m, tea.Batch(notice, persist)
}

// fuzzyMatchPositions reports the rune positions of query inside text when query is a
// subsequence of text, preferring a prefix match. It powers the slash menu highlight.
func fuzzyMatchPositions(text, query string) ([]int, bool) {
	if query == "" {
		return nil, true
	}
	tr, qr := []rune(strings.ToLower(text)), []rune(strings.ToLower(query))
	pos, qi := make([]int, 0, len(qr)), 0
	for i := 0; i < len(tr) && qi < len(qr); i++ {
		if tr[i] == qr[qi] {
			pos, qi = append(pos, i), qi+1
		}
	}
	return pos, qi == len(qr)
}

// matchingSlashCommands returns the commands that apply now and match the typed prefix,
// prefix matches first, then fuzzy matches, each in menu order.
func (m Model) matchingSlashCommands(input string) []SlashCommand {
	s := strings.TrimSpace(input)
	if !strings.HasPrefix(s, "/") || strings.ContainsAny(s, "\n ") {
		return nil
	}
	query := strings.ToLower(strings.TrimPrefix(s, "/"))
	var prefix, fuzzy []SlashCommand
	for _, action := range []string{"in", "out", "model", "quotas", "keys", "quit"} {
		if action == "out" && m.project == "" {
			continue
		}
		pos, ok := fuzzyMatchPositions(action, query)
		if !ok {
			continue
		}
		for _, b := range m.keys.Bindings() {
			if !b.Command || b.Action != action {
				continue
			}
			group, arg := "App", ""
			switch action {
			case "in":
				group, arg = "Go", "<space|agent>"
			case "out":
				group = "Go"
			case "model":
				arg = "<model>"
			}
			cmd := SlashCommand{Cmd: "/" + action, Hint: b.Label, Group: group, Arg: arg, Key: m.keys.First(config.Global, action), Match: pos}
			if strings.HasPrefix(action, query) {
				prefix = append(prefix, cmd)
			} else {
				fuzzy = append(fuzzy, cmd)
			}
			break
		}
	}
	return append(prefix, fuzzy...)
}

func withTimeoutCmd(d time.Duration, fn func(context.Context) tea.Msg) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		return fn(ctx)
	}
}
func apiKeyCmd[T any](c *Client, d time.Duration, method, path string, body any, key string) tea.Cmd {
	return withTimeoutCmd(d, func(ctx context.Context) tea.Msg {
		v, err := apiKey[T](c, ctx, method, path, body, key)
		return apiMsg[T]{v, err}
	})
}
func (m Model) cmdFetchStatus() tea.Cmd {
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		st, err := m.client.FetchStatusFor(ctx, m.project)
		return statusMsg{st, err}
	})
}
func (m Model) cmdFetchEvents() tea.Cmd {
	project, client := m.project, m.client
	if client == nil {
		return nil
	}
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		events, err := apiKey[[]StreamEventPayload](client, ctx, http.MethodGet, withQueryParam("/api/v1/stream/events", "project_id", project), nil, "events")
		return chatEventsMsg{project, events, err}
	})
}
func (m Model) cmdFetchProjects() tea.Cmd {
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		projs, err := apiKey[[]Space](m.client, ctx, http.MethodGet, "/api/v1/projects", nil, "projects")
		return projectsMsg{projs, err}
	})
}
func (m Model) cmdFetchProjectDetail(projectID string) tea.Cmd {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil
	}
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		d, err := apiDo[*ProjectDetail](m.client, ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(projectID), nil)
		return projectDetailMsg{d, err}
	})
}
func (m Model) cmdRefreshQuotas() tea.Cmd {
	return apiKeyCmd[[]usage.PlanQuota](m.client, 40*time.Second, http.MethodPost, "/api/v1/tanks/refresh", nil, "quotas")
}
