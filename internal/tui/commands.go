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
var slashGroups = []string{"Space", "Model", "Stream", "Play", "Flow", "Changes", "App"}

var slashCommandRegistry []slashCommandDef

func (m Model) usageErr(usageText string) (tea.Model, tea.Cmd) {
	m.appendSystem(usageText)
	return m, nil
}

func init() {
	slashCommandRegistry = []slashCommandDef{
		{cmd: "/in", group: "Space", arg: "<space|agent>", hint: "mount a Space or dive into an Agent", keyAction: "palette", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if rest == "" {
				return m.openPickerScoped(pickerScopeSpaces), nil
			}
			if ag := m.agentByRef(rest); ag != nil {
				return m.diveAgent(*ag)
			}
			return m.mountProject(rest)
		}},
		{cmd: "/out", group: "Space", hint: "step out to the parent Stream", zeroArg: true, when: func(m Model) bool { return m.project != "" || m.focusedAgentID != "" }, run: func(m Model, _ string) (tea.Model, tea.Cmd) {
			if m.focusedAgentID != "" {
				return m.stepOutAgent()
			}
			return m.mountProject("")
		}},
		{cmd: "/local", group: "Space", arg: "[path|off]", aliases: []string{"/pin"}, hint: "let the Mouth and ! shell touch files on this machine", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) { return m.handleLocalCommand(rest) }},
		{cmd: "/revert", group: "Space", arg: "[path]", hint: "restore a local file from before the Mouth edited it", zeroArg: true, when: func(m Model) bool { return m.bridge != nil }, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if m.bridge == nil {
				return m.usageErr("No local edits to revert.")
			}
			if msgText, err := m.bridge.RevertFile(rest); err != nil {
				m.appendError(err.Error())
			} else {
				m.appendSystem(msgText)
				return m, m.setNotice("Reverted the local edit", noticeTTL)
			}
			return m, nil
		}},

		{cmd: "/model", group: "Model", arg: "<model>", hint: "change the model of the Mouth", keyAction: "models", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if rest == "" {
				return m.openPickerScoped(pickerScopeModels), nil
			}
			return m, m.cmdSelectModel(rest)
		}},
		{cmd: "/deep", group: "Model", arg: "<prompt>", hint: "one Frontier answer for this prompt"},
		{cmd: "/compare", group: "Model", arg: "<a> <b> <prompt>", hint: "answer with two models side by side", minArgs: 3, usage: "Usage: /compare <model-a> <model-b> <prompt>", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			parts := strings.SplitN(rest, " ", 3)
			m.streaming = true
			m.appendSystem(fmt.Sprintf("Comparing %s and %s", parts[0], parts[1]))
			return m, withTimeoutCmd(120*time.Second, func(ctx context.Context) tea.Msg {
				v, err := apiDo[*CompareResult](m.client, ctx, http.MethodPost, "/api/v1/stream/compare",
					map[string]any{"project_id": m.project, "model_a": parts[0], "model_b": parts[1], "message": parts[2]})
				return apiMsg[*CompareResult]{v, err}
			})
		}},

		{cmd: "/attach", group: "Stream", arg: "<path>", hint: "attach a local file to the next message", minArgs: 1, usage: "Usage: /attach <local-file-path>", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			paths := ExtractDroppedFilePaths(rest)
			if len(paths) == 0 {
				m.appendError("File not found: " + rest)
				return m, nil
			}
			return m, m.startFileUpload(paths)
		}},
		{cmd: "/copy", group: "Stream", hint: "copy the latest reply as clean text", keyAction: "copy_reply", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.copyLatestReply() }},
		{cmd: "/retry", group: "Stream", hint: "undo and resend the last turn", keyAction: "retry", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.triggerUndoOrRetry(true) }},
		{cmd: "/undo", group: "Stream", hint: "undo the last turn back into the composer", keyAction: "undo", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.triggerUndoOrRetry(false) }},
		{cmd: "/clear", group: "Stream", hint: "clear the visible transcript, history is kept", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.clearStreamCanvas() }},
		{cmd: "/history", group: "Stream", hint: "open past Agents and dive into one", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.openAgentHistory() }},
		{cmd: "/answer", group: "Stream", arg: "<text>", hint: "answer the Blocked item", minArgs: 1, usage: "Usage: /answer <text>", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			item := m.focusedBlockedItem()
			if item == nil {
				return m.usageErr("Nothing is Blocked right now.")
			}
			if strings.TrimSpace(rest) == "" {
				return m.usageErr("Usage: /answer <text>")
			}
			if strings.EqualFold(strings.TrimSpace(item.Kind), "irreversible") {
				return m, m.cmdGuardOverride(*item, rest)
			}
			return m, m.cmdAnswerBlocked(item.ID, rest)
		}},

		{cmd: "/sketch", group: "Play", arg: "<idea>", hint: "start a throwaway Sketch with a live Preview", minArgs: 1, usage: "Usage: /sketch <idea>", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			return m, m.cmdStartSketch(rest)
		}},
		{cmd: "/promote", group: "Play", arg: "[space-name]", hint: "promote the latest Sketch into a real Space", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			id := ""
			if m.activeSketch != nil {
				id = m.activeSketch.ID
			}
			return m, m.cmdPromoteSketch(id, rest)
		}},
		{cmd: "/arena", group: "Play", arg: "<idea>", hint: "try 2 or 3 parallel creative variants", minArgs: 1, usage: "Usage: /arena <idea>", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			return m, m.cmdStartArena(rest)
		}},
		{cmd: "/pick", group: "Play", arg: "<agent-name>", hint: "pick the winning Arena variant", minArgs: 1, usage: "Usage: /pick <agent-name>", when: func(m Model) bool { return m.activePlayArena() != nil }, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			arena := m.activePlayArena()
			if arena == nil {
				return m.usageErr("Start an Arena with /arena <idea> first.")
			}
			return m, m.cmdPickArena(arena.ID, arenaVariantRef(arena, rest))
		}},
		{cmd: "/remix", group: "Play", arg: "<instruction>", hint: "remix Arena variants in plain language", minArgs: 1, usage: "Usage: /remix <instruction>", when: func(m Model) bool { return m.activePlayArena() != nil }, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			arena := m.activePlayArena()
			if arena == nil {
				return m.usageErr("Start an Arena with /arena <idea> first.")
			}
			return m, m.cmdRemixArena(arena.ID, rest)
		}},

		{cmd: "/cook", group: "Flow", arg: "<goal>", hint: "cook overnight, optional --until HH:MM --cap 40", minArgs: 1, usage: "Usage: /cook <goal> [--until HH:MM] [--cap 40]", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if m.project == "" {
				return m.usageErr("Mount a Space first with /in <space>, then /cook <goal>.")
			}
			in, err := parseCookCommand(m.project, rest, m.now())
			if err != nil {
				return m.usageErr(err.Error())
			}
			m.notice = "Cooking " + m.project
			return m, m.cmdStartCook(in)
		}},
		{cmd: "/live", group: "Flow", arg: "[slug]", hint: "make the mounted Space live with the app template", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if m.project == "" {
				return m.usageErr("Mount a Space first with /in <space>, then /live [slug].")
			}
			slug := strings.TrimSpace(rest)
			m.notice = "Making " + m.project + " live"
			return m, m.cmdMakeSpaceLive(m.project, MakeLiveRequest{Slug: slug})
		}},
		{cmd: "/rule", group: "Flow", arg: "<title> | <regex>", hint: "add a checked rule that blocks a forbidden pattern", minArgs: 1, usage: "Usage: /rule <title> | <regex>", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			title, pattern, ok := strings.Cut(rest, "|")
			title, pattern = strings.TrimSpace(title), strings.TrimSpace(pattern)
			if !ok || title == "" || pattern == "" {
				return m.usageErr("Usage: /rule <title> | <regex>")
			}
			m.notice = "Adding rule " + title
			return m, m.cmdAddRule(m.project, title, pattern)
		}},
		{cmd: "/rules", group: "Flow", arg: "[number|id] [on|off]", hint: "list or toggle checked rules", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			target, enabled, errText := parseRulesCommand(rest)
			if errText != "" {
				return m.usageErr(errText)
			}
			return m, m.cmdManageRules(m.project, target, enabled)
		}},
		{cmd: "/watch", group: "Flow", arg: "<ci|live|schedule> [config]", hint: "add a bounded self-tending watcher", minArgs: 1, usage: "Usage: /watch <ci|live|schedule> [config]", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if m.project == "" {
				return m.usageErr("Mount a Space first with /in <space>, then /watch <kind> [config].")
			}
			kind, config, errText := parseWatchCommand(rest)
			if errText != "" {
				return m.usageErr(errText)
			}
			m.notice = "Adding " + kind + " watcher"
			return m, m.cmdAddWatcher(m.project, WatcherRequest{SpaceID: m.project, Kind: kind, Config: config})
		}},
		{cmd: "/reveal", group: "Flow", hint: "show the latest Morning Reveal", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) {
			return m, m.cmdFetchLatestReveal(m.project)
		}},
		{cmd: "/dismiss", group: "Flow", hint: "dismiss the Morning Reveal card", zeroArg: true, hidden: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) {
			m.dismissReveal()
			return m, m.setNotice("Dismissed Morning Reveal", noticeTTL)
		}},

		{cmd: "/changes", group: "Changes", hint: "open the change history, Esc closes it", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.openChangeHistory() }},
		{cmd: "/build", group: "Changes", arg: "<brief>", hint: "start work in the mounted Space", minArgs: 1, usage: "Usage: /build <brief>", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if m.project == "" {
				return m.usageErr("Mount a Space first with /in <space>, then /build <brief>.")
			}
			space := m.project
			return m, tea.Batch(actionCmd(20*time.Second, func(ctx context.Context) (string, error) {
				if _, err := apiDo[*brain.Run](m.client, ctx, http.MethodPost, "/api/v1/runs", map[string]any{"project_id": space, "brief": rest}); err != nil {
					return "", err
				}
				return "Started work in " + space, nil
			}), m.scheduleWorkerPoll())
		}},
		{cmd: "/steer", group: "Changes", arg: "<note>", hint: "steer the running change at its next step", when: func(m Model) bool { return len(m.activeWorkerRuns()) > 0 }, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			runID, steerMsg := m.resolveRunArg(rest)
			if runID == "" || steerMsg == "" {
				return m.usageErr("Usage: /steer <note>. With several running changes: /steer <change> <note>.")
			}
			return m, actionCmd(15*time.Second, func(ctx context.Context) (string, error) {
				if _, err := apiKey[*brain.RunSteer](m.client, ctx, http.MethodPost, "/api/v1/runs/"+url.PathEscape(runID)+"/steer", map[string]any{"message": steerMsg}, "steer"); err != nil {
					return "", err
				}
				return "Steer queued for the next step", nil
			})
		}},
		{cmd: "/cancel", group: "Changes", arg: "[change]", hint: "cancel the running change", zeroArg: true, when: func(m Model) bool { return len(m.activeWorkerRuns()) > 0 }, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			runID, arg := m.resolveRunArg(strings.TrimSpace(rest + " cancel"))
			if runID == "" || arg != "cancel" {
				return m.usageErr("Choose a running change with /cancel <change>, or Shift+X on the change in /changes.")
			}
			return m, actionCmd(15*time.Second, func(ctx context.Context) (string, error) {
				return "Cancelled the running change", m.client.post(ctx, "/api/v1/runs/"+url.PathEscape(runID)+"/cancel", map[string]any{"reason": "Cancelled by you from Stream"})
			})
		}},

		{cmd: "/quotas", group: "App", aliases: []string{"/usage"}, hint: "open the Quotas cockpit", keyAction: "usage", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { m.openOverlay("usage"); return m, nil }},
		{cmd: "/keys", group: "App", aliases: []string{"/help", "/shortcuts", "/settings"}, hint: "keyboard shortcuts and settings", keyAction: "help", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { m.openOverlay("keys"); return m, nil }},
		{cmd: "/quit", group: "App", aliases: []string{"/exit"}, hint: "leave Pantheon", keyAction: "quit", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m, tea.Quit }},
	}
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
func (m Model) cmdSelectModel(model string) tea.Cmd {
	return postNoteCmd(m.client, 10*time.Second, "/api/v1/tanks/select", map[string]string{"model": model}, "voice -> "+model)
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
