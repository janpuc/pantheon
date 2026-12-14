package main

import (
	"bufio"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/tui"
	"github.com/janpuc/pantheon/internal/usage"
)

func runInit(cur config.Config, args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	urlFlag := fs.String("url", "", "Pantheon server URL")
	tokenFlag := fs.String("token", "", "Bearer API token")
	themeFlag := fs.String("theme", "", "Theme (dark or light)")
	_ = fs.Parse(args)

	cfg := cur
	reader := bufio.NewReader(os.Stdin)
	prompt := func(label, fallback string) string {
		if fallback != "" {
			fmt.Printf("%s [%s]: ", label, fallback)
		} else {
			fmt.Printf("%s: ", label)
		}
		line, _ := reader.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			return fallback
		}
		return line
	}

	if *urlFlag != "" {
		cfg.ServerURL = strings.TrimRight(strings.TrimSpace(*urlFlag), "/")
	} else {
		cfg.ServerURL = strings.TrimRight(prompt("Pantheon URL", cfg.ServerURL), "/")
	}
	if *tokenFlag != "" {
		cfg.Token = strings.TrimSpace(*tokenFlag)
	} else {
		masked := ""
		if cfg.Token != "" {
			masked = "keep existing"
		}
		entered := prompt("Bearer token (leave blank to keep/skip)", masked)
		if entered != "" && entered != "keep existing" {
			cfg.Token = entered
		}
	}
	if *themeFlag != "" {
		cfg.Theme = strings.ToLower(strings.TrimSpace(*themeFlag))
	} else {
		cfg.Theme = strings.ToLower(prompt("Theme (dark|light)", cfg.Theme))
	}
	if cfg.Theme != "light" {
		cfg.Theme = "dark"
	}

	path := config.DefaultTOMLPath()
	if err := config.SaveTOML(path, cfg); err != nil {
		fatal(err)
	}
	fmt.Printf("Saved %s\n", path)
	fmt.Println("Run 'pantheon doctor' to verify connectivity and probes.")
}

func runDoctor(cfg config.Config, client *apiClient) {
	fmt.Printf("Pantheon Doctor (%s)\n", resolvedVersion())
	fmt.Printf("  Config:      %s (url=%s, token=%v)\n", config.DefaultTOMLPath(), cfg.ServerURL, cfg.Token != "")

	okAll := true
	check := func(name string, ok bool, detail string) {
		mark := "OK"
		if !ok {
			mark = "FAIL"
			okAll = false
		}
		fmt.Printf("  [%4s] %-14s %s\n", mark, name, detail)
	}

	var hz struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := client.doJSON(http.MethodGet, "/healthz", nil, &hz); err != nil {
		check("healthz", false, err.Error())
		os.Exit(1)
	}
	check("healthz", hz.Status == "ok", fmt.Sprintf("server=%s", hz.Version))

	var st statusResp
	if err := client.doJSON(http.MethodGet, "/api/v1/status", nil, &st); err != nil {
		check("auth/status", false, err.Error())
		os.Exit(1)
	}
	check("auth/status", true, fmt.Sprintf("db=%s restate=%v projects=%d inbox=%d active_runs=%d", st.DatabaseDriver, st.RestateEnabled, st.ProjectCount, st.InboxOpenCount, st.ActiveRuns))

	if st.SubscriptionRunner.Enabled {
		readyCount := 0
		for _, c := range st.SubscriptionRunner.CLIs {
			if c.Installed && c.Authenticated {
				readyCount++
			}
		}
		check("sub-runner", st.SubscriptionRunner.Reachable, fmt.Sprintf("reachable=%v authenticated=%d/%d", st.SubscriptionRunner.Reachable, readyCount, len(st.SubscriptionRunner.CLIs)))
	}

	okProbes := 0
	activeProbes := 0
	for _, q := range st.Quotas {
		if q.Status == usage.StatusUnconfigured {
			continue
		}
		activeProbes++
		if q.Status == usage.StatusOK {
			okProbes++
		}
	}
	if activeProbes > 0 {
		check("quota-probes", okProbes == activeProbes, fmt.Sprintf("%d/%d pools ok", okProbes, activeProbes))
	}

	var vapid struct {
		Enabled       bool `json:"enabled"`
		Subscriptions int  `json:"subscriptions"`
	}
	if err := client.doJSON(http.MethodGet, "/api/v1/push/vapid-public-key", nil, &vapid); err == nil {
		check("web-push", vapid.Enabled, fmt.Sprintf("enabled=%v devices=%d", vapid.Enabled, vapid.Subscriptions))
	}

	oscEnv := os.Getenv("PANTHEON_PROGRAM_STATUS")
	if oscEnv == "" {
		oscEnv = "auto"
	}
	check("terminal", true, fmt.Sprintf("TERM=%s OSC7501=%s palette=%s help=%s", os.Getenv("TERM"), oscEnv, cfg.KeyBindings.Palette, cfg.KeyBindings.Shortcuts))

	_ = tui.DefaultTheme()
	if !okAll {
		os.Exit(1)
	}
}

