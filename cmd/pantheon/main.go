package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/usage"
)

var version = "v0.1.0"

type cliConfig struct {
	ServerURL string `json:"server_url"`
	Token     string `json:"token"`
}

func loadConfig() cliConfig {
	cfg := cliConfig{
		ServerURL: strings.TrimRight(os.Getenv("PANTHEON_URL"), "/"),
		Token:     os.Getenv("PANTHEON_TOKEN"),
	}
	home, _ := os.UserHomeDir()
	path := filepath.Join(home, ".config", "pantheon", "config.json")
	if b, err := os.ReadFile(path); err == nil {
		var fc cliConfig
		if json.Unmarshal(b, &fc) == nil {
			if cfg.ServerURL == "" {
				cfg.ServerURL = strings.TrimRight(fc.ServerURL, "/")
			}
			if cfg.Token == "" {
				cfg.Token = fc.Token
			}
		}
	}
	if cfg.ServerURL == "" {
		cfg.ServerURL = "http://127.0.0.1:8080"
	}
	return cfg
}

type apiClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newClient(cfg cliConfig) *apiClient {
	return &apiClient{
		baseURL: strings.TrimRight(cfg.ServerURL, "/"),
		token:   cfg.Token,
		http:    &http.Client{Timeout: 120 * time.Second},
	}
}

func (c *apiClient) doJSON(method, path string, reqBody, respOut any) error {
	var body io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if respOut != nil && len(raw) > 0 {
		return json.Unmarshal(raw, respOut)
	}
	return nil
}

type statusResp struct {
	Version         string       `json:"version"`
	DatabaseDriver  string       `json:"database_driver"`
	RestateEnabled  bool         `json:"restate_enabled"`
	ForegroundModel string       `json:"foreground_model"`
	StatusLine      string       `json:"status_line"`
	MCPServers      []string     `json:"mcp_servers"`
	ProjectCount    int          `json:"project_count"`
	InboxOpenCount  int          `json:"inbox_open_count"`
	ActiveRuns         int               `json:"active_runs"`
	RecentRuns         []brain.Run       `json:"recent_runs"`
	Quotas             []usage.PlanQuota `json:"quotas"`
	Usage              []struct {
		LogicalModel string  `json:"logical_model"`
		Requests     int64   `json:"requests"`
		CostUSD      float64 `json:"cost_usd"`
		ListCostUSD  float64 `json:"list_cost_usd"`
		SavedUSD     float64 `json:"saved_usd"`
	} `json:"usage"`
	SubscriptionRunner struct {
		Enabled   bool `json:"enabled"`
		Reachable bool `json:"reachable"`
		CLIs      []struct {
			Name          string `json:"name"`
			Installed     bool   `json:"installed"`
			Authenticated bool   `json:"authenticated"`
			LoginCommand  string `json:"login_command"`
		} `json:"clis"`
	} `json:"subscription_runner"`
}

type chatResp struct {
	Engine     string `json:"engine"`
	Model      string `json:"model"`
	Text       string `json:"text"`
	Steps      int    `json:"steps"`
	ToolTraces []struct {
		Name   string `json:"name"`
		Output string `json:"output"`
	} `json:"tool_traces"`
}

