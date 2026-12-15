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
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/localai"
	"github.com/janpuc/pantheon/internal/usage"
)

// Client speaks to pantheond's REST and SSE streaming endpoints.
type Client struct {
	BaseURL             string
	Token               string
	HTTP                *http.Client
	Stream              *http.Client
	GETRetryBackoffs    []time.Duration // optional test override (defaults to 350ms, 1s -> 3 total attempts)
	StreamRetryBackoffs []time.Duration // optional test override (defaults to 1s, 2.5s, 4s -> 4 total attempts)
}

// NewClient creates a Pantheon TUI API client.
func NewClient(baseURL, token string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   token,
		HTTP:    &http.Client{Timeout: 60 * time.Second},
		Stream:  &http.Client{Timeout: 0}, // streaming turns are cancelled via ctx
	}
}

// EnrichedTank mirrors pantheond's /api/v1/tanks and /api/v1/status tank entry.
type EnrichedTank struct {
	brain.Tank
	Pool         string              `json:"pool,omitempty"`
	ProbeStatus  usage.QuotaStatus   `json:"probe_status,omitempty"`
	Stale        bool                `json:"stale,omitempty"`
	Windows      []usage.QuotaWindow `json:"windows,omitempty"`
	QuotaNote    string              `json:"quota_note,omitempty"`
	AvgTokPerSec float64             `json:"avg_tok_per_sec,omitempty"`
	LastTTFTMs   int64               `json:"last_ttft_ms,omitempty"`
}

