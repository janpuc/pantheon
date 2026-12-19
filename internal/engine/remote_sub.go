package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/httpclient"
)

const defaultSubStreamIdleTimeout = 180 * time.Second

type SubCLIStatus struct {
	Name          string `json:"name"`
	Adapter       string `json:"adapter"`
	Installed     bool   `json:"installed"`
	BinaryPath    string `json:"binary_path,omitempty"`
	Version       string `json:"version,omitempty"`
	Authenticated bool   `json:"authenticated"`
	LoginCommand  string `json:"login_command"`
}

type SubRunnerStatus struct {
	Enabled   bool           `json:"enabled"`
	Reachable bool           `json:"reachable"`
	Endpoint  string         `json:"endpoint,omitempty"`
	CLIs      []SubCLIStatus `json:"clis,omitempty"`
	Error     string         `json:"error,omitempty"`
}

// TraceParentFromContext extracts an optional W3C traceparent value from ctx.
// Callers (such as pantheond) can wire this to internal/telemetry without introducing import cycles.
var TraceParentFromContext func(context.Context) string

type RemoteSubRequest struct {
	Adapter           string            `json:"adapter"`
	Command           string            `json:"command,omitempty"`
	Args              []string          `json:"args,omitempty"`
	Role              string            `json:"role,omitempty"`
	Model             string            `json:"model"`
	Effort            string            `json:"effort,omitempty"`
	SystemPrompt      string            `json:"system_prompt,omitempty"`
	CompiledPacket    string            `json:"compiled_packet,omitempty"`
	LocalSystemPrompt string            `json:"local_system_prompt,omitempty"`
	History           []Message         `json:"history,omitempty"`
	UserPrompt        string            `json:"user_prompt"`
	Images            []ImageAttachment `json:"images,omitempty"`
	MaxSteps          int               `json:"max_steps,omitempty"`
	MCPServerURL      string            `json:"mcp_server_url"`
	MCPToken          string            `json:"mcp_token,omitempty"`
	WorkDir           string            `json:"work_dir,omitempty"`
	Stream            bool              `json:"stream,omitempty"`
	TraceParent       string            `json:"traceparent,omitempty"`
}

type RemoteSubStreamEvent struct {
	Type   string       `json:"type"`
	Event  *StreamEvent `json:"event,omitempty"`
	Result *TurnResult  `json:"result,omitempty"`
	Error  string       `json:"error,omitempty"`
}

// RemoteSubAdapter proxies acp/pi-rpc/claude-cli/codex-cli turns to pantheon-sub-runner.
type RemoteSubAdapter struct {
	AdapterName     string
	BaseURL         string
	Token           string
	Command         string
	Args            []string
	HTTPClient      *http.Client
	IdleReadTimeout time.Duration
	RetryBackoffs   []time.Duration
}

func NewRemoteSubAdapter(adapterName, baseURL, token, command string, args ...string) *RemoteSubAdapter {
	return &RemoteSubAdapter{
		AdapterName:     adapterName,
		BaseURL:         strings.TrimRight(baseURL, "/"),
		Token:           token,
		Command:         command,
		Args:            args,
		HTTPClient:      httpclient.Stream(45 * time.Second),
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
		return nil, &EngineError{Code: ErrCodeSubRunnerUnreachable, Summary: "Subscription runner is not configured", Detail: "subscription runner URL is not configured"}
	}
	var traceParent string
	if fn := TraceParentFromContext; fn != nil {
		traceParent = strings.TrimSpace(fn(ctx))
	}
	body, err := json.Marshal(RemoteSubRequest{
		Adapter: r.AdapterName, Command: r.Command, Args: r.Args, Model: req.Model, Effort: req.Effort,
		SystemPrompt: req.SystemPrompt, CompiledPacket: req.CompiledPacket, LocalSystemPrompt: req.LocalSystemPrompt,
		History: req.History, UserPrompt: req.PromptWithContext(), Images: req.Images, MaxSteps: req.MaxSteps,
		MCPServerURL: req.MCPServerURL, MCPToken: req.MCPToken, WorkDir: req.WorkDir, Stream: onEvent != nil,
		TraceParent: traceParent,
	})
	if err != nil {
		return nil, err
	}

	return retryLoop(ctx, "subscription runner", r.retryBackoffs(), func(phase, msg string) {
		emitEvent(onEvent, StreamEvent{Type: "status", Phase: phase, Message: msg})
	}, func() (*TurnResult, *EngineError, bool) {
		emittedOutput := false
		wrapped := onEvent
		if onEvent != nil {
			wrapped = func(ev StreamEvent) {
				switch ev.Type {
				case "text_delta", "thought_delta", "thought_progress", "tool_start", "tool_result":
					emittedOutput = true
				}
				onEvent(ev)
			}
		}
		res, statusCode, retryAfter, callErr := r.runTurnOnce(ctx, body, traceParent, wrapped)
		if callErr == nil {
			return res, nil, false
		}
		return nil, ClassifySubRunnerError(callErr, statusCode, retryAfter), emittedOutput
	})
}

