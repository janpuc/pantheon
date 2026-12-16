package main

import (
	"bufio"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/localai"
	"github.com/janpuc/pantheon/internal/tui"
	"github.com/janpuc/pantheon/internal/usage"
)

func saveConfigMsg(path string, cfg config.Config, format string, args ...any) {
	if err := config.SaveTOML(path, cfg); err != nil {
		fatal(err)
	}
	fmt.Printf(format+"\n", args...)
}

func runInit(cur config.Config, args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	urlFlag, tokenFlag, themeFlag := fs.String("url", "", "Pantheon server URL"), fs.String("token", "", "API token"), fs.String("theme", "", "Theme (dark or light)")
	_ = fs.Parse(args)

	cfg, reader := cur, bufio.NewReader(os.Stdin)
	prompt := func(label, fallback string) string {
		if fallback != "" {
			fmt.Printf("%s [%s]: ", label, fallback)
		} else {
			fmt.Printf("%s: ", label)
		}
		line, _ := reader.ReadString('\n')
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
		return fallback
	}
	pick := func(flagVal, label, fallback string) string {
		if flagVal != "" {
			return strings.TrimSpace(flagVal)
		}
		return prompt(label, fallback)
	}

	cfg.ServerURL = strings.TrimRight(pick(*urlFlag, "Pantheon URL", cfg.ServerURL), "/")
	if *tokenFlag != "" {
		cfg.Token = strings.TrimSpace(*tokenFlag)
	} else {
		masked := ""
		if cfg.Token != "" {
			masked = "keep existing"
		}
		if entered := prompt("API token (leave blank to keep/skip)", masked); entered != "" && entered != "keep existing" {
			cfg.Token = entered
		}
	}
	if cfg.Theme = strings.ToLower(pick(*themeFlag, "Theme (dark|light)", cfg.Theme)); cfg.Theme != "light" {
		cfg.Theme = "dark"
	}
	path := config.DefaultTOMLPath()
	saveConfigMsg(path, cfg, "Saved %s\nRun 'pantheon doctor' to verify connectivity and probes.", path)
}