// TankUsageLedger mirrors pantheond's /api/v1/status usage entry.
type TankUsageLedger struct {
	LogicalModel string  `json:"logical_model"`
	Requests     int64   `json:"requests"`
	InputTokens  int64   `json:"input_tokens"`
	CachedTokens int64   `json:"cached_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	ListCostUSD  float64 `json:"list_cost_usd"`
	SavedUSD     float64 `json:"saved_usd"`
}

// PolicyView mirrors GET /api/v1/policy entries.
type PolicyView struct {
	Scope        string   `json:"scope"`
	Role         string   `json:"role"`
	PrimaryModel string   `json:"primary_model"`
	Fallbacks    []string `json:"fallbacks"`
	Enabled      bool     `json:"enabled"`
	IsOverride   bool     `json:"is_override"`
}

// StatusPayload holds GET /api/v1/status.
type StatusPayload struct {
	Version            string                    `json:"version"`
	DatabaseDriver     string                    `json:"database_driver"`
	RestateEnabled     bool                      `json:"restate_enabled"`
	ForegroundModel    string                    `json:"foreground_model"`
	StatusLine         string                    `json:"status_line"`
	Tanks              []EnrichedTank            `json:"tanks"`
	Quotas             []usage.PlanQuota         `json:"quotas"`
	Usage              []TankUsageLedger         `json:"usage"`
	Policies           []PolicyView              `json:"policies"`
	MCPServers         []string                  `json:"mcp_servers"`
	ProjectCount       int                       `json:"project_count"`
	InboxOpenCount     int                       `json:"inbox_open_count"`
	ActiveRuns         int                       `json:"active_runs"`
	ActiveRunSteps     map[string]brain.RunStep  `json:"active_run_steps"`
	RecentRuns         []brain.Run               `json:"recent_runs"`
	SubscriptionRunner struct {
		Enabled   bool `json:"enabled"`
		Reachable bool `json:"reachable"`
		CLIs      []struct {
			Name          string `json:"name"`
			Adapter       string `json:"adapter"`
			Installed     bool   `json:"installed"`
			Version       string `json:"version"`
			Authenticated bool   `json:"authenticated"`
		} `json:"clis"`
	} `json:"subscription_runner"`
}

// StreamEventPayload is a stored WAL stream event from GET /api/v1/stream/events.
type StreamEventPayload struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Kind      string `json:"kind"`
	Payload   struct {
		Text           string             `json:"text"`
		Thinking       string             `json:"thinking"`
		RecalledClaims []string           `json:"recalled_claims"`
		Command        string             `json:"command"`
		Cwd          string             `json:"cwd"`
		ExitCode     int                `json:"exit_code"`
		Output       string             `json:"output"`
		Truncated    bool               `json:"truncated"`
		Role         string             `json:"role"`
		Model        string             `json:"model"`
		RouteReason  string             `json:"route_reason"`
		QuotaWarning string             `json:"quota_warning"`
		Engine       string             `json:"engine"`
		InputTokens  int                `json:"input_tokens"`
		CachedTokens int                `json:"cached_tokens"`
		OutputTokens int                `json:"output_tokens"`
		CostUSD      float64            `json:"cost_usd"`
		TTFTMs       int64              `json:"ttft_ms"`
		DurationMs   int64              `json:"duration_ms"`
		TokensPerSec float64            `json:"tokens_per_sec"`
		ToolTraces   []engine.ToolTrace `json:"tool_traces"`
		Attachments  []brain.Artifact   `json:"attachments"`
	} `json:"payload"`
	CreatedAt time.Time `json:"created_at"`
}

// ArtifactBundle matches pantheond's JSON artifact bundle.
type ArtifactBundle struct {
	RunID     string                `json:"run_id,omitempty"`
	ProjectID string                `json:"project_id,omitempty"`
	RepoURL   string                `json:"repo_url,omitempty"`
	Branch    string                `json:"branch,omitempty"`
	Summary   string                `json:"summary,omitempty"`
	DiffStat  string                `json:"diff_stat,omitempty"`
	DiffPatch string                `json:"diff_patch,omitempty"`
	Files     map[string]string     `json:"files,omitempty"`
	Sensors   []brain.SensorVerdict `json:"sensors,omitempty"`
}

// RunDetail matches GET /api/v1/runs/{id}.
type RunDetail struct {
	brain.Run
	RunSteps  []brain.RunStep  `json:"run_steps"`
	RunSteers []brain.RunSteer `json:"run_steers"`
}

// ProjectDetail matches GET /api/v1/projects/{id}.
type ProjectDetail struct {
	Project         brain.Project          `json:"project"`
	Tasks           []brain.Task           `json:"tasks"`
	Claims          []brain.Claim          `json:"claims"`
	Runs            []brain.Run            `json:"runs"`
	CompiledContext *brain.CompiledContext `json:"compiled_context"`
}

// CompareSide holds one side of POST /api/v1/stream/compare.
type CompareSide struct {
	Model      string             `json:"model"`
	Text       string             `json:"text"`
	DurationMs int64              `json:"duration_ms"`
	Tokens     int                `json:"tokens"`
	CostUSD    float64            `json:"cost_usd"`
	ToolTraces []engine.ToolTrace `json:"tool_traces,omitempty"`
	Error      string             `json:"error,omitempty"`
}

// CompareResult matches POST /api/v1/stream/compare.
type CompareResult struct {
	Prompt string      `json:"prompt"`
	A      CompareSide `json:"a"`
	B      CompareSide `json:"b"`
}

// SSEChunk represents one decoded SSE event from POST /api/v1/stream/chat (stream=true).
type SSEChunk struct {
	Event          string
	Text           string
	RecalledClaims []string
	WorkRole       string
	Model          string
	RouteReason    string
	QuotaWarning   string
	Engine         string
	StatusPhase    string
	StatusMessage  string
	TTFTMs         int64
	ElapsedMs      int64
	ApproxTokens   int
	TokPerSec      float64
	ToolCallID     string
	ToolName       string
	ToolArgs       string
	ToolResult     string
	Final          *engine.TurnResult
	Err            error
	ErrCode        string
	ErrDetail      string
	ErrRetryable   bool
}

var defaultClientGETBackoffs = []time.Duration{
	350 * time.Millisecond,
	1 * time.Second,
}

func (c *Client) getRetryBackoffs() []time.Duration {
	if c.GETRetryBackoffs != nil {
		return c.GETRetryBackoffs
	}
	return defaultClientGETBackoffs
}

// FormatUserError normalizes any TUI/CLI error into a clean human summary, optional raw technical detail,
// and retryability flag so no view ever flashes raw Go dial errors, ClusterIPs, or SQL internals.
func FormatUserError(err error) (summary, detail string, retryable bool) {
	if err == nil {
		return "", "", false
	}
	var ee *engine.EngineError
	if errors.As(err, &ee) && strings.TrimSpace(ee.Summary) != "" {
		return strings.TrimSpace(ee.Summary), strings.TrimSpace(ee.Detail), ee.Retryable
	}
	// Unwrap structured JSON domain errors embedded in HTTP error strings (e.g. from `pantheon api`).
	raw := strings.TrimSpace(err.Error())
	if idx := strings.IndexByte(raw, '{'); idx >= 0 {
		var parsed struct {
			Error     string `json:"error"`
			Detail    string `json:"detail"`
			Retryable *bool  `json:"retryable"`
		}
		if json.Unmarshal([]byte(raw[idx:]), &parsed) == nil && strings.TrimSpace(parsed.Error) != "" {
			d := strings.TrimSpace(parsed.Detail)
			if d == "" {
				d = raw
			}
			r := false
			if parsed.Retryable != nil {
				r = *parsed.Retryable
			}
			return strings.TrimSpace(parsed.Error), d, r
		}
	}
	summary, _, detail, retryable = classifyClientStreamFailure(err, 0)
	if summary == "" {
		summary = raw
	}
	return summary, detail, retryable
}

// FormatUserErrorSummary returns just the clean human-facing summary from FormatUserError.
func FormatUserErrorSummary(err error) string {
	summary, _, _ := FormatUserError(err)
	return summary
}

func parseStructuredHTTPError(statusCode int, raw []byte) *engine.EngineError {
	rawStr := strings.TrimSpace(string(raw))
	var parsed struct {
		Error     string `json:"error"`
		Code      string `json:"code"`
		Detail    string `json:"detail"`
		Retryable *bool  `json:"retryable"`
	}
	_ = json.Unmarshal(raw, &parsed)
	httpErr := fmt.Errorf("HTTP %d: %s", statusCode, rawStr)
	summary, code, detail, retryable := classifyClientStreamFailure(httpErr, statusCode)
	if strings.TrimSpace(parsed.Error) != "" {
		summary = strings.TrimSpace(parsed.Error)
	}
	if strings.TrimSpace(parsed.Code) != "" {
		code = strings.TrimSpace(parsed.Code)
	}
	if strings.TrimSpace(parsed.Detail) != "" {
		detail = strings.TrimSpace(parsed.Detail)
	}
	if parsed.Retryable != nil {
		retryable = *parsed.Retryable
	}
	return &engine.EngineError{
		Code:       code,
		Summary:    summary,
		Detail:     detail,
		Retryable:  retryable,
		StatusCode: statusCode,
		Cause:      httpErr,
	}
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody, respOut any) error {
	var bodyBytes []byte
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyBytes = b
	}

	maxAttempts := 1
	var backoffs []time.Duration
	if method == http.MethodGet {
		backoffs = c.getRetryBackoffs()
		maxAttempts = 1 + len(backoffs)
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		var body io.Reader
		if bodyBytes != nil {
			body = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
		if err != nil {
			return err
		}
		if reqBody != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			if method == http.MethodGet && ctx.Err() == nil && isTransientClientStreamErr(err, 0) && attempt < maxAttempts-1 {
				if engine.SleepContext(ctx, engine.JitteredDelay(backoffs[attempt])) != nil {
					return ctx.Err()
				}
				continue
			}
			summary, code, detail, retryable := classifyClientStreamFailure(err, 0)
			return &engine.EngineError{
				Code:      code,
				Summary:   summary,
				Detail:    detail,
				Retryable: retryable,
				Cause:     err,
			}
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			if method == http.MethodGet && ctx.Err() == nil && isTransientClientStreamErr(rerr, 0) && attempt < maxAttempts-1 {
				if engine.SleepContext(ctx, engine.JitteredDelay(backoffs[attempt])) != nil {
					return ctx.Err()
				}
				continue
			}
			summary, code, detail, retryable := classifyClientStreamFailure(rerr, 0)
			return &engine.EngineError{Code: code, Summary: summary, Detail: detail, Retryable: retryable, Cause: rerr}
		}
		if resp.StatusCode >= 300 {
			if method == http.MethodGet && ctx.Err() == nil && isTransientClientStreamErr(nil, resp.StatusCode) && attempt < maxAttempts-1 {
				if engine.SleepContext(ctx, engine.JitteredDelay(backoffs[attempt])) != nil {
					return ctx.Err()
				}
				continue
			}
			return parseStructuredHTTPError(resp.StatusCode, raw)
		}
		if respOut != nil && len(raw) > 0 {
			return json.Unmarshal(raw, respOut)
		}
		return nil
	}
	return &engine.EngineError{
		Code:      engine.ErrCodeUpstreamUnavailable,
		Summary:   "Pantheon server temporarily unreachable",
		Retryable: true,
	}
}

func (c *Client) FetchStatus(ctx context.Context) (*StatusPayload, error) {
	var out StatusPayload
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/status", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FetchEvents(ctx context.Context, projectID string) ([]StreamEventPayload, error) {
	path := "/api/v1/stream/events"
	if projectID != "" {
		path += "?project_id=" + url.QueryEscape(projectID)
	}
	var out struct {
		Events []StreamEventPayload `json:"events"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Events, nil
}

