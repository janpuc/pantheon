package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

// MatchingSlashCommands lists the slash commands for an input without a live model, for tests and tools.
func MatchingSlashCommands(input string) []SlashCommand {
	return Model{keys: config.DefaultKeyMap()}.matchingSlashCommands(input)
}

// resolveRunArg splits "<id> <text>" or "<text>" into the target run and the text. A bare
// text targets the only running change.
func (m Model) resolveRunArg(rest string) (string, string) {
	rest = strings.TrimSpace(rest)
	active := m.activeWorkerRuns()
	if rest == "" || len(active) == 0 {
		return "", ""
	}
	first, tail, _ := strings.Cut(rest, " ")
	space, number, numbered := brain.ParseForgeNumber(first, m.project)
	for _, r := range active {
		ch := m.forgeChangeForRun(r.ID)
		if r.ID == first || strings.HasPrefix(r.ID, first) && len(first) >= 6 {
			return r.ID, strings.TrimSpace(tail)
		}
		if ch != nil && (first == ch.ID || first == ch.ShortID || (numbered && space == ch.SpaceID && number == ch.Number)) {
			return r.ID, strings.TrimSpace(tail)
		}
	}
	if len(active) == 1 && !numbered && !strings.HasPrefix(first, "chg-") {
		return active[0].ID, rest
	}
	return "", ""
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

func (m Model) handleLocalCommand(rest string) (tea.Model, tea.Cmd) {
	if m.isSSH {
		return m.usageErr("Local workstation access is disabled in SSH sessions (pure remote mode).")
	}
	fields := strings.Fields(rest)
	if len(fields) == 1 && slices.Contains([]string{"off", "clear", "stop"}, strings.ToLower(fields[0])) {
		m.stopBridge()
		m.pinnedDir, m.localFiles, m.localFilesRoot, m.atIdx, m.atDismissedToken, m.notice = "", nil, "", 0, "", "Local access off"
		return m.usageErr("Local session access revoked (pure remote mode).")
	}
	rawPath, baseDir := strings.TrimSpace(rest), m.pinnedDir
	if len(fields) == 0 || (len(fields) == 1 && strings.EqualFold(fields[0], "on")) {
		wd, err := os.Getwd()
		if err != nil || strings.TrimSpace(wd) == "" {
			m.appendError("cannot resolve current directory: " + fmt.Sprint(err))
			return m, nil
		}
		rawPath, baseDir = wd, ""
	}
	absDir, err := ExpandAndValidateDir(rawPath, baseDir)
	if err != nil {
		m.appendError("cannot enable local access: " + err.Error())
		return m, nil
	}
	m.setPinnedDir(absDir)
	bridgeCmd := m.ensureBridgeStarted()
	m.notice = "Local: " + ShortenLocalPath(absDir)
	m.appendSystem("Local session shelf enabled: " + absDir + " (session-only, run /local off to revoke)")
	return m, bridgeCmd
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
func actionCmd(d time.Duration, fn func(context.Context) (string, error)) tea.Cmd {
	return withTimeoutCmd(d, func(ctx context.Context) tea.Msg {
		note, err := fn(ctx)
		return actionNoteMsg{note: note, err: err, refresh: true}
	})
}
func postNoteCmd(c *Client, d time.Duration, path string, body any, note string) tea.Cmd {
	return actionCmd(d, func(ctx context.Context) (string, error) { return note, c.post(ctx, path, body) })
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

func parseCookCommand(spaceID, rest string, now time.Time) (CookRequest, error) {
	usage := "Usage: /cook <goal> [--until HH:MM] [--cap 40]"
	req := CookRequest{SpaceID: strings.TrimSpace(spaceID), MaxPoolUsedPct: 40}
	fields := strings.Fields(rest)
	var goalParts []string
	for i := 0; i < len(fields); i++ {
		field := fields[i]
		switch {
		case field == "--until" || strings.HasPrefix(field, "--until="):
			val := strings.TrimPrefix(field, "--until=")
			if field == "--until" {
				if i+1 >= len(fields) {
					return req, fmt.Errorf("%s", usage)
				}
				i++
				val = fields[i]
			}
			hh, mm, ok := parseClockHHMM(val)
			if !ok {
				return req, fmt.Errorf("%s", usage)
			}
			base := now.In(now.Location())
			target := time.Date(base.Year(), base.Month(), base.Day(), hh, mm, 0, 0, base.Location())
			if !target.After(base) {
				target = target.AddDate(0, 0, 1)
			}
			req.UntilAt = target.UTC().Format(time.RFC3339)
		case field == "--cap" || strings.HasPrefix(field, "--cap="):
			val := strings.TrimPrefix(field, "--cap=")
			if field == "--cap" {
				if i+1 >= len(fields) {
					return req, fmt.Errorf("%s", usage)
				}
				i++
				val = fields[i]
			}
			capPct, err := strconv.ParseFloat(val, 64)
			if err != nil || capPct <= 0 || capPct > 100 {
				return req, fmt.Errorf("%s", usage)
			}
			req.MaxPoolUsedPct = capPct
		case strings.HasPrefix(field, "--"):
			return req, fmt.Errorf("%s", usage)
		default:
			goalParts = append(goalParts, field)
		}
	}
	req.Goal = strings.TrimSpace(strings.Join(goalParts, " "))
	if req.Goal == "" {
		return req, fmt.Errorf("%s", usage)
	}
	return req, nil
}

func parseClockHHMM(val string) (int, int, bool) {
	parts := strings.Split(strings.TrimSpace(val), ":")
	if len(parts) != 2 {
		return 0, 0, false
	}
	hh, errH := strconv.Atoi(parts[0])
	mm, errM := strconv.Atoi(parts[1])
	if errH != nil || errM != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, 0, false
	}
	return hh, mm, true
}

func parseRulesCommand(rest string) (string, *bool, string) {
	const usage = "Usage: /rules [number|id] [on|off]"
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", nil, ""
	}
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return "", nil, usage
	}
	last := fields[len(fields)-1]
	enabled := true
	switch strings.ToLower(last) {
	case "on":
	case "off":
		enabled = false
	default:
		return "", nil, usage
	}
	target := strings.TrimSpace(rest[:len(rest)-len(last)])
	if target == "" {
		return "", nil, usage
	}
	return target, &enabled, ""
}

