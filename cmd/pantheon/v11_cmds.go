package main

import (
	"bufio"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/localai"
	"github.com/janpuc/pantheon/internal/tui"
	"github.com/janpuc/pantheon/internal/usage"
)

func runInit(cur config.Config, args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	urlFlag := fs.String("url", "", "Pantheon server URL")
	tokenFlag := fs.String("token", "", "API token")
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
		entered := prompt("API token (leave blank to keep/skip)", masked)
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
	fmt.Printf("Φ Pantheon Doctor (%s)\n", resolvedVersion())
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

	printLocalChecks := func() {
		oscEnv := os.Getenv("PANTHEON_PROGRAM_STATUS")
		if oscEnv == "" {
			oscEnv = "auto"
		}
		check("terminal", true, fmt.Sprintf("TERM=%s OSC7501=%s palette=%s help=%s", os.Getenv("TERM"), oscEnv, cfg.KeyBindings.Palette, cfg.KeyBindings.Shortcuts))

		intelSt := localai.InspectStatus(cfg.Intelligence.EffectiveProvider())
		intelDetail := fmt.Sprintf("active=%s requested=%s apple_ane=%v vision=%v", intelSt.Active, intelSt.Requested, intelSt.AppleAvailable, intelSt.VisionAvailable)
		if intelSt.FallbackReason != "" {
			intelDetail += fmt.Sprintf(" fallback=(%s)", intelSt.FallbackReason)
		} else if !intelSt.AppleAvailable && intelSt.AppleReason != "" {
			intelDetail += fmt.Sprintf(" ane_note=(%s)", intelSt.AppleReason)
		}
		check("intelligence", true, intelDetail)
	}

	var hz struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := client.doJSON(http.MethodGet, "/healthz", nil, &hz); err != nil {
		check("healthz", false, err.Error())
		printLocalChecks()
		os.Exit(1)
	}
	check("healthz", hz.Status == "ok", fmt.Sprintf("server=%s", hz.Version))

	var st statusResp
	if err := client.doJSON(http.MethodGet, "/api/v1/status", nil, &st); err != nil {
		check("auth/status", false, err.Error())
		printLocalChecks()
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

	printLocalChecks()

	_ = tui.DefaultTheme()
	if !okAll {
		os.Exit(1)
	}
}

func isInteractiveTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func runFirstTimeOnboarding(cur config.Config) config.Config {
	fmt.Println("Φ Welcome to Pantheon. No config file found at " + config.DefaultTOMLPath())
	fmt.Print("Run interactive setup now? [Y/n]: ")
	reader := bufio.NewReader(os.Stdin)
	ans, _ := reader.ReadString('\n')
	ans = strings.ToLower(strings.TrimSpace(ans))
	if ans == "n" || ans == "no" {
		return cur
	}
	runInit(cur, nil)
	loaded := config.Load()
	fmt.Println("Running quick connection check")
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
			fmt.Println("No named profiles configured. Add one with: pantheon config profile add <name> --url <url>")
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
			fatal(fmt.Errorf("usage: pantheon config profile use <name>"))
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
			fatal(fmt.Errorf("usage: pantheon config profile add <name> --url <url> [--token <tok>] [--theme dark|light]"))
		}
		name := strings.TrimSpace(args[1])
		fs := flag.NewFlagSet("profile add", flag.ExitOnError)
		u := fs.String("url", "", "Server URL")
		tok := fs.String("token", "", "API token")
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
		fatal(fmt.Errorf("usage: pantheon config profile [list | use <name> | add <name> --url <url>]"))
	}
}

