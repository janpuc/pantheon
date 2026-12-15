package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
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
	cmd, hint, usage string
	aliases          []string
	minArgs          int
	zeroArg, hidden  bool
	run              func(m Model, rest string) (tea.Model, tea.Cmd)
}

var slashCommandRegistry []slashCommandDef

func (m Model) usageErr(usageText string) (tea.Model, tea.Cmd) {
	m.appendSystem(usageText)
	return m, nil
}

func init() {
	slashCommandRegistry = []slashCommandDef{
		{cmd: "/model", hint: "<model-id> switch foreground voice", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if rest == "" {
				m.palette.Open, m.palette.Query = true, "model"
				m.refreshPaletteItems()
				return m, nil
			}
			return m, m.cmdSelectModel(rest)
		}},
		{cmd: "/in", hint: "<space> mount or create Space context", minArgs: 1, usage: "Usage: /in <space-id>", run: func(m Model, rest string) (tea.Model, tea.Cmd) { return m.mountProject(rest) }},
		{cmd: "/out", hint: "return to global stream", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.mountProject("") }},
		{cmd: "/local", aliases: []string{"/pin"}, hint: "[path|off] toggle ephemeral local session access", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) { return m.handleLocalCommand(rest) }},
		{cmd: "/unpin", zeroArg: true, hidden: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.handleLocalCommand("off") }},
		{cmd: "/workers", hint: "inspect live and recent cluster worker jobs", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) { return m.openWorkersOverlay(strings.TrimSpace(rest)) }},
		{cmd: "/sanctuary", hint: "enter living Ambient Sanctuary view", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.enterSanctuary() }},
		{cmd: "/clear", hint: "clear visible stream canvas (keeps history)", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.clearStreamCanvas() }},
		{cmd: "/history", hint: "reload persisted stream history", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) {
			m.notice = "reloading stream history"
			return m, m.cmdFetchEvents()
		}},
		{cmd: "/revert", hint: "[path] restore previous local file before Pantheon edit", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if m.bridge == nil {
				return m.usageErr("No local edits to revert.")
			}
			if msgText, err := m.bridge.RevertFile(rest); err != nil {
				m.appendError(err.Error())
			} else {
				m.notice = "reverted local edit"
				m.appendSystem(msgText)
			}
			return m, nil
		}},
		{cmd: "/forge", hint: "switch to Forge living change graph", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.switchTab(TabForge, false) }},
		{cmd: "/inbox", hint: "switch to Inbox triage view", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.switchTab(TabInbox, false) }},
		{cmd: "/projects", hint: "switch to Projects and Brain view", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.switchTab(TabProjects, false) }},
		{cmd: "/run", hint: "<project> <brief> dispatch durable worker run", minArgs: 2, usage: "Usage: /run <project> <brief>", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			parts := strings.SplitN(rest, " ", 2)
			return m, tea.Batch(actionCmd(20*time.Second, func(ctx context.Context) (string, error) {
				r, err := apiDo[*brain.Run](m.client, ctx, http.MethodPost, "/api/v1/runs", map[string]any{"project_id": parts[0], "brief": parts[1]})
				if err != nil {
					return "", err
				}
				return "run started: " + r.ID, nil
			}), m.scheduleWorkerPoll())
		}},
		{cmd: "/steer", hint: "[run-id] <msg> steer an active run live", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			runID, steerMsg := parseSteerArgs(rest, m.status)
			if runID == "" || steerMsg == "" {
				return m.usageErr("Usage: /steer <run-id> <message> (or /steer <message> when 1 run is active)")
			}
			return m, actionCmd(15*time.Second, func(ctx context.Context) (string, error) {
				st, err := apiKey[*brain.RunSteer](m.client, ctx, http.MethodPost, "/api/v1/runs/"+url.PathEscape(runID)+"/steer", map[string]any{"message": steerMsg}, "steer")
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("steered %s: %s", truncateStr(runID, 10), truncateStr(st.Message, 50)), nil
			})
		}},
		{cmd: "/steps", hint: "[run-id] inspect vertical Step Rail", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			target := strings.TrimSpace(rest)
			if target == "" && len(m.recentRuns()) > 0 {
				target = m.recentRuns()[0].ID
			}
			if target == "" {
				return m.usageErr("Usage: /steps <run-id>")
			}
			return m, dumpCmd(func(ctx context.Context) (string, error) {
				steps, steers, err := m.client.FetchRunSteps(ctx, target)
				if err != nil {
					return "", err
				}
				lines := []string{fmt.Sprintf("Step Rail for run %s (%d steps):", target, len(steps))}
				for _, st := range steps {
					mark := pick(st.Status == "done", "✓", pick(st.Status == "failed", "✗", "●"))
					line := fmt.Sprintf("  %s [%s] %s (%dms)", mark, st.Phase, st.StepName, st.ElapsedMs)
					if st.Model != "" {
						line += fmt.Sprintf("  %s / %s", st.Role, shortName(st.Model)) + pick(st.RouteReason != "", " ("+st.RouteReason+")", "")
					}
					lines = append(lines, line)
					if st.Summary != "" {
						lines = append(lines, "      "+st.Summary)
					}
				}
				for _, sr := range steers {
					lines = append(lines, fmt.Sprintf("  [steer:%s] %s", pick(sr.AppliedAt != nil, "applied", "queued"), sr.Message))
				}
				return strings.Join(lines, "\n"), nil
			})
		}},
		{cmd: "/deep", hint: "<prompt> run explicit deep-role reasoning"},
		{cmd: "/policy", hint: "inspect 5-role model policy", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) {
			proj := m.project
			return m, dumpCmd(func(ctx context.Context) (string, error) {
				pols, err := apiKey[[]PolicyView](m.client, ctx, http.MethodGet, withQueryParam("/api/v1/policy", "project_id", proj), nil, "policies")
				if err != nil {
					return "", err
				}
				lines := []string{fmt.Sprintf("5-Role Model Policy (%s):", pick(proj != "", "project:"+proj, "global"))}
				for _, p := range pols {
					lines = append(lines, fmt.Sprintf("  %-6s [%-10s] %s", p.Role, pick(p.Enabled, "on", "opt-in/off"), p.PrimaryModel))
				}
				return strings.Join(lines, "\n"), nil
			})
		}},
		{cmd: "/scoreboard", hint: "show personal model scoreboard", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) {
			return m, dumpCmd(func(ctx context.Context) (string, error) {
				rows, err := apiKey[[]brain.ScoreboardRow](m.client, ctx, http.MethodGet, "/api/v1/scoreboard", nil, "rows")
				if err != nil {
					return "", err
				}
				if len(rows) == 0 {
					return "Scoreboard is empty.", nil
				}
				lines := []string{"Personal Scoreboard (role / model):"}
				for _, r := range rows {
					lines = append(lines, fmt.Sprintf("  %-6s %-26s runs=%-3d pass=%3.0f%% tok/s=%5.1f wins=%d spend=$%.4f saved=$%.4f",
						r.Role, shortName(r.Model), r.Runs, r.PassRate, r.AvgTokPerSec, r.CompareWins, r.ActualSpendUSD, r.SavingsUSD))
				}
				return strings.Join(lines, "\n"), nil
			})
		}},
		{cmd: "/compare", hint: "<model-a> <model-b> <prompt> side-by-side A/B", minArgs: 3, usage: "Usage: /compare <model-a> <model-b> <prompt>", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			parts := strings.SplitN(rest, " ", 3)
			m.streaming = true
			m.appendSystem(fmt.Sprintf("Comparing %s vs %s", parts[0], parts[1]))
			return m, withTimeoutCmd(120*time.Second, func(ctx context.Context) tea.Msg {
				v, err := apiDo[*CompareResult](m.client, ctx, http.MethodPost, "/api/v1/stream/compare",
					map[string]any{"project_id": m.project, "model_a": parts[0], "model_b": parts[1], "message": parts[2]})
				return apiMsg[*CompareResult]{v, err}
			})
		}},
		{cmd: "/spark", hint: "<idea> capture a new Spark", minArgs: 1, usage: "Usage: /spark <idea>", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			return m, actionCmd(30*time.Second, func(ctx context.Context) (string, error) {
				t, err := apiKey[*brain.Task](m.client, ctx, http.MethodPost, "/api/v1/sparks", map[string]any{"idea": rest}, "task")
				if err != nil {
					return "", err
				}
				return "spark created: " + t.ProjectID, nil
			})
		}},
		{cmd: "/attach", hint: "<local-path> upload and attach a file", minArgs: 1, usage: "Usage: /attach <local-file-path>", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			paths := ExtractDroppedFilePaths(rest)
			if len(paths) == 0 {
				m.appendError("file not found: " + rest)
				return m, nil
			}
			return m, m.startFileUpload(paths)
		}},
		{cmd: "/detach", hint: "[name|index] remove pending attachments", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			m.detachPending(strings.TrimSpace(rest))
			return m, nil
		}},
		{cmd: "/download", hint: "<artifact-id> [dest] download artifact to cwd", minArgs: 1, usage: "Usage: /download <artifact-id> [dest-path]", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			parts := strings.Fields(rest)
			dest := ""
			if len(parts) >= 2 {
				dest = parts[1]
			}
			return m, actionCmd(60*time.Second, func(ctx context.Context) (string, error) {
				saved, n, err := m.client.DownloadArtifact(ctx, parts[0], dest)
				return pick(err != nil, "", fmt.Sprintf("downloaded %s (%s)", saved, FormatBytes(n))), err
			})
		}},
		{cmd: "/usage", aliases: []string{"/quotas"}, hint: "open multi-window subscription quotas overlay", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { m.openOverlay("usage"); return m, nil }},
		{cmd: "/keys", aliases: []string{"/help", "/shortcuts"}, hint: "open Keyboard Shortcuts overlay", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { m.openOverlay("keys"); return m, nil }},
		{cmd: "/bind", hint: "<action> <key> remap and persist a TUI shortcut live", run: func(m Model, rest string) (tea.Model, tea.Cmd) { return m.handleBindCommand(rest) }},
		{cmd: "/suggest", hint: "[on|off] toggle inline ghost-text autocomplete", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			switch strings.ToLower(strings.TrimSpace(rest)) {
			case "":
				m.setAutocomplete(!m.autocompleteEnabled)
			case "on", "true", "1":
				m.setAutocomplete(true)
			case "off", "false", "0":
				m.setAutocomplete(false)
			default:
				return m.usageErr("Usage: /suggest [on|off]")
			}
			return m, nil
		}},
		{cmd: "/intelligence", hint: "[provider|feature] inspect or configure local intelligence", zeroArg: true, run: func(m Model, rest string) (tea.Model, tea.Cmd) { return m.handleIntelligenceCommand(rest) }},
		{cmd: "/haptics", hint: "[on|off|reset|<key> <val>] inspect or tune Force Touch haptics", run: func(m Model, rest string) (tea.Model, tea.Cmd) { return m.handleHapticsCommand(rest) }},
		{cmd: "/copy", hint: "copy latest reply to clipboard (OSC 52)", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.copyLatestReply() }},
		{cmd: "/undo", hint: "undo last turn back into composer", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.triggerUndoOrRetry(false) }},
		{cmd: "/retry", hint: "undo and resend last turn", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m.triggerUndoOrRetry(true) }},
		{cmd: "/brain", hint: "<query> hybrid recall from Brain", run: func(m Model, rest string) (tea.Model, tea.Cmd) {
			if rest == "" {
				return m.switchTab(TabProjects, true)
			}
			return m, m.trackBgFetch(actionCmd(15*time.Second, func(ctx context.Context) (string, error) {
				claims, err := apiKey[[]brain.Claim](m.client, ctx, http.MethodPost, "/api/v1/brain/recall", map[string]any{"query": rest, "limit": 12}, "claims")
				if err != nil {
					return "", err
				}
				if len(claims) == 0 {
					return "brain recall: 0 matches", nil
				}
				return fmt.Sprintf("brain recall: %d claims (top: %s)", len(claims), truncateStr(claims[0].Statement, 60)), nil
			}))
		}},
		{cmd: "/quit", aliases: []string{"/exit"}, hint: "exit Pantheon TUI", zeroArg: true, run: func(m Model, _ string) (tea.Model, tea.Cmd) { return m, tea.Quit }},
	}
}

