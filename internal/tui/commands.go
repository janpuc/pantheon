package tui

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/usage"
)

type slashCommandDef struct {
	cmd, group, arg, hint, usage string
	keyAction                    string
	aliases                      []string
	minArgs                      int
	zeroArg, hidden              bool
	when                         func(m Model) bool
	run                          func(m Model, rest string) (tea.Model, tea.Cmd)
}

// slashGroups is the display order of the grouped slash menu.
var slashGroups = []string{"Go", "App"}

var slashCommandRegistry []slashCommandDef

func (m Model) usageErr(usageText string) (tea.Model, tea.Cmd) {
	m.appendSystem(usageText)
	return m, nil
}

func init() {
	// Six commands. Everything else is said in words and the chat model acts on it.
	slashCommandRegistry = []slashCommandDef{
		{cmd: "/in", group: "Go", arg: "<space|agent>", hint: "go into a Space or watch an agent", keyAction: "palette", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if rest == "" {
				return m.openPickerScoped(pickerScopeSpaces), nil
			}
			if ag := m.agentByRef(rest); ag != nil {
				return m.diveAgent(*ag)
			}
			return m.mountProject(rest)
		}},
		{cmd: "/out", group: "Go", hint: "step back out", zeroArg: true, when: func(m Model) bool { return m.project != "" || m.focusedAgentID != "" }, run: func(m Model, _ string) (tea.Model, tea.Cmd) {
			if m.focusedAgentID != "" {
				return m.stepOutAgent()
			}
			return m.mountProject("")
		}},
		{cmd: "/model", group: "App", arg: "<model>", hint: "chat model for this pane", keyAction: "models", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if rest == "" {
				return m.openPickerScoped(pickerScopeModels), nil
			}
			return m.setPaneModel(rest)
		}},
		{cmd: "/quotas", group: "App", aliases: []string{"/usage"}, hint: "show quotas", keyAction: "usage", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { m.openOverlay("usage"); return m, nil }},
		{cmd: "/keys", group: "App", aliases: []string{"/help"}, hint: "keys and settings", keyAction: "help", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { m.openOverlay("keys"); return m, nil }},
		{cmd: "/quit", group: "App", aliases: []string{"/exit"}, hint: "leave Pantheon", keyAction: "quit", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m, tea.Quit }},
	}
}

// setPaneModel picks the chat model for this pane only. Other panes and devices keep theirs.
func (m Model) setPaneModel(model string) (tea.Model, tea.Cmd) {
	m.paneModel = strings.TrimSpace(model)
	m.syncProgramStatus()
	return m, m.setNotice("This pane talks to "+m.displayModelName(m.paneModel), noticeTTL)
}

func lookupSlashCommand(cmd string) *slashCommandDef {
	if i := slices.IndexFunc(slashCommandRegistry, func(d slashCommandDef) bool { return d.cmd == cmd || slices.Contains(d.aliases, cmd) }); i >= 0 {
		return &slashCommandRegistry[i]
	}
	return nil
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
	if !strings.HasPrefix(s, "/") || strings.Contains(s, "\n") || strings.Contains(s, " ") {
		return nil
	}
	query := strings.ToLower(strings.TrimPrefix(s, "/"))
	var prefix, fuzzy []SlashCommand
	for _, group := range slashGroups {
		for _, sc := range slashCommandRegistry {
			if sc.hidden || sc.group != group || (sc.when != nil && !sc.when(m)) {
				continue
			}
			pos, ok := fuzzyMatchPositions(strings.TrimPrefix(sc.cmd, "/"), query)
			if !ok {
				continue
			}
			item := SlashCommand{Cmd: sc.cmd, Hint: sc.hint, Group: sc.group, Arg: sc.arg, Key: pick(sc.keyAction != "", m.keys.First(sc.keyAction), ""), Match: pos}
			if strings.HasPrefix(strings.TrimPrefix(sc.cmd, "/"), query) {
				prefix = append(prefix, item)
			} else {
				fuzzy = append(fuzzy, item)
			}
		}
	}
	return append(prefix, fuzzy...)
}

func (m *Model) updateConfig(mutate func(*config.Config) error) (path, saveNote string, err error) {
	path = defaultIfEmpty(m.configPath, config.DefaultTOMLPath())
	cfg := config.LoadFromDir(filepath.Dir(path))
	if err = mutate(&cfg); err != nil {
		return path, "", err
	}
	if serr := config.SaveTOML(path, cfg); serr != nil {
		return path, "save error: " + serr.Error(), nil
	}
	return path, "saved", nil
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
	return apiKeyCmd[[]StreamEventPayload](m.client, 15*time.Second, http.MethodGet, withQueryParam("/api/v1/stream/events", "project_id", m.project), nil, "events")
}
func (m Model) cmdFetchProjects() tea.Cmd {
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		projs, err := apiKey[[]brain.Project](m.client, ctx, http.MethodGet, "/api/v1/projects", nil, "projects")
		return projectsMsg{projs, err}
	})
}
func (m Model) cmdFetchProjectDetail(projectID string) tea.Cmd {
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		d, err := apiDo[*ProjectDetail](m.client, ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(projectID), nil)
		return projectDetailMsg{d, err}
	})
}
func (m Model) cmdRefreshQuotas() tea.Cmd {
	return apiKeyCmd[[]usage.PlanQuota](m.client, 40*time.Second, http.MethodPost, "/api/v1/tanks/refresh", nil, "quotas")
}