func runDoctor(cfg config.Config, client *apiClient) {
	fmt.Printf("Φ Pantheon Doctor (%s)\n  Config:      %s (url=%s, token=%v)\n",
		resolvedVersion(), config.DefaultTOMLPath(), cfg.ServerURL, cfg.Token != "")

	okAll := true
	check := func(name string, ok bool, detail string) {
		mark := "OK"
		if !ok {
			mark, okAll = "FAIL", false
		}
		fmt.Printf("  [%4s] %-14s %s\n", mark, name, detail)
	}

	// Execute all independent network + local probes concurrently for fast doctor latency.
	var (
		hz    struct{ Status, Version string }
		st    statusResp
		vapid struct {
			Enabled       bool `json:"enabled"`
			Subscriptions int  `json:"subscriptions"`
		}
		hzErr, stErr, vapidErr error
		intelSt                localai.ProviderStatus
		wg                     sync.WaitGroup
	)
	wg.Add(4)
	go func() { defer wg.Done(); hzErr = client.doJSON(http.MethodGet, "/healthz", nil, &hz) }()
	go func() { defer wg.Done(); stErr = client.doJSON(http.MethodGet, "/api/v1/status", nil, &st) }()
	go func() {
		defer wg.Done()
		vapidErr = client.doJSON(http.MethodGet, "/api/v1/push/vapid-public-key", nil, &vapid)
	}()
	go func() { defer wg.Done(); intelSt = localai.InspectStatus(cfg.Intelligence.EffectiveProvider()) }()
	wg.Wait()

	printLocalChecks := func() {
		oscEnv := os.Getenv("PANTHEON_PROGRAM_STATUS")
		if oscEnv == "" {
			oscEnv = "auto"
		}
		check("terminal", true, fmt.Sprintf("TERM=%s OSC7501=%s palette=%s help=%s", os.Getenv("TERM"), oscEnv, cfg.KeyBindings.Key("palette"), cfg.KeyBindings.Key("help")))
		detail := fmt.Sprintf("active=%s requested=%s apple_ane=%v vision=%v", intelSt.Active, intelSt.Requested, intelSt.AppleAvailable, intelSt.VisionAvailable)
		if intelSt.FallbackReason != "" {
			detail += fmt.Sprintf(" fallback=(%s)", intelSt.FallbackReason)
		} else if !intelSt.AppleAvailable && intelSt.AppleReason != "" {
			detail += fmt.Sprintf(" ane_note=(%s)", intelSt.AppleReason)
		}
		check("intelligence", true, detail)
	}

	for _, step := range []struct {
		name string
		err  error
		ok   bool
		msg  string
	}{
		{"healthz", hzErr, hz.Status == "ok", "server=" + hz.Version},
		{"auth/status", stErr, true, fmt.Sprintf("db=%s restate=%v projects=%d inbox=%d active_runs=%d", st.DatabaseDriver, st.RestateEnabled, st.ProjectCount, st.InboxOpenCount, st.ActiveRuns)},
	} {
		if step.err != nil {
			check(step.name, false, step.err.Error())
			printLocalChecks()
			os.Exit(1)
		}
		check(step.name, step.ok, step.msg)
	}
	if st.SubscriptionRunner.Enabled {
		ready := 0
		for _, c := range st.SubscriptionRunner.CLIs {
			if c.Installed && c.Authenticated {
				ready++
			}
		}
		check("sub-runner", st.SubscriptionRunner.Reachable, fmt.Sprintf("reachable=%v authenticated=%d/%d", st.SubscriptionRunner.Reachable, ready, len(st.SubscriptionRunner.CLIs)))
	}
	okProbes, activeProbes := 0, 0
	for _, q := range st.Quotas {
		if q.Status != usage.StatusUnconfigured {
			activeProbes++
			if q.Status == usage.StatusOK {
				okProbes++
			}
		}
	}
	if activeProbes > 0 {
		check("quota-probes", okProbes == activeProbes, fmt.Sprintf("%d/%d pools ok", okProbes, activeProbes))
	}
	if vapidErr == nil {
		check("web-push", vapid.Enabled, fmt.Sprintf("enabled=%v devices=%d", vapid.Enabled, vapid.Subscriptions))
	}
	if len(st.BrainEngines) > 0 {
		check("brain", true, "engines="+strings.Join(st.BrainEngines, ","))
	}
	if st.Fabric.Iroh.Enabled {
		detail := fmt.Sprintf("iroh=%s reachable=%v latency=%dms", st.Fabric.Iroh.Endpoint, st.Fabric.Iroh.Reachable, st.Fabric.Iroh.LatencyMs)
		if st.Fabric.Iroh.NodeID != "" {
			detail += " node=" + st.Fabric.Iroh.NodeID
		}
		check("fabric", st.Fabric.Iroh.Reachable, detail)
	} else {
		fmt.Printf("  [INFO] %-14s blake3=ready iroh=disabled http3=%v\n", "fabric", st.Fabric.HTTP3Enabled)
	}
	if st.BuildKit.Enabled {
		detail := fmt.Sprintf("host=%s latency=%dms", st.BuildKit.Host, st.BuildKit.LatencyMs)
		if !st.BuildKit.Reachable && st.BuildKit.Error != "" {
			detail = fmt.Sprintf("host=%s err=%s", st.BuildKit.Host, st.BuildKit.Error)
		}
		check("buildkit", st.BuildKit.Reachable, detail)
	} else {
		fmt.Printf("  [INFO] %-14s disabled\n", "buildkit")
	}
	printLocalChecks()
	_ = tui.DefaultTheme()
	if !okAll {
		os.Exit(1)
	}
}

func runFirstTimeOnboarding(cur config.Config) config.Config {
	fmt.Print("Φ Welcome to Pantheon. No config file found at " + config.DefaultTOMLPath() + "\nRun interactive setup now? [Y/n]: ")
	ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if ans = strings.ToLower(strings.TrimSpace(ans)); ans == "n" || ans == "no" {
		return cur
	}
	runInit(cur, nil)
	loaded := config.Load()
	fmt.Println("Running quick connection check")
	var hz struct{ Status, Version string }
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
		for _, n := range slices.Sorted(maps.Keys(cur.Profiles)) {
			p, mark := cur.Profiles[n], " "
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
		saveConfigMsg(path, cur, "Default profile set to %s in %s", name, path)
	case "add":
		if len(args) < 2 {
			fatal(fmt.Errorf("usage: pantheon config profile add <name> --url <url> [--token <tok>] [--theme dark|light]"))
		}
		name := strings.TrimSpace(args[1])
		fs := flag.NewFlagSet("profile add", flag.ExitOnError)
		u, tok, th, useNow := fs.String("url", "", "Server URL"), fs.String("token", "", "API token"), fs.String("theme", "dark", "Theme"), fs.Bool("use", false, "Set as default")
		_ = fs.Parse(args[2:])
		if *u == "" {
			fatal(fmt.Errorf("--url is required"))
		}
		if cur.Profiles == nil {
			cur.Profiles = make(map[string]config.Profile)
		}
		cur.Profiles[name] = config.Profile{ServerURL: strings.TrimRight(strings.TrimSpace(*u), "/"), Token: strings.TrimSpace(*tok), Theme: strings.ToLower(strings.TrimSpace(*th))}
		if *useNow || cur.DefaultProfile == "" {
			cur.DefaultProfile = name
		}
		saveConfigMsg(path, cur, "Saved profile %s (%s) in %s", name, *u, path)
	default:
		fatal(fmt.Errorf("usage: pantheon config profile [list | use <name> | add <name> --url <url>]"))
	}
}

