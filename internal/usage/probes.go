package usage

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Default endpoints for flat-rate HTTP quota APIs (overridable in tests).
var (
	MinimaxUsageURL    = "https://api.minimax.io/v1/token_plan/remains"
	OpencodeGoUsageURL = "https://opencode.ai/zen/go/v1/usage"
)

// ProbeAgy queries local agy CLI quota without sending any model prompt.
func ProbeAgy(ctx context.Context) (out PlanQuota) {
	now := time.Now().UTC()
	out = PlanQuota{Pool: "google", Label: PoolLabel("google"), CheckedAt: now}
	defer func() {
		if r := recover(); r != nil {
			out.Status = StatusParseError
			out.Error = fmt.Sprintf("agy probe panic: %v", r)
		}
	}()

	bin, err := exec.LookPath("agy")
	if err != nil {
		out.Status = StatusUnconfigured
		out.Error = "agy CLI not installed"
		return out
	}

	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, bin, "-p", "/quota", "--output-format", "json")
	cmd.Dir = os.TempDir()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// If stdout still holds JSON, attempt parsing before reporting error.
		if parsed, perr := ParseAgyQuota(extractJSONBytes(stdout.Bytes()), now); perr == nil {
			return *parsed
		}
		out.Status = StatusParseError
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		out.Error = fmt.Sprintf("agy quota exec: %s", truncateErr(msg))
		return out
	}
	parsed, err := ParseAgyQuota(extractJSONBytes(stdout.Bytes()), now)
	if err != nil {
		out.Status = StatusParseError
		out.Error = err.Error()
		return out
	}
	return *parsed
}

// ProbeCodex queries local codex app-server account/rateLimits/read over stdio JSON-RPC.
func ProbeCodex(ctx context.Context) (out PlanQuota) {
	now := time.Now().UTC()
	out = PlanQuota{Pool: "chatgpt", Label: PoolLabel("chatgpt"), CheckedAt: now}
	defer func() {
		if r := recover(); r != nil {
			out.Status = StatusParseError
			out.Error = fmt.Sprintf("codex probe panic: %v", r)
		}
	}()

	bin, err := exec.LookPath("codex")
	if err != nil {
		out.Status = StatusUnconfigured
		out.Error = "codex CLI not installed"
		return out
	}

	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, bin, "app-server")
	cmd.Dir = os.TempDir()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		out.Status = StatusParseError
		out.Error = err.Error()
		return out
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		out.Status = StatusParseError
		out.Error = err.Error()
		return out
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		out.Status = StatusParseError
		out.Error = err.Error()
		return out
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	payload := strings.Join([]string{
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"clientInfo":{"name":"pantheon-usage","title":"pantheon usage","version":"0.6.0"}}}`,
		`{"jsonrpc":"2.0","method":"initialized"}`,
		`{"jsonrpc":"2.0","id":1,"method":"account/rateLimits/read"}`,
	}, "\n") + "\n"
	if _, err := io.WriteString(stdin, payload); err != nil {
		out.Status = StatusParseError
		out.Error = err.Error()
		return out
	}
	defer stdin.Close()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var header struct {
			ID *int `json:"id"`
		}
		if json.Unmarshal([]byte(line), &header) == nil && header.ID != nil && *header.ID == 1 {
			parsed, err := ParseCodexQuota([]byte(line), now)
			if err != nil {
				out.Status = StatusParseError
				out.Error = err.Error()
				return out
			}
			return *parsed
		}
	}
	out.Status = StatusParseError
	if msg := strings.TrimSpace(stripANSI(stderr.String())); msg != "" {
		out.Error = fmt.Sprintf("codex app-server no id=1 response: %s", truncateErr(msg))
	} else {
		out.Error = "codex app-server closed before returning rateLimits"
	}
	return out
}

// ProbeClaude queries Claude Code /usage via the non-prompting Claude Agent SDK helper script.
func ProbeClaude(ctx context.Context, scriptPath, sdkPath string) (out PlanQuota) {
	now := time.Now().UTC()
	out = PlanQuota{Pool: "claude", Label: PoolLabel("claude"), CheckedAt: now}
	defer func() {
		if r := recover(); r != nil {
			out.Status = StatusParseError
			out.Error = fmt.Sprintf("claude probe panic: %v", r)
		}
	}()

	if scriptPath == "" {
		scriptPath = "/usr/local/lib/pantheon/claude-usage.mjs"
	}
	if sdkPath == "" {
		sdkPath = "/usr/local/lib/node_modules/@anthropic-ai/claude-agent-sdk/sdk.mjs"
	}
	if _, err := os.Stat(scriptPath); err != nil {
		out.Status = StatusUnconfigured
		out.Error = "claude-usage helper not installed"
		return out
	}
	if _, err := os.Stat(sdkPath); err != nil {
		out.Status = StatusUnconfigured
		out.Error = "claude-agent-sdk not installed"
		return out
	}
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		out.Status = StatusUnconfigured
		out.Error = "node runtime not installed"
		return out
	}

	pctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, nodeBin, scriptPath, sdkPath)
	cmd.Dir = os.TempDir()
	cmd.Env = buildClaudeProbeEnv(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if parsed, perr := ParseClaudeQuota(extractJSONBytes(stdout.Bytes()), now); perr == nil {
			return *parsed
		}
		out.Status = StatusParseError
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		out.Error = fmt.Sprintf("claude usage exec: %s", truncateErr(msg))
		return out
	}
	parsed, err := ParseClaudeQuota(extractJSONBytes(stdout.Bytes()), now)
	if err != nil {
		out.Status = StatusParseError
		out.Error = err.Error()
		return out
	}
	return *parsed
}

// ProbeAllSubRunnerCLIs runs the local agy, codex, and claude quota probes in parallel with fault isolation.
func ProbeAllSubRunnerCLIs(ctx context.Context, scriptPath, sdkPath string) map[string]PlanQuota {
	results := make(map[string]PlanQuota, 3)
	var mu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		q := ProbeAgy(ctx)
		mu.Lock()
		results["google"] = q
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		q := ProbeCodex(ctx)
		mu.Lock()
		results["chatgpt"] = q
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		q := ProbeClaude(ctx, scriptPath, sdkPath)
		mu.Lock()
		results["claude"] = q
		mu.Unlock()
	}()
	wg.Wait()
	return results
}

// ProbeMinimax queries the MiniMax token plan remains endpoint using an API key.
func ProbeMinimax(ctx context.Context, apiKey string, client *http.Client) (out PlanQuota) {
	now := time.Now().UTC()
	out = PlanQuota{Pool: "minimax", Label: PoolLabel("minimax"), CheckedAt: now}
	defer func() {
		if r := recover(); r != nil {
			out.Status = StatusParseError
			out.Error = fmt.Sprintf("minimax probe panic: %v", r)
		}
	}()

	key := normalizeBearerKey(apiKey)
	if key == "" {
		out.Status = StatusUnconfigured
		return out
	}
	raw, err := httpGetJSON(ctx, client, MinimaxUsageURL, key)
	if err != nil {
		out.Status = StatusStale
		out.Error = err.Error()
		return out
	}
	parsed, err := ParseMinimaxQuota(raw, now)
	if err != nil {
		out.Status = StatusParseError
		out.Error = err.Error()
		return out
	}
	return *parsed
}

// ProbeOpencodeGo queries the OpenCode Go usage endpoint using an API key.
func ProbeOpencodeGo(ctx context.Context, apiKey string, client *http.Client) (out PlanQuota) {
	now := time.Now().UTC()
	out = PlanQuota{Pool: "opencode-go", Label: PoolLabel("opencode-go"), CheckedAt: now}
	defer func() {
		if r := recover(); r != nil {
			out.Status = StatusParseError
			out.Error = fmt.Sprintf("opencode-go probe panic: %v", r)
		}
	}()

	key := normalizeBearerKey(apiKey)
	if key == "" {
		out.Status = StatusUnconfigured
		return out
	}
	raw, err := httpGetJSON(ctx, client, OpencodeGoUsageURL, key)
	if err != nil {
		out.Status = StatusStale
		out.Error = err.Error()
		return out
	}
	parsed, err := ParseOpencodeGoQuota(raw, now)
	if err != nil {
		out.Status = StatusParseError
		out.Error = err.Error()
		return out
	}
	return *parsed
}

// FetchSubRunnerUsage queries GET /v1/usage on pantheon-sub-runner.
func FetchSubRunnerUsage(ctx context.Context, baseURL, token string, client *http.Client) (map[string]PlanQuota, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil, nil
	}
	if client == nil {
		client = &http.Client{Timeout: 35 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/v1/usage", nil)
	if err != nil {
		return nil, err
	}
	if tok := strings.TrimSpace(token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("sub-runner /v1/usage returned HTTP %d: %s", resp.StatusCode, truncateErr(string(raw)))
	}
	var env struct {
		Quotas map[string]PlanQuota `json:"quotas"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode sub-runner /v1/usage: %w", err)
	}
	return env.Quotas, nil
}