func runConfig(cur config.Config, args []string) {
	path := config.DefaultTOMLPath()
	if len(args) == 0 || strings.EqualFold(args[0], "show") {
		fmt.Printf("Config file: %s\n", path)
		fmt.Printf("server_url   = %s\n", cur.ServerURL)
		fmt.Printf("token        = %v\n", cur.Token != "")
		fmt.Printf("theme        = %s\n", cur.Theme)
		fmt.Printf("autocomplete = %v\n\n", cur.AutocompleteEnabled())
		ui := cur.UI.Merge()
		fmt.Println("[ui]")
		fmt.Printf("  boot_splash            = %v\n", ui.BootSplashEnabled())
		fmt.Printf("  boot_splash_ms         = %d\n", ui.EffectiveBootSplashMs())
		fmt.Printf("  sanctuary_idle_seconds = %d\n\n", ui.EffectiveSanctuaryIdleSeconds())
		intelSt := localai.InspectStatus(cur.Intelligence.EffectiveProvider())
		fmt.Println("[intelligence]")
		fmt.Printf("  provider           = %s (active=%s, apple_ane=%v, vision=%v)\n", cur.Intelligence.EffectiveProvider(), intelSt.Active, intelSt.AppleAvailable, intelSt.VisionAvailable)
		if intelSt.AppleReason != "" && !intelSt.AppleAvailable {
			fmt.Printf("  apple_ane_status   = %s\n", intelSt.AppleReason)
		}
		fmt.Printf("  autocomplete       = %v\n", cur.AutocompleteEnabled())
		fmt.Printf("  next_step_chip     = %v\n", cur.Intelligence.NextStepChipEnabled())
		fmt.Printf("  command_risk       = %v\n", cur.Intelligence.CommandRiskEnabled())
		fmt.Printf("  command_triage     = %v\n", cur.Intelligence.CommandTriageEnabled())
		fmt.Printf("  semantic_tab_title = %v\n", cur.Intelligence.SemanticTabTitleEnabled())
		fmt.Printf("  screenshot_ocr     = %v\n\n", cur.Intelligence.ScreenshotOCREnabled())
		hp := cur.Haptics.Merge()
		fmt.Println("[haptics]")
		fmt.Printf("  enabled            = %v (native_supported=%v)\n", hp.IsEnabled(), localai.HapticsSupported())
		fmt.Printf("  hover              = %s\n", hp.Hover)
		fmt.Printf("  click              = %s\n", hp.Click)
		fmt.Printf("  scroll_wheel       = %s\n", hp.ScrollWheel)
		fmt.Printf("  scroll_boundary    = %s\n", hp.ScrollBoundary)
		fmt.Printf("  scroll_edge        = %s\n", hp.ScrollEdge)
		fmt.Printf("  tab_accept         = %s\n", hp.TabAccept)
		fmt.Printf("  mode_switch        = %s\n", hp.ModeSwitch)
		fmt.Printf("  alert              = %s\n", hp.Alert)
		fmt.Printf("  scroll_every_steps = %d\n", hp.EffectiveScrollEverySteps())
		fmt.Printf("  hover_cooldown_ms  = %d\n", hp.EffectiveHoverCooldownMs())
		fmt.Printf("  scroll_cooldown_ms = %d\n", hp.EffectiveScrollCooldownMs())
		fmt.Printf("  edge_cooldown_ms   = %d\n\n", hp.EffectiveEdgeCooldownMs())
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
	case "profile":
		runProfile(cur, args[1:])
	case "completion":
		printCompletion(args[1:])
	default:
		fatal(fmt.Errorf("usage: pantheon config <show | set <key> <value> | reset-keybindings | profile | completion <bash|zsh|fish>>"))
	}
}

func printCompletion(args []string) {
	if len(args) < 1 {
		fatal(fmt.Errorf("usage: pantheon config completion <bash|zsh|fish>"))
	}
	cmds := "in spark push pull api mcp init config doctor"
	switch strings.ToLower(args[0]) {
	case "bash":
		fmt.Printf(`_pantheon_completions() {
  local cur="${COMP_WORDS[COMP_CWORD]}"
  if [[ ${COMP_CWORD} -eq 1 ]]; then
    COMPREPLY=( $(compgen -W "%s" -- "${cur}") )
  elif [[ ${COMP_CWORD} -eq 2 && "${COMP_WORDS[1]}" == "config" ]]; then
    COMPREPLY=( $(compgen -W "show set reset-keybindings profile completion" -- "${cur}") )
  fi
}
complete -F _pantheon_completions pantheon
`, cmds)
	case "zsh":
		fmt.Printf(`#compdef pantheon
_pantheon() {
  local -a commands
  commands=(
    'in:Open a project in TUI or run one prompt'
    'spark:Capture a spark from the terminal'
    'push:Upload a local file as an artifact'
    'pull:Download an artifact to local disk'
    'api:Call any Pantheon API endpoint (--list to browse)'
    'mcp:Bridge stdio MCP to remote /mcp/workspace or /mcp'
    'init:Interactive XDG config.toml setup'
    'config:Manage local config, profiles, keybindings, and completions'
    'doctor:Verify local config, server, auth, quotas, and push'
  )
  _describe 'command' commands
}
compdef _pantheon pantheon
`)
	case "fish":
		fmt.Println("# Fish completions for pantheon")
		for _, c := range strings.Fields(cmds) {
			fmt.Printf("complete -c pantheon -f -n '__fish_use_subcommand' -a '%s'\n", c)
		}
		for _, sub := range []string{"show", "set", "reset-keybindings", "profile", "completion"} {
			fmt.Printf("complete -c pantheon -f -n '__fish_seen_subcommand_from config' -a '%s'\n", sub)
		}
	default:
		fatal(fmt.Errorf("unsupported shell %q (supported: bash, zsh, fish)", args[0]))
	}
}
