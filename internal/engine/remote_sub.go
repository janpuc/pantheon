package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

const defaultSubStreamIdleTimeout = 180 * time.Second

// SubCLIStatus describes one official subscription CLI inside pantheon-sub-runner.
type SubCLIStatus struct {
	Name          string `json:"name"`
	Adapter       string `json:"adapter"` // pi-rpc or acp
	Installed     bool   `json:"installed"`
	BinaryPath    string `json:"binary_path,omitempty"`
	Version       string `json:"version,omitempty"`
	Authenticated bool   `json:"authenticated"`
	LoginCommand  string `json:"login_command"`
}

// SubRunnerStatus reports the health and auth readiness of the optional subscription CLI runner.
type SubRunnerStatus struct {
	Enabled   bool           `json:"enabled"`
	Reachable bool           `json:"reachable"`
	Endpoint  string         `json:"endpoint,omitempty"`
	CLIs      []SubCLIStatus `json:"clis,omitempty"`
	Error     string         `json:"error,omitempty"`
}

// RemoteSubRequest is sent from pantheond to pantheon-sub-runner /v1/turn.
type RemoteSubRequest struct {
	Adapter           string    `json:"adapter"` // acp | pi-rpc | claude-cli | codex-cli
	Command           string    `json:"command,omitempty"`
	Args              []string  `json:"args,omitempty"`
	Model             string    `json:"model"`
	Effort            string    `json:"effort,omitempty"` // low | medium | high
	SystemPrompt      string    `json:"system_prompt,omitempty"`
	CompiledPacket    string    `json:"compiled_packet,omitempty"`
	LocalSystemPrompt string    `json:"local_system_prompt,omitempty"`
	History           []Message         `json:"history,omitempty"`
	UserPrompt        string            `json:"user_prompt"`
	Images            []ImageAttachment `json:"images,omitempty"`
	MCPServerURL      string            `json:"mcp_server_url"`
	MCPToken          string    `json:"mcp_token,omitempty"`
	WorkDir           string    `json:"work_dir,omitempty"`
	Stream            bool      `json:"stream,omitempty"`
}

// RemoteSubStreamEvent is one NDJSON line returned by pantheon-sub-runner when Stream is true.
type RemoteSubStreamEvent struct {
	Type   string       `json:"type"` // event | result | error | ping
	Event  *StreamEvent `json:"event,omitempty"`
	Result *TurnResult  `json:"result,omitempty"`
	Error  string       `json:"error,omitempty"`
}

// RemoteSubAdapter proxies acp or pi-rpc turns to the isolated pantheon-sub-runner pod,
// keeping pantheond distroless while preserving 100% pantheon-codemode MCP parity.
type RemoteSubAdapter struct {
	AdapterName     string // "acp" or "pi-rpc"
	BaseURL         string
	Token           string
	Command         string
	Args            []string
	HTTPClient      *http.Client
	IdleReadTimeout time.Duration // idle read deadline between NDJSON lines/pings (default 180s)
	RetryBackoffs   []time.Duration // optional override for tests (defaults to 1s, 2.5s, 5s -> 4 total attempts)
}

// NewRemoteSubAdapter creates an EngineAdapter backed by pantheon-sub-runner.
// Uses Timeout: 0 with Transport dial/header timeouts and an idle stream read deadline so
// active multi-minute coding turns are never guillotined at a fixed wall-clock cap.
func NewRemoteSubAdapter(adapterName, baseURL, token, command string, args ...string) *RemoteSubAdapter {
	tr := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: 45 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	return &RemoteSubAdapter{
		AdapterName:     adapterName,
		BaseURL:         strings.TrimRight(baseURL, "/"),
		Token:           token,
		Command:         command,
		Args:            args,
		HTTPClient:      &http.Client{Timeout: 0, Transport: tr},
		IdleReadTimeout: defaultSubStreamIdleTimeout,
	}
}

func (r *RemoteSubAdapter) Name() string { return r.AdapterName }

func (r *RemoteSubAdapter) retryBackoffs() []time.Duration {
	if r.RetryBackoffs != nil {
		return r.RetryBackoffs
	}
	return defaultSubRunnerBackoffs
}