func main() {
	cfg := loadConfig()
	client := newClient(cfg)

	if len(os.Args) < 2 {
		runTUI(client, "")
		return
	}

	sub := os.Args[1]
	args := os.Args[2:]

	switch sub {
	case "version", "--version", "-v":
		fmt.Printf("pantheon %s\n", version)
	case "help", "--help", "-h":
		printHelp()
	case "status":
		var st statusResp
		if err := client.doJSON(http.MethodGet, "/api/v1/status", nil, &st); err != nil {
			fatal(err)
		}
		fmt.Printf("Pantheon %s (%s, restate=%v)\n", st.Version, st.DatabaseDriver, st.RestateEnabled)
		fmt.Printf("Voice:    %s\n", st.StatusLine)
		fmt.Printf("MCP:      %s\n", strings.Join(st.MCPServers, ", "))
		fmt.Printf("Counts:   %d projects | %d open inbox | %d active runs\n", st.ProjectCount, st.InboxOpenCount, st.ActiveRuns)
		if st.SubscriptionRunner.Enabled {
			var parts []string
			for _, cli := range st.SubscriptionRunner.CLIs {
				state := "missing"
				if cli.Installed && cli.Authenticated {
					state = "ready"
				} else if cli.Installed {
					state = "login-needed"
				}
				parts = append(parts, fmt.Sprintf("%s:%s", cli.Name, state))
			}
			fmt.Printf("SubCLIs:  %s (reachable=%v)\n", strings.Join(parts, " | "), st.SubscriptionRunner.Reachable)
		}
		printQuotaSummary(st.Quotas)
		if len(st.Usage) > 0 {
			var metered, saved float64
			for _, u := range st.Usage {
				metered += u.CostUSD
				saved += u.SavedUSD
			}
			fmt.Printf("Spend:    metered=$%.4f | included list savings=$%.4f ($0 actual)\n", metered, saved)
		}

	case "tanks":
		method := http.MethodGet
		path := "/api/v1/tanks"
		if len(args) > 0 && args[0] == "refresh" {
			method = http.MethodPost
			path = "/api/v1/tanks/refresh"
		}
		var out struct {
			ForegroundModel string            `json:"foreground_model"`
			StatusLine      string            `json:"status_line"`
			Quotas          []usage.PlanQuota `json:"quotas"`
			Usage           []struct {
				LogicalModel string  `json:"logical_model"`
				Requests     int64   `json:"requests"`
				CostUSD      float64 `json:"cost_usd"`
				SavedUSD     float64 `json:"saved_usd"`
			} `json:"usage"`
		}
		if err := client.doJSON(method, path, nil, &out); err != nil {
			fatal(err)
		}
		fmt.Printf("Voice: %s\n", out.StatusLine)
		printQuotaSummary(out.Quotas)
		if len(out.Usage) > 0 {
			var metered, saved float64
			for _, u := range out.Usage {
				metered += u.CostUSD
				saved += u.SavedUSD
			}
			fmt.Printf("Spend: metered=$%.4f | included list savings=$%.4f ($0 actual)\n", metered, saved)
		}

	case "in":
		if len(args) < 1 {
			fatal(fmt.Errorf("usage: pantheon in <project> [-p \"prompt\"]"))
		}
		project := args[0]
		fs := flag.NewFlagSet("in", flag.ExitOnError)
		prompt := fs.String("p", "", "Run one prompt non-interactively in this project")
		model := fs.String("model", "", "Optional explicit model override")
		_ = fs.Parse(args[1:])
		if *prompt != "" {
			var res chatResp
			if err := client.doJSON(http.MethodPost, "/api/v1/stream/chat", map[string]any{
				"project_id": project,
				"message":    *prompt,
				"model":      *model,
			}, &res); err != nil {
				fatal(err)
			}
			fmt.Printf("[%s | %s | steps=%d]\n%s\n", project, res.Model, res.Steps, res.Text)
			return
		}
		runTUI(client, project)

	case "fork", "?":
		if len(args) < 1 {
			fatal(fmt.Errorf("usage: pantheon fork \"<question>\""))
		}
		question := strings.Join(args, " ")
		var res chatResp
		if err := client.doJSON(http.MethodPost, "/api/v1/stream/chat", map[string]any{
			"message": question,
			"fork":    true,
		}, &res); err != nil {
			fatal(err)
		}
		fmt.Printf("[side-fork | %s]\n%s\n", res.Model, res.Text)

	case "spark":
		fs := flag.NewFlagSet("spark", flag.ExitOnError)
		title := fs.String("title", "", "Optional short project title")
		build := fs.Bool("build", false, "Immediately dispatch an MVP build worker run")
		_ = fs.Parse(args)
		idea := strings.Join(fs.Args(), " ")
		if strings.TrimSpace(idea) == "" {
			fatal(fmt.Errorf("usage: pantheon spark [--title name] [--build] \"<idea>\""))
		}
		var out struct {
			Task brain.Task `json:"task"`
			Run  *brain.Run `json:"run"`
		}
		if err := client.doJSON(http.MethodPost, "/api/v1/sparks", map[string]any{
			"title":      *title,
			"idea":       idea,
			"auto_build": *build,
		}, &out); err != nil {
			fatal(err)
		}
		fmt.Printf("Spark created: %s (project=%s)\n", out.Task.ID, out.Task.ProjectID)
		if out.Task.Card != nil && out.Task.Card.Body != "" {
			fmt.Printf("\n%s\n", out.Task.Card.Body)
		}
		if out.Run != nil {
			fmt.Printf("\nDispatched run: %s (driver=%s)\n", out.Run.ID, out.Run.WorkerDriver)
		}

	case "inbox":
		var out struct {
			Cards []brain.Task `json:"cards"`
		}
		if err := client.doJSON(http.MethodGet, "/api/v1/inbox", nil, &out); err != nil {
			fatal(err)
		}
		if len(out.Cards) == 0 {
			fmt.Println("Inbox is clear. Zero items waiting on you.")
			return
		}
		for i, t := range out.Cards {
			fmt.Printf("%d. [%s] %s (%s)\n", i+1, t.ProjectID, t.Title, t.ID)
			if t.Card != nil {
				fmt.Printf("   %s\n", t.Card.Summary)
				if len(t.Card.Sensors) > 0 {
					var badges []string
					for _, s := range t.Card.Sensors {
						mark := "FAIL"
						if s.Passed {
							mark = "PASS"
						}
						badges = append(badges, fmt.Sprintf("%s:%s", s.Name, mark))
					}
					fmt.Printf("   Sensors: %s\n", strings.Join(badges, " | "))
				}
				if len(t.Card.Options) > 0 {
					var opts []string
					for _, o := range t.Card.Options {
						opts = append(opts, fmt.Sprintf("[%s: %s]", o.Key, o.Label))
					}
					fmt.Printf("   Options: %s\n", strings.Join(opts, " "))
				}
			}
		}

	case "decide":
		if len(args) < 2 {
			fatal(fmt.Errorf("usage: pantheon decide <id-or-index> <choice> [notes]"))
		}
		target := args[0]
		choice := args[1]
		notes := strings.Join(args[2:], " ")
		if idx, err := strconv.Atoi(target); err == nil && idx > 0 {
			var out struct {
				Cards []brain.Task `json:"cards"`
			}
			if err := client.doJSON(http.MethodGet, "/api/v1/inbox", nil, &out); err != nil {
				fatal(err)
			}
			if idx > len(out.Cards) {
				fatal(fmt.Errorf("inbox index %d out of range (%d open)", idx, len(out.Cards)))
			}
			target = out.Cards[idx-1].ID
		}
		var res struct {
			Task brain.Task `json:"task"`
			Run  *brain.Run `json:"run"`
		}
		if err := client.doJSON(http.MethodPost, "/api/v1/inbox/"+target+"/decide", map[string]any{
			"choice": choice,
			"notes":  notes,
		}, &res); err != nil {
			fatal(err)
		}
		fmt.Printf("Decided %s -> %s\n", res.Task.ID, choice)
		if res.Run != nil {
			fmt.Printf("Dispatched build run: %s\n", res.Run.ID)
		}

	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		wait := fs.Bool("wait", false, "Wait until the durable worker run finishes")
		model := fs.String("model", "", "Optional model override")
		repo := fs.String("repo", "", "Optional Git repository URL to clone inside the worker")
		branch := fs.String("branch", "", "Optional Git branch name")
		_ = fs.Parse(args)
		rest := fs.Args()
		if len(rest) < 2 {
			fatal(fmt.Errorf("usage: pantheon run [--wait] [--model m] [--repo url] [--branch b] <project> \"<brief>\""))
		}
		project := rest[0]
		brief := strings.Join(rest[1:], " ")
		var run brain.Run
		if err := client.doJSON(http.MethodPost, "/api/v1/runs", map[string]any{
			"project_id": project,
			"brief":      brief,
			"model":      *model,
			"repo_url":   *repo,
			"branch":     *branch,
		}, &run); err != nil {
			fatal(err)
		}
		fmt.Printf("Run started: %s (project=%s, driver=%s, model=%s, restate=%s)\n",
			run.ID, run.ProjectID, run.WorkerDriver, run.Model, run.RestateInvocationID)
		if *wait {
			for {
				time.Sleep(2 * time.Second)
				var cur brain.Run
				if err := client.doJSON(http.MethodGet, "/api/v1/runs/"+run.ID, nil, &cur); err != nil {
					fatal(err)
				}
				if cur.Status == "succeeded" || cur.Status == "failed" {
					fmt.Printf("Run finished: status=%s steps=%d\n", cur.Status, cur.Steps)
					if cur.Verdict != nil {
						fmt.Printf("Summary: %s\nArtifact: %s\n", cur.Verdict.Summary, cur.Verdict.ArtifactID)
						for _, s := range cur.Verdict.Sensors {
							fmt.Printf("  Sensor %s: passed=%v exit=%d (%dms)\n", s.Name, s.Passed, s.ExitCode, s.DurationMs)
						}
					}
					if cur.Status != "succeeded" {
						os.Exit(1)
					}
					return
				}
			}
		}

	case "rm":
		if len(args) < 1 {
			fatal(fmt.Errorf("usage: pantheon rm <project-id>"))
		}
		var res map[string]any
		if err := client.doJSON(http.MethodDelete, "/api/v1/projects/"+args[0], nil, &res); err != nil {
			fatal(err)
		}
		fmt.Printf("Deleted project %s\n", args[0])

	case "project":
		if len(args) < 2 || (args[0] != "rm" && args[0] != "delete") {
			fatal(fmt.Errorf("usage: pantheon project rm <project-id>"))
		}
		var res map[string]any
		if err := client.doJSON(http.MethodDelete, "/api/v1/projects/"+args[1], nil, &res); err != nil {
			fatal(err)
		}
		fmt.Printf("Deleted project %s\n", args[1])

	case "cancel":
		if len(args) < 1 {
			fatal(fmt.Errorf("usage: pantheon cancel <run-id> [reason]"))
		}
		reason := strings.Join(args[1:], " ")
		var res map[string]any
		if err := client.doJSON(http.MethodPost, "/api/v1/runs/"+args[0]+"/cancel", map[string]any{"reason": reason}, &res); err != nil {
			fatal(err)
		}
		fmt.Printf("Run %s -> %v\n", args[0], res["status"])

	case "compare":
		if len(args) < 3 {
			fatal(fmt.Errorf("usage: pantheon compare <model-a> <model-b> \"<prompt>\""))
		}
		modelA, modelB := args[0], args[1]
		prompt := strings.Join(args[2:], " ")
		var res struct {
			A struct {
				Model      string  `json:"model"`
				Text       string  `json:"text"`
				DurationMs int64   `json:"duration_ms"`
				Tokens     int     `json:"tokens"`
				CostUSD    float64 `json:"cost_usd"`
				Error      string  `json:"error"`
			} `json:"a"`
			B struct {
				Model      string  `json:"model"`
				Text       string  `json:"text"`
				DurationMs int64   `json:"duration_ms"`
				Tokens     int     `json:"tokens"`
				CostUSD    float64 `json:"cost_usd"`
				Error      string  `json:"error"`
			} `json:"b"`
		}
		if err := client.doJSON(http.MethodPost, "/api/v1/stream/compare", map[string]any{
			"model_a": modelA,
			"model_b": modelB,
			"message": prompt,
		}, &res); err != nil {
			fatal(err)
		}
		fmt.Printf("=== [A] %s (%dms, %d tok, $%.4f) ===\n%s%s\n\n", res.A.Model, res.A.DurationMs, res.A.Tokens, res.A.CostUSD, res.A.Text, res.A.Error)
		fmt.Printf("=== [B] %s (%dms, %d tok, $%.4f) ===\n%s%s\n", res.B.Model, res.B.DurationMs, res.B.Tokens, res.B.CostUSD, res.B.Text, res.B.Error)

	case "subs":
		var st struct {
			Enabled   bool `json:"enabled"`
			Reachable bool `json:"reachable"`
			CLIs      []struct {
				Name          string `json:"name"`
				Adapter       string `json:"adapter"`
				Installed     bool   `json:"installed"`
				Version       string `json:"version"`
				Authenticated bool   `json:"authenticated"`
				LoginCommand  string `json:"login_command"`
			} `json:"clis"`
		}
		if err := client.doJSON(http.MethodGet, "/api/v1/auth/subscriptions", nil, &st); err != nil {
			fatal(err)
		}
		if !st.Enabled {
			fmt.Println("Subscription runner is disabled on this cluster.")
			return
		}
		fmt.Printf("Subscription Runner (reachable=%v)\n", st.Reachable)
		for _, c := range st.CLIs {
			state := "missing"
			if c.Installed && c.Authenticated {
				state = "authenticated"
			} else if c.Installed {
				state = "login-needed"
			}
			fmt.Printf("  %-8s %-7s %-14s %s\n", c.Name, c.Adapter, state, c.Version)
		}

	case "recall":
		if len(args) < 1 {
			fatal(fmt.Errorf("usage: pantheon recall \"<query>\""))
		}
		var out struct {
			Claims []brain.Claim `json:"claims"`
		}
		if err := client.doJSON(http.MethodPost, "/api/v1/brain/recall", map[string]any{
			"query": strings.Join(args, " "),
			"limit": 8,
		}, &out); err != nil {
			fatal(err)
		}
		for i, c := range out.Claims {
			fmt.Printf("%d. [%s/%s score=%.3f] %s\n", i+1, c.Scope, c.Layer, c.Score, c.Statement)
		}

	default:
		// Treat unknown first argument as quick prompt if it starts with '?'
		if strings.HasPrefix(sub, "?") {
			q := strings.TrimSpace(strings.TrimPrefix(strings.Join(os.Args[1:], " "), "?"))
			var res chatResp
			if err := client.doJSON(http.MethodPost, "/api/v1/stream/chat", map[string]any{
				"message": q,
				"fork":    true,
			}, &res); err != nil {
				fatal(err)
			}
			fmt.Printf("[side-fork | %s]\n%s\n", res.Model, res.Text)
			return
		}
		printHelp()
		os.Exit(1)
	}
}

