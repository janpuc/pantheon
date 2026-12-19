package tui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/httpclient"
	"github.com/janpuc/pantheon/internal/localai"
	"github.com/janpuc/pantheon/internal/usage"
)

// Client speaks to pantheond's REST and SSE streaming endpoints.
type Client struct {
	BaseURL, Token                        string
	HTTP, Stream                          *http.Client
	GETRetryBackoffs, StreamRetryBackoffs []time.Duration
	RealtimeRetryMin, RealtimeRetryMax    time.Duration
}

// NewClient creates a Pantheon TUI API client backed by the shared keepalive transport.
func NewClient(baseURL, token string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, HTTP: httpclient.New(60 * time.Second), Stream: httpclient.Stream(0)}
}

type EnrichedTank struct {
	brain.Tank
	Configured   bool                `json:"configured"`
	DisplayName  string              `json:"display_name,omitempty"`
	Status       string              `json:"status,omitempty"`
	Pool         string              `json:"pool,omitempty"`
	Tier         string              `json:"tier,omitempty"`
	Windows      []usage.QuotaWindow `json:"windows,omitempty"`
	AvgTokPerSec float64             `json:"avg_tok_per_sec,omitempty"`
}

type TankUsageLedger struct {
	LogicalModel string  `json:"logical_model,omitempty"`
	Requests     int64   `json:"requests,omitempty"`
	CostUSD      float64 `json:"cost_usd"`
	SavedUSD     float64 `json:"saved_usd"`
}

// PolicyView is one role of the routing policy with its GitOps value and any live override.
type PolicyView struct {
	Scope             string     `json:"scope,omitempty"`
	Role              string     `json:"role"`
	PrimaryModel      string     `json:"primary_model"`
	Fallbacks         []string   `json:"fallbacks,omitempty"`
	Enabled           bool       `json:"enabled"`
	IsOverride        bool       `json:"is_override"`
	Description       string     `json:"description,omitempty"`
	DisplayName       string     `json:"display_name,omitempty"`
	ConfigPrimary     string     `json:"config_primary,omitempty"`
	ConfigFallbacks   []string   `json:"config_fallbacks,omitempty"`
	OverrideScope     *string    `json:"override_scope,omitempty"`
	OverrideUpdatedAt *time.Time `json:"override_updated_at,omitempty"`
	CostHint          *CostHint  `json:"cost_hint,omitempty"`
}

// CostHint names the model and pool a deliberate Frontier turn would draw on.
type CostHint struct {
	DisplayName string `json:"display_name"`
	PoolLabel   string `json:"pool_label"`
	LeftPct     *int   `json:"left_pct"`
}

// AttentionCounter counts Forge changes in one state and names the oldest of them.
type AttentionCounter struct {
	Count   int    `json:"count"`
	ID      string `json:"id,omitempty"`
	SpaceID string `json:"space_id,omitempty"`
}

// AttentionCounters is the one attention vocabulary: running, needs you, ready.
type AttentionCounters struct {
	Running  AttentionCounter `json:"running"`
	NeedsYou AttentionCounter `json:"needs_you"`
	Ready    AttentionCounter `json:"ready"`
}

// LowPoolWarning is set when the pool behind the Mouth is close to empty.
type LowPoolWarning struct {
	Pool      string     `json:"pool"`
	PoolLabel string     `json:"pool_label"`
	Window    string     `json:"window"`
	LeftPct   int        `json:"left_pct"`
	ResetAt   *time.Time `json:"reset_at"`
	NextModel *struct {
		Model       string `json:"model"`
		DisplayName string `json:"display_name"`
	} `json:"next_model"`
}

// ContextMeter is the input size of the last Mouth turn in a Space over the model window.
type ContextMeter struct {
	InputTokens int `json:"input_tokens"`
	Window      int `json:"window"`
	Pct         int `json:"pct"`
}

type StatusPayload struct {
	Version         string                   `json:"version"`
	ForegroundModel string                   `json:"foreground_model"`
	Tanks           []EnrichedTank           `json:"tanks"`
	Quotas          []usage.PlanQuota        `json:"quotas"`
	Usage           []TankUsageLedger        `json:"usage"`
	InboxOpenCount  int                      `json:"inbox_open_count"`
	ActiveRuns      int                      `json:"active_runs"`
	ActiveRunSteps  map[string]brain.RunStep `json:"active_run_steps"`
	RecentRuns      []brain.Run              `json:"recent_runs"`
	Policies        []PolicyView             `json:"policies,omitempty"`
	Counters        *AttentionCounters       `json:"counters,omitempty"`
	LowPoolWarning  *LowPoolWarning          `json:"low_pool_warning,omitempty"`
	Context         *ContextMeter            `json:"context,omitempty"`
	Timezone        string                   `json:"timezone,omitempty"`
	Warming         bool                     `json:"warming,omitempty"`
	StaleMs         int64                    `json:"stale_ms,omitempty"`
	contextSpace    string
}

type StreamEventPayload struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Kind      string `json:"kind"`
	Payload   struct {
		engine.TurnResult
		Command     string           `json:"command"`
		Cwd         string           `json:"cwd"`
		ExitCode    int              `json:"exit_code"`
		Output      string           `json:"output"`
		Truncated   bool             `json:"truncated"`
		Attachments []brain.Artifact `json:"attachments"`
		Error       string           `json:"error"`
		Code        string           `json:"code"`
		Detail      string           `json:"detail"`
		Retryable   bool             `json:"retryable"`
		Status      string           `json:"status"`
		Survived    string           `json:"survived"`
		Dispatches  []DispatchRef    `json:"dispatches"`
		TurnID      string           `json:"turn_id"`
		URL         string           `json:"url"`
		Space       *Space           `json:"project"`
	} `json:"payload"`
	CreatedAt time.Time      `json:"created_at"`
	RunCard   *brain.RunCard `json:"-"`
}