// SuggestRequest holds the prompt prefix and rich live workspace context for POST /api/v1/stream/suggest.
type SuggestRequest struct {
	ProjectID    string   `json:"project_id"`
	Prefix       string   `json:"prefix"`
	LocalDir     string   `json:"local_dir,omitempty"`
	GitBranch    string   `json:"git_branch,omitempty"`
	RecentFiles  []string `json:"recent_files,omitempty"`
	LastLocalCmd string   `json:"last_local_cmd,omitempty"`
	Mode         string   `json:"mode,omitempty"`
}

// SuggestStream fetches an inline ghost-text suffix from POST /api/v1/stream/suggest.
func (c *Client) SuggestStream(ctx context.Context, projectID, prefix string) (string, error) {
	return c.SuggestStreamWithContext(ctx, SuggestRequest{
		ProjectID: projectID,
		Prefix:    prefix,
	})
}

// SuggestStreamWithContext fetches an inline ghost-text suffix with workspace and mode context.
func (c *Client) SuggestStreamWithContext(ctx context.Context, req SuggestRequest) (string, error) {
	var out struct {
		Suffix string `json:"suffix"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/stream/suggest", req, &out); err != nil {
		return "", err
	}
	return out.Suffix, nil
}

// SuggestText implements localai.RemoteClient for inline ghost-text completion via roles.microTask.
func (c *Client) SuggestText(ctx context.Context, req localai.CompleteRequest) (string, error) {
	return c.SuggestStreamWithContext(ctx, SuggestRequest{
		ProjectID:    req.ProjectID,
		Prefix:       req.Prefix,
		LocalDir:     req.LocalDir,
		GitBranch:    req.GitBranch,
		RecentFiles:  req.RecentFiles,
		LastLocalCmd: req.LastLocalCmd,
		Mode:         req.Mode,
	})
}

// SuggestNextStep implements localai.RemoteClient for empty-composer follow-up chips via POST /api/v1/stream/suggest.
func (c *Client) SuggestNextStep(ctx context.Context, req localai.NextStepRequest) (string, error) {
	return c.SuggestStreamWithContext(ctx, SuggestRequest{
		ProjectID:    req.ProjectID,
		Prefix:       "",
		LocalDir:     req.LocalDir,
		GitBranch:    req.GitBranch,
		RecentFiles:  req.RecentFiles,
		LastLocalCmd: req.LastLocalCmd,
		Mode:         "next_step",
	})
}

// ClassifyCommandRemote implements localai.RemoteClient via POST /api/v1/micro/classify-cmd.
func (c *Client) ClassifyCommandRemote(ctx context.Context, req localai.ClassifyCommandRequest) (localai.CommandRisk, error) {
	var out localai.CommandRisk
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/micro/classify-cmd", req, &out); err != nil {
		return localai.CommandRisk{}, err
	}
	return out, nil
}

// TriageOutputRemote implements localai.RemoteClient via POST /api/v1/micro/triage-output.
func (c *Client) TriageOutputRemote(ctx context.Context, req localai.TriageOutputRequest) (string, error) {
	var out struct {
		Summary string `json:"summary"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/micro/triage-output", req, &out); err != nil {
		return "", err
	}
	return out.Summary, nil
}

