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
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/httpclient"
)

// Default endpoints for flat-rate HTTP quota APIs (overridable in tests).
var (
	MinimaxUsageURL    = "https://api.minimax.io/v1/token_plan/remains"
	OpencodeGoUsageURL = "https://opencode.ai/zen/go/v1/usage"
	ansiEscRe          = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
)

func initProbe(pool string) (PlanQuota, time.Time) {
	now := time.Now().UTC()
	return PlanQuota{Pool: pool, Label: PoolLabel(pool), CheckedAt: now}, now
}

func failQuota(out PlanQuota, status QuotaStatus, errMsg string) PlanQuota {
	out.Status, out.Error = status, errMsg
	return out
}

func recoverProbePanic(name string, out *PlanQuota) {
	if r := recover(); r != nil {
		out.Status, out.Error = StatusParseError, fmt.Sprintf("%s probe panic: %v", name, r)
	}
}

func runCLIQuotaProbe(ctx context.Context, pool, name string, timeout time.Duration, bin string, args, env []string, parse func([]byte, time.Time) (*PlanQuota, error)) (out PlanQuota) {
	out, now := initProbe(pool)
	defer recoverProbePanic(name, &out)
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(pctx, bin, args...)
	cmd.Dir = os.TempDir()
	if env != nil {
		cmd.Env = env
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if parsed, perr := parse(extractJSONBytes(stdout.Bytes()), now); perr == nil {
			return *parsed
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return failQuota(out, StatusParseError, fmt.Sprintf("%s exec: %s", name, truncateErr(msg)))
	}
	parsed, err := parse(extractJSONBytes(stdout.Bytes()), now)
	if err != nil {
		return failQuota(out, StatusParseError, err.Error())
	}
	return *parsed
}

// ProbeAgy queries local agy CLI quota without sending any model prompt.
func ProbeAgy(ctx context.Context) PlanQuota {
	bin, err := exec.LookPath("agy")
	if err != nil {
		out, _ := initProbe("google")
		return failQuota(out, StatusUnconfigured, "agy CLI not installed")
	}
	return runCLIQuotaProbe(ctx, "google", "agy quota", 20*time.Second, bin, []string{"-p", "/quota", "--output-format", "json"}, nil, ParseAgyQuota)
}

// ProbeCodex queries local codex app-server account/rateLimits/read over stdio JSON-RPC.
func ProbeCodex(ctx context.Context) (out PlanQuota) {
	out, now := initProbe("chatgpt")
	defer recoverProbePanic("codex", &out)
	bin, err := exec.LookPath("codex")
	if err != nil {
		return failQuota(out, StatusUnconfigured, "codex CLI not installed")
	}
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, bin, "app-server")
	cmd.Dir = os.TempDir()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return failQuota(out, StatusParseError, err.Error())
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return failQuota(out, StatusParseError, err.Error())
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return failQuota(out, StatusParseError, err.Error())
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()
	const payload = `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"clientInfo":{"name":"pantheon-usage","title":"pantheon usage","version":"0.6.0"}}}` + "\n" +
		`{"jsonrpc":"2.0","method":"initialized"}` + "\n" +
		`{"jsonrpc":"2.0","id":1,"method":"account/rateLimits/read"}` + "\n"
	if _, err := io.WriteString(stdin, payload); err != nil {
		return failQuota(out, StatusParseError, err.Error())
	}
	defer stdin.Close()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		var header struct {
			ID *int `json:"id"`
		}
		if line != "" && json.Unmarshal([]byte(line), &header) == nil && header.ID != nil && *header.ID == 1 {
			parsed, err := ParseCodexQuota([]byte(line), now)
			if err != nil {
				return failQuota(out, StatusParseError, err.Error())
			}
			return *parsed
		}
	}
	if msg := strings.TrimSpace(ansiEscRe.ReplaceAllString(stderr.String(), "")); msg != "" {
		return failQuota(out, StatusParseError, "codex app-server no id=1 response: "+truncateErr(msg))
	}
	return failQuota(out, StatusParseError, "codex app-server closed before returning rateLimits")
}

// ProbeClaude queries Claude Code /usage via the non-prompting Claude Agent SDK helper script.
func ProbeClaude(ctx context.Context, scriptPath, sdkPath string) PlanQuota {
	if scriptPath == "" {
		scriptPath = "/usr/local/lib/pantheon/claude-usage.mjs"
	}
	if sdkPath == "" {
		sdkPath = "/usr/local/lib/node_modules/@anthropic-ai/claude-agent-sdk/sdk.mjs"
	}
	out, _ := initProbe("claude")
	if _, err := os.Stat(scriptPath); err != nil {
		return failQuota(out, StatusUnconfigured, "claude-usage helper not installed")
	}
	if _, err := os.Stat(sdkPath); err != nil {
		return failQuota(out, StatusUnconfigured, "claude-agent-sdk not installed")
	}
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		return failQuota(out, StatusUnconfigured, "node runtime not installed")
	}
	return runCLIQuotaProbe(ctx, "claude", "claude usage", 25*time.Second, nodeBin, []string{scriptPath, sdkPath}, buildClaudeProbeEnv(os.Environ()), ParseClaudeQuota)
}