// UnmarshalJSON also decodes the payload of a run_card event into RunCard.
func (e *StreamEventPayload) UnmarshalJSON(data []byte) error {
	type plain StreamEventPayload
	if err := json.Unmarshal(data, (*plain)(e)); err != nil {
		return err
	}
	if e.Kind != string(brain.EventRunCard) {
		return nil
	}
	var raw struct {
		Payload brain.RunCard `json:"payload"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	e.RunCard = &raw.Payload
	return nil
}

type ArtifactBundle struct {
	ProjectID string                `json:"project_id,omitempty"`
	Summary   string                `json:"summary,omitempty"`
	DiffPatch string                `json:"diff_patch,omitempty"`
	Files     map[string]string     `json:"files,omitempty"`
	Sensors   []brain.SensorVerdict `json:"sensors,omitempty"`
}

type Space struct {
	brain.Project
	LiveURL string `json:"live_url"`
}

type ProjectDetail struct {
	Project         Space                  `json:"project"`
	Claims          []brain.Claim          `json:"claims"`
	Runs            []brain.Run            `json:"runs"`
	CompiledContext *brain.CompiledContext `json:"compiled_context"`
}

type CompareSide struct {
	Model      string  `json:"model"`
	Text       string  `json:"text"`
	DurationMs int64   `json:"duration_ms"`
	Tokens     int     `json:"tokens"`
	CostUSD    float64 `json:"cost_usd"`
	Error      string  `json:"error,omitempty"`
}

type CompareResult struct {
	Prompt string      `json:"prompt"`
	A      CompareSide `json:"a"`
	B      CompareSide `json:"b"`
}

// ForgeLandResult holds the response from POST /api/v1/forge/changes/{id}/land.
type ForgeLandResult struct {
	Change         brain.ForgeChange `json:"change"`
	SymbolsIndexed int               `json:"symbols_indexed"`
	Mirrored       bool              `json:"mirrored"`
}

// ForgeFreezeResult holds the response from POST /api/v1/forge/changes/{id}/freeze and /resume.
type ForgeFreezeResult struct {
	Change     brain.ForgeChange      `json:"change"`
	Checkpoint *brain.ForgeCheckpoint `json:"checkpoint,omitempty"`
}

// ForgeForkRequest defines the payload for POST /api/v1/forge/changes/{id}/fork.
type ForgeForkRequest struct {
	StepNum    int    `json:"step_num"`
	Model      string `json:"model,omitempty"`
	Title      string `json:"title,omitempty"`
	PromptNote string `json:"prompt_note,omitempty"`
}

type SSEChunk struct {
	Event          string              `json:"-"`
	Text           string              `json:"text"`
	RecalledClaims []string            `json:"recalled_claims"`
	WorkRole       string              `json:"role"`
	Effort         string              `json:"effort"`
	Model          string              `json:"model"`
	RouteReason    string              `json:"route_reason"`
	QuotaWarning   string              `json:"quota_warning"`
	Engine         string              `json:"engine"`
	StatusPhase    string              `json:"phase"`
	StatusMessage  string              `json:"message"`
	TTFTMs         int64               `json:"ttft_ms"`
	ApproxTokens   int                 `json:"approx_tokens"`
	Tokens         int                 `json:"tokens"`
	TokPerSec      float64             `json:"tok_per_sec"`
	ToolCallID     string              `json:"tool_call_id"`
	ToolName       string              `json:"tool_name"`
	ToolArgs       string              `json:"args"`
	ToolResult     string              `json:"result"`
	SpaceID        string              `json:"space_id"`
	RunID          string              `json:"run_id"`
	RunCard        *StreamEventPayload `json:"-"`
	Dispatches     []DispatchRef       `json:"dispatches"`
	Survived       string              `json:"survived"`
	Final          *engine.TurnResult  `json:"-"`
	Err            error               `json:"-"`
	ErrCode        string              `json:"code"`
	ErrDetail      string              `json:"detail"`
	ErrRetryable   bool                `json:"-"`
}

// RealtimePulse represents a server-sent cluster event from GET /api/v1/realtime.
type RealtimePulse struct {
	Kind      string          `json:"kind"`
	ProjectID string          `json:"project_id,omitempty"`
	ID        string          `json:"id,omitempty"`
	Timestamp int64           `json:"ts,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	Connected *bool           `json:"-"`
}

// StatusPulse is the part of the status snapshot the server pushes when it changes, so
// clients do not poll for counters, quotas or the Mouth model.
type StatusPulse struct {
	Quotas          []usage.PlanQuota  `json:"quotas"`
	Counters        *AttentionCounters `json:"counters"`
	LowPoolWarning  *LowPoolWarning    `json:"low_pool_warning"`
	InboxOpenCount  *int               `json:"inbox_open_count"`
	ActiveRuns      *int               `json:"active_runs"`
	ForegroundModel string             `json:"foreground_model"`
}

type SuggestRequest = localai.CompleteRequest

type structuredErrJSON struct {
	Error     string `json:"error"`
	Code      string `json:"code"`
	Detail    string `json:"detail"`
	Retryable *bool  `json:"retryable"`
}

var (
	defaultClientGETBackoffs    = []time.Duration{350 * time.Millisecond, 1 * time.Second}
	defaultClientStreamBackoffs = []time.Duration{1 * time.Second, 2500 * time.Millisecond, 4 * time.Second}
)

func isTransientStreamErr(err error, statusCode int) bool {
	if statusCode == http.StatusBadGateway || statusCode == http.StatusServiceUnavailable || statusCode == http.StatusGatewayTimeout {
		return true
	}
	if err == nil {
		return false
	}
	ee := engine.ClassifyError(err, statusCode)
	return ee.Retryable && ee.Code != engine.ErrCodeCancelled
}

func classifyStreamErr(err error, statusCode int) *engine.EngineError {
	ee := engine.ClassifyError(err, statusCode)
	if ee == nil {
		return &engine.EngineError{Code: engine.ErrCodeProviderError, Summary: "Request failed", Cause: err}
	}
	cp := *ee
	cp.StatusCode, cp.Cause = statusCode, err
	if cp.Code == engine.ErrCodeUpstreamUnavailable && (statusCode == 0 || statusCode == http.StatusBadGateway || statusCode == http.StatusServiceUnavailable || statusCode == http.StatusGatewayTimeout) {
		cp.Summary = "Pantheon server temporarily unreachable"
	}
	return &cp
}

func parseStructuredErr(statusCode int, raw []byte) *engine.EngineError {
	var parsed structuredErrJSON
	_ = json.Unmarshal(raw, &parsed)
	baseErr := pick(statusCode > 0, fmt.Errorf("HTTP %d: %s", statusCode, strings.TrimSpace(string(raw))), fmt.Errorf("%s", strings.TrimSpace(parsed.Error)))
	ee := classifyStreamErr(baseErr, statusCode)
	if s := strings.TrimSpace(parsed.Error); s != "" && (statusCode > 0 || parsed.Retryable != nil) {
		ee.Summary = s
	}
	ee.Code, ee.Detail = defaultIfEmpty(parsed.Code, ee.Code), defaultIfEmpty(parsed.Detail, ee.Detail)
	if parsed.Retryable != nil {
		ee.Retryable = *parsed.Retryable
	}
	return ee
}

func errChunk(ee *engine.EngineError) SSEChunk {
	return SSEChunk{Event: "error", Err: fmt.Errorf("%s", ee.Summary), ErrCode: ee.Code, ErrDetail: ee.Detail, ErrRetryable: ee.Retryable}
}

func retryWait(ctx context.Context, backoffs []time.Duration, attempt int, err error, statusCode int, onRetry func(next, max int)) bool {
	if ctx.Err() != nil || attempt >= len(backoffs) || !isTransientStreamErr(err, statusCode) {
		return false
	}
	if onRetry != nil {
		onRetry(attempt+2, 1+len(backoffs))
	}
	return engine.SleepContext(ctx, engine.JitteredDelay(backoffs[attempt])) == nil
}

// FormatUserError normalizes any TUI/CLI error into a clean human summary, optional technical detail, and retryable flag.
func FormatUserError(err error) (summary, detail string, retryable bool) {
	if err == nil {
		return "", "", false
	}
	var ee *engine.EngineError
	if errors.As(err, &ee) && strings.TrimSpace(ee.Summary) != "" {
		return strings.TrimSpace(ee.Summary), strings.TrimSpace(ee.Detail), ee.Retryable
	}
	raw := strings.TrimSpace(err.Error())
	if idx := strings.IndexByte(raw, '{'); idx >= 0 {
		var parsed structuredErrJSON
		if json.Unmarshal([]byte(raw[idx:]), &parsed) == nil && strings.TrimSpace(parsed.Error) != "" {
			return strings.TrimSpace(parsed.Error), defaultIfEmpty(parsed.Detail, raw), parsed.Retryable != nil && *parsed.Retryable
		}
	}
	ce := classifyStreamErr(err, 0)
	return defaultIfEmpty(ce.Summary, raw), ce.Detail, ce.Retryable
}

func FormatUserErrorSummary(err error) string {
	s, _, _ := FormatUserError(err)
	return s
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader, contentType string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if zone := localZoneName(); zone != "" {
		req.Header.Set("X-Client-Timezone", zone)
	}
	return req, nil
}

var localZoneOnce = sync.OnceValue(func() string {
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" && tz != "Local" {
		if _, err := time.LoadLocation(strings.TrimPrefix(tz, ":")); err == nil {
			return strings.TrimPrefix(tz, ":")
		}
	}
	if name := time.Local.String(); name != "" && name != "Local" {
		return name
	}
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if _, zone, ok := strings.Cut(target, "zoneinfo/"); ok {
			if _, err := time.LoadLocation(zone); err == nil {
				return zone
			}
		}
	}
	return ""
})