func (r *RemoteSubAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	if r.BaseURL == "" {
		return nil, &EngineError{
			Code:      ErrCodeSubRunnerUnreachable,
			Summary:   "Subscription runner is not configured",
			Detail:    "subscription runner URL is not configured",
			Retryable: false,
		}
	}
	payload := RemoteSubRequest{
		Adapter:           r.AdapterName,
		Command:           r.Command,
		Args:              r.Args,
		Model:             req.Model,
		Effort:            req.Effort,
		SystemPrompt:      req.SystemPrompt,
		CompiledPacket:    req.CompiledPacket,
		LocalSystemPrompt: req.LocalSystemPrompt,
		History:           req.History,
		UserPrompt:        req.UserPrompt,
		Images:            req.Images,
		MCPServerURL:      req.MCPServerURL,
		MCPToken:          req.MCPToken,
		WorkDir:           req.WorkDir,
		Stream:            onEvent != nil,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	backoffs := r.retryBackoffs()
	maxAttempts := 1 + len(backoffs)

	for attempt := 0; attempt < maxAttempts; attempt++ {
		emittedOutput := false
		wrappedOnEvent := onEvent
		if onEvent != nil {
			wrappedOnEvent = func(ev StreamEvent) {
				if ev.Type == "text_delta" || ev.Type == "thought_delta" || ev.Type == "tool_start" || ev.Type == "tool_result" {
					emittedOutput = true
				}
				onEvent(ev)
			}
		}

		res, statusCode, retryAfter, callErr := r.runTurnOnce(ctx, body, wrappedOnEvent)
		if callErr == nil {
			return res, nil
		}

		ee := ClassifySubRunnerError(callErr, statusCode, retryAfter)
		if emittedOutput || !ee.Retryable || ctx.Err() != nil || attempt >= maxAttempts-1 {
			return nil, ee
		}

		wait := JitteredDelay(backoffs[attempt])
		if ee.RetryAfter > wait {
			wait = minDuration(ee.RetryAfter, maxRetryAfterWait)
		}
		if onEvent != nil {
			onEvent(StreamEvent{
				Type:    "status",
				Phase:   "retrying",
				Message: FormatRetryStatus("subscription runner", attempt+2, maxAttempts),
			})
		}
		if sleepErr := SleepContext(ctx, wait); sleepErr != nil {
			return nil, ClassifyError(sleepErr, 0)
		}
	}
	return nil, ClassifySubRunnerError(fmt.Errorf("subscription runner unavailable"), 0, 0)
}

func (r *RemoteSubAdapter) runTurnOnce(ctx context.Context, body []byte, onEvent func(StreamEvent)) (*TurnResult, int, time.Duration, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, r.BaseURL+"/v1/turn", bytes.NewReader(body))
	if err != nil {
		return nil, 0, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if r.Token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+r.Token)
	}
	resp, err := r.HTTPClient.Do(httpReq)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("call subscription runner: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		retryAfter := ParseRetryAfter(resp.Header.Get("Retry-After"))
		return nil, resp.StatusCode, retryAfter, fmt.Errorf("subscription runner status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/x-ndjson") {
		idleTimeout := r.IdleReadTimeout
		if idleTimeout <= 0 {
			idleTimeout = defaultSubStreamIdleTimeout
		}
		var idleTimedOut atomic.Bool
		idleTimer := time.AfterFunc(idleTimeout, func() {
			idleTimedOut.Store(true)
			_ = resp.Body.Close()
		})
		defer idleTimer.Stop()

		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		var finalRes *TurnResult
		for scanner.Scan() {
			idleTimer.Reset(idleTimeout)
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var ev RemoteSubStreamEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				continue
			}
			switch ev.Type {
			case "ping":
				// Lightweight keepalive from pantheon-sub-runner: keeps idleTimer fresh during long steps.
			case "event":
				if ev.Event != nil && onEvent != nil {
					onEvent(*ev.Event)
				}
			case "result":
				finalRes = ev.Result
			case "error":
				return nil, 0, 0, fmt.Errorf("subscription runner: %s", ev.Error)
			}
		}
		if idleTimedOut.Load() {
			return nil, 0, 0, fmt.Errorf("subscription runner stream idle timeout after %s", idleTimeout)
		}
		if err := scanner.Err(); err != nil && ctx.Err() == nil {
			return nil, 0, 0, fmt.Errorf("read subscription stream: %w", err)
		}
		if finalRes == nil {
			return nil, 0, 0, fmt.Errorf("subscription runner stream closed without final result")
		}
		return finalRes, 0, 0, nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, 0, 0, err
	}
	var out TurnResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, 0, 0, fmt.Errorf("decode subscription runner response: %w", err)
	}
	if onEvent != nil {
		if out.Thinking != "" {
			onEvent(StreamEvent{Type: "thought_delta", Text: out.Thinking})
		}
		for i, tr := range out.ToolTraces {
			cid := fmt.Sprintf("sub-%d", i+1)
			onEvent(StreamEvent{Type: "tool_start", ToolCallID: cid, ToolName: tr.Name, ToolArgs: string(tr.Arguments)})
			onEvent(StreamEvent{Type: "tool_result", ToolCallID: cid, ToolName: tr.Name, ToolResult: tr.Output})
		}
		if out.Text != "" {
			onEvent(StreamEvent{Type: "text_delta", Text: out.Text})
		}
	}
	return &out, 0, 0, nil
}

// FetchSubRunnerStatus queries the subscription runner /v1/status endpoint with a short timeout.
func FetchSubRunnerStatus(ctx context.Context, baseURL, token string) SubRunnerStatus {
	if strings.TrimSpace(baseURL) == "" {
		return SubRunnerStatus{Enabled: false}
	}
	sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(sctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/v1/status", nil)
	if err != nil {
		return SubRunnerStatus{Enabled: true, Endpoint: baseURL, Error: err.Error()}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return SubRunnerStatus{Enabled: true, Endpoint: baseURL, Error: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return SubRunnerStatus{Enabled: true, Endpoint: baseURL, Error: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}
	var st SubRunnerStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return SubRunnerStatus{Enabled: true, Endpoint: baseURL, Error: err.Error()}
	}
	st.Enabled = true
	st.Reachable = true
	st.Endpoint = baseURL
	return st
}