// ProbeGoogleAIUltra checks whether Pi stores a google-ai-ultra OAuth entry.
// It inspects key existence only and never reads, decodes, or logs credential values.
func ProbeGoogleAIUltra(ctx context.Context) (out PlanQuota) {
	out, now := initProbe("google-ai-ultra")
	defer recoverProbePanic("google-ai-ultra", &out)
	for _, authPath := range piAuthPaths() {
		raw, err := os.ReadFile(authPath)
		if err != nil {
			continue
		}
		var entries map[string]json.RawMessage
		if json.Unmarshal(raw, &entries) != nil {
			continue
		}
		if _, ok := entries["google-ai-ultra"]; !ok {
			continue
		}
		out.Plan = "ultra-pi"
		out.Status = StatusOK
		out.EffectiveRemainingPct, out.EffectiveUsedPct = 100, 0
		out.CheckedAt = now
		out.LastOKAt = &now
		return out
	}
	return failQuota(out, StatusUnconfigured, "Pi google-ai-ultra credentials not found")
}

func piAuthPaths() []string {
	var paths []string
	seen := map[string]bool{}
	add := func(p string) {
		p = filepath.Clean(strings.TrimSpace(p))
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		paths = append(paths, p)
	}
	if dir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); dir != "" {
		add(filepath.Join(dir, "auth.json"))
	}
	home := strings.TrimSpace(os.Getenv("HOME"))
	if home == "" {
		if resolved, err := os.UserHomeDir(); err == nil {
			home = resolved
		}
	}
	if home != "" {
		add(filepath.Join(home, ".pi", "agent", "auth.json"))
	}
	return paths
}

// ProbeAllSubRunnerCLIs runs the local Pi, agy, codex, and claude quota probes in parallel with fault isolation.
func ProbeAllSubRunnerCLIs(ctx context.Context, scriptPath, sdkPath string) map[string]PlanQuota {
	probes := map[string]func() PlanQuota{
		"google":          func() PlanQuota { return ProbeAgy(ctx) },
		"google-ai-ultra": func() PlanQuota { return ProbeGoogleAIUltra(ctx) },
		"chatgpt":         func() PlanQuota { return ProbeCodex(ctx) },
		"claude":          func() PlanQuota { return ProbeClaude(ctx, scriptPath, sdkPath) },
	}
	results := make(map[string]PlanQuota, len(probes))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for pool, fn := range probes {
		wg.Add(1)
		go func(k string, run func() PlanQuota) {
			defer wg.Done()
			q := run()
			mu.Lock()
			results[k] = q
			mu.Unlock()
		}(pool, fn)
	}
	wg.Wait()
	for pool, q := range splitGoogleQuota(results["google"], time.Now()) {
		results[pool] = q
	}
	return results
}

func probeHTTPQuota(ctx context.Context, pool, endpoint, apiKey string, client *http.Client, parse func([]byte, time.Time) (*PlanQuota, error)) (out PlanQuota) {
	out, now := initProbe(pool)
	defer recoverProbePanic(pool, &out)
	key := normalizeBearerKey(apiKey)
	if key == "" {
		return failQuota(out, StatusUnconfigured, "")
	}
	raw, err := httpGetJSON(ctx, client, endpoint, key, 12*time.Second)
	if err != nil {
		return failQuota(out, StatusStale, err.Error())
	}
	parsed, err := parse(raw, now)
	if err != nil {
		return failQuota(out, StatusParseError, err.Error())
	}
	return *parsed
}

// ProbeMinimax queries the MiniMax token plan remains endpoint using an API key.
func ProbeMinimax(ctx context.Context, apiKey string, client *http.Client) PlanQuota {
	return probeHTTPQuota(ctx, "minimax", MinimaxUsageURL, apiKey, client, ParseMinimaxQuota)
}

// ProbeOpencodeGo queries the OpenCode Go usage endpoint using an API key.
func ProbeOpencodeGo(ctx context.Context, apiKey string, client *http.Client) PlanQuota {
	return probeHTTPQuota(ctx, "opencode-go", OpencodeGoUsageURL, apiKey, client, ParseOpencodeGoQuota)
}

// FetchSubRunnerUsage queries GET /v1/usage on pantheon-sub-runner.
func FetchSubRunnerUsage(ctx context.Context, baseURL, token string, client *http.Client) (map[string]PlanQuota, error) {
	if baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/"); baseURL == "" {
		return nil, nil
	}
	raw, err := httpGetJSON(ctx, client, baseURL+"/v1/usage", strings.TrimSpace(token), 35*time.Second)
	if err != nil {
		return nil, fmt.Errorf("sub-runner /v1/usage: %w", err)
	}
	var env struct {
		Quotas map[string]PlanQuota `json:"quotas"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode sub-runner /v1/usage: %w", err)
	}
	return env.Quotas, nil
}

func httpGetJSON(ctx context.Context, client *http.Client, url, bearerKey string, defaultTimeout time.Duration) ([]byte, error) {
	if client == nil {
		client = httpclient.New(defaultTimeout)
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
		return strings.TrimSpace(s[7:])
	}
	return s
}

func buildClaudeProbeEnv(base []string) []string {
	out := make([]string, 0, len(base)+3)
	for _, kv := range base {
		if k, _, _ := strings.Cut(kv, "="); k != "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC" && k != "CLAUDE_CODE_OAUTH_TOKEN" {
			out = append(out, kv)
		}
	}
	return append(out, "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "DISABLE_AUTOUPDATER=1")
}

func extractJSONBytes(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if idx := bytes.IndexByte(trimmed, '{'); idx > 0 {
		trimmed = trimmed[idx:]
	}
	if last := bytes.LastIndexByte(trimmed, '}'); last >= 0 && last+1 < len(trimmed) {
		trimmed = trimmed[:last+1]
	}
	return trimmed
}

func truncateErr(s string) string {
	if s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " ")); len(s) > 180 {
		return s[:180]
	}
	return s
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