func lookupSlashCommand(cmd string) *slashCommandDef {
	if i := slices.IndexFunc(slashCommandRegistry, func(d slashCommandDef) bool { return d.cmd == cmd || slices.Contains(d.aliases, cmd) }); i >= 0 {
		return &slashCommandRegistry[i]
	}
	return nil
}

func MatchingSlashCommands(input string) []SlashCommand {
	s := strings.TrimSpace(input)
	if !strings.HasPrefix(s, "/") || strings.Contains(s, "\n") {
		return nil
	}
	first := strings.ToLower(strings.Fields(s)[0])
	var out []SlashCommand
	for _, sc := range slashCommandRegistry {
		if !sc.hidden && strings.HasPrefix(sc.cmd, first) {
			out = append(out, SlashCommand{sc.cmd, sc.hint})
		}
	}
	return out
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
		m.pinnedDir, m.localFiles, m.localFilesRoot, m.atIdx, m.atDismissedToken, m.notice = "", nil, "", 0, "", "local access off"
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
	m.notice = "local: " + ShortenLocalPath(absDir)
	m.appendSystem("Local session shelf enabled: " + absDir + " (session-only, run /local off to revoke)")
	return m, bridgeCmd
}

func (m Model) handleBindCommand(rest string) (tea.Model, tea.Cmd) {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return m.usageErr("Usage: /bind <action> <key> or /bind reset\nActions: " + strings.Join(config.ValidKeyActions(), ", "))
	}
	if strings.EqualFold(fields[0], "reset") {
		m.keys = config.DefaultKeyMap()
		_, saveNote, _ := m.updateConfig(func(cfg *config.Config) error { cfg.KeyBindings = m.keys; return nil })
		m.notice = pick(saveNote == "saved", "reset keybindings to defaults", "bind "+saveNote)
		m.refreshPaletteItems()
		m.refreshViewportContent()
		return m, nil
	}
	if len(fields) < 2 {
		return m.usageErr("Usage: /bind <action> <key> (example: /bind palette ctrl+p)")
	}
	action, newKey := fields[0], fields[1]
	next := m.keys.Merge()
	if err := next.Set(action, newKey); err != nil {
		m.appendError(err.Error())
		return m, nil
	}
	m.keys = next
	path, saveNote, _ := m.updateConfig(func(cfg *config.Config) error { cfg.KeyBindings = m.keys; return nil })
	m.notice = fmt.Sprintf("bound %s -> %s (%s)", action, displayKey(newKey), saveNote)
	m.refreshPaletteItems()
	return m.usageErr(fmt.Sprintf("Remapped %s -> %s in %s", action, displayKey(newKey), path))
}

