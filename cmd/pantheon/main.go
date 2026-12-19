package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/janpuc/pantheon/internal/httpclient"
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
	baseURL, token string
	http           *http.Client
}

func newClient(cfg config.Config) *apiClient {
	return &apiClient{baseURL: strings.TrimRight(cfg.ServerURL, "/"), token: cfg.Token, http: httpclient.New(120 * time.Second)}
}

func (c *apiClient) doRaw(method, fullURL string, reqBody []byte, contentType string, extraHeaders []string, maxBytes int64) ([]byte, error) {
	var body io.Reader
	if len(reqBody) > 0 {
		body = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequest(method, fullURL, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for _, h := range extraHeaders {
		k, v, ok := strings.Cut(h, ":")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("invalid header %q (expected 'Name: Value')", h)
		}
		req.Header.Add(strings.TrimSpace(k), strings.TrimSpace(v))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func (c *apiClient) doJSON(method, path string, reqBody, respOut any) error {
	var body []byte
	var ct string
	if reqBody != nil {
		var err error
		if body, err = json.Marshal(reqBody); err != nil {
			return err
		}
		ct = "application/json"
	}
	raw, err := c.doRaw(method, c.baseURL+path, body, ct, nil, 4<<20)
	if err != nil || respOut == nil || len(raw) == 0 {
		return err
	}
	return json.Unmarshal(raw, respOut)
}

type statusResp struct {
	Version        string `json:"version"`
	DatabaseDriver string `json:"database_driver"`
	WorkerDriver   string `json:"worker_driver"`
	BuildKit       struct {
		Enabled   bool   `json:"enabled"`
		Host      string `json:"host"`
		Reachable bool   `json:"reachable"`
		LatencyMs int64  `json:"latency_ms"`
		Error     string `json:"error"`
	} `json:"buildkit"`
	BrainEngines       []string          `json:"brain_engines"`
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

func buildTUIOptions(cfg config.Config, initialProject, pinnedDir string, localOn bool) tui.RunOptions {
	return tui.RunOptions{
		BaseURL: cfg.ServerURL, Token: cfg.Token, InitialProject: initialProject, PinnedDir: pinnedDir, LocalOn: localOn,
		Local: cfg.Local, UI: cfg.UI, Keys: cfg.Keys, KeyNotices: cfg.KeyNotices,
		Theme: cfg.Theme, Provider: cfg.Provider, ConfigPath: config.DefaultTOMLPath(),
	}
}

func main() {
	var dirFlag string
	var localFlag bool
	var cliArgs []string
	rawArgs := os.Args[1:]
	valFlags := map[string]*string{"--dir": &dirFlag, "-dir": &dirFlag}
	for i := 0; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		if arg == "--local" || arg == "-local" {
			localFlag = true
		} else if dst, ok := valFlags[arg]; ok {
			if i+1 < len(rawArgs) {
				i++
				*dst = rawArgs[i]
			}
		} else if v, ok := strings.CutPrefix(arg, "--dir="); ok {
			dirFlag = v
		} else {
			cliArgs = append(cliArgs, arg)
		}
	}

	if len(cliArgs) > 0 {
		switch cliArgs[0] {
		case "version", "--version", "-v":
			fmt.Printf("pantheon %s\n", resolvedVersion())
			return
		case "help", "--help", "-h":
			printHelp()
			return
		case "completion":
			printCompletion(cliArgs[1:])
			return
		case "keys":
			// The default map needs no config, so it still prints when config.toml is broken.
			if len(cliArgs) == 2 && cliArgs[1] == "--toml" {
				fmt.Print((config.KeyMap{}).TOML())
				return
			}
		case "spot":
			// Allow offline local scoring even without a server config.
			cfg, _ := config.Load()
			runSpot(cfg, cliArgs[1:])
			return
		case "config":
			if len(cliArgs) == 2 && cliArgs[1] == "edit" {
				editConfig()
				return
			}
		}
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	client := newClient(cfg)
	if len(cliArgs) == 0 {
		pinnedDir, localOn, err := resolveLaunchDir(localFlag, dirFlag)
		if err != nil {
			fatal(err)
		}
		if err := tui.RunWithConfig(buildTUIOptions(cfg, "", pinnedDir, localOn)); err != nil {
			fatal(err)
		}
		return
	}

	sub, args := cliArgs[0], cliArgs[1:]
	switch sub {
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
	case "worker":
		runWorker(cfg, client, args)
	case "init":
		runInit(cfg, args)
	case "config":
		runConfig(cfg, args)
	case "doctor":
		runDoctor(cfg, client)
	case "keys":
		runKeys(cfg, args)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (run 'pantheon --help' or 'pantheon api --list')\n", sub)
		os.Exit(1)
	}
}

// resolveLaunchDir returns the folder "here" means for this pane: the one named by --dir, else
// the folder pantheon runs in. on is true when the flags asked for local access from the start.
func resolveLaunchDir(localFlag bool, dirFlag string) (dir string, on bool, err error) {
	if raw := strings.TrimSpace(dirFlag); raw != "" {
		abs, err := expandDirPath(raw)
		if err != nil {
			return "", false, fmt.Errorf("--dir %q: %w", raw, err)
		}
		return abs, true, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", false, nil
	}
	abs, err := expandDirPath(wd)
	return abs, localFlag && err == nil, nil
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
	if st, err := os.Stat(abs); err != nil {
		return "", err
	} else if !st.IsDir() {
		return "", fmt.Errorf("not a directory")
	}
	return abs, nil
}

func runIn(cfg config.Config, client *apiClient, args []string, localFlag bool, dirFlag string) {
	if len(args) < 1 {
		fatal(usageErr("usage: pantheon in <project> [-p \"prompt\"] [--model m] [--local] [--dir path]"))
	}
	project := args[0]
	fs := flag.NewFlagSet("in", flag.ExitOnError)
	prompt := fs.String("p", "", "Run one prompt non-interactively in this project")
	model := fs.String("model", "", "Optional explicit model override")
	localOpt := fs.Bool("local", localFlag, "Start with local access on for the current directory")
	localDir := fs.String("dir", dirFlag, "Start with local access on for this directory")
	_ = fs.Parse(args[1:])
	if *prompt != "" {
		var res struct {
			Model string `json:"model"`
			Text  string `json:"text"`
			Steps int    `json:"steps"`
		}
		if err := client.doJSON(http.MethodPost, "/api/v1/stream/chat", map[string]any{"project_id": project, "message": *prompt, "model": *model}, &res); err != nil {
			fatal(err)
		}
		fmt.Printf("[%s | %s | steps=%d]\n%s\n", project, res.Model, res.Steps, res.Text)
		return
	}
	pinnedDir, localOn, err := resolveLaunchDir(*localOpt, *localDir)
	if err != nil {
		fatal(err)
	}
	if err := tui.RunWithConfig(buildTUIOptions(cfg, project, pinnedDir, localOn)); err != nil {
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
		fatal(usageErr("usage: pantheon spark [--title name] [--build] \"<idea>\""))
	}
	var out struct {
		Task brain.Task `json:"task"`
		Run  *brain.Run `json:"run"`
	}
	if err := client.doJSON(http.MethodPost, "/api/v1/sparks", map[string]any{"title": *title, "idea": idea, "auto_build": *build}, &out); err != nil {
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
	if len(fs.Args()) < 1 {
		fatal(usageErr("usage: pantheon push [--project <id>] <local-file> [extra-files]"))
	}
	tc := tui.NewClient(cfg.ServerURL, cfg.Token)
	for _, fpath := range fs.Args() {
		art, err := tc.UploadArtifact(context.Background(), fpath, *project)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Uploaded %s (%s)\n  ID:       %s\n  Download: %s\n",
			art.Filename, tui.FormatBytes(art.SizeBytes), art.ID, tui.ArtifactDownloadURL(cfg.ServerURL, art.DownloadURL))
	}
}

func runPull(cfg config.Config, args []string) {
	if len(args) < 1 {
		fatal(usageErr("usage: pantheon pull <artifact-id> [dest-path]"))
	}
	dest := ""
	if len(args) >= 2 {
		dest = args[1]
	}
	saved, n, err := tui.NewClient(cfg.ServerURL, cfg.Token).DownloadArtifact(context.Background(), args[0], dest)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("Downloaded %s (%s)\n", saved, tui.FormatBytes(n))
}

func isTTY(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

func printHelp() {
	fmt.Printf("Φ Pantheon CLI (%s)\n\n", resolvedVersion())
	fmt.Print(`Usage:
  pantheon                          Open interactive TUI
  pantheon in <project> [-p "<prompt>"]  Open a project in TUI (or run one prompt)
  pantheon spark [--build] "<idea>" Capture a spark
  pantheon push [--project p] <f>   Upload a local file
  pantheon pull <id> [dest]         Download an artifact
  pantheon api [resource action]    Call any API operation dynamically from OpenAPI 3.1
  pantheon mcp [--endpoint path]    Bridge stdio MCP to remote /mcp/workspace or /mcp
  pantheon worker [--name hermes] [--builds-dir ~/Builds] [--once]  Run queued Mac or remote jobs
  pantheon init                     Create config.toml and the token file
  pantheon config show|edit         Inspect or edit local configuration
  pantheon keys [--check|--toml]    Show or check the key map
  pantheon spot -q "<query>" [file] Highlight relevant lines in a file or stdin
  pantheon doctor                   Verify server, auth, quotas, and push

Global Flags:
  --local                           Opt-in: grant ephemeral local access to current dir (remote-first by default)
  --dir <path>                      Start with local access on for this directory

Config & Environment:
  ~/.config/pantheon/config.toml    XDG config (server_url, theme, [ui], [local], [keys])
  ~/.config/pantheon/token          API token file (mode 0600)
  PANTHEON_URL                      Base URL override (default http://127.0.0.1:8080)
  PANTHEON_TOKEN                    API token override
`)
}

// usageError is a mistake in how a command was called. It is printed as it is.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usageErr(format string, args ...any) error { return usageError{fmt.Sprintf(format, args...)} }

func fatal(err error) {
	if err == nil {
		os.Exit(1)
	}
	var ue usageError
	if errors.As(err, &ue) {
		fmt.Fprintln(os.Stderr, ue.msg)
		os.Exit(2)
	}
	if errors.Is(err, tui.ErrNoTerminal) {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(2)
	}
	summary, detail, _ := tui.FormatUserError(err)
	if summary == "" {
		summary = strings.TrimSpace(err.Error())
	}
	fmt.Fprintf(os.Stderr, "error: %s\n", summary)
	if dbg := strings.TrimSpace(os.Getenv("PANTHEON_DEBUG")); (dbg == "1" || strings.EqualFold(dbg, "true")) && detail != "" && detail != summary {
		fmt.Fprintf(os.Stderr, "detail: %s\n", detail)
	}
	os.Exit(1)
}