// localZoneName returns the IANA name of the user's zone so the server and the Mouth can
// speak in local time. It is empty when the zone can not be named.
func localZoneName() string { return localZoneOnce() }

func (c *Client) doRaw(ctx context.Context, method, path string, body io.Reader, ct string) (*http.Response, error) {
	req, err := c.newRequest(ctx, method, path, body, ct)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return resp, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody, respOut any) error {
	var bodyBytes []byte
	ct := ""
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyBytes, ct = b, "application/json"
	}
	var backoffs []time.Duration
	if method == http.MethodGet {
		backoffs = pick(c.GETRetryBackoffs != nil, c.GETRetryBackoffs, defaultClientGETBackoffs)
	}
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		var body io.Reader
		if bodyBytes != nil {
			body = bytes.NewReader(bodyBytes)
		}
		req, err := c.newRequest(ctx, method, path, body, ct)
		if err != nil {
			return err
		}
		resp, err := c.HTTP.Do(req)
		var raw []byte
		statusCode := 0
		if err == nil {
			statusCode = resp.StatusCode
			raw, err = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			_ = resp.Body.Close()
		}
		if err != nil || statusCode >= 300 {
			if retryWait(ctx, backoffs, attempt, err, statusCode, nil) {
				continue
			}
			if ctx.Err() != nil && attempt < len(backoffs) && isTransientStreamErr(err, statusCode) {
				return ctx.Err()
			}
			if err != nil {
				return classifyStreamErr(err, 0)
			}
			return parseStructuredErr(statusCode, raw)
		}
		if respOut != nil && len(raw) > 0 {
			return json.Unmarshal(raw, respOut)
		}
		return nil
	}
	return &engine.EngineError{Code: engine.ErrCodeUpstreamUnavailable, Summary: "Pantheon server temporarily unreachable", Retryable: true}
}

func apiDo[T any](c *Client, ctx context.Context, method, path string, body any) (T, error) {
	var out T
	return out, c.doJSON(ctx, method, path, body, &out)
}

func apiKey[T any](c *Client, ctx context.Context, method, path string, body any, key string) (T, error) {
	var zero T
	var env map[string]json.RawMessage
	if err := c.doJSON(ctx, method, path, body, &env); err != nil {
		return zero, err
	}
	if raw := env[key]; len(raw) > 0 {
		var out T
		return out, json.Unmarshal(raw, &out)
	}
	return zero, nil
}

func (c *Client) post(ctx context.Context, path string, body any) error {
	return c.doJSON(ctx, http.MethodPost, path, body, nil)
}

func withQueryParam(path, key, val string) string {
	v := strings.TrimSpace(val)
	return pick(v != "", path+"?"+key+"="+url.QueryEscape(v), path)
}

func (c *Client) FetchStatus(ctx context.Context) (*StatusPayload, error) {
	return c.FetchStatusFor(ctx, "")
}

// FetchStatusFor reads the status snapshot with the context meter of one Space.
func (c *Client) FetchStatusFor(ctx context.Context, spaceID string) (*StatusPayload, error) {
	st, err := apiDo[*StatusPayload](c, ctx, http.MethodGet, withQueryParam("/api/v1/status", "project_id", spaceID), nil)
	if st != nil {
		st.contextSpace = spaceID
	}
	return st, err
}
func (c *Client) FetchRunSteps(ctx context.Context, runID string) ([]brain.RunStep, []brain.RunSteer, error) {
	out, err := apiDo[struct {
		Steps  []brain.RunStep  `json:"steps"`
		Steers []brain.RunSteer `json:"steers"`
	}](c, ctx, http.MethodGet, "/api/v1/runs/"+url.PathEscape(runID)+"/steps", nil)
	return out.Steps, out.Steers, err
}

// SteerRunImmediate posts a steering note to POST /api/v1/runs/{id}/steer with optional immediate interrupt.
func (c *Client) SteerRunImmediate(ctx context.Context, runID, message string, immediate bool) error {
	id := strings.TrimSpace(runID)
	if id == "" {
		return fmt.Errorf("run id is required")
	}
	body := map[string]any{"message": message}
	if immediate {
		body["immediate"] = true
	}
	return c.post(ctx, "/api/v1/runs/"+url.PathEscape(id)+"/steer", body)
}

// GetRunTrace fetches distributed trace spans from GET /api/v1/runs/{id}/trace.
func (c *Client) GetRunTrace(ctx context.Context, runID string) ([]brain.TraceSpan, error) {
	id := strings.TrimSpace(runID)
	if id == "" {
		return nil, nil
	}
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/runs/"+url.PathEscape(id)+"/trace", nil, &raw); err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var spans []brain.TraceSpan
		return spans, json.Unmarshal(trimmed, &spans)
	}
	var env struct {
		Spans []brain.TraceSpan `json:"spans"`
	}
	return env.Spans, json.Unmarshal(trimmed, &env)
}
func (c *Client) SuggestText(ctx context.Context, req localai.CompleteRequest) (string, error) {
	return apiKey[string](c, ctx, http.MethodPost, "/api/v1/stream/suggest", req, "suffix")
}
func (c *Client) SuggestNextStep(ctx context.Context, req localai.NextStepRequest) (string, error) {
	return c.SuggestText(ctx, SuggestRequest{ProjectID: req.ProjectID, LocalDir: req.LocalDir, GitBranch: req.GitBranch, RecentFiles: req.RecentFiles, LastLocalCmd: req.LastLocalCmd, Mode: "next_step"})
}
func (c *Client) ClassifyCommandRemote(ctx context.Context, req localai.ClassifyCommandRequest) (localai.CommandRisk, error) {
	return apiDo[localai.CommandRisk](c, ctx, http.MethodPost, "/api/v1/micro/classify-cmd", req)
}
func (c *Client) TriageOutputRemote(ctx context.Context, req localai.TriageOutputRequest) (string, error) {
	return apiKey[string](c, ctx, http.MethodPost, "/api/v1/micro/triage-output", req, "summary")
}
func (c *Client) SummarizeTitleRemote(ctx context.Context, req localai.TabTitleRequest) (string, error) {
	return apiKey[string](c, ctx, http.MethodPost, "/api/v1/micro/tab-title", req, "title")
}

// CreateProject creates or updates a Space/Project via POST /api/v1/projects.
func (c *Client) CreateProject(ctx context.Context, proj brain.Project) (*brain.Project, error) {
	return apiDo[*brain.Project](c, ctx, http.MethodPost, "/api/v1/projects", proj)
}

// ListForgeChanges fetches living changes from GET /api/v1/forge/changes.
func (c *Client) ListForgeChanges(ctx context.Context, spaceID, status string) ([]brain.ForgeChange, error) {
	q := url.Values{}
	if s := strings.TrimSpace(spaceID); s != "" {
		q.Set("space_id", s)
	}
	if st := strings.TrimSpace(status); st != "" {
		q.Set("status", st)
	}
	path := "/api/v1/forge/changes"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	return apiKey[[]brain.ForgeChange](c, ctx, http.MethodGet, path, nil, "changes")
}

// GetForgeChange fetches a single ForgeChange from GET /api/v1/forge/changes/{id}.
func (c *Client) GetForgeChange(ctx context.Context, id string) (*brain.ForgeChange, error) {
	return apiDo[*brain.ForgeChange](c, ctx, http.MethodGet, "/api/v1/forge/changes/"+url.PathEscape(strings.TrimSpace(id)), nil)
}

// LandForgeChange lands a change onto main via POST /api/v1/forge/changes/{id}/land.
func (c *Client) LandForgeChange(ctx context.Context, id string) (*ForgeLandResult, error) {
	return apiDo[*ForgeLandResult](c, ctx, http.MethodPost, "/api/v1/forge/changes/"+url.PathEscape(strings.TrimSpace(id))+"/land", map[string]any{})
}