func printHelp() {
	fmt.Print(`Pantheon CLI (Rex-native client)

Usage:
  pantheon                          Open live interactive Stream TUI
  pantheon in <project> [-p "..."]  Mount project directly in Stream
  pantheon spark [--build] "<idea>" Capture a spark and run background spike
  pantheon inbox                    List numbered Unblock Queue and Artifact Cards
  pantheon decide <id|#> <choice>   Resolve an Inbox decision card
  pantheon run [--wait] <p> "<txt>" Dispatch a durable isolated worker run
  pantheon fork "<question>"        Run a 1-turn disposable ? side-fork
  pantheon status                   Show server health, voice, tanks, quotas, and MCP routes
  pantheon tanks [refresh]          Show live quota pools or trigger an on-demand quota refresh

Environment:
  PANTHEON_URL    Base URL (default http://127.0.0.1:8080)
  PANTHEON_TOKEN  Bearer auth token
`)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	os.Exit(1)
}

func printQuotaSummary(quotas []usage.PlanQuota) {
	var active []usage.PlanQuota
	for _, q := range quotas {
		if q.Status != usage.StatusUnconfigured {
			active = append(active, q)
		}
	}
	if len(active) == 0 {
		return
	}
	fmt.Println("Quotas:")
	for _, q := range active {
		badge := string(q.Status)
		if q.Stale && q.Status != usage.StatusStale {
			badge += ",stale"
		}
		var winParts []string
		for _, w := range q.Windows {
			lbl := w.Label
			if w.ModelScope != "" {
				lbl += "(" + w.ModelScope + ")"
			}
			resetTxt := ""
			if w.ResetAt != nil {
				resetTxt = " " + formatDurationUntil(*w.ResetAt)
			}
			winParts = append(winParts, fmt.Sprintf("%s:%.0f%% left%s", lbl, w.RemainingPct, resetTxt))
		}
		if len(winParts) == 0 && q.Error != "" {
			winParts = append(winParts, q.Error)
		}
		fmt.Printf("  %-12s [%-11s] %s\n", q.Pool, badge, strings.Join(winParts, " | "))
	}
}

