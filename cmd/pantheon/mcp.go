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
)

// runMCP bridges stdio JSON-RPC 2.0 (for Claude Desktop, Cursor, Pi, Codex, and Antigravity)
// cleanly to a remote Pantheon StreamableHTTP MCP endpoint (/mcp/workspace or /mcp).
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
	targetURL := base + ep

	httpClient := &http.Client{Timeout: 120 * time.Second}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	sessionID := ""
	writeOut := func(payload []byte) error {
		trimmed := bytes.TrimSpace(payload)
		if len(trimmed) == 0 {
			return nil
		}
		if _, err := out.Write(trimmed); err != nil {
			return err
		}
		_, err := out.Write([]byte("\n"))
		return err
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		// Inspect JSON-RPC id so we can return a well-formed JSON-RPC error if HTTP fails on a request.
		var envelope struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(line, &envelope)
		hasID := len(bytes.TrimSpace(envelope.ID)) > 0 && string(bytes.TrimSpace(envelope.ID)) != "null"

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(line))
		if err != nil {
			if hasID {
				_ = writeJSONRPCError(out, envelope.ID, -32603, err.Error())
			} else if errOut != nil {
				fmt.Fprintf(errOut, "pantheon mcp request error: %v\n", err)
			}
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
			if hasID {
				_ = writeJSONRPCError(out, envelope.ID, -32000, "remote MCP request failed: "+err.Error())
			} else if errOut != nil {
				fmt.Fprintf(errOut, "pantheon mcp transport error: %v\n", err)
			}
			continue
		}

		if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
			sessionID = sid
		}

		if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
			_ = resp.Body.Close()
			continue
		}

		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
			_ = resp.Body.Close()
			msg := fmt.Sprintf("HTTP %d from %s: %s", resp.StatusCode, ep, strings.TrimSpace(string(raw)))
			if hasID {
				_ = writeJSONRPCError(out, envelope.ID, -32000, msg)
			} else if errOut != nil {
				fmt.Fprintf(errOut, "pantheon mcp %s\n", msg)
			}
			continue
		}

		if strings.Contains(ct, "text/event-stream") {
			sseScanner := bufio.NewScanner(resp.Body)
			sseScanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
			var dataLines [][]byte
			flushSSE := func() error {
				if len(dataLines) == 0 {
					return nil
				}
				joined := bytes.Join(dataLines, []byte("\n"))
				dataLines = nil
				return writeOut(joined)
			}
			for sseScanner.Scan() {
				sline := sseScanner.Bytes()
				if len(bytes.TrimSpace(sline)) == 0 {
					if werr := flushSSE(); werr != nil {
						_ = resp.Body.Close()
						return werr
					}
					continue
				}
				if bytes.HasPrefix(sline, []byte("data:")) {
					data := bytes.TrimSpace(bytes.TrimPrefix(sline, []byte("data:")))
					if len(data) > 0 {
						dataLines = append(dataLines, append([]byte(nil), data...))
					}
				}
			}
			if werr := flushSSE(); werr != nil {
				_ = resp.Body.Close()
				return werr
			}
			_ = resp.Body.Close()
			continue
		}

		raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if err != nil {
			if hasID {
				_ = writeJSONRPCError(out, envelope.ID, -32000, "read remote MCP response: "+err.Error())
			}
			continue
		}
		if werr := writeOut(raw); werr != nil {
			return werr
		}
	}
	return scanner.Err()
}

func writeJSONRPCError(out io.Writer, id json.RawMessage, code int, message string) error {
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
	_, err := out.Write(append(payload, '\n'))
	return err
}