// UndoForgeChange reverts a landed change via POST /api/v1/forge/changes/{id}/undo.
func (c *Client) UndoForgeChange(ctx context.Context, id string) (*brain.ForgeChange, error) {
	return apiKey[*brain.ForgeChange](c, ctx, http.MethodPost, "/api/v1/forge/changes/"+url.PathEscape(strings.TrimSpace(id))+"/undo", map[string]any{}, "change")
}

// AbandonForgeChange abandons a change via POST /api/v1/forge/changes/{id}/abandon.
func (c *Client) AbandonForgeChange(ctx context.Context, id string) (*brain.ForgeChange, error) {
	return apiKey[*brain.ForgeChange](c, ctx, http.MethodPost, "/api/v1/forge/changes/"+url.PathEscape(strings.TrimSpace(id))+"/abandon", map[string]any{}, "change")
}

// ResolveForgeChange resolves a conflicted or gated change via POST /api/v1/forge/changes/{id}/resolve.
func (c *Client) ResolveForgeChange(ctx context.Context, id, notes string) (*brain.ForgeChange, error) {
	body := map[string]any{}
	if n := strings.TrimSpace(notes); n != "" {
		body["notes"] = n
	}
	return apiKey[*brain.ForgeChange](c, ctx, http.MethodPost, "/api/v1/forge/changes/"+url.PathEscape(strings.TrimSpace(id))+"/resolve", body, "change")
}

// ListForgeXRay fetches kernel X-Ray telemetry events via GET /api/v1/forge/changes/{id}/xray.
func (c *Client) ListForgeXRay(ctx context.Context, changeID string) ([]brain.ForgeXRayEvent, error) {
	id := strings.TrimSpace(changeID)
	if id == "" {
		return nil, nil
	}
	return apiKey[[]brain.ForgeXRayEvent](c, ctx, http.MethodGet, "/api/v1/forge/changes/"+url.PathEscape(id)+"/xray", nil, "events")
}

// FreezeForgeChange freezes an active or ready change via POST /api/v1/forge/changes/{id}/freeze.
func (c *Client) FreezeForgeChange(ctx context.Context, id string) (*ForgeFreezeResult, error) {
	return apiDo[*ForgeFreezeResult](c, ctx, http.MethodPost, "/api/v1/forge/changes/"+url.PathEscape(strings.TrimSpace(id))+"/freeze", map[string]any{})
}

// ResumeForgeChange resumes a frozen change via POST /api/v1/forge/changes/{id}/resume.
func (c *Client) ResumeForgeChange(ctx context.Context, id string) (*ForgeFreezeResult, error) {
	return apiDo[*ForgeFreezeResult](c, ctx, http.MethodPost, "/api/v1/forge/changes/"+url.PathEscape(strings.TrimSpace(id))+"/resume", map[string]any{})
}

// ListForgeCheckpoints fetches durable freeze checkpoints via GET /api/v1/forge/changes/{id}/checkpoints.
func (c *Client) ListForgeCheckpoints(ctx context.Context, changeID string) ([]brain.ForgeCheckpoint, error) {
	id := strings.TrimSpace(changeID)
	if id == "" {
		return nil, nil
	}
	return apiKey[[]brain.ForgeCheckpoint](c, ctx, http.MethodGet, "/api/v1/forge/changes/"+url.PathEscape(id)+"/checkpoints", nil, "checkpoints")
}

// ForkForgeChange forks a sibling change from a step via POST /api/v1/forge/changes/{id}/fork.
func (c *Client) ForkForgeChange(ctx context.Context, id string, req ForgeForkRequest) (*brain.ForgeChange, error) {
	return apiKey[*brain.ForgeChange](c, ctx, http.MethodPost, "/api/v1/forge/changes/"+url.PathEscape(strings.TrimSpace(id))+"/fork", req, "change")
}

// SearchSpaceSymbols queries structural AST/SCIP symbols via GET /api/v1/spaces/{id}/symbols.
func (c *Client) SearchSpaceSymbols(ctx context.Context, spaceID, query string) ([]brain.SpaceSymbol, error) {
	path := withQueryParam("/api/v1/spaces/"+url.PathEscape(strings.TrimSpace(spaceID))+"/symbols", "q", query)
	return apiKey[[]brain.SpaceSymbol](c, ctx, http.MethodGet, path, nil, "symbols")
}

func (c *Client) UploadArtifact(ctx context.Context, localPath, projectID string) (*brain.Artifact, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filepath.Base(localPath))
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return nil, err
	}
	if p := strings.TrimSpace(projectID); p != "" {
		_ = mw.WriteField("project_id", p)
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	resp, err := c.doRaw(ctx, http.MethodPost, "/api/v1/artifacts", &body, mw.FormDataContentType())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var art brain.Artifact
	return &art, json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&art)
}

func (c *Client) DownloadArtifact(ctx context.Context, artifactID, destPath string) (string, int64, error) {
	rawID := strings.TrimPrefix(strings.TrimSpace(artifactID), "artifact://")
	if rawID == "" {
		return "", 0, fmt.Errorf("artifact id is required")
	}
	resp, err := c.doRaw(ctx, http.MethodGet, "/api/v1/artifacts/"+url.PathEscape(rawID)+"/download", nil, "")
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if strings.TrimSpace(destPath) == "" {
		destPath = "artifact-" + rawID
		if _, rest, ok := strings.Cut(resp.Header.Get("Content-Disposition"), `filename="`); ok {
			if name, _, ok := strings.Cut(rest, `"`); ok && name != "" {
				destPath = filepath.Base(name)
			}
		}
	}
	if dir := filepath.Dir(destPath); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o755)
	}
	out, err := os.Create(destPath)
	if err != nil {
		return "", 0, err
	}
	defer out.Close()
	n, err := io.Copy(out, resp.Body)
	return destPath, n, err
}

// FetchArtifactBytes downloads raw artifact bytes into memory (bounded to 10 MiB) for inline previews.
func (c *Client) FetchArtifactBytes(ctx context.Context, artifactID string) ([]byte, error) {
	rawID := strings.TrimPrefix(strings.TrimSpace(artifactID), "artifact://")
	if rawID == "" {
		return nil, fmt.Errorf("artifact id is required")
	}
	resp, err := c.doRaw(ctx, http.MethodGet, "/api/v1/artifacts/"+url.PathEscape(rawID)+"/download", nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 10<<20))
}

// StreamRealtime subscribes to GET /api/v1/realtime (SSE) with jittered exponential backoff (1s -> 30s).
func (c *Client) StreamRealtime(ctx context.Context) <-chan RealtimePulse {
	ch := make(chan RealtimePulse, 32)
	go func() {
		defer close(ch)
		minDelay := pick(c.RealtimeRetryMin > 0, c.RealtimeRetryMin, time.Second)
		maxDelay := pick(c.RealtimeRetryMax > 0, c.RealtimeRetryMax, 30*time.Second)
		if maxDelay < minDelay {
			maxDelay = minDelay
		}
		httpCli := c.Stream
		if httpCli == nil {
			httpCli = c.HTTP
		}
		if httpCli == nil {
			httpCli = http.DefaultClient
		}
		emitConn := func(state bool) bool {
			v := state
			select {
			case ch <- RealtimePulse{Connected: &v}:
				return true
			case <-ctx.Done():
				return false
			}
		}

		backoff := minDelay
		connected := false
		for ctx.Err() == nil {
			req, err := c.newRequest(ctx, http.MethodGet, "/api/v1/realtime", nil, "")
			if err != nil {
				return
			}
			req.Header.Set("Accept", "text/event-stream")
			resp, err := httpCli.Do(req)
			if err == nil && resp.StatusCode == http.StatusOK {
				backoff = minDelay
				if !connected {
					connected = true
					if !emitConn(true) {
						_ = resp.Body.Close()
						return
					}
				}
				decodeRealtimeSSE(ctx, resp.Body, ch)
				_ = resp.Body.Close()
			} else if resp != nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
			}
			if connected {
				connected = false
				if !emitConn(false) {
					return
				}
			}
			if ctx.Err() != nil {
				return
			}
			if engine.SleepContext(ctx, engine.JitteredDelay(backoff)) != nil {
				return
			}
			backoff = min(maxDelay, backoff*2)
		}
	}()
	return ch
}

