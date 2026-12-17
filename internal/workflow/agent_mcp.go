package workflow

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/runtime"
)

type agentMCPRegistry struct {
	secret []byte
	active sync.Map
}

type agentMCPSession struct {
	ctx   context.Context
	tools *agenttools.Toolset
}

func newAgentMCPRegistry(serverSecret string) *agentMCPRegistry {
	secret := []byte(serverSecret)
	if len(secret) == 0 {
		secret = make([]byte, 32)
		rand.Read(secret)
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte("pantheon-run-mcp"))
	return &agentMCPRegistry{secret: mac.Sum(nil)}
}

func (m *Manager) RunMCPHandler() http.Handler {
	return agenttools.NewRunMCPHandler(func(id string) (*agenttools.Toolset, bool) {
		val, ok := m.agentMCP.active.Load(id)
		if !ok {
			return nil, false
		}
		session := val.(agentMCPSession)
		return session.tools, session.ctx.Err() == nil
	}, func(id, token string) bool {
		return agenttools.VerifyRunToken(m.agentMCP.secret, id, token)
	})
}

func (m *Manager) agentMCPCredentials(runID string) (string, string, error) {
	u, err := url.Parse(m.AgentMCPURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", fmt.Errorf("Internal MCP service URL is not configured")
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment = agenttools.RunMCPPathPrefix+runID, "", "", ""
	return u.String(), agenttools.RunToken(m.agentMCP.secret, runID), nil
}

func (m *Manager) agentToolOptions(in RunInput, h runtime.SandboxHandle, base string) agenttools.Options {
	opts := agenttools.Options{
		WorkDir: h.WorkDir, BaseCommit: base, PantheonGET: m.PantheonGET,
		RunSensors: func(ctx context.Context) ([]brain.SensorVerdict, bool) {
			sensors := m.agentSensors(ctx, in.Sensors, h)
			if len(sensors) == 0 {
				return skippedWorkerSensors(), true
			}
			return runtime.RunSensors(ctx, m.Runtime, h, sensors)
		},
	}
	if m.AgentTelemetry != nil {
		servers := m.AgentTelemetry.Servers()
		if slices.Contains(servers, "prometheus") {
			opts.QueryMetrics = func(ctx context.Context, query string) (string, error) {
				return m.agentTelemetryQuery(ctx, "prometheus", []string{"execute_query", "query"}, []string{"query", "promql"}, query, 0)
			}
		}
		if slices.Contains(servers, "victoria-logs") {
			opts.QueryLogs = func(ctx context.Context, query string, limit int) (string, error) {
				return m.agentTelemetryQuery(ctx, "victoria-logs", []string{"query_logs", "query"}, []string{"query", "logsql"}, query, limit)
			}
		}
	}
	return opts
}

func (m *Manager) agentTelemetryQuery(ctx context.Context, route string, names, queryKeys []string, query string, limit int) (string, error) {
	tools, err := m.AgentTelemetry.ListTools(ctx, []string{route})
	if err != nil {
		return "", err
	}
	for _, name := range names {
		for _, tool := range tools {
			if tool.Server != route || tool.Name != name {
				continue
			}
			props, _ := tool.InputSchema["properties"].(map[string]any)
			for _, key := range queryKeys {
				if _, ok := props[key]; !ok {
					continue
				}
				args := map[string]any{key: query}
				if _, ok := props["limit"]; ok && limit > 0 {
					args["limit"] = limit
				}
				res, err := m.AgentTelemetry.CallTool(ctx, route, name, args)
				if err != nil {
					return "", err
				}
				if msg, ok := res.(string); ok {
					return msg, nil
				}
				data, err := json.Marshal(res)
				return string(data), err
			}
		}
	}
	return "", fmt.Errorf("No supported read-only query tool on MCP route %s", route)
}

func (m *Manager) workerSensors(ctx context.Context, sensors []brain.SensorSpec, h runtime.SandboxHandle, files map[string]string) []brain.SensorSpec {
	if len(sensors) > 0 {
		return sensors
	}
	return runtime.DetectWorkspaceAutoSensors(ctx, m.Runtime, h, files)
}

func (m *Manager) agentSensors(ctx context.Context, sensors []brain.SensorSpec, h runtime.SandboxHandle) []brain.SensorSpec {
	if len(sensors) > 0 {
		return sensors
	}
	// The workspace probe loads manifests. Include code and test names so it
	// can use the same filename-based sensor detection as bundle verification.
	files := make(map[string]string)
	tracked, err := m.execWorkerGit(ctx, h, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err == nil {
		for path := range strings.SplitSeq(tracked, "\x00") {
			name := strings.ToLower(path)
			if !forge.IsProcessFile(path) && (strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".py") || path == "pytest.ini") {
				files[path] = "present"
			}
		}
		if deleted, err := m.execWorkerGit(ctx, h, "ls-files", "-z", "--deleted"); err == nil {
			for path := range strings.SplitSeq(deleted, "\x00") {
				delete(files, path)
			}
		}
	}
	return m.workerSensors(ctx, sensors, h, files)
}

func skippedWorkerSensors() []brain.SensorVerdict {
	return []brain.SensorVerdict{{Name: "auto", Status: "skipped", Reason: "No verification sensors matched the workspace."}}
}