func parseWatchCommand(rest string) (string, map[string]any, string) {
	const usage = "Usage: /watch <ci|live|schedule> [config]"
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", nil, usage
	}
	kind := strings.ToLower(fields[0])
	if !slices.Contains([]string{"ci", "live", "schedule", "deps", "logs", "upstream"}, kind) {
		return "", nil, usage
	}
	cfgText := strings.TrimSpace(strings.TrimPrefix(rest, fields[0]))
	config := map[string]any{}
	if cfgText != "" {
		switch {
		case strings.HasPrefix(cfgText, "{"):
			if err := json.Unmarshal([]byte(cfgText), &config); err != nil {
				return "", nil, "Watcher config must be a JSON object or short text."
			}
		case strings.Contains(cfgText, "="):
			ok := true
			for _, tok := range fields[1:] {
				key, val, found := strings.Cut(tok, "=")
				if !found || strings.TrimSpace(key) == "" {
					ok = false
					break
				}
				config[strings.TrimSpace(key)] = strings.TrimSpace(val)
			}
			if !ok {
				config = map[string]any{watchDefaultConfigKey(kind): cfgText}
			}
		default:
			config[watchDefaultConfigKey(kind)] = cfgText
		}
	}
	return kind, config, ""
}

func watchDefaultConfigKey(kind string) string {
	switch kind {
	case "live":
		return "url"
	case "schedule":
		return "prompt"
	default:
		return "target"
	}
}