func decodeRealtimeSSE(ctx context.Context, r io.Reader, ch chan<- RealtimePulse) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 16*1024), 512*1024)
	curEvent := ""
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			curEvent = ""
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if ev, ok := strings.CutPrefix(line, "event:"); ok {
			curEvent = strings.TrimSpace(ev)
			continue
		}
		if raw, ok := strings.CutPrefix(line, "data:"); ok {
			if curEvent != "" && curEvent != "pulse" {
				continue
			}
			data := strings.TrimSpace(raw)
			if data == "" {
				continue
			}
			var pulse RealtimePulse
			if json.Unmarshal([]byte(data), &pulse) == nil && strings.TrimSpace(pulse.Kind) != "" {
				select {
				case ch <- pulse:
				case <-ctx.Done():
					return
				}
			}
		}
	}
}

func (c *Client) StreamChat(ctx context.Context, projectID, message, model string, fork bool, attachments []string) <-chan SSEChunk {
	return c.StreamChatWithContext(ctx, projectID, message, model, fork, attachments, nil)
}

// ChatOptions describes one chat turn. Peek asks for a light Side-Peek answer: the fast
// role with a slim context that is not stored in the Stream.
type ChatOptions struct {
	ProjectID, Message, Model string
	Fork, Peek                bool
	Attachments               []string
	LocalCtx                  *LocalContext
	Trail                     *ChatTrail
}

// ChatTrail is a pane's last exchange in the place it just left.
type ChatTrail struct {
	From      string `json:"from"`
	User      string `json:"user"`
	Assistant string `json:"assistant"`
}

// StreamChatWithContext opens an SSE stream to POST /api/v1/stream/chat with optional local_context metadata.
func (c *Client) StreamChatWithContext(ctx context.Context, projectID, message, model string, fork bool, attachments []string, localCtx *LocalContext) <-chan SSEChunk {
	return c.StreamChatOpts(ctx, ChatOptions{ProjectID: projectID, Message: message, Model: model, Fork: fork, Attachments: attachments, LocalCtx: localCtx})
}

// StreamChatOpts opens an SSE stream to POST /api/v1/stream/chat.
func (c *Client) StreamChatOpts(ctx context.Context, opts ChatOptions) <-chan SSEChunk {
	projectID, message, model, fork, attachments, localCtx := opts.ProjectID, opts.Message, opts.Model, opts.Fork || opts.Peek, opts.Attachments, opts.LocalCtx
	ch := make(chan SSEChunk, 64)
	go func() {
		defer close(ch)
		defer func() {
			if r := recover(); r != nil {
				ch <- SSEChunk{Event: "error", Err: fmt.Errorf("Stream interrupted unexpectedly"), ErrCode: engine.ErrCodeProviderError, ErrDetail: fmt.Sprintf("stream panic recovered: %v", r), ErrRetryable: true}
			}
		}()
		payload := map[string]any{"project_id": projectID, "message": message, "model": model, "fork": fork, "stream": true, "attachments": attachments}
		if opts.Peek {
			payload["peek"] = true
		}
		if zone := localZoneName(); zone != "" {
			payload["timezone"] = zone
		}
		if localCtx != nil {
			payload["local_context"] = localCtx
		}
		if opts.Trail != nil {
			payload["trail"] = opts.Trail
		}
		body, _ := json.Marshal(payload)
		backoffs := pick(c.StreamRetryBackoffs != nil, c.StreamRetryBackoffs, defaultClientStreamBackoffs)
		onRetry := func(next, maxAttempts int) {
			ch <- SSEChunk{Event: "status", StatusPhase: "retrying", StatusMessage: engine.FormatRetryStatus("Pantheon", next, maxAttempts)}
		}
		for attempt := 0; attempt <= len(backoffs); attempt++ {
			req, err := c.newRequest(ctx, http.MethodPost, "/api/v1/stream/chat", bytes.NewReader(body), "application/json")
			if err != nil {
				ch <- SSEChunk{Event: "error", Err: err, ErrDetail: err.Error()}
				return
			}
			req.Header.Set("Accept", "text/event-stream")
			resp, err := c.Stream.Do(req)
			var (
				statusCode int
				ee         *engine.EngineError
				allowRetry = true
			)
			switch {
			case err != nil:
				ee = classifyStreamErr(err, 0)
			case resp.StatusCode >= 300:
				statusCode = resp.StatusCode
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				_ = resp.Body.Close()
				ee = parseStructuredErr(statusCode, raw)
				err = ee.Cause
			case !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream"):
				raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
				_ = resp.Body.Close()
				if rerr == nil {
					var res engine.TurnResult
					if uerr := json.Unmarshal(raw, &res); uerr != nil {
						ch <- SSEChunk{Event: "error", Err: uerr, ErrDetail: uerr.Error()}
					} else {
						ch <- SSEChunk{Event: "done", Final: &res}
					}
					return
				}
				err, ee = rerr, classifyStreamErr(rerr, 0)
			default:
				receivedContent, sawTerminal, scanErr := decodeSSEStream(resp.Body, ch)
				_ = resp.Body.Close()
				if sawTerminal {
					return
				}
				allowRetry = !receivedContent
				err = scanErr
				if err == nil && allowRetry {
					err = io.ErrUnexpectedEOF
				}
				if scanErr != nil {
					ee = classifyStreamErr(scanErr, 0)
				}
			}
			if allowRetry && retryWait(ctx, backoffs, attempt, err, statusCode, onRetry) {
				continue
			}
			if ee != nil && (statusCode >= 300 || ctx.Err() == nil) {
				ch <- errChunk(ee)
			}
			return
		}
	}()
	return ch
}