func runShip(client *apiClient, args []string) {
	fs := flag.NewFlagSet("ship", flag.ExitOnError)
	repo := fs.String("repo", "", "Override GitHub repository URL")
	base := fs.String("base", "", "Base branch (default main)")
	branch := fs.String("branch", "", "Head branch name")
	draft := fs.Bool("draft", false, "Open pull request as draft")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fatal(fmt.Errorf("usage: pantheon ship [--repo url] [--base main] [--draft] <inbox-task-id>"))
	}
	taskID := fs.Arg(0)
	var out struct {
		Ship struct {
			PRNumber int    `json:"pr_number"`
			PRURL    string `json:"pr_url"`
			Branch   string `json:"branch"`
			DryRun   bool   `json:"dry_run"`
			Message  string `json:"message"`
		} `json:"ship"`
	}
	if err := client.doJSON(http.MethodPost, "/api/v1/inbox/"+taskID+"/ship", map[string]any{
		"repo_url":    *repo,
		"base_branch": *base,
		"branch_name": *branch,
		"draft":       *draft,
	}, &out); err != nil {
		fatal(err)
	}
	if out.Ship.PRURL != "" {
		fmt.Printf("Opened PR #%d (%s): %s\n", out.Ship.PRNumber, out.Ship.Branch, out.Ship.PRURL)
	} else {
		fmt.Println(out.Ship.Message)
	}
}

func runWake(client *apiClient) {
	var out struct {
		WokenProjects []string `json:"woken_projects"`
		Count         int      `json:"count"`
	}
	if err := client.doJSON(http.MethodPost, "/api/v1/superpowers/wake-check", nil, &out); err != nil {
		fatal(err)
	}
	if out.Count == 0 {
		fmt.Println("No parked projects satisfied wake conditions.")
		return
	}
	fmt.Printf("Woke %d project(s): %s\n", out.Count, strings.Join(out.WokenProjects, ", "))
}

func runHarvest(client *apiClient, args []string) {
	if len(args) > 0 && args[0] == "enable" {
		var out map[string]any
		if err := client.doJSON(http.MethodPut, "/api/v1/superpowers/harvest", map[string]any{"enabled": true}, &out); err != nil {
			fatal(err)
		}
		fmt.Println("Enabled opt-in Spare-Quota Harvesting.")
		return
	}
	if len(args) > 0 && args[0] == "disable" {
		var out map[string]any
		if err := client.doJSON(http.MethodPut, "/api/v1/superpowers/harvest", map[string]any{"enabled": false}, &out); err != nil {
			fatal(err)
		}
		fmt.Println("Disabled Spare-Quota Harvesting.")
		return
	}
	if len(args) > 0 && args[0] == "run" {
		var out struct {
			Actions []struct {
				Pool   string `json:"pool"`
				Action string `json:"action"`
			} `json:"actions"`
		}
		if err := client.doJSON(http.MethodPost, "/api/v1/superpowers/harvest/run?force=true", nil, &out); err != nil {
			fatal(err)
		}
		if len(out.Actions) == 0 {
			fmt.Println("No expiring spare-quota pools matched harvest thresholds.")
			return
		}
		for _, a := range out.Actions {
			fmt.Printf("[%s] %s\n", a.Pool, a.Action)
		}
		return
	}
	var out struct {
		Policy struct {
			Enabled              bool    `json:"enabled"`
			MinRemainingPct      float64 `json:"min_remaining_pct"`
			WindowBeforeResetMin int     `json:"window_before_reset_min"`
			MaxUsedCeilingPct    float64 `json:"max_used_ceiling_pct"`
		} `json:"policy"`
	}
	if err := client.doJSON(http.MethodGet, "/api/v1/superpowers/harvest", nil, &out); err != nil {
		fatal(err)
	}
	fmt.Printf("Spare-Quota Harvest: enabled=%v min_remaining=%.0f%% window=%dm ceiling=%.0f%%\n",
		out.Policy.Enabled, out.Policy.MinRemainingPct, out.Policy.WindowBeforeResetMin, out.Policy.MaxUsedCeilingPct)
}