// SummarizeTitleRemote implements localai.RemoteClient via POST /api/v1/micro/tab-title.
func (c *Client) SummarizeTitleRemote(ctx context.Context, req localai.TabTitleRequest) (string, error) {
	var out struct {
		Title string `json:"title"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/micro/tab-title", req, &out); err != nil {
		return "", err
	}
	return out.Title, nil
}

// UndoLastTurn calls POST /api/v1/stream/undo for the active Stream scope.
func (c *Client) UndoLastTurn(ctx context.Context, projectID string) (bool, error) {
	var out struct {
		Undone  bool `json:"undone"`
		Removed int  `json:"removed"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/stream/undo", map[string]any{
		"session_id": "default",
		"project_id": projectID,
	}, &out); err != nil {
		return false, err
	}
	return out.Undone, nil
}

// PromotePeek persists ephemeral Side-Peek turns into the main Stream via POST /api/v1/stream/promote.
func (c *Client) PromotePeek(ctx context.Context, projectID string, turns []PeekTurn) error {
	type wireTurn struct {
		Question string `json:"question"`
		Answer   string `json:"answer"`
		Model    string `json:"model,omitempty"`
		Role     string `json:"role,omitempty"`
	}
	payload := make([]wireTurn, 0, len(turns))
	for _, t := range turns {
		payload = append(payload, wireTurn{
			Question: t.Question,
			Answer:   t.Answer,
			Model:    t.Model,
			Role:     t.WorkRole,
		})
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v1/stream/promote", map[string]any{
		"session_id": "default",
		"project_id": projectID,
		"turns":      payload,
	}, nil)
}

// RetainClaim persists a durable Brain claim via POST /api/v1/brain/retain.
func (c *Client) RetainClaim(ctx context.Context, projectID, statement string) error {
	scope := "global"
	if strings.TrimSpace(projectID) != "" {
		scope = "project:" + strings.TrimSpace(projectID)
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v1/brain/retain", map[string]any{
		"scope":      scope,
		"statement":  strings.TrimSpace(statement),
		"confidence": 0.9,
		"source":     "side-peek",
	}, nil)
}

// RecordLocalCommand persists a user-run ! local shell command and output into Stream history via POST /api/v1/stream/local-cmd.
func (c *Client) RecordLocalCommand(ctx context.Context, projectID, command, cwd string, exitCode int, durationMs int64, output string, truncated bool) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/stream/local-cmd", map[string]any{
		"session_id":  "default",
		"project_id":  projectID,
		"command":     command,
		"cwd":         cwd,
		"exit_code":   exitCode,
		"duration_ms": durationMs,
		"output":      output,
		"truncated":   truncated,
	}, nil)
}