func decodeSSEStream(r io.Reader, ch chan<- SSEChunk) (receivedContent, sawTerminal bool, scanErr error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	curEvent := ""
	for scanner.Scan() {
		line := scanner.Text()
		if ev, ok := strings.CutPrefix(line, "event:"); ok {
			curEvent = strings.TrimSpace(ev)
			continue
		}
		if raw, ok := strings.CutPrefix(line, "data:"); ok {
			data := strings.TrimSpace(raw)
			if data == "" {
				continue
			}
			switch curEvent {
			case "start", "status", "thought", "delta", "tool_start", "tool_result":
				var chunk SSEChunk
				_ = json.Unmarshal([]byte(data), &chunk)
				chunk.Event = curEvent
				if (curEvent == "status" && chunk.StatusMessage == "") || (curEvent == "thought" && chunk.Text == "" && chunk.Tokens == 0) {
					continue
				}
				if curEvent == "thought" || curEvent == "tool_start" || curEvent == "tool_result" || (curEvent == "delta" && chunk.Text != "") {
					receivedContent = true
				}
				ch <- chunk
			case "navigate":
				var chunk SSEChunk
				if json.Unmarshal([]byte(data), &chunk) == nil && (chunk.SpaceID != "" || chunk.RunID != "") {
					chunk.Event = curEvent
					receivedContent = true
					ch <- chunk
				}
			case "run_card":
				var card StreamEventPayload
				wrapped := append(append([]byte(`{"kind":"run_card","payload":`), []byte(data)...), '}')
				if json.Unmarshal(wrapped, &card) == nil && card.RunCard != nil {
					receivedContent = true
					ch <- SSEChunk{Event: curEvent, RunCard: &card}
				}
			case "dispatch":
				var dispatch DispatchRef
				if json.Unmarshal([]byte(data), &dispatch) == nil && (dispatch.RunID != "" || dispatch.ChangeID != "") {
					receivedContent = true
					ch <- SSEChunk{Event: "dispatch", Dispatches: []DispatchRef{dispatch}}
				}
			case "done":
				var res struct {
					engine.TurnResult
					Dispatches []DispatchRef `json:"dispatches"`
				}
				if json.Unmarshal([]byte(data), &res) == nil {
					receivedContent, sawTerminal = true, true
					ch <- SSEChunk{Event: "done", Final: &res.TurnResult, Dispatches: res.Dispatches}
				}
			case "cancelled":
				sawTerminal = true
				ch <- SSEChunk{Event: "cancelled"}
			case "error":
				sawTerminal = true
				chunk := errChunk(parseStructuredErr(0, []byte(data)))
				var payload struct {
					Dispatches []DispatchRef `json:"dispatches"`
					Survived   string        `json:"survived"`
				}
				if json.Unmarshal([]byte(data), &payload) == nil {
					chunk.Dispatches, chunk.Survived = payload.Dispatches, payload.Survived
				}
				ch <- chunk
			}
		}
	}
	return receivedContent, sawTerminal, scanner.Err()
}

// V2Agent is one Agent row of the v2 projection with readable naming and Preview metadata.
type V2Agent struct {
	brain.Agent
	PreviewURL           string `json:"preview_url,omitempty"`
	ScreenshotArtifactID string `json:"screenshot_artifact_id,omitempty"`
	LatestStepSummary    string `json:"latest_step_summary,omitempty"`
}

// V2Space is one Space row enriched with its deterministic Where-We-Are resume card.
type V2Space struct{ Space }

// MorningRevealQuota summarizes tokens, cost, and pool usage from an overnight cook.
type MorningRevealQuota struct {
	InputTokens  int                `json:"input_tokens"`
	OutputTokens int                `json:"output_tokens"`
	Tokens       int                `json:"tokens"`
	CostUSD      float64            `json:"cost_usd"`
	PoolUsedPct  map[string]float64 `json:"pool_used_pct,omitempty"`
}

// MorningReveal is the calm summary card emitted after an overnight cook.
type MorningReveal struct {
	SpaceID       string             `json:"space_id,omitempty"`
	Goal          string             `json:"goal,omitempty"`
	Shipped       []string           `json:"shipped"`
	Previews      []string           `json:"previews"`
	RolledBack    []string           `json:"rolled_back"`
	ParkedNotes   []string           `json:"parked_notes"`
	QuotaSpent    MorningRevealQuota `json:"quota_spent"`
	MythDiscovery string             `json:"myth_discovery"`
	Summary       string             `json:"summary"`
	GeneratedAt   time.Time          `json:"generated_at"`
}

// CookRequest configures one bounded Overnight Cook invocation.
type CookRequest struct {
	SpaceID        string  `json:"space_id"`
	Goal           string  `json:"goal"`
	UntilAt        string  `json:"until_at,omitempty"`
	MaxPoolUsedPct float64 `json:"max_pool_used_pct,omitempty"`
	MaxRuns        int     `json:"max_runs,omitempty"`
}

// MakeLiveRequest configures the Spark-to-Live runtime template.
type MakeLiveRequest struct {
	Slug   string `json:"slug,omitempty"`
	DryRun bool   `json:"dry_run,omitempty"`
}

type MakeLiveResult struct {
	SpaceID string             `json:"space_id"`
	Stage   brain.ProjectStage `json:"stage"`
	URL     string             `json:"url"`
	Warning string             `json:"warning"`
}

// RuleRequest creates one executable checked rule.
type RuleRequest struct {
	SpaceID string `json:"space_id"`
	Title   string `json:"title"`
	Kind    string `json:"kind"`
	Spec    any    `json:"spec"`
}

// WatcherRequest creates or updates one bounded self-tending watcher.
type WatcherRequest struct {
	SpaceID     string         `json:"space_id"`
	Kind        string         `json:"kind"`
	Config      map[string]any `json:"config,omitempty"`
	EverySec    int            `json:"every_sec,omitempty"`
	CooldownSec int            `json:"cooldown_sec,omitempty"`
	MaxAttempts int            `json:"max_attempts,omitempty"`
	Enabled     *bool          `json:"enabled,omitempty"`
}

// V2Snapshot is the complete v2 state projection clients load before replaying events.
type V2Snapshot struct {
	WatermarkSeq int64                      `json:"watermark_seq"`
	Spaces       []V2Space                  `json:"spaces"`
	Agents       []V2Agent                  `json:"agents"`
	Blocked      []brain.BlockedItem        `json:"blocked"`
	Previews     []brain.Preview            `json:"previews"`
	Usage        map[string]usage.PlanQuota `json:"usage"`
	LatestReveal *MorningReveal             `json:"latest_reveal,omitempty"`
}

// V2AgentDetail is the full dive view of one Agent with events, steps, previews, and result.
type V2AgentDetail struct {
	Agent    V2Agent              `json:"agent"`
	Events   []brain.OrderedEvent `json:"events"`
	Steps    []brain.RunStep      `json:"steps"`
	Previews []brain.Preview      `json:"previews"`
	Result   *brain.Run           `json:"result"`
}

// Sketch is one throwaway Play artifact with a living Preview and optional Space promotion.
type Sketch struct {
	ID                   string         `json:"id"`
	AgentID              string         `json:"agent_id"`
	Name                 string         `json:"name"`
	SpaceID              string         `json:"space_id,omitempty"`
	Prompt               string         `json:"prompt,omitempty"`
	Model                string         `json:"model,omitempty"`
	Kind                 string         `json:"kind,omitempty"`
	Status               string         `json:"status,omitempty"`
	Summary              string         `json:"summary,omitempty"`
	PreviewID            string         `json:"preview_id,omitempty"`
	PreviewURL           string         `json:"preview_url,omitempty"`
	ScreenshotArtifactID string         `json:"screenshot_artifact_id,omitempty"`
	PromotedSpaceID      string         `json:"promoted_space_id,omitempty"`
	PromotedCommit       string         `json:"promoted_commit,omitempty"`
	PromotedChangeID     string         `json:"promoted_change_id,omitempty"`
	PromotedSpace        *brain.Project `json:"promoted_space,omitempty"`
	CreatedAt            time.Time      `json:"created_at,omitempty"`
	UpdatedAt            time.Time      `json:"updated_at,omitempty"`
}

type SketchInput struct {
	Prompt string `json:"prompt"`
	Model  string `json:"model,omitempty"`
	Kind   string `json:"kind,omitempty"`
}

type PromoteSketchInput struct {
	SpaceID string `json:"space_id,omitempty"`
	Name    string `json:"name,omitempty"`
	Stage   string `json:"stage,omitempty"`
}

// ArenaVariant is one parallel child Agent in a Creative Arena.
type ArenaVariant struct {
	AgentID              string `json:"agent_id"`
	Label                string `json:"label,omitempty"`
	Name                 string `json:"name,omitempty"`
	Model                string `json:"model,omitempty"`
	Family               string `json:"family,omitempty"`
	Status               string `json:"status,omitempty"`
	Summary              string `json:"summary,omitempty"`
	PreviewID            string `json:"preview_id,omitempty"`
	PreviewURL           string `json:"preview_url,omitempty"`
	ScreenshotArtifactID string `json:"screenshot_artifact_id,omitempty"`
	ForgeChangeID        string `json:"forge_change_id,omitempty"`
	Commit               string `json:"commit,omitempty"`
}

