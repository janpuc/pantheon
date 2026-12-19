package workflow

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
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
	epoch int64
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
	return agenttools.NewRunMCPHandlerWithSessions(func(id string) (*agenttools.RunMCPSession, bool) {
		if m.agentMCP == nil {
			return nil, false
		}
		inactiveCheck := func(ctx context.Context, token string) error {
			if m.Brain != nil && m.Brain.Store != nil {
				if ag, err := m.Brain.Store.GetAgent(ctx, id); err == nil && ag != nil &&
					agenttools.VerifyRunEpochToken(m.agentMCP.secret, id, ag.LeaseEpoch, token) {
					return nil
				}
			}
			if agenttools.VerifyRunEpochToken(m.agentMCP.secret, id, 0, token) || agenttools.VerifyRunToken(m.agentMCP.secret, id, token) {
				return nil
			}
			return fmt.Errorf("%w: MCP token rejected", brain.ErrLeaseLost)
		}
		val, ok := m.agentMCP.active.Load(id)
		if !ok {
			return &agenttools.RunMCPSession{Verify: inactiveCheck}, false
		}
		session := val.(agentMCPSession)
		if session.ctx.Err() != nil || session.tools == nil {
			return &agenttools.RunMCPSession{Verify: inactiveCheck}, false
		}
		selected := session
		return &agenttools.RunMCPSession{
			Tools: selected.tools,
			Verify: func(ctx context.Context, token string) error {
				if !m.verifyAgentMCPSessionToken(ctx, id, selected, token) {
					return fmt.Errorf("%w: MCP token or lease epoch rejected", brain.ErrLeaseLost)
				}
				return nil
			},
		}, true
	})
}

func (m *Manager) verifyAgentMCPSessionToken(ctx context.Context, id string, selected agentMCPSession, token string) bool {
	if m.agentMCP == nil || selected.ctx.Err() != nil || selected.tools == nil {
		return false
	}
	val, ok := m.agentMCP.active.Load(id)
	if !ok {
		return false
	}
	current, ok := val.(agentMCPSession)
	if !ok || current.epoch != selected.epoch || current.tools != selected.tools || current.ctx.Err() != nil {
		return false
	}
	if !agenttools.VerifyRunEpochToken(m.agentMCP.secret, id, selected.epoch, token) {
		return false
	}
	if m.Brain != nil && m.Brain.Store != nil {
		ag, err := m.Brain.Store.GetAgent(ctx, id)
		if err != nil || ag == nil || ag.LeaseEpoch != selected.epoch {
			return false
		}
	}
	return true
}

// verifyAgentMCPToken binds every MCP request to the active session epoch and, when a
// durable Agent row exists, to its current lease_epoch so reclaimed workers get 401.
func (m *Manager) verifyAgentMCPToken(ctx context.Context, id, token string) bool {
	if m.agentMCP == nil {
		return false
	}
	val, ok := m.agentMCP.active.Load(id)
	if !ok {
		return false
	}
	return m.verifyAgentMCPSessionToken(ctx, id, val.(agentMCPSession), token)
}

func (m *Manager) agentMCPCredentials(runID string, epoch int64) (string, string, error) {
	u, err := url.Parse(m.AgentMCPURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", fmt.Errorf("Internal MCP service URL is not configured")
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment = agenttools.RunMCPPathPrefix+runID, "", "", ""
	return u.String(), agenttools.RunEpochToken(m.agentMCP.secret, runID, epoch), nil
}

func (m *Manager) agentToolAllowsMCPRoute(ctx context.Context, in RunInput, route string) error {
	if in.MCPRoutePolicy != nil {
		if !in.MCPRoutePolicy.AllowsMCPRoute(route) {
			return agenttools.PolicyRefusal("MCP route %s is not allowed in Space %s. %s", route, in.ProjectID, allowedMCPRoutesClause(*in.MCPRoutePolicy))
		}
		return nil
	}
	return m.agentSpaceAllowsMCPRoute(ctx, in.ProjectID, route)
}

func (m *Manager) agentSpaceAllowsMCPRoute(ctx context.Context, spaceID, route string) error {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return nil
	}
	if m.Brain == nil || m.Brain.Store == nil {
		return agenttools.PolicyRefusal("MCP route %s is not allowed in Space %s because the Space policy is unavailable", route, spaceID)
	}
	project, err := m.Brain.Store.GetProject(ctx, spaceID)
	if errors.Is(err, sql.ErrNoRows) || project == nil {
		return agenttools.PolicyRefusal("MCP route %s is not allowed in Space %s because the Space does not exist", route, spaceID)
	}
	if err != nil {
		return err
	}
	if !project.Manifest.AllowsMCPRoute(route) {
		return agenttools.PolicyRefusal("MCP route %s is not allowed in Space %s. %s", route, spaceID, allowedMCPRoutesClause(project.Manifest))
	}
	return nil
}

func allowedMCPRoutesClause(manifest brain.ProjectManifest) string {
	if !manifest.MCPRoutesConfigured {
		return "This Space allows every connected MCP route"
	}
	if len(manifest.AllowedMCPRoutes) == 0 {
		return "This Space allows no MCP routes"
	}
	return "Allowed MCP routes in this Space: " + strings.Join(manifest.AllowedMCPRoutes, ", ")
}