func (c *Client) FetchInbox(ctx context.Context) ([]brain.Task, error) {
	var out struct {
		Cards []brain.Task `json:"cards"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/inbox", nil, &out); err != nil {
		return nil, err
	}
	return out.Cards, nil
}

func (c *Client) DecideInbox(ctx context.Context, taskID, choice, notes string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/inbox/"+url.PathEscape(taskID)+"/decide", map[string]any{
		"choice": choice,
		"notes":  notes,
	}, nil)
}

func (c *Client) AuditInbox(ctx context.Context, taskID string) (*brain.AuditReport, error) {
	var out struct {
		Audit brain.AuditReport `json:"audit"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/inbox/"+url.PathEscape(taskID)+"/audit", map[string]any{}, &out); err != nil {
		return nil, err
	}
	return &out.Audit, nil
}

func (c *Client) ListRuns(ctx context.Context, projectID string) ([]brain.Run, error) {
	path := "/api/v1/runs"
	if strings.TrimSpace(projectID) != "" {
		path += "?project_id=" + url.QueryEscape(strings.TrimSpace(projectID))
	}
	var out struct {
		Runs []brain.Run `json:"runs"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Runs, nil
}

func (c *Client) GetRun(ctx context.Context, runID string) (*RunDetail, error) {
	var out RunDetail
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/runs/"+url.PathEscape(strings.TrimSpace(runID)), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetRunSteps(ctx context.Context, runID string) ([]brain.RunStep, []brain.RunSteer, error) {
	return c.FetchRunSteps(ctx, runID)
}

func (c *Client) FetchRunSteps(ctx context.Context, runID string) ([]brain.RunStep, []brain.RunSteer, error) {
	var out struct {
		Steps  []brain.RunStep  `json:"steps"`
		Steers []brain.RunSteer `json:"steers"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/runs/"+url.PathEscape(runID)+"/steps", nil, &out); err != nil {
		return nil, nil, err
	}
	return out.Steps, out.Steers, nil
}