func parseSteerArgs(rest string, st *StatusPayload) (string, string) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", ""
	}
	parts := strings.SplitN(rest, " ", 2)
	if st != nil {
		var activeIDs []string
		for _, r := range st.RecentRuns {
			if r.Status == "running" || r.Status == "queued" {
				activeIDs = append(activeIDs, r.ID)
				if r.ID == parts[0] && len(parts) == 2 {
					return parts[0], strings.TrimSpace(parts[1])
				}
			}
		}
		if len(activeIDs) == 1 {
			return activeIDs[0], rest
		}
	}
	if len(parts) == 2 {
		return parts[0], strings.TrimSpace(parts[1])
	}
	return "", ""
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
func dumpCmd(fn func(context.Context) (string, error)) tea.Cmd {
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg { text, err := fn(ctx); return apiMsg[string]{text, err} })
}

func (m Model) cmdFetchStatus() tea.Cmd {
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		st, err := m.client.FetchStatus(ctx)
		return statusMsg{st, err}
	})
}
func (m Model) cmdFetchEvents() tea.Cmd {
	return apiKeyCmd[[]StreamEventPayload](m.client, 15*time.Second, http.MethodGet, withQueryParam("/api/v1/stream/events", "project_id", m.project), nil, "events")
}
func (m Model) cmdFetchInbox() tea.Cmd {
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		cards, err := apiKey[[]brain.Task](m.client, ctx, http.MethodGet, "/api/v1/inbox", nil, "cards")
		return inboxMsg{cards, err}
	})
}
func (m Model) cmdFetchArtifact(id string, inspect bool) tea.Cmd {
	p := "/api/v1/artifacts/" + url.PathEscape(strings.TrimPrefix(id, "artifact://"))
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		b, err := apiDo[*ArtifactBundle](m.client, ctx, http.MethodGet, p, nil)
		return artifactMsg{id, b, inspect, err}
	})
}
func (m Model) cmdFetchProjects() tea.Cmd {
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		projs, err := apiKey[[]brain.Project](m.client, ctx, http.MethodGet, "/api/v1/projects", nil, "projects")
		if err != nil {
			return projectsMsg{err: err}
		}
		claims, _ := apiKey[[]brain.Claim](m.client, ctx, http.MethodGet, "/api/v1/brain/claims", nil, "claims")
		return projectsMsg{projs, claims, nil}
	})
}
func (m Model) cmdFetchProjectDetail(projectID string) tea.Cmd {
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		d, err := apiDo[*ProjectDetail](m.client, ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(projectID), nil)
		var steps []brain.RunStep
		if err == nil && d != nil && len(d.Runs) > 0 {
			steps, _, _ = m.client.FetchRunSteps(ctx, d.Runs[0].ID)
		}
		return projectDetailMsg{d, steps, err}
	})
}
func (m Model) cmdSelectModel(model string) tea.Cmd {
	return postNoteCmd(m.client, 10*time.Second, "/api/v1/tanks/select", map[string]string{"model": model}, "voice -> "+model)
}
func (m Model) cmdRefreshQuotas() tea.Cmd {
	return apiKeyCmd[[]usage.PlanQuota](m.client, 40*time.Second, http.MethodPost, "/api/v1/tanks/refresh", nil, "quotas")
}