// Arena is one open creative comparison waiting for a pick or remix.
type Arena struct {
	ID              string         `json:"id"`
	SpaceID         string         `json:"space_id,omitempty"`
	Prompt          string         `json:"prompt,omitempty"`
	Status          string         `json:"status,omitempty"`
	Variants        []ArenaVariant `json:"variants,omitempty"`
	WinnerAgentID   string         `json:"winner_agent_id,omitempty"`
	WinnerModel     string         `json:"winner_model,omitempty"`
	RemixAgentID    string         `json:"remix_agent_id,omitempty"`
	RemixPreviewURL string         `json:"remix_preview_url,omitempty"`
	Remixes         []ArenaVariant `json:"remixes,omitempty"`
	CreatedAt       time.Time      `json:"created_at,omitempty"`
	UpdatedAt       time.Time      `json:"updated_at,omitempty"`
}

type ArenaInput struct {
	SpaceID string   `json:"space_id"`
	Prompt  string   `json:"prompt"`
	Models  []string `json:"models,omitempty"`
	Count   int      `json:"count,omitempty"`
}

type ArenaPickInput struct {
	WinnerAgentID  string   `json:"winner_agent_id,omitempty"`
	RemixPrompt    string   `json:"remix_prompt,omitempty"`
	SourceAgentIDs []string `json:"source_agent_ids,omitempty"`
}

// GuardOverrideInput grants one single-use override for an exact hard-denied command.
type GuardOverrideInput struct {
	SpaceID   string `json:"space_id,omitempty"`
	AgentID   string `json:"agent_id"`
	BlockedID string `json:"blocked_id,omitempty"`
	Command   string `json:"command"`
	Rule      string `json:"rule,omitempty"`
	Reason    string `json:"reason"`
}