func (c *Client) SteerRun(ctx context.Context, runID, message string) (*brain.RunSteer, error) {
	var out struct {
		Steer brain.RunSteer `json:"steer"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/runs/"+url.PathEscape(runID)+"/steer", map[string]any{"message": message}, &out); err != nil {
		return nil, err
	}
	return &out.Steer, nil
}

func (c *Client) FetchPolicies(ctx context.Context, projectID string) ([]PolicyView, error) {
	path := "/api/v1/policy"
	if projectID != "" {
		path += "?project_id=" + url.QueryEscape(projectID)
	}
	var out struct {
		Policies []PolicyView `json:"policies"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Policies, nil
}

func (c *Client) FetchScoreboard(ctx context.Context) ([]brain.ScoreboardRow, error) {
	var out struct {
		Rows []brain.ScoreboardRow `json:"rows"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/scoreboard", nil, &out); err != nil {
		return nil, err
	}
	return out.Rows, nil
}

func (c *Client) FetchArtifact(ctx context.Context, artifactID string) (*ArtifactBundle, error) {
	rawID := strings.TrimPrefix(artifactID, "artifact://")
	var out ArtifactBundle
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/artifacts/"+url.PathEscape(rawID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FetchProjects(ctx context.Context) ([]brain.Project, error) {
	var out struct {
		Projects []brain.Project `json:"projects"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/projects", nil, &out); err != nil {
		return nil, err
	}
	return out.Projects, nil
}

func (c *Client) FetchProjectDetail(ctx context.Context, projectID string) (*ProjectDetail, error) {
	var out ProjectDetail
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(projectID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FetchClaims(ctx context.Context, scope string) ([]brain.Claim, error) {
	path := "/api/v1/brain/claims"
	if scope != "" {
		path += "?scope=" + url.QueryEscape(scope)
	}
	var out struct {
		Claims []brain.Claim `json:"claims"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Claims, nil
}

func (c *Client) RecallClaims(ctx context.Context, query string) ([]brain.Claim, error) {
	var out struct {
		Claims []brain.Claim `json:"claims"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/brain/recall", map[string]any{
		"query": query,
		"limit": 12,
	}, &out); err != nil {
		return nil, err
	}
	return out.Claims, nil
}

func (c *Client) SelectModel(ctx context.Context, model string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/tanks/select", map[string]string{"model": model}, nil)
}

func (c *Client) RefreshQuotas(ctx context.Context) ([]usage.PlanQuota, error) {
	var out struct {
		Quotas []usage.PlanQuota `json:"quotas"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/tanks/refresh", nil, &out); err != nil {
		return nil, err
	}
	return out.Quotas, nil
}

func (c *Client) CancelRun(ctx context.Context, runID string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/runs/"+url.PathEscape(runID)+"/cancel", map[string]any{"reason": "cancelled from TUI"}, nil)
}

func (c *Client) CreateSpark(ctx context.Context, idea string) (*brain.Task, error) {
	var out struct {
		Task brain.Task `json:"task"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/sparks", map[string]any{"idea": idea}, &out); err != nil {
		return nil, err
	}
	return &out.Task, nil
}

func (c *Client) StartRun(ctx context.Context, projectID, brief string) (*brain.Run, error) {
	var out brain.Run
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/runs", map[string]any{
		"project_id": projectID,
		"brief":      brief,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CompareModels(ctx context.Context, projectID, modelA, modelB, prompt string) (*CompareResult, error) {
	var out CompareResult
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/stream/compare", map[string]any{
		"project_id": projectID,
		"model_a":    modelA,
		"model_b":    modelB,
		"message":    prompt,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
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
	if strings.TrimSpace(projectID) != "" {
		_ = mw.WriteField("project_id", strings.TrimSpace(projectID))
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/api/v1/artifacts", &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var art brain.Artifact
	if err := json.Unmarshal(raw, &art); err != nil {
		return nil, err
	}
	return &art, nil
}

func (c *Client) DownloadArtifact(ctx context.Context, artifactID, destPath string) (string, int64, error) {
	rawID := strings.TrimPrefix(strings.TrimSpace(artifactID), "artifact://")
	if rawID == "" {
		return "", 0, fmt.Errorf("artifact id is required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/api/v1/artifacts/"+url.PathEscape(rawID)+"/download", nil)
	if err != nil {
		return "", 0, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", 0, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if strings.TrimSpace(destPath) == "" {
		fname := "artifact-" + rawID
		if cd := resp.Header.Get("Content-Disposition"); cd != "" {
			if idx := strings.Index(cd, `filename="`); idx >= 0 {
				rest := cd[idx+10:]
				if end := strings.Index(rest, `"`); end > 0 {
					fname = filepath.Base(rest[:end])
				}
			}
		}
		destPath = fname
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
	if err != nil {
		return "", 0, err
	}
	return destPath, n, nil
}

// StreamChat opens an SSE stream to POST /api/v1/stream/chat (stream=true) and delivers incremental chunks.
func (c *Client) StreamChat(ctx context.Context, projectID, message, model string, fork bool, attachments []string) <-chan SSEChunk {
	return c.StreamChatWithContext(ctx, projectID, message, model, fork, attachments, nil)
}

var defaultClientStreamBackoffs = []time.Duration{
	1 * time.Second,
	2500 * time.Millisecond,
	4 * time.Second,
}

func (c *Client) streamRetryBackoffs() []time.Duration {
	if c.StreamRetryBackoffs != nil {
		return c.StreamRetryBackoffs
	}
	return defaultClientStreamBackoffs
}

func isTransientClientStreamErr(err error, statusCode int) bool {
	if statusCode == http.StatusBadGateway || statusCode == http.StatusServiceUnavailable || statusCode == http.StatusGatewayTimeout {
		return true
	}
	if err == nil {
		return false
	}
	ee := engine.ClassifyError(err, statusCode)
	return ee.Retryable && ee.Code != engine.ErrCodeCancelled
}

func classifyClientStreamFailure(err error, statusCode int) (summary, code, detail string, retryable bool) {
	ee := engine.ClassifyError(err, statusCode)
	if ee == nil {
		return "Request failed", engine.ErrCodeProviderError, "", false
	}
	summary = ee.Summary
	code = ee.Code
	detail = ee.Detail
	retryable = ee.Retryable
	if code == engine.ErrCodeUpstreamUnavailable && (statusCode == 0 || statusCode == http.StatusBadGateway || statusCode == http.StatusServiceUnavailable || statusCode == http.StatusGatewayTimeout) {
		summary = "Pantheon server temporarily unreachable"
	}
	return summary, code, detail, retryable
}

// StreamChatWithContext opens an SSE stream to POST /api/v1/stream/chat with optional local_context metadata.
// If the initial connection fails with a transient transport or 502/503/504 error before any content chunk arrives,
// it automatically retries up to 3 times with backoff while emitting live "status" chunks.
func (c *Client) StreamChatWithContext(ctx context.Context, projectID, message, model string, fork bool, attachments []string, localCtx *LocalContext) <-chan SSEChunk {
	ch := make(chan SSEChunk, 64)
	go func() {
		defer close(ch)
		defer func() {
			if r := recover(); r != nil {
				ch <- SSEChunk{
					Event:        "error",
					Err:          fmt.Errorf("Stream interrupted unexpectedly"),
					ErrCode:      engine.ErrCodeProviderError,
					ErrDetail:    fmt.Sprintf("stream panic recovered: %v", r),
					ErrRetryable: true,
				}
			}
		}()
		payload := map[string]any{
			"project_id":  projectID,
			"message":     message,
			"model":       model,
			"fork":        fork,
			"stream":      true,
			"attachments": attachments,
		}
		if localCtx != nil {
			payload["local_context"] = localCtx
		}
		body, _ := json.Marshal(payload)

		backoffs := c.streamRetryBackoffs()
		maxAttempts := 1 + len(backoffs)

		for attempt := 0; attempt < maxAttempts; attempt++ {
			receivedContent := false
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/api/v1/stream/chat", bytes.NewReader(body))
			if err != nil {
				ch <- SSEChunk{Event: "error", Err: err, ErrDetail: err.Error()}
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "text/event-stream")
			if c.Token != "" {
				req.Header.Set("Authorization", "Bearer "+c.Token)
			}

			resp, err := c.Stream.Do(req)
			if err != nil {
				if ctx.Err() == nil && isTransientClientStreamErr(err, 0) && attempt < maxAttempts-1 {
					ch <- SSEChunk{
						Event:         "status",
						StatusPhase:   "retrying",
						StatusMessage: engine.FormatRetryStatus("Pantheon", attempt+2, maxAttempts),
					}
					if engine.SleepContext(ctx, engine.JitteredDelay(backoffs[attempt])) != nil {
						return
					}
					continue
				}
				summary, code, detail, retryable := classifyClientStreamFailure(err, 0)
				ch <- SSEChunk{
					Event:        "error",
					Err:          fmt.Errorf("%s", summary),
					ErrCode:      code,
					ErrDetail:    detail,
					ErrRetryable: retryable,
				}
				return
			}

			if resp.StatusCode >= 300 {
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				_ = resp.Body.Close()
				rawStr := strings.TrimSpace(string(raw))
				var parsed struct {
					Error     string `json:"error"`
					Code      string `json:"code"`
					Detail    string `json:"detail"`
					Retryable *bool  `json:"retryable"`
				}
				_ = json.Unmarshal(raw, &parsed)
				httpErr := fmt.Errorf("HTTP %d: %s", resp.StatusCode, rawStr)
				if ctx.Err() == nil && isTransientClientStreamErr(httpErr, resp.StatusCode) && attempt < maxAttempts-1 {
					ch <- SSEChunk{
						Event:         "status",
						StatusPhase:   "retrying",
						StatusMessage: engine.FormatRetryStatus("Pantheon", attempt+2, maxAttempts),
					}
					if engine.SleepContext(ctx, engine.JitteredDelay(backoffs[attempt])) != nil {
						return
					}
					continue
				}
				summary, code, detail, retryable := classifyClientStreamFailure(httpErr, resp.StatusCode)
				if parsed.Error != "" {
					summary = parsed.Error
				}
				if parsed.Code != "" {
					code = parsed.Code
				}
				if parsed.Detail != "" {
					detail = parsed.Detail
				}
				if parsed.Retryable != nil {
					retryable = *parsed.Retryable
				}
				ch <- SSEChunk{
					Event:        "error",
					Err:          fmt.Errorf("%s", summary),
					ErrCode:      code,
					ErrDetail:    detail,
					ErrRetryable: retryable,
				}
				return
			}

			// Backwards-compatible fallback if talking to an older pantheond returning JSON.
			if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
				raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
				_ = resp.Body.Close()
				if err != nil {
					if ctx.Err() == nil && isTransientClientStreamErr(err, 0) && attempt < maxAttempts-1 {
						ch <- SSEChunk{
							Event:         "status",
							StatusPhase:   "retrying",
							StatusMessage: engine.FormatRetryStatus("Pantheon", attempt+2, maxAttempts),
						}
						if engine.SleepContext(ctx, engine.JitteredDelay(backoffs[attempt])) != nil {
							return
						}
						continue
					}
					summary, code, detail, retryable := classifyClientStreamFailure(err, 0)
					ch <- SSEChunk{Event: "error", Err: fmt.Errorf("%s", summary), ErrCode: code, ErrDetail: detail, ErrRetryable: retryable}
					return
				}
				var res engine.TurnResult
				if err := json.Unmarshal(raw, &res); err != nil {
					ch <- SSEChunk{Event: "error", Err: err, ErrDetail: err.Error()}
					return
				}
				ch <- SSEChunk{Event: "done", Final: &res}
				return
			}

			scanner := bufio.NewScanner(resp.Body)
			scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
			curEvent := ""
			sawTerminal := false
			for scanner.Scan() {
				line := scanner.Text()
				if strings.HasPrefix(line, "event:") {
					curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
					continue
				}
				if !strings.HasPrefix(line, "data:") {
					continue
				}
				data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if data == "" {
					continue
				}
				switch curEvent {
				case "start":
					var p struct {
						Role           string   `json:"role"`
						Model          string   `json:"model"`
						RouteReason    string   `json:"route_reason"`
						QuotaWarning   string   `json:"quota_warning"`
						Engine         string   `json:"engine"`
						RecalledClaims []string `json:"recalled_claims"`
					}
					_ = json.Unmarshal([]byte(data), &p)
					ch <- SSEChunk{Event: "start", WorkRole: p.Role, Model: p.Model, RouteReason: p.RouteReason, QuotaWarning: p.QuotaWarning, Engine: p.Engine, RecalledClaims: p.RecalledClaims}
				case "status":
					var p struct {
						Phase   string `json:"phase"`
						Message string `json:"message"`
						Model   string `json:"model"`
					}
					_ = json.Unmarshal([]byte(data), &p)
					if p.Message != "" {
						ch <- SSEChunk{Event: "status", StatusPhase: p.Phase, StatusMessage: p.Message, Model: p.Model}
					}
				case "thought":
					var p struct {
						Text string `json:"text"`
					}
					_ = json.Unmarshal([]byte(data), &p)
					if p.Text != "" {
						receivedContent = true
						ch <- SSEChunk{Event: "thought", Text: p.Text}
					}
				case "delta":
					var p struct {
						Text         string  `json:"text"`
						TTFTMs       int64   `json:"ttft_ms"`
						ElapsedMs    int64   `json:"elapsed_ms"`
						ApproxTokens int     `json:"approx_tokens"`
						TokPerSec    float64 `json:"tok_per_sec"`
					}
					_ = json.Unmarshal([]byte(data), &p)
					if p.Text != "" {
						receivedContent = true
					}
					ch <- SSEChunk{
						Event:        "delta",
						Text:         p.Text,
						TTFTMs:       p.TTFTMs,
						ElapsedMs:    p.ElapsedMs,
						ApproxTokens: p.ApproxTokens,
						TokPerSec:    p.TokPerSec,
					}
				case "tool_start":
					var p struct {
						ToolCallID string `json:"tool_call_id"`
						ToolName   string `json:"tool_name"`
						Args       string `json:"args"`
					}
					_ = json.Unmarshal([]byte(data), &p)
					receivedContent = true
					ch <- SSEChunk{Event: "tool_start", ToolCallID: p.ToolCallID, ToolName: p.ToolName, ToolArgs: p.Args}
				case "tool_result":
					var p struct {
						ToolCallID string `json:"tool_call_id"`
						ToolName   string `json:"tool_name"`
						Result     string `json:"result"`
					}
					_ = json.Unmarshal([]byte(data), &p)
					receivedContent = true
					ch <- SSEChunk{Event: "tool_result", ToolCallID: p.ToolCallID, ToolName: p.ToolName, ToolResult: p.Result}
				case "done":
					var res engine.TurnResult
					if err := json.Unmarshal([]byte(data), &res); err == nil {
						receivedContent = true
						sawTerminal = true
						ch <- SSEChunk{Event: "done", Final: &res}
					}
				case "error":
					var p struct {
						Error     string `json:"error"`
						Code      string `json:"code"`
						Detail    string `json:"detail"`
						Retryable *bool  `json:"retryable"`
					}
					_ = json.Unmarshal([]byte(data), &p)
					sawTerminal = true
					summary := strings.TrimSpace(p.Error)
					code := p.Code
					detail := p.Detail
					retryable := false
					if p.Retryable != nil {
						retryable = *p.Retryable
					} else {
						ee := engine.ClassifyError(fmt.Errorf("%s", summary), 0)
						summary = ee.Summary
						if code == "" {
							code = ee.Code
						}
						if detail == "" {
							detail = ee.Detail
						}
						retryable = ee.Retryable
					}
					ch <- SSEChunk{
						Event:        "error",
						Err:          fmt.Errorf("%s", summary),
						ErrCode:      code,
						ErrDetail:    detail,
						ErrRetryable: retryable,
					}
				}
			}
			scanErr := scanner.Err()
			_ = resp.Body.Close()

			if sawTerminal {
				return
			}
			if !receivedContent && ctx.Err() == nil && attempt < maxAttempts-1 {
				if scanErr == nil {
					scanErr = io.ErrUnexpectedEOF
				}
				if isTransientClientStreamErr(scanErr, 0) {
					ch <- SSEChunk{
						Event:         "status",
						StatusPhase:   "retrying",
						StatusMessage: engine.FormatRetryStatus("Pantheon", attempt+2, maxAttempts),
					}
					if engine.SleepContext(ctx, engine.JitteredDelay(backoffs[attempt])) != nil {
						return
					}
					continue
				}
			}
			if scanErr != nil && ctx.Err() == nil {
				summary, code, detail, retryable := classifyClientStreamFailure(scanErr, 0)
				ch <- SSEChunk{
					Event:        "error",
					Err:          fmt.Errorf("%s", summary),
					ErrCode:      code,
					ErrDetail:    detail,
					ErrRetryable: retryable,
				}
			}
			return
		}
	}()
	return ch
}