func runConfig(cur config.Config, args []string) {
	path := config.DefaultTOMLPath()
	if len(args) == 0 || strings.EqualFold(args[0], "show") {
		ui, hp, intelSt := cur.UI.Merge(), cur.Haptics.Merge(), localai.InspectStatus(cur.Intelligence.EffectiveProvider())
		fmt.Printf("Config file: %s\nserver_url   = %s\ntoken        = %v\ntheme        = %s\nautocomplete = %v\n\n",
			path, cur.ServerURL, cur.Token != "", cur.Theme, cur.AutocompleteEnabled())
		fmt.Printf("[ui]\n  boot_splash            = %v\n  boot_splash_ms         = %d\n  sanctuary_idle_seconds = %d\n  inline_images          = %v\n\n",
			ui.BootSplashEnabled(), ui.EffectiveBootSplashMs(), ui.EffectiveSanctuaryIdleSeconds(), ui.InlineImagesEnabled())
		fmt.Printf("[intelligence]\n  provider           = %s (active=%s, apple_ane=%v, vision=%v)\n",
			cur.Intelligence.EffectiveProvider(), intelSt.Active, intelSt.AppleAvailable, intelSt.VisionAvailable)
		if intelSt.AppleReason != "" && !intelSt.AppleAvailable {
			fmt.Printf("  apple_ane_status   = %s\n", intelSt.AppleReason)
		}
		fmt.Printf("  autocomplete       = %v\n  next_step_chip     = %v\n  command_risk       = %v\n  command_triage     = %v\n  semantic_tab_title = %v\n  screenshot_ocr     = %v\n\n",
			cur.AutocompleteEnabled(), cur.Intelligence.NextStepChipEnabled(), cur.Intelligence.CommandRiskEnabled(),
			cur.Intelligence.CommandTriageEnabled(), cur.Intelligence.SemanticTabTitleEnabled(), cur.Intelligence.ScreenshotOCREnabled())
		fmt.Printf("[haptics]\n  enabled            = %v (native_supported=%v)\n  hover              = %s\n  click              = %s\n  scroll_wheel       = %s\n  scroll_boundary    = %s\n  scroll_edge        = %s\n  tab_accept         = %s\n  mode_switch        = %s\n  alert              = %s\n  scroll_every_steps = %d\n  hover_cooldown_ms  = %d\n  scroll_cooldown_ms = %d\n  edge_cooldown_ms   = %d\n\n",
			hp.IsEnabled(), localai.HapticsSupported(), hp.Hover, hp.Click, hp.ScrollWheel, hp.ScrollBoundary, hp.ScrollEdge,
			hp.TabAccept, hp.ModeSwitch, hp.Alert, hp.EffectiveScrollEverySteps(), hp.EffectiveHoverCooldownMs(), hp.EffectiveScrollCooldownMs(), hp.EffectiveEdgeCooldownMs())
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
		if err := cur.SetField(args[1], args[2]); err != nil {
			fatal(err)
		}
		saveConfigMsg(path, cur, "Updated %s = %s in %s", args[1], args[2], path)
	case "reset-keybindings":
		cur.KeyBindings = config.DefaultKeyMap()
		saveConfigMsg(path, cur, "Reset all [keybindings] to defaults in %s", path)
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
	const cmds = "in spark push pull api mcp init config doctor"
	switch strings.ToLower(args[0]) {
	case "bash":
		fmt.Printf("_pantheon_completions() {\n  local cur=\"${COMP_WORDS[COMP_CWORD]}\"\n  if [[ ${COMP_CWORD} -eq 1 ]]; then\n    COMPREPLY=( $(compgen -W \"%s\" -- \"${cur}\") )\n  elif [[ ${COMP_CWORD} -eq 2 && \"${COMP_WORDS[1]}\" == \"config\" ]]; then\n    COMPREPLY=( $(compgen -W \"show set reset-keybindings profile completion\" -- \"${cur}\") )\n  fi\n}\ncomplete -F _pantheon_completions pantheon\n", cmds)
	case "zsh":
		fmt.Print("#compdef pantheon\n_pantheon() {\n  local -a commands\n  commands=(\n    'in:Open a project in TUI or run one prompt'\n    'spark:Capture a spark from the terminal'\n    'push:Upload a local file as an artifact'\n    'pull:Download an artifact to local disk'\n    'api:Call any Pantheon API endpoint (--list to browse)'\n    'mcp:Bridge stdio MCP to remote /mcp/workspace or /mcp'\n    'init:Interactive XDG config.toml setup'\n    'config:Manage local config, profiles, keybindings, and completions'\n    'doctor:Verify local config, server, auth, quotas, and push'\n  )\n  _describe 'command' commands\n}\ncompdef _pantheon pantheon\n")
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
