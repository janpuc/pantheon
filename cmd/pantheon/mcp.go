package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/httpclient"
)

func runMCP(cfg config.Config, args []string) {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	endpoint := fs.String("endpoint", "/mcp/workspace", "Remote MCP StreamableHTTP path (/mcp/workspace or /mcp)")
	_ = fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := bridgeMCPStdio(ctx, cfg.ServerURL, cfg.Token, *endpoint, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "pantheon mcp: %v\n", err)
		os.Exit(1)
	}
}

func bridgeMCPStdio(ctx context.Context, baseURL, token, endpoint string, in io.Reader, out, errOut io.Writer) error {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "http://127.0.0.1:8080"
	}
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		ep = "/mcp/workspace"
	}
	if !strings.HasPrefix(ep, "/") {
		ep = "/" + ep
	}
	targetURL, httpClient := base+ep, httpclient.New(5*time.Minute)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	var sessionID string
	writeOut := func(payload []byte) error {
		if trimmed := bytes.TrimSpace(payload); len(trimmed) > 0 {
			_, err := out.Write(append(trimmed, '\n'))
			return err
		}
		return nil
	}
	reportErr := func(hasID bool, id json.RawMessage, code int, msg string) {
		if hasID {
			payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
			_, _ = out.Write(append(payload, '\n'))
		} else if errOut != nil {
			fmt.Fprintf(errOut, "pantheon mcp %s\n", msg)
		}
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var env struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(line, &env)
		trimmedID := bytes.TrimSpace(env.ID)
		hasID := len(trimmedID) > 0 && !bytes.Equal(trimmedID, []byte("null"))

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(line))
		if err != nil {
			reportErr(hasID, env.ID, -32603, err.Error())
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			reportErr(hasID, env.ID, -32000, "remote MCP request failed: "+err.Error())
			continue
		}
		if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
			sessionID = sid
		}
		if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
			_ = resp.Body.Close()
			continue
		}
		if resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
			_ = resp.Body.Close()
			reportErr(hasID, env.ID, -32000, fmt.Sprintf("HTTP %d from %s: %s", resp.StatusCode, ep, strings.TrimSpace(string(raw))))
			continue
		}
		if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
			err = forwardMCPSSE(resp.Body, writeOut)
			_ = resp.Body.Close()
			if err != nil {
				return err
			}
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if err != nil {
			reportErr(hasID, env.ID, -32000, "read remote MCP response: "+err.Error())
			continue
		}
		if err := writeOut(raw); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func forwardMCPSSE(body io.Reader, writeOut func([]byte) error) error {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var dataLines [][]byte
	flush := func() error {
		if len(dataLines) == 0 {
			return nil
		}
		joined := bytes.Join(dataLines, []byte("\n"))
		dataLines = nil
		return writeOut(joined)
	}
	for sc.Scan() {
		sline := sc.Bytes()
		if len(bytes.TrimSpace(sline)) == 0 {
			if err := flush(); err != nil {
				return err
			}
		} else if data, ok := bytes.CutPrefix(sline, []byte("data:")); ok {
			if data = bytes.TrimSpace(data); len(data) > 0 {
				dataLines = append(dataLines, append([]byte(nil), data...))
			}
		}
	}
	return flush()
}
