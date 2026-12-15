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
	"path/filepath"
	"runtime/debug"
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
	Version            string            `json:"version"`
	DatabaseDriver     string            `json:"database_driver"`
	RestateEnabled     bool              `json:"restate_enabled"`
	ForegroundModel    string            `json:"foreground_model"`
	StatusLine         string            `json:"status_line"`
	MCPServers         []string          `json:"mcp_servers"`
	ProjectCount       int               `json:"project_count"`
	InboxOpenCount     int               `json:"inbox_open_count"`
	ActiveRuns         int               `json:"active_runs"`
	Quotas             []usage.PlanQuota `json:"quotas"`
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
	Engine string `json:"engine"`
	Model  string `json:"model"`
	Text   string `json:"text"`
	Steps  int    `json:"steps"`
}

func main() {
	rawArgs := os.Args[1:]
	profileFlag := ""
	dirFlag := ""
	localFlag := false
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
		} else if arg == "--local" || arg == "-local" {
			localFlag = true
			continue
		} else if arg == "--dir" || arg == "-dir" {
			if i+1 < len(rawArgs) {
				dirFlag = rawArgs[i+1]
				i++
				continue
			}
		} else if strings.HasPrefix(arg, "--dir=") {
			dirFlag = strings.TrimPrefix(arg, "--dir=")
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
		pinnedDir, err := resolveLaunchDir(localFlag, dirFlag)
		if err != nil {
			fatal(err)
		}
		if err := tui.RunWithConfig(tui.RunOptions{
			BaseURL:        cfg.ServerURL,
			Token:          cfg.Token,
			PinnedDir:      pinnedDir,
			Local:          cfg.Local,
			LocalAutoAllow: cfg.Local.EffectiveAutoAllow(),
			UI:             cfg.UI,
			KeyBindings:    cfg.KeyBindings,
			Theme:          cfg.Theme,
			Autocomplete:   cfg.AutocompleteEnabled(),
			Intelligence:   cfg.Intelligence,
			Haptics:        cfg.Haptics,
		}); err != nil {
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
	case "in":
		runIn(cfg, client, args, localFlag, dirFlag)
	case "spark":
		runSpark(client, args)
	case "push":
		runPush(cfg, args)
	case "pull":
		runPull(cfg, args)
	case "api":
		runAPI(client, args)
	case "mcp":
		runMCP(cfg, args)
	case "init":
		runInit(cfg, args)
	case "config":
		runConfig(cfg, args)
	case "doctor":
		runDoctor(cfg, client)
	// Compatibility aliases for Homebrew formula completion generation and existing scripts.
	case "completion":
		printCompletion(args)
	case "profile":
		runProfile(cfg, args)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (run 'pantheon --help' or 'pantheon api --list')\n", sub)
		os.Exit(1)
	}
}

func resolveLaunchDir(localFlag bool, dirFlag string) (string, error) {
	if raw := strings.TrimSpace(dirFlag); raw != "" {
		abs, err := expandDirPath(raw)
		if err != nil {
			return "", fmt.Errorf("--dir %q: %w", raw, err)
		}
		return abs, nil
	}
	if localFlag {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("--local: %w", err)
		}
		return expandDirPath(wd)
	}
	// Pure remote-first default: plain pantheon and pantheon in <project> always start with zero local directory attached.
	// Local access is strictly ephemeral per session via --local, --dir <path>, or /local inside the TUI.
	return "", nil
}

func expandDirPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("not a directory")
	}
	return abs, nil
}

func runIn(cfg config.Config, client *apiClient, args []string, localFlag bool, dirFlag string) {
	if len(args) < 1 {
		fatal(fmt.Errorf("usage: pantheon in <project> [-p \"prompt\"] [--model m] [--local] [--dir path]"))
	}
	project := args[0]
	fs := flag.NewFlagSet("in", flag.ExitOnError)
	prompt := fs.String("p", "", "Run one prompt non-interactively in this project")
	model := fs.String("model", "", "Optional explicit model override")
	localOpt := fs.Bool("local", localFlag, "Opt-in: grant ephemeral local access to the current directory for this session")
	localDir := fs.String("dir", dirFlag, "Opt-in: grant ephemeral local access to a directory for this session")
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
	pinnedDir, err := resolveLaunchDir(*localOpt, *localDir)
	if err != nil {
		fatal(err)
	}
	if err := tui.RunWithConfig(tui.RunOptions{
		BaseURL:        cfg.ServerURL,
		Token:          cfg.Token,
		InitialProject: project,
		PinnedDir:      pinnedDir,
		Local:          cfg.Local,
		LocalAutoAllow: cfg.Local.EffectiveAutoAllow(),
		UI:             cfg.UI,
		KeyBindings:    cfg.KeyBindings,
		Theme:          cfg.Theme,
		Autocomplete:   cfg.AutocompleteEnabled(),
		Intelligence:   cfg.Intelligence,
		Haptics:        cfg.Haptics,
	}); err != nil {
		fatal(err)
	}
}

func runSpark(client *apiClient, args []string) {
	fs := flag.NewFlagSet("spark", flag.ExitOnError)
	title := fs.String("title", "", "Optional short project title")
	build := fs.Bool("build", false, "Immediately start a build run")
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
	fmt.Printf("Spark created: %s (project=%s)\n", out.Task.Title, out.Task.ProjectID)
	if out.Task.Card != nil && out.Task.Card.Body != "" {
		fmt.Printf("\n%s\n", out.Task.Card.Body)
	}
	if out.Run != nil {
		fmt.Printf("\nStarted build run (%s)\n", out.Run.Model)
	}
}

func runPush(cfg config.Config, args []string) {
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
}

func runPull(cfg config.Config, args []string) {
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
}

func printHelp() {
	fmt.Printf("Φ Pantheon CLI (%s)\n\n", resolvedVersion())
	fmt.Print(`Usage:
  pantheon                          Open interactive TUI
  pantheon in <project> [-p "..."]  Open a project in TUI (or run one prompt)
  pantheon spark [--build] "<idea>" Capture a spark
  pantheon push [--project p] <f>   Upload a local file
  pantheon pull <id> [dest]         Download an artifact
  pantheon api [resource action]    Call any API operation dynamically from OpenAPI 3.1
  pantheon mcp [--endpoint path]    Bridge stdio MCP to remote /mcp/workspace or /mcp
  pantheon init                     Interactive XDG config.toml setup
  pantheon config <subcommand>      Local config, profiles, keybindings, and completions
  pantheon doctor                   Verify server, auth, quotas, and push

Global Flags:
  --profile <name>                  Select a named server profile from config.toml
  --local                           Opt-in: grant ephemeral local access to current dir (remote-first by default)
  --dir <path>                      Opt-in: grant ephemeral local access to a directory for this session

Config & Environment:
  ~/.config/pantheon/config.toml    XDG config (server_url, token, theme, profiles, [ui], [local], [keybindings])
  PANTHEON_URL                      Base URL override (default http://127.0.0.1:8080)
  PANTHEON_TOKEN                    API token override
`)
}

func fatal(err error) {
	if err == nil {
		os.Exit(1)
	}
	summary, detail, _ := tui.FormatUserError(err)
	if summary == "" {
		summary = strings.TrimSpace(err.Error())
	}
	fmt.Fprintf(os.Stderr, "error: %s\n", summary)
	if debug := strings.TrimSpace(os.Getenv("PANTHEON_DEBUG")); (debug == "1" || strings.EqualFold(debug, "true")) && detail != "" && detail != summary {
		fmt.Fprintf(os.Stderr, "detail: %s\n", detail)
	}
	os.Exit(1)
}