func formatDurationUntil(t time.Time) string {
	d := time.Until(t)
	if d <= time.Minute {
		return "(soon)"
	}
	mins := int(d.Minutes())
	days := mins / 1440
	hours := (mins % 1440) / 60
	rem := mins % 60
	if days > 0 {
		return fmt.Sprintf("(%dd%dh)", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("(%dh%dm)", hours, rem)
	}
	return fmt.Sprintf("(%dm)", rem)
}

// --- Interactive Rex-Native Bubble Tea TUI ---

type tuiMsg struct {
	role string
	text string
}

type statusLoadedMsg struct {
	st  statusResp
	err error
}

type replyLoadedMsg struct {
	res chatResp
	err error
}

type tuiModel struct {
	client     *apiClient
	project    string
	statusLine string
	inboxCount int
	activeRuns int
	input      string
	busy       bool
	messages   []tuiMsg
	width      int
}

func runTUI(client *apiClient, project string) {
	m := tuiModel{
		client:     client,
		project:    project,
		statusLine: "connecting...",
		messages: []tuiMsg{
			{role: "system", text: "Pantheon Stream ready. Commands: /in <project>, /out, /model <id>, /inbox, ? <side-fork>, /quit"},
		},
	}
	p := tea.NewProgram(m, tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		fatal(err)
	}
}

func (m tuiModel) Init() tea.Cmd {
	return m.fetchStatusCmd()
}

func (m tuiModel) fetchStatusCmd() tea.Cmd {
	return func() tea.Msg {
		var st statusResp
		err := m.client.doJSON(http.MethodGet, "/api/v1/status", nil, &st)
		return statusLoadedMsg{st: st, err: err}
	}
}

func (m tuiModel) sendPromptCmd(text string, fork bool) tea.Cmd {
	return func() tea.Msg {
		var res chatResp
		err := m.client.doJSON(http.MethodPost, "/api/v1/stream/chat", map[string]any{
			"project_id": m.project,
			"message":    text,
			"fork":       fork,
		}, &res)
		return replyLoadedMsg{res: res, err: err}
	}
}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		return m, nil
	case statusLoadedMsg:
		if msg.err != nil {
			m.statusLine = "offline: " + msg.err.Error()
		} else {
			m.statusLine = msg.st.StatusLine
			m.inboxCount = msg.st.InboxOpenCount
			m.activeRuns = msg.st.ActiveRuns
		}
		return m, nil
	case replyLoadedMsg:
		m.busy = false
		if msg.err != nil {
			m.messages = append(m.messages, tuiMsg{role: "error", text: msg.err.Error()})
		} else {
			m.messages = append(m.messages, tuiMsg{role: "assistant", text: msg.res.Text})
		}
		return m, m.fetchStatusCmd()
	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC, tea.KeyEsc:
			return m, tea.Quit
		case tea.KeyBackspace:
			if len(m.input) > 0 {
				m.input = m.input[:len(m.input)-1]
			}
			return m, nil
		case tea.KeyEnter:
			text := strings.TrimSpace(m.input)
			m.input = ""
			if text == "" || m.busy {
				return m, nil
			}
			if text == "/quit" || text == "/exit" {
				return m, tea.Quit
			}
			if strings.HasPrefix(text, "/in ") {
				m.project = strings.TrimSpace(strings.TrimPrefix(text, "/in "))
				m.messages = append(m.messages, tuiMsg{role: "system", text: "Mounted project: " + m.project})
				return m, m.fetchStatusCmd()
			}
			if text == "/out" {
				m.project = ""
				m.messages = append(m.messages, tuiMsg{role: "system", text: "Returned to global stream."})
				return m, nil
			}
			if strings.HasPrefix(text, "/model ") {
				mod := strings.TrimSpace(strings.TrimPrefix(text, "/model "))
				_ = m.client.doJSON(http.MethodPost, "/api/v1/tanks/select", map[string]string{"model": mod}, nil)
				m.messages = append(m.messages, tuiMsg{role: "system", text: "Switched foreground voice to: " + mod})
				return m, m.fetchStatusCmd()
			}
			fork := false
			display := text
			if strings.HasPrefix(text, "? ") {
				fork = true
				text = strings.TrimSpace(strings.TrimPrefix(text, "? "))
			}
			m.messages = append(m.messages, tuiMsg{role: "user", text: display})
			m.busy = true
			return m, m.sendPromptCmd(text, fork)
		default:
			if msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace {
				m.input += msg.String()
			}
			return m, nil
		}
	}
	return m, nil
}

func (m tuiModel) View() string {
	barStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("252")).Background(lipgloss.Color("236")).Padding(0, 1)
	chipStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("111"))
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("244"))

	scope := "global"
	if m.project != "" {
		scope = "/in " + m.project
	}
	header := barStyle.Render(fmt.Sprintf("PANTHEON  %s  |  %s  |  inbox:%d  runs:%d", scope, m.statusLine, m.inboxCount, m.activeRuns))

	var body strings.Builder
	start := 0
	if len(m.messages) > 16 {
		start = len(m.messages) - 16
	}
	for _, msg := range m.messages[start:] {
		switch msg.role {
		case "user":
			body.WriteString(chipStyle.Render("you> ") + msg.text + "\n\n")
		case "assistant":
			body.WriteString("pantheon> " + msg.text + "\n\n")
		case "error":
			body.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Render("error> "+msg.text) + "\n\n")
		default:
			body.WriteString(muted.Render(msg.text) + "\n\n")
		}
	}
	if m.busy {
		body.WriteString(muted.Render("thinking...\n"))
	}

	prompt := fmt.Sprintf("> %s█", m.input)
	return header + "\n\n" + body.String() + "\n" + prompt + "\n"
}
