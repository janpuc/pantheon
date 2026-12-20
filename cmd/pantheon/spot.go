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
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/spotlight"
)

func runSpot(cfg config.Config, args []string) {
	fs := flag.NewFlagSet("spot", flag.ExitOnError)
	var query string
	var limit int
	var asJSON, localOnly, remote bool
	fs.StringVar(&query, "query", "", "Query to rank lines against")
	fs.StringVar(&query, "q", "", "Query to rank lines against")
	fs.IntVar(&limit, "limit", 0, "Show only the top N lines sorted by score (0 shows all in source order)")
	fs.BoolVar(&asJSON, "json", false, "Emit scored lines as JSON")
	fs.BoolVar(&localOnly, "local", false, "Score locally, which is already the default and keeps file contents on this machine")
	fs.BoolVar(&remote, "remote", false, "Opt in to scoring on the Pantheon server (query and lines are redacted before upload)")
	_ = fs.Parse(args)
	if strings.TrimSpace(query) == "" {
		fatal(usageErr("usage: pantheon spot --query \"<query>\" [--limit N] [--json] [--remote] [file]"))
	}

	var data []byte
	var err error
	source := "stdin"
	if fs.NArg() > 0 {
		source = fs.Arg(0)
		data, err = os.ReadFile(source)
	} else {
		data, err = io.ReadAll(io.LimitReader(os.Stdin, 4<<20))
	}
	if err != nil {
		fatal(err)
	}

	scorer := spotScorer(cfg, localOnly, remote)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	scored, backend, err := spotlight.SpotLines(ctx, scorer, query, source, string(data), limit)
	if err != nil {
		fatal(err)
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"source": source, "query": query, "backend": backend, "lines": scored})
		return
	}
	color := termSupportsColor()
	for _, sl := range scored {
		if color {
			fmt.Printf("%s%5d  %.2f  %s\x1b[0m\n", spotHeatColor(sl.Score), sl.Line, sl.Score, sl.Text)
		} else {
			fmt.Printf("%5d  %.2f  %s\n", sl.Line, sl.Score, sl.Text)
		}
	}
}

// spotScorer picks the Spotlight backend for one spot run. Local lexical scoring is the
// default because it never uploads file contents. Remote scoring is opt in through --remote,
// redacts secrets from the query and the items, and keeps a local fallback for a missing
// server, a missing token, or an unreachable backend.
func spotScorer(cfg config.Config, localOnly, remote bool) spotlight.Scorer {
	if localOnly || !remote || cfg.ServerURL == "" || cfg.Token == "" {
		return spotlight.LexicalScorer{}
	}
	return &spotlight.ChainScorer{Scorers: []spotlight.Scorer{
		&remoteSpotlightScorer{baseURL: cfg.ServerURL, token: cfg.Token},
		spotlight.LexicalScorer{},
	}}
}

func termSupportsColor() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	fi, err := os.Stdout.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

func spotHeatColor(score float64) string {
	switch {
	case score >= 0.75:
		return "\x1b[1;36m" // bright cyan for peak lines
	case score >= 0.40:
		return "\x1b[37m" // normal light text for warm lines
	default:
		return "\x1b[90m" // dim gray for cold lines
	}
}

// redactedScoreRequest strips credentials from everything the remote scorer uploads.
// Line indexes stay stable because redaction never adds or removes lines.
func redactedScoreRequest(req spotlight.ScoreRequest) spotlight.ScoreRequest {
	items := make([]string, len(req.Items))
	for i, item := range req.Items {
		items[i] = redact.RedactText(item)
	}
	state := req.State
	state.Task = redact.RedactText(state.Task)
	state.Said = redact.RedactText(state.Said)
	state.Intent = redact.RedactText(state.Intent)
	commands := make([]string, len(state.Commands))
	for i, command := range state.Commands {
		commands[i] = redact.RedactText(command)
	}
	state.Commands = commands
	return spotlight.ScoreRequest{
		State:    state,
		Source:   req.Source,
		Query:    redact.RedactText(req.Query),
		Items:    items,
		Thinking: redact.RedactText(req.Thinking),
	}
}

type remoteSpotlightScorer struct {
	baseURL string
	token   string
}

func (r *remoteSpotlightScorer) Score(ctx context.Context, req spotlight.ScoreRequest) (*spotlight.ScoreResult, error) {
	body, err := json.Marshal(redactedScoreRequest(req))
	if err != nil {
		return nil, err
	}
	url := strings.TrimRight(r.baseURL, "/") + "/api/v1/spotlight/score"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+r.token)
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("spotlight HTTP %d", resp.StatusCode)
	}
	var out spotlight.ScoreResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}