func (r *RemoteSubAdapter) runTurnOnce(ctx context.Context, body []byte, traceParent string, onEvent func(StreamEvent)) (*TurnResult, int, time.Duration, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, r.BaseURL+"/v1/turn", bytes.NewReader(body))
	if err != nil {
		return nil, 0, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if r.Token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+r.Token)
	}
	if traceParent != "" {
		httpReq.Header.Set("traceparent", traceParent)
	}
	resp, err := r.HTTPClient.Do(httpReq)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("call subscription runner: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, resp.StatusCode, ParseRetryAfter(resp.Header.Get("Retry-After")), fmt.Errorf("subscription runner status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/x-ndjson") {
		idleTimeout := r.IdleReadTimeout
		if idleTimeout <= 0 {
			idleTimeout = defaultSubStreamIdleTimeout
		}
		var finalRes *TurnResult
		var streamErr error
		timedOut, scanErr := scanLinesWithIdleTimeout(resp.Body, idleTimeout, func(line string) error {
			if line == "" {
				return nil
			}
			var ev RemoteSubStreamEvent
			if json.Unmarshal([]byte(line), &ev) != nil {
				return nil
			}
			switch ev.Type {
			case "event":
				if ev.Event != nil {
					emitEvent(onEvent, *ev.Event)
				}
			case "result":
				finalRes = ev.Result
			case "error":
				streamErr = fmt.Errorf("subscription runner: %s", ev.Error)
				return errStopScan
			}
			return nil
		})
		if streamErr != nil {
			return nil, 0, 0, streamErr
		}
		if timedOut {
			return nil, 0, 0, fmt.Errorf("subscription runner stream idle timeout after %s", idleTimeout)
		}
		if scanErr != nil && !errors.Is(scanErr, errStopScan) && ctx.Err() == nil {
			return nil, 0, 0, fmt.Errorf("read subscription stream: %w", scanErr)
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

var errStopScan = errors.New("stop scan")

var statusHTTPClient = httpclient.New(2 * time.Second)

// FetchSubRunnerStatus queries the subscription runner /v1/status endpoint with a short timeout.
func FetchSubRunnerStatus(ctx context.Context, baseURL, token string) SubRunnerStatus {
	if strings.TrimSpace(baseURL) == "" {
		return SubRunnerStatus{Enabled: false}
	}
	fail := func(msg string) SubRunnerStatus { return SubRunnerStatus{Enabled: true, Endpoint: baseURL, Error: msg} }
	sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(sctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/v1/status", nil)
	if err != nil {
		return fail(err.Error())
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := statusHTTPClient.Do(req)
	if err != nil {
		return fail(err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fail(fmt.Sprintf("HTTP %d", resp.StatusCode))
	}
	var st SubRunnerStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return fail(err.Error())
	}
	st.Enabled, st.Reachable, st.Endpoint = true, true, baseURL
	return st
}