func httpGetJSON(ctx context.Context, client *http.Client, url, bearerKey string) ([]byte, error) {
	if client == nil {
		client = &http.Client{Timeout: 12 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if bearerKey != "" {
		req.Header.Set("Authorization", "Bearer "+bearerKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateErr(string(raw)))
	}
	return raw, nil
}

func normalizeBearerKey(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 7 && strings.EqualFold(s[:7], "bearer ") {
		s = strings.TrimSpace(s[7:])
	}
	return s
}

func buildClaudeProbeEnv(base []string) []string {
	out := make([]string, 0, len(base)+4)
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "CLAUDE_CODE_OAUTH_TOKEN":
			continue
		default:
			out = append(out, kv)
		}
	}
	out = append(out,
		"DISABLE_TELEMETRY=1",
		"DISABLE_ERROR_REPORTING=1",
		"DISABLE_AUTOUPDATER=1",
	)
	return out
}

func extractJSONBytes(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	idx := bytes.IndexByte(trimmed, '{')
	if idx > 0 {
		trimmed = trimmed[idx:]
	}
	last := bytes.LastIndexByte(trimmed, '}')
	if last >= 0 && last+1 < len(trimmed) {
		trimmed = trimmed[:last+1]
	}
	return trimmed
}

func truncateErr(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) > 180 {
		return s[:180]
	}
	return s
}

func stripANSI(s string) string {
	var b strings.Builder
	inEsc := false
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			inEsc = true
			i++
			continue
		}
		if inEsc {
			if (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') {
				inEsc = false
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// DefaultClaudePaths returns the expected helper script and SDK locations.
func DefaultClaudePaths() (string, string) {
	script := strings.TrimSpace(os.Getenv("PANTHEON_CLAUDE_USAGE_SCRIPT"))
	if script == "" {
		script = "/usr/local/lib/pantheon/claude-usage.mjs"
	}
	sdk := strings.TrimSpace(os.Getenv("PANTHEON_CLAUDE_AGENT_SDK"))
	if sdk == "" {
		sdk = filepath.Join("/usr/local/lib/node_modules", "@anthropic-ai", "claude-agent-sdk", "sdk.mjs")
	}
	return script, sdk
}