type GuardOverrideResult struct {
	Granted     bool   `json:"granted"`
	CommandHash string `json:"command_hash,omitempty"`
	AgentID     string `json:"agent_id,omitempty"`
	SpaceID     string `json:"space_id,omitempty"`
	BlockedID   string `json:"blocked_id,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// V2Event is one ordered event from GET /api/v1/events.
type V2Event struct {
	Seq     int64           `json:"seq,omitempty"`
	ID      string          `json:"id,omitempty"`
	Kind    string          `json:"kind"`
	Event   string          `json:"event,omitempty"`
	SpaceID string          `json:"space_id,omitempty"`
	AgentID string          `json:"agent_id,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Aliases keep both word orders available to callers.
type AgentV2 = V2Agent
type SnapshotV2 = V2Snapshot
type AgentDetailV2 = V2AgentDetail

// GetSnapshot loads the v2 state snapshot with its event watermark.
func (c *Client) GetSnapshot(ctx context.Context) (*V2Snapshot, error) {
	return apiDo[*V2Snapshot](c, ctx, http.MethodGet, "/api/v1/snapshot", nil)
}

// ResumeSpace loads the deterministic Where-We-Are resume card for a Space.
func (c *Client) ResumeSpace(ctx context.Context, spaceID string) (*brain.WhereWeAreCard, error) {
	id := strings.TrimSpace(spaceID)
	if id == "" {
		return nil, fmt.Errorf("space id is required")
	}
	return apiDo[*brain.WhereWeAreCard](c, ctx, http.MethodGet, "/api/v1/spaces/"+url.PathEscape(id)+"/resume", nil)
}

// StartCook runs bounded Overnight Cook iterations and returns the Morning Reveal.
func (c *Client) StartCook(ctx context.Context, in CookRequest) (*MorningReveal, error) {
	if strings.TrimSpace(in.SpaceID) == "" {
		return nil, fmt.Errorf("space id is required")
	}
	return apiDo[*MorningReveal](c, ctx, http.MethodPost, "/api/v1/cook", in)
}

// LatestReveal loads the latest Morning Reveal from the ordered event log.
func (c *Client) LatestReveal(ctx context.Context, spaceID string) (*MorningReveal, error) {
	return apiDo[*MorningReveal](c, ctx, http.MethodGet, withQueryParam("/api/v1/reveal/latest", "space_id", spaceID), nil)
}

// MakeSpaceLive renders and applies the Spark-to-Live runtime template.
func (c *Client) MakeSpaceLive(ctx context.Context, spaceID string, in MakeLiveRequest) (*MakeLiveResult, error) {
	id := strings.TrimSpace(spaceID)
	if id == "" {
		return nil, fmt.Errorf("space id is required")
	}
	liveClient, liveHTTP := *c, *c.HTTP
	liveHTTP.Timeout = 7 * time.Minute
	liveClient.HTTP = &liveHTTP
	return apiDo[*MakeLiveResult](&liveClient, ctx, http.MethodPost, "/api/v1/spaces/"+url.PathEscape(id)+"/make-live", in)
}

// ListRules lists executable Brain checked rules, optionally filtered to one Space.
func (c *Client) ListRules(ctx context.Context, spaceID string) ([]brain.CheckedRule, error) {
	return apiKey[[]brain.CheckedRule](c, ctx, http.MethodGet, withQueryParam("/api/v1/rules", "space_id", spaceID), nil, "rules")
}

// CreateRule creates one executable Brain checked rule.
func (c *Client) CreateRule(ctx context.Context, in RuleRequest) (*brain.CheckedRule, error) {
	var env struct {
		Rule brain.CheckedRule `json:"rule"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/rules", in, &env); err != nil {
		return nil, err
	}
	return &env.Rule, nil
}

// SetRuleEnabled toggles one checked rule for instant undo.
func (c *Client) SetRuleEnabled(ctx context.Context, id string, enabled bool) (*brain.CheckedRule, error) {
	ref := strings.TrimSpace(id)
	if ref == "" {
		return nil, fmt.Errorf("rule id is required")
	}
	var env struct {
		Rule brain.CheckedRule `json:"rule"`
	}
	if err := c.doJSON(ctx, http.MethodPatch, "/api/v1/rules/"+url.PathEscape(ref), map[string]any{"enabled": enabled}, &env); err != nil {
		return nil, err
	}
	return &env.Rule, nil
}

// ListWatchers lists bounded self-tending watchers, optionally filtered to one Space.
func (c *Client) ListWatchers(ctx context.Context, spaceID string) ([]brain.Watcher, error) {
	return apiKey[[]brain.Watcher](c, ctx, http.MethodGet, withQueryParam("/api/v1/watchers", "space_id", spaceID), nil, "watchers")
}

// CreateWatcher creates or updates one bounded self-tending watcher.
func (c *Client) CreateWatcher(ctx context.Context, in WatcherRequest) (*brain.Watcher, error) {
	var env struct {
		Watcher brain.Watcher `json:"watcher"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/watchers", in, &env); err != nil {
		return nil, err
	}
	return &env.Watcher, nil
}

// ListAgents lists active and historical Agents with readable names, previews, and latest step.
func (c *Client) ListAgents(ctx context.Context, spaceID string, limit int) ([]V2Agent, error) {
	q := url.Values{}
	if s := strings.TrimSpace(spaceID); s != "" {
		q.Set("space_id", s)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/v1/agents"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	agents, err := apiKey[[]V2Agent](c, ctx, http.MethodGet, path, nil, "agents")
	return agents, err
}

// GetAgent loads one Agent's full dive view by ID or readable name.
func (c *Client) GetAgent(ctx context.Context, idOrName, spaceID string) (*V2AgentDetail, error) {
	ref := strings.TrimSpace(idOrName)
	if ref == "" {
		return nil, fmt.Errorf("agent id or name is required")
	}
	path := withQueryParam("/api/v1/agents/"+url.PathEscape(ref), "space_id", spaceID)
	return apiDo[*V2AgentDetail](c, ctx, http.MethodGet, path, nil)
}

// SteerAgent queues a mid-flight steering message for an active Agent.
func (c *Client) SteerAgent(ctx context.Context, id, message string) error {
	ref := strings.TrimSpace(id)
	if ref == "" {
		return fmt.Errorf("agent id is required")
	}
	if strings.TrimSpace(message) == "" {
		return fmt.Errorf("message is required")
	}
	return c.post(ctx, "/api/v1/agents/"+url.PathEscape(ref)+"/steer", map[string]any{"message": message})
}

// StopAgent stops an active Agent and cancels its run.
func (c *Client) StopAgent(ctx context.Context, id string) error {
	ref := strings.TrimSpace(id)
	if ref == "" {
		return fmt.Errorf("agent id is required")
	}
	return c.post(ctx, "/api/v1/agents/"+url.PathEscape(ref)+"/stop", map[string]any{})
}

// AnswerBlocked closes an open Blocked item with Jan's answer.
func (c *Client) AnswerBlocked(ctx context.Context, id, answer string) error {
	ref := strings.TrimSpace(id)
	if ref == "" {
		return fmt.Errorf("blocked item id is required")
	}
	return c.post(ctx, "/api/v1/blocked/"+url.PathEscape(ref)+"/answer", map[string]any{"answer": answer})
}

// StartSketch launches one throwaway Sketch with no Space ceremony.
func (c *Client) StartSketch(ctx context.Context, in SketchInput) (*Sketch, error) {
	return apiDo[*Sketch](c, ctx, http.MethodPost, "/api/v1/sketches", in)
}

// ListSketches returns persisted Sketches ordered newest first.
func (c *Client) ListSketches(ctx context.Context) ([]Sketch, error) {
	return apiKey[[]Sketch](c, ctx, http.MethodGet, "/api/v1/sketches", nil, "sketches")
}

// IterateSketch runs a follow-up Sketch generation and refreshes its living Preview.
func (c *Client) IterateSketch(ctx context.Context, id, message string) (*Sketch, error) {
	ref := strings.TrimSpace(id)
	if ref == "" {
		return nil, fmt.Errorf("sketch id is required")
	}
	return apiDo[*Sketch](c, ctx, http.MethodPost, "/api/v1/sketches/"+url.PathEscape(ref)+"/iterate", map[string]any{"message": message})
}

// PromoteSketch transactionally promotes a Sketch into a real Space.
func (c *Client) PromoteSketch(ctx context.Context, id string, in PromoteSketchInput) (*Sketch, error) {
	ref := strings.TrimSpace(id)
	if ref == "" {
		return nil, fmt.Errorf("sketch id is required")
	}
	return apiDo[*Sketch](c, ctx, http.MethodPost, "/api/v1/sketches/"+url.PathEscape(ref)+"/promote", in)
}

// DiscardSketch expires a Sketch Preview and marks the Sketch discarded.
func (c *Client) DiscardSketch(ctx context.Context, id string) (*Sketch, error) {
	ref := strings.TrimSpace(id)
	if ref == "" {
		return nil, fmt.Errorf("sketch id is required")
	}
	return apiDo[*Sketch](c, ctx, http.MethodDelete, "/api/v1/sketches/"+url.PathEscape(ref), nil)
}

// StartArena launches two or three parallel variants across distinct model families.
func (c *Client) StartArena(ctx context.Context, in ArenaInput) (*Arena, error) {
	return apiDo[*Arena](c, ctx, http.MethodPost, "/api/v1/arenas", in)
}

// GetArena loads one persisted Arena with its variants and Previews.
func (c *Client) GetArena(ctx context.Context, id string) (*Arena, error) {
	ref := strings.TrimSpace(id)
	if ref == "" {
		return nil, fmt.Errorf("arena id is required")
	}
	return apiDo[*Arena](c, ctx, http.MethodGet, "/api/v1/arenas/"+url.PathEscape(ref), nil)
}

// PickArena records a winning variant or launches a remix Agent.
func (c *Client) PickArena(ctx context.Context, id string, in ArenaPickInput) (*Arena, error) {
	ref := strings.TrimSpace(id)
	if ref == "" {
		return nil, fmt.Errorf("arena id is required")
	}
	return apiDo[*Arena](c, ctx, http.MethodPost, "/api/v1/arenas/"+url.PathEscape(ref)+"/pick", in)
}

// GuardOverride grants a single-use override for one exact hard-denied command.
func (c *Client) GuardOverride(ctx context.Context, in GuardOverrideInput) (*GuardOverrideResult, error) {
	return apiDo[*GuardOverrideResult](c, ctx, http.MethodPost, "/api/v1/guard/override", in)
}

// StreamEventsV2 replays ordered v2 events after afterSeq and streams live events with Last-Event-ID resume.
func (c *Client) StreamEventsV2(ctx context.Context, afterSeq int64) <-chan V2Event {
	ch := make(chan V2Event, 64)
	go func() {
		defer close(ch)
		lastSeq := afterSeq
		minDelay := pick(c.RealtimeRetryMin > 0, c.RealtimeRetryMin, 250*time.Millisecond)
		maxDelay := pick(c.RealtimeRetryMax > 0, c.RealtimeRetryMax, 5*time.Second)
		if maxDelay < minDelay {
			maxDelay = minDelay
		}
		delay := minDelay
		httpCli := c.Stream
		if httpCli == nil {
			httpCli = c.HTTP
		}
		if httpCli == nil {
			httpCli = http.DefaultClient
		}
		for {
			if ctx.Err() != nil {
				return
			}
			path := "/api/v1/events?after=" + strconv.FormatInt(lastSeq, 10)
			req, err := c.newRequest(ctx, http.MethodGet, path, nil, "")
			if err == nil {
				req.Header.Set("Accept", "text/event-stream")
				if lastSeq > 0 {
					req.Header.Set("Last-Event-ID", strconv.FormatInt(lastSeq, 10))
				}
				resp, rerr := httpCli.Do(req)
				if rerr == nil {
					ct := strings.ToLower(resp.Header.Get("Content-Type"))
					if resp.StatusCode < 300 && !strings.Contains(ct, "application/json") {
						delay = minDelay
						_ = decodeV2EventStream(ctx, resp.Body, ch, &lastSeq)
					} else {
						_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
					}
					_ = resp.Body.Close()
					if ctx.Err() != nil {
						return
					}
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = min(maxDelay, delay*2)
		}
	}()
	return ch
}

func decodeV2EventStream(ctx context.Context, r io.Reader, ch chan<- V2Event, lastSeq *int64) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	id, event := "", ""
	var data []string
	reset := func() { id, event, data = "", "", nil }
	dispatch := func() bool {
		if event == "" && len(data) == 0 && id == "" {
			return true
		}
		ev := V2Event{ID: id, Kind: event, Event: event}
		raw := strings.TrimSpace(strings.Join(data, "\n"))
		if raw == "" {
			raw = "{}"
		}
		ev.Data = json.RawMessage(raw)
		if n, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64); err == nil && n >= 0 {
			ev.Seq = n
			if n > *lastSeq {
				*lastSeq = n
			}
		}
		populateV2Event(&ev)
		reset()
		if ev.Kind == "" && len(bytes.TrimSpace(ev.Data)) <= 2 {
			return true
		}
		select {
		case ch <- ev:
			return true
		case <-ctx.Done():
			return false
		}
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		switch {
		case line == "":
			if !dispatch() {
				return ctx.Err()
			}
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "id:"):
			id = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			v := strings.TrimPrefix(line, "data:")
			data = append(data, strings.TrimPrefix(v, " "))
		}
	}
	if len(data) > 0 || event != "" || id != "" {
		if !dispatch() {
			return ctx.Err()
		}
	}
	return scanner.Err()
}
