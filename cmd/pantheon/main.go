package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/tui"
	"github.com/janpuc/pantheon/internal/usage"
)

var version = "dev"

func resolvedVersion() string {
	if version != "" && version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

type apiClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newClient(cfg config.Config) *apiClient {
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
	rawArgs := os.Args[1:]
	profileFlag := ""
	var cliArgs []string
	for i := 0; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		if arg == "--profile" || arg == "-profile" {
			if i+1 < len(rawArgs) {
				profileFlag = rawArgs[i+1]
				i++
				continue
			}
		} else if strings.HasPrefix(arg, "--profile=") {
			profileFlag = strings.TrimPrefix(arg, "--profile=")
			continue
		}
		cliArgs = append(cliArgs, arg)
	}

	cfg := config.LoadProfile(profileFlag)
	client := newClient(cfg)

	if len(cliArgs) == 0 {
		if !cfg.ConfigExists && strings.TrimSpace(os.Getenv("PANTHEON_URL")) == "" && isInteractiveTTY() {
			cfg = runFirstTimeOnboarding(cfg)
		}
		if err := tui.RunWithOptions(cfg.ServerURL, cfg.Token, "", cfg.KeyBindings, cfg.Theme); err != nil {
			fatal(err)
		}
		return
	}

	sub := cliArgs[0]
	args := cliArgs[1:]

	switch sub {
	case "version", "--version", "-v":
		fmt.Printf("pantheon %s\n", resolvedVersion())
	case "help", "--help", "-h":
		printHelp()
	case "init":
		runInit(cfg, args)
	case "config":
		runConfig(cfg, args)
	case "profile":
		runProfile(cfg, args)
	case "doctor":
		runDoctor(cfg, client)
	case "completion":
		printCompletion(args)
	case "ship":
		runShip(client, args)
	case "wake":
		runWake(client)
	case "harvest":
		runHarvest(client, args)
	case "race":
		runRace(client, args)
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
		if err := tui.RunWithOptions(cfg.ServerURL, cfg.Token, project, cfg.KeyBindings, cfg.Theme); err != nil {
			fatal(err)
		}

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
		role := fs.String("role", "", "Optional work role (code or deep)")
		review := fs.Bool("review", false, "Opt in to a cross-family blocker audit after verification")
		repo := fs.String("repo", "", "Optional Git repository URL to clone inside the worker")
		branch := fs.String("branch", "", "Optional Git branch name")
		_ = fs.Parse(args)
		rest := fs.Args()
		if len(rest) < 2 {
			fatal(fmt.Errorf("usage: pantheon run [--wait] [--role code|deep] [--review] [--model m] [--repo url] [--branch b] <project> \"<brief>\""))
		}
		project := rest[0]
		brief := strings.Join(rest[1:], " ")
		var run brain.Run
		if err := client.doJSON(http.MethodPost, "/api/v1/runs", map[string]any{
			"project_id":    project,
			"brief":         brief,
			"role":          *role,
			"model":         *model,
			"request_audit": *review,
			"repo_url":      *repo,
			"branch":        *branch,
		}, &run); err != nil {
			fatal(err)
		}
		fmt.Printf("Run started: %s (project=%s, driver=%s, %s · %s [%s], restate=%s)\n",
			run.ID, run.ProjectID, run.WorkerDriver, run.Role, run.Model, run.RouteReason, run.RestateInvocationID)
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

	case "steer":
		if len(args) < 2 {
			fatal(fmt.Errorf("usage: pantheon steer <run-id> \"<message>\""))
		}
		runID := args[0]
		msg := strings.Join(args[1:], " ")
		var out struct {
			Steer brain.RunSteer `json:"steer"`
		}
		if err := client.doJSON(http.MethodPost, "/api/v1/runs/"+runID+"/steer", map[string]any{"message": msg}, &out); err != nil {
			fatal(err)
		}
		fmt.Printf("Steer queued on run %s (%s): %s\n", runID, out.Steer.ID, out.Steer.Message)

	case "steps":
		if len(args) < 1 {
			fatal(fmt.Errorf("usage: pantheon steps <run-id>"))
		}
		var out struct {
			Steps  []brain.RunStep  `json:"steps"`
			Steers []brain.RunSteer `json:"steers"`
		}
		if err := client.doJSON(http.MethodGet, "/api/v1/runs/"+args[0]+"/steps", nil, &out); err != nil {
			fatal(err)
		}
		if len(out.Steps) == 0 {
			fmt.Println("No steps recorded yet.")
			return
		}
		for _, st := range out.Steps {
			route := ""
			if st.Model != "" {
				route = fmt.Sprintf(" [%s · %s]", st.Role, st.Model)
				if st.RouteReason != "" {
					route = fmt.Sprintf(" [%s · %s (%s)]", st.Role, st.Model, st.RouteReason)
				}
			}
			fmt.Printf("  #%-2d %-8s %-8s %6dms %s%s\n", st.Seq, st.Status, st.Phase, st.ElapsedMs, st.StepName, route)
			if st.Summary != "" {
				fmt.Printf("      %s\n", st.Summary)
			}
		}

	case "audit":
		if len(args) < 1 {
			fatal(fmt.Errorf("usage: pantheon audit <inbox-task-id>"))
		}
		var out struct {
			Audit brain.AuditReport `json:"audit"`
		}
		if err := client.doJSON(http.MethodPost, "/api/v1/inbox/"+args[0]+"/audit", map[string]any{}, &out); err != nil {
			fatal(err)
		}
		verdict := "CLEAN"
		if !out.Audit.Clean {
			verdict = fmt.Sprintf("BLOCKERS (%d)", len(out.Audit.Blockers))
		}
		fmt.Printf("Audit [%s] via %s · %s (%s)\n%s\n", verdict, out.Audit.Role, out.Audit.Model, out.Audit.RouteReason, out.Audit.Summary)
		for _, b := range out.Audit.Blockers {
			fmt.Printf("  - %s\n", b)
		}

	case "policy":
		if len(args) > 0 && args[0] == "set" {
			fs := flag.NewFlagSet("policy set", flag.ExitOnError)
			project := fs.String("project", "", "Optional project ID for a per-project override")
			fallbacks := fs.String("fallbacks", "", "Optional comma-separated fallback models")
			enabled := fs.Bool("enabled", true, "Enable or disable (applies to review role)")
			_ = fs.Parse(args[1:])
			rest := fs.Args()
			if len(rest) < 2 {
				fatal(fmt.Errorf("usage: pantheon policy set [--project <id>] [--fallbacks a,b] [--enabled=true|false] <role> <primary-model>"))
			}
			var fb []string
			for _, item := range strings.Split(*fallbacks, ",") {
				if s := strings.TrimSpace(item); s != "" {
					fb = append(fb, s)
				}
			}
			scope := "global"
			if *project != "" {
				scope = "project:" + *project
			}
			var out map[string]any
			if err := client.doJSON(http.MethodPut, "/api/v1/policy", map[string]any{
				"scope":         scope,
				"role":          rest[0],
				"primary_model": rest[1],
				"fallbacks":     fb,
				"enabled":       *enabled,
			}, &out); err != nil {
				fatal(err)
			}
			fmt.Printf("Saved policy %s/%s -> %s\n", scope, rest[0], rest[1])
			return
		}
		fs := flag.NewFlagSet("policy", flag.ExitOnError)
		project := fs.String("project", "", "Optional project ID to inspect effective project policy")
		_ = fs.Parse(args)
		path := "/api/v1/policy"
		if *project != "" {
			path += "?project_id=" + *project
		}
		var out struct {
			Scope    string `json:"scope"`
			Policies []struct {
				Role         string   `json:"role"`
				PrimaryModel string   `json:"primary_model"`
				Fallbacks    []string `json:"fallbacks"`
				Enabled      bool     `json:"enabled"`
				IsOverride   bool     `json:"is_override"`
			} `json:"policies"`
		}
		if err := client.doJSON(http.MethodGet, path, nil, &out); err != nil {
			fatal(err)
		}
		fmt.Printf("Model Policy (%s)\n", out.Scope)
		for _, p := range out.Policies {
			state := "on"
			if !p.Enabled {
				state = "opt-in/off"
			}
			ov := ""
			if p.IsOverride {
				ov = " [override]"
			}
			fmt.Printf("  %-7s %-10s primary=%-36s fallbacks=%d%s\n", p.Role, state, p.PrimaryModel, len(p.Fallbacks), ov)
		}

	case "scoreboard":
		var out struct {
			Rows   []brain.ScoreboardRow `json:"rows"`
			Totals struct {
				ActualSpendUSD float64 `json:"actual_spend_usd"`
				ListValueUSD   float64 `json:"list_value_usd"`
				SavingsUSD     float64 `json:"savings_usd"`
			} `json:"totals"`
		}
		if err := client.doJSON(http.MethodGet, "/api/v1/scoreboard", nil, &out); err != nil {
			fatal(err)
		}
		if len(out.Rows) == 0 {
			fmt.Println("No scoreboard data yet.")
			return
		}
		fmt.Printf("%-7s %-34s %5s %6s %5s %7s %7s %4s %9s %9s\n", "ROLE", "MODEL", "RUNS", "PASS%", "STEPS", "TOK/S", "TTFTms", "WINS", "SPEND", "SAVED")
		for _, r := range out.Rows {
			fmt.Printf("%-7s %-34s %5d %5.0f%% %5.1f %7.1f %7.0f %4d $%8.4f $%8.4f\n",
				r.Role, r.Model, r.Runs, r.PassRate, r.AvgSteps, r.AvgTokPerSec, r.AvgTTFTMs, r.CompareWins, r.ActualSpendUSD, r.SavingsUSD)
		}
		fmt.Printf("\nTotals: actual=$%.4f | list=$%.4f | saved=$%.4f\n", out.Totals.ActualSpendUSD, out.Totals.ListValueUSD, out.Totals.SavingsUSD)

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

	case "push":
		fs := flag.NewFlagSet("push", flag.ExitOnError)
		project := fs.String("project", "", "Optional project ID to associate with the uploaded artifact")
		_ = fs.Parse(args)
		rest := fs.Args()
		if len(rest) < 1 {
			fatal(fmt.Errorf("usage: pantheon push [--project <id>] <local-file> [more-files...]"))
		}
		tc := tui.NewClient(cfg.ServerURL, cfg.Token)
		for _, fpath := range rest {
			art, err := tc.UploadArtifact(context.Background(), fpath, *project)
			if err != nil {
				fatal(err)
			}
			dlURL := tui.ArtifactDownloadURL(cfg.ServerURL, art.DownloadURL)
			fmt.Printf("Uploaded %s (%s)\n  ID:       %s\n  Download: %s\n", art.Filename, tui.FormatBytes(art.SizeBytes), art.ID, dlURL)
		}

	case "pull":
		if len(args) < 1 {
			fatal(fmt.Errorf("usage: pantheon pull <artifact-id> [dest-path]"))
		}
		dest := ""
		if len(args) >= 2 {
			dest = args[1]
		}
		tc := tui.NewClient(cfg.ServerURL, cfg.Token)
		saved, n, err := tc.DownloadArtifact(context.Background(), args[0], dest)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Downloaded %s (%s)\n", saved, tui.FormatBytes(n))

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
	fmt.Print(`Pantheon CLI (Cyber-Roman terminal client)

Usage:
  pantheon                          Open interactive TUI (Stream, Inbox, Projects)
  pantheon init                     Interactive XDG config.toml onboarding
  pantheon profile list|use|add ... Manage named server profiles (--profile <name>)
  pantheon config show|set ...      Inspect or update config.toml and [keybindings]
  pantheon doctor                   Verify health, auth, Restate, SubCLIs, quotas, push, TTY
  pantheon in <project> [-p "..."]  Mount project directly in Stream
  pantheon spark [--build] "<idea>" Capture a spark and run background spike
  pantheon inbox                    List numbered Unblock Queue and Artifact Cards
  pantheon decide <id|#> <choice>   Resolve an Inbox decision card
  pantheon audit <task-id>          Run opt-in cross-family blocker audit
  pantheon ship <task-id>           Pre-PR secret scan and open GitHub PR
  pantheon run [--wait] <p> "<txt>" Dispatch a durable isolated worker run
  pantheon race --project p "<txt>" Run opt-in Best-of-2 dual-model race
  pantheon steps <run-id>           Show live Step Rail for a run
  pantheon steer <run-id> "<msg>"   Send mid-run steering to an active run
  pantheon wake                     Evaluate Watch & Wake conditions on parked projects
  pantheon harvest [enable|disable|run] Manage opt-in Spare-Quota Harvesting
  pantheon fork "<question>"        Run a 1-turn disposable ? side-fork
  pantheon status                   Show server health, voice, tanks, quotas, and MCP routes
  pantheon tanks [refresh]          Show live quota pools or trigger an on-demand quota refresh
  pantheon policy                   Show 5-role model policy
  pantheon scoreboard               Show personal model scoreboard and savings
  pantheon push [--project p] <f>   Upload a local file as a downloadable Pantheon artifact
  pantheon pull <artifact-id> [dst] Download a Pantheon artifact to local disk
  pantheon completion bash|zsh|fish Generate shell completion script

Config & Environment:
  ~/.config/pantheon/config.toml    XDG config (server_url, token, theme, [keybindings])
  PANTHEON_URL                      Base URL override (default http://127.0.0.1:8080)
  PANTHEON_TOKEN                    Bearer auth token override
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