func (m *Manager) agentToolOptions(in RunInput, h runtime.SandboxHandle, base string, a *agentConversation) agenttools.Options {
	opts := agenttools.Options{
		WorkDir: h.WorkDir, BaseCommit: base, PantheonGET: m.PantheonGET, CheckPublish: agentPublishCheck,
		AuthorizeCommand: func(ctx context.Context, cmd string) (context.Context, error) {
			return m.authorizeAgentCommand(ctx, in, cmd)
		},
		RunSensors: func(ctx context.Context) ([]brain.SensorVerdict, bool) {
			sensors := m.agentSensors(ctx, in.Sensors, h, base)
			verdicts, ok := skippedWorkerSensors(), true
			if len(sensors) > 0 {
				verdicts, ok = runtime.RunSensors(ctx, m.Runtime, h, sensors)
			}
			if rv, ran := m.checkedRulesVerdict(ctx, in.ProjectID, h, m.sandboxChangedPaths(ctx, h, base)); ran {
				verdicts = append(verdicts, rv)
				ok = ok && rv.Passed
			}
			return verdicts, ok
		},
		ForkAgent: func(ctx context.Context, spaceID, intent, model string) (string, error) {
			return m.forkAgent(ctx, in, spaceID, intent, model)
		},
	}
	if m.CodeMode != nil {
		opts.ExecCode = func(ctx context.Context, script string) (string, error) {
			if in.MCPRoutePolicy != nil {
				ctx = codemode.WithMCPRoutePolicy(ctx, in.MCPRoutePolicy)
			}
			res, err := m.CodeMode.ExecuteCode(ctx, codemode.ExecRequest{Code: script, ProjectID: in.ProjectID, RunID: in.RunID, Model: in.Model})
			if err != nil {
				return "", err
			}
			payload, err := json.Marshal(res)
			if err != nil {
				return "", err
			}
			return codemode.LimitModelToolResult(string(payload)), nil
		}
	}
	opts.AskAdvisor = func(ctx context.Context, kind, question, evidence string) (string, error) {
		return m.adviseAgent(ctx, in, a, kind, question, evidence)
	}
	opts.AskUser = func(ctx context.Context, question string, options []string, def string) (string, error) {
		return m.askUser(ctx, in, question, options, def)
	}
	opts.PublishPreview = func(ctx context.Context, req agenttools.PreviewRequest) (agenttools.PreviewResult, error) {
		return m.publishAgentPreview(ctx, in, h, req)
	}
	if m.AgentTelemetry != nil {
		servers := m.AgentTelemetry.Servers()
		if slices.Contains(servers, "prometheus") && m.agentToolAllowsMCPRoute(context.Background(), in, "prometheus") == nil {
			opts.QueryMetrics = func(ctx context.Context, query string) (string, error) {
				if err := m.agentToolAllowsMCPRoute(ctx, in, "prometheus"); err != nil {
					return "", err
				}
				return m.agentTelemetryQuery(ctx, "prometheus", []string{"execute_query", "query"}, []string{"query", "promql"}, query, 0)
			}
		}
		if slices.Contains(servers, "victoria-logs") && m.agentToolAllowsMCPRoute(context.Background(), in, "victoria-logs") == nil {
			opts.QueryLogs = func(ctx context.Context, query string, limit int) (string, error) {
				if err := m.agentToolAllowsMCPRoute(ctx, in, "victoria-logs"); err != nil {
					return "", err
				}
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
				if _, ok := props["start"]; ok {
					args["start"] = time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
				}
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

// agentSensors picks the sensors for the agent's run_sensors tool and for the
// final verification, so both run the same list. With a base commit the Go
// sensors are scoped to the change, see runtime.ScopeGoSensors.
func (m *Manager) agentSensors(ctx context.Context, sensors []brain.SensorSpec, h runtime.SandboxHandle, base string) []brain.SensorSpec {
	if len(sensors) > 0 {
		return sensors
	}
	// The workspace probe loads manifests. Include code and test names so it
	// can use the same filename-based sensor detection as bundle verification.
	files := make(map[string]string)
	var goPaths []string
	tracked, err := m.execWorkerGit(ctx, h, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err == nil {
		deleted := make(map[string]bool)
		if out, err := m.execWorkerGit(ctx, h, "ls-files", "-z", "--deleted"); err == nil {
			for path := range strings.SplitSeq(out, "\x00") {
				deleted[path] = true
			}
		}
		for path := range strings.SplitSeq(tracked, "\x00") {
			if path == "" || deleted[path] || forge.IsProcessFile(path) {
				continue
			}
			name := strings.ToLower(path)
			if strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".py") || path == "pytest.ini" {
				files[path] = "present"
			}
			if strings.HasSuffix(path, ".go") || path == "go.mod" || strings.HasSuffix(path, "/go.mod") {
				goPaths = append(goPaths, path)
			}
		}
	}
	detected := m.workerSensors(ctx, sensors, h, files)
	if base == "" || err != nil {
		return detected
	}
	changed, err := m.agentChangedPaths(ctx, h, base)
	if err != nil {
		return detected
	}
	return runtime.ScopeGoSensors(detected, changed, goPaths)
}

// agentChangedPaths lists the product paths that differ from base, including
// deletions and untracked files.
func (m *Manager) agentChangedPaths(ctx context.Context, h runtime.SandboxHandle, base string) ([]string, error) {
	diff, err := m.execWorkerGit(ctx, h, "diff", "--name-only", "-z", "--no-renames", base, "--")
	if err != nil {
		return nil, err
	}
	untracked, err := m.execWorkerGit(ctx, h, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	var paths []string
	for path := range strings.SplitSeq(diff+untracked, "\x00") {
		if path != "" && !forge.IsProcessFile(path) {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

func skippedWorkerSensors() []brain.SensorVerdict {
	return []brain.SensorVerdict{{Name: "auto", Status: "skipped", Reason: "No verification sensors matched the workspace."}}
}