func runRace(client *apiClient, args []string) {
	fs := flag.NewFlagSet("race", flag.ExitOnError)
	project := fs.String("project", "", "Project ID")
	modelA := fs.String("model-a", "", "First model")
	modelB := fs.String("model-b", "", "Second model")
	title := fs.String("title", "Best-of-2 Race", "Race title")
	_ = fs.Parse(args)
	if *project == "" || fs.NArg() < 1 {
		fatal(fmt.Errorf("usage: pantheon race --project <id> [--model-a m1 --model-b m2] \"<brief>\""))
	}
	var out struct {
		WinnerModel string `json:"winner_model"`
		WinnerRunID string `json:"winner_run_id"`
		DurationMsA int64  `json:"duration_ms_a"`
		DurationMsB int64  `json:"duration_ms_b"`
		CardID      string `json:"card_id"`
	}
	if err := client.doJSON(http.MethodPost, "/api/v1/runs/race", map[string]any{
		"project_id": *project,
		"title":      *title,
		"brief":      strings.Join(fs.Args(), " "),
		"model_a":    *modelA,
		"model_b":    *modelB,
	}, &out); err != nil {
		fatal(err)
	}
	fmt.Printf("Race Winner: %s (run %s, A=%dms B=%dms, card %s)\n", out.WinnerModel, out.WinnerRunID, out.DurationMsA, out.DurationMsB, out.CardID)
}

func isInteractiveTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func runFirstTimeOnboarding(cur config.Config) config.Config {
	fmt.Println("Welcome to Pantheon. No config file found at " + config.DefaultTOMLPath())
	fmt.Print("Run interactive setup now? [Y/n]: ")
	reader := bufio.NewReader(os.Stdin)
	ans, _ := reader.ReadString('\n')
	ans = strings.ToLower(strings.TrimSpace(ans))
	if ans == "n" || ans == "no" {
		return cur
	}
	runInit(cur, nil)
	loaded := config.Load()
	fmt.Println("Running quick connection check...")
	var hz struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := newClient(loaded).doJSON(http.MethodGet, "/healthz", nil, &hz); err != nil {
		fmt.Printf("  [WARN] Could not reach %s yet (%v). Opening TUI anyway.\n", loaded.ServerURL, err)
	} else {
		fmt.Printf("  [  OK] Connected to Pantheon %s at %s\n", hz.Version, loaded.ServerURL)
	}
	return loaded
}

func runProfile(cur config.Config, args []string) {
	path := config.DefaultTOMLPath()
	if len(args) == 0 || strings.EqualFold(args[0], "list") {
		if len(cur.Profiles) == 0 {
			fmt.Println("No named profiles configured. Add one with: pantheon profile add <name> --url <url>")
			return
		}
		var names []string
		for k := range cur.Profiles {
			names = append(names, k)
		}
		for i := 0; i < len(names); i++ {
			for j := i + 1; j < len(names); j++ {
				if names[j] < names[i] {
					names[i], names[j] = names[j], names[i]
				}
			}
		}
		for _, n := range names {
			p := cur.Profiles[n]
			mark := " "
			if n == cur.DefaultProfile {
				mark = "*"
			}
			fmt.Printf("%s %-16s %s (theme=%s, token=%v)\n", mark, n, p.ServerURL, p.Theme, p.Token != "")
		}
		return
	}
	switch strings.ToLower(args[0]) {
	case "use":
		if len(args) < 2 {
			fatal(fmt.Errorf("usage: pantheon profile use <name>"))
		}
		name := strings.TrimSpace(args[1])
		if _, ok := cur.Profiles[name]; !ok {
			fatal(fmt.Errorf("profile %q not found", name))
		}
		cur.DefaultProfile = name
		if err := config.SaveTOML(path, cur); err != nil {
			fatal(err)
		}
		fmt.Printf("Default profile set to %s in %s\n", name, path)
	case "add":
		if len(args) < 2 {
			fatal(fmt.Errorf("usage: pantheon profile add <name> --url <url> [--token <tok>] [--theme dark|light]"))
		}
		name := strings.TrimSpace(args[1])
		fs := flag.NewFlagSet("profile add", flag.ExitOnError)
		u := fs.String("url", "", "Server URL")
		tok := fs.String("token", "", "Bearer token")
		th := fs.String("theme", "dark", "Theme (dark or light)")
		useNow := fs.Bool("use", false, "Set as default profile")
		_ = fs.Parse(args[2:])
		if *u == "" {
			fatal(fmt.Errorf("--url is required"))
		}
		if cur.Profiles == nil {
			cur.Profiles = make(map[string]config.Profile)
		}
		cur.Profiles[name] = config.Profile{
			ServerURL: strings.TrimRight(strings.TrimSpace(*u), "/"),
			Token:     strings.TrimSpace(*tok),
			Theme:     strings.ToLower(strings.TrimSpace(*th)),
		}
		if *useNow || cur.DefaultProfile == "" {
			cur.DefaultProfile = name
		}
		if err := config.SaveTOML(path, cur); err != nil {
			fatal(err)
		}
		fmt.Printf("Saved profile %s (%s) in %s\n", name, *u, path)
	default:
		fatal(fmt.Errorf("usage: pantheon profile [list | use <name> | add <name> --url <url>]"))
	}
}

