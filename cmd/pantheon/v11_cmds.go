package main

import (
	"bufio"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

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
	reader := bufio.NewReader(os.Stdin)
	prompt := func(flagValue, label, fallback string) string {
		if flagValue != "" {
			return strings.TrimSpace(flagValue)
		}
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
	serverURL, theme := cur.ServerURL, cur.Theme
	if !cur.ConfigExists {
		serverURL = strings.TrimRight(prompt(*urlFlag, "Pantheon URL", serverURL), "/")
		theme = prompt(*themeFlag, "Theme", theme)
	} else if *urlFlag != "" || *themeFlag != "" {
		fatal(usageErr("config.toml already exists. Use pantheon config edit"))
	}
	if theme != "dark" && theme != "light" {
		fatal(usageErr("theme must be dark or light"))
	}
	token := prompt(*tokenFlag, "API token (leave blank to keep or skip)", "")
	if err := config.InitFiles(config.ConfigDir(), serverURL, theme, token); err != nil {
		fatal(err)
	}
	fmt.Println("Config:", config.DefaultTOMLPath())
	if token != "" {
		fmt.Println("Token:", filepath.Join(config.ConfigDir(), "token"))
	}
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
	go func() { defer wg.Done(); intelSt = localai.InspectStatus(cfg.Provider) }()
	wg.Wait()

	printLocalChecks := func() {
		oscEnv := os.Getenv("PANTHEON_PROGRAM_STATUS")
		if oscEnv == "" {
			oscEnv = "auto"
		}
		check("terminal", true, fmt.Sprintf("TERM=%s OSC7501=%s", os.Getenv("TERM"), oscEnv))
		for _, notice := range cfg.KeyNotices {
			check("keys", false, notice)
		}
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
		{"auth/status", stErr, true, fmt.Sprintf("db=%s projects=%d inbox=%d active_runs=%d", st.DatabaseDriver, st.ProjectCount, st.InboxOpenCount, st.ActiveRuns)},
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

func editConfig() {
	editor := strings.Fields(os.Getenv("VISUAL"))
	if len(editor) == 0 {
		editor = strings.Fields(os.Getenv("EDITOR"))
	}
	if len(editor) == 0 {
		editor = []string{"vi"}
	}
	path := config.DefaultTOMLPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		fatal(err)
	}
	cmd := exec.Command(editor[0], append(editor[1:], path)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fatal(err)
	}
}

func runConfig(cur config.Config, args []string) {
	if len(args) > 1 || (len(args) == 1 && args[0] != "show") {
		fatal(usageErr("usage: pantheon config show|edit"))
	}
	fmt.Println("Config:", config.DefaultTOMLPath())
	for _, field := range []struct {
		key   string
		value any
	}{
		{"server_url", cur.ServerURL}, {"theme", cur.Theme}, {"token", map[bool]string{true: "set", false: "not set"}[cur.Token != ""]},
		{"ui.boot_splash", cur.UI.BootSplash}, {"ui.images", cur.UI.Images}, {"ui.ghost_text", cur.UI.GhostText}, {"ui.haptics", cur.UI.Haptics},
		{"local.shell", cur.Local.Shell}, {"local.hard_deny", cur.Local.HardDeny}, {"intelligence_provider", cur.Provider},
	} {
		fmt.Printf("%-23s = %v (%s)\n", field.key, field.value, cur.Source(field.key))
	}
	fmt.Println("Use pantheon keys to see active bindings.")
}

func runKeys(cfg config.Config, args []string) {
	if len(args) > 1 {
		fatal(usageErr("usage: pantheon keys [--check|--toml]"))
	}
	for _, notice := range cfg.KeyNotices {
		fmt.Fprintln(os.Stderr, notice)
	}
	if len(args) == 1 {
		switch args[0] {
		case "--check":
			if len(cfg.KeyNotices) > 0 {
				os.Exit(1)
			}
			fmt.Println("Keys OK")
		case "--toml":
			fmt.Print((config.KeyMap{}).TOML())
		default:
			fatal(usageErr("usage: pantheon keys [--check|--toml]"))
		}
		return
	}
	context := "-"
	for _, b := range cfg.Keys.Bindings() {
		if sec := b.Context.Section(); sec != context {
			context = sec
			fmt.Printf("[%s]\n", context)
		}
		chords := strings.Join(b.Chords, ", ")
		tag := ""
		if b.Custom {
			tag += " (custom)"
		}
		for _, chord := range b.Chords {
			if config.EnhancedChord(chord) {
				tag += " (enhanced reporting)"
				break
			}
		}
		if chords == "" && b.Command {
			chords = "/" + b.Action
		}
		fmt.Printf("  %-12s  %s%s\n", b.Action, chords, tag)
	}
}

func printCompletion(args []string) {
	if len(args) < 1 {
		fatal(usageErr("usage: pantheon config completion <bash|zsh|fish>"))
	}
	const cmds = "in spark push pull api mcp init config keys doctor completion"
	switch strings.ToLower(args[0]) {
	case "bash":
		fmt.Printf("_pantheon_completions() {\n  local cur=\"${COMP_WORDS[COMP_CWORD]}\"\n  if [[ ${COMP_CWORD} -eq 1 ]]; then\n    COMPREPLY=( $(compgen -W \"%s\" -- \"${cur}\") )\n  elif [[ ${COMP_CWORD} -eq 2 && \"${COMP_WORDS[1]}\" == \"config\" ]]; then\n    COMPREPLY=( $(compgen -W \"show edit\" -- \"${cur}\") )\n  fi\n}\ncomplete -F _pantheon_completions pantheon\n", cmds)
	case "zsh":
		fmt.Print("#compdef pantheon\n_pantheon() {\n  local -a commands\n  commands=(\n    'in:Open a project in TUI or run one prompt'\n    'spark:Capture a spark from the terminal'\n    'push:Upload a local file as an artifact'\n    'pull:Download an artifact to local disk'\n    'api:Call any Pantheon API endpoint (--list to browse)'\n    'mcp:Bridge stdio MCP to remote /mcp/workspace or /mcp'\n    'init:Interactive XDG config.toml setup'\n    'config:Show or edit local configuration'\n    'keys:Show or check key bindings'\n    'doctor:Verify local config, server, auth, quotas, and push'\n  )\n  _describe 'command' commands\n}\ncompdef _pantheon pantheon\n")
	case "fish":
		fmt.Println("# Fish completions for pantheon")
		for _, c := range strings.Fields(cmds) {
			fmt.Printf("complete -c pantheon -f -n '__fish_use_subcommand' -a '%s'\n", c)
		}
		for _, sub := range []string{"show", "edit"} {
			fmt.Printf("complete -c pantheon -f -n '__fish_seen_subcommand_from config' -a '%s'\n", sub)
		}
	default:
		fatal(fmt.Errorf("unsupported shell %q (supported: bash, zsh, fish)", args[0]))
	}
}