func runConfig(cur config.Config, args []string) {
	path := config.DefaultTOMLPath()
	if len(args) == 0 || strings.EqualFold(args[0], "show") {
		fmt.Printf("Config file: %s\n", path)
		fmt.Printf("server_url = %s\n", cur.ServerURL)
		fmt.Printf("token      = %v\n", cur.Token != "")
		fmt.Printf("theme      = %s\n\n", cur.Theme)
		fmt.Println("[keybindings]")
		for _, spec := range cur.KeyBindings.AllActions() {
			mark := ""
			if spec.Customized {
				mark = " [custom]"
			}
			fmt.Printf("  %-14s = %-16s (%s)%s\n", spec.Action, spec.Key, config.FormatKeyDisplay(spec.Key), mark)
		}
		return
	}
	switch strings.ToLower(args[0]) {
	case "set":
		if len(args) < 3 {
			fatal(fmt.Errorf("usage: pantheon config set <key|keybindings.action> <value>"))
		}
		// Reload from disk without env overrides where possible so token/url stay clean.
		cfg := cur
		if err := cfg.SetField(args[1], args[2]); err != nil {
			fatal(err)
		}
		if err := config.SaveTOML(path, cfg); err != nil {
			fatal(err)
		}
		fmt.Printf("Updated %s = %s in %s\n", args[1], args[2], path)
	case "reset-keybindings":
		cfg := cur
		cfg.KeyBindings = config.DefaultKeyMap()
		if err := config.SaveTOML(path, cfg); err != nil {
			fatal(err)
		}
		fmt.Printf("Reset all [keybindings] to defaults in %s\n", path)
	default:
		fatal(fmt.Errorf("usage: pantheon config [show | set <key> <value> | reset-keybindings]"))
	}
}

func printCompletion(args []string) {
	if len(args) < 1 {
		fatal(fmt.Errorf("usage: pantheon completion <bash|zsh|fish>"))
	}
	cmds := "init profile config doctor status tanks subs policy scoreboard inbox decide audit ship spark run steps steer cancel race wake harvest project in fork compare push pull recall completion version help"
	switch strings.ToLower(args[0]) {
	case "bash":
		fmt.Printf(`_pantheon_completions() {
  local cur="${COMP_WORDS[COMP_CWORD]}"
  if [[ ${COMP_CWORD} -eq 1 ]]; then
    COMPREPLY=( $(compgen -W "%s" -- "${cur}") )
  fi
}
complete -F _pantheon_completions pantheon
`, cmds)
	case "zsh":
		fmt.Printf(`#compdef pantheon
_pantheon() {
  local -a commands
  commands=(%s)
  _describe 'command' commands
}
compdef _pantheon pantheon
`, cmds)
	case "fish":
		fmt.Println("# Fish completions for pantheon")
		for _, c := range strings.Fields(cmds) {
			fmt.Printf("complete -c pantheon -f -n '__fish_use_subcommand' -a '%s'\n", c)
		}
	default:
		fatal(fmt.Errorf("unsupported shell %q (supported: bash, zsh, fish)", args[0]))
	}
}
