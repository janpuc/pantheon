package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/runtime"
)

const agentSubscriptionTimeout = 15 * time.Minute

// subscriptionAgentToolNote keeps CLI agents off their builtin tools, which only see an empty local cwd.
const subscriptionAgentToolNote = "Your own working directory is not the repository. The repository lives in a remote sandbox. Do all work through the Forge tools on the pantheon-codemode MCP server, such as list_files, read_file, search, write_file, edit_file, run, run_sensors and finish. Builtin shell and file tools cannot see or change the repository."

type journalAgentSession struct {
	journalAgentTurn
	ToolCount int `json:"tool_count,omitempty"`
}

func agentSessionStepName(attempt int) string {
	return fmt.Sprintf("agent_session_%d", attempt)
}

func (m *Manager) runAgentSubscription(runStep stepRunner, nextSeq func() int, in RunInput, h runtime.SandboxHandle, opts agenttools.Options, a *agentConversation, attempt int, priorUsage engine.CompletionUsage) (journalAgentTurn, error) {
	name := agentSessionStepName(attempt)
	seq := nextSeq()
	res, err := runStepJSON(runStep, name, func(ctx context.Context) (journalAgentSession, error) {
		if err := m.recordRunFork(ctx, in, "subscription", attempt, ""); err != nil {
			return journalAgentSession{}, err
		}
		var count atomic.Int32
		turn, err := m.trackAgentModel(ctx, in, seq, attempt, name, agentSubscriptionTimeout, priorUsage, func(turnCtx context.Context, onEvent func(engine.StreamEvent)) (engine.APIToolTurn, error) {
			adapterName, _, _ := engine.ResolveSubModel(in.Model)
			if m.Engines == nil {
				return engine.APIToolTurn{}, fmt.Errorf("Subscription adapter %s is not configured", adapterName)
			}
			adapter, err := m.Engines.Get(adapterName)
			if err != nil {
				return engine.APIToolTurn{}, err
			}
			endpoint, token, err := m.agentMCPCredentials(in.RunID, a.leaseEpoch)
			if err != nil {
				return engine.APIToolTurn{}, err
			}
			forAdapter := func(msg string) string { return redact.RedactText(strings.ReplaceAll(msg, token, "[REDACTED_TOKEN]")) }
			sessionCtx, cancel := context.WithCancel(turnCtx)
			defer cancel()
			opts.Session = sessionCtx
			var finishSummary atomic.Pointer[string]
			opts.GateRefused = func(_ context.Context, tool, args, refusal string, failed bool) {
				i := int(count.Add(1))
				_, done := m.beginAgentTool(ctx, in, seq+i, attempt, fmt.Sprintf("%s_tool_%d", name, i), tool, forAdapter(args))
				done(forAdapter(refusal), failed, false)
			}
			opts.Observe = func(obsCtx context.Context, tool, args string) (func(string, bool, bool), error) {
				var durable *brain.ToolCall
				var effect brain.ToolCallEffect
				if a.spine != nil {
					var beginErr error
					durable, effect, beginErr = a.spine.beginTool(obsCtx, "", tool, args)
					if beginErr != nil {
						return nil, beginErr
					}
				}
				i := int(count.Add(1))
				_, done := m.beginAgentTool(ctx, in, seq+i, attempt, fmt.Sprintf("%s_tool_%d", name, i), tool, forAdapter(args))
				return func(out string, failed, finished bool) {
					out = forAdapter(out)
					if durable != nil {
						if ferr := a.spine.finishTool(obsCtx, durable, effect, out, failed); ferr != nil && !errors.Is(ferr, brain.ErrLeaseLost) {
							m.Logger.Warn("finish durable tool call failed", "run_id", in.RunID, "tool", tool, "err", ferr)
						}
					}
					done(out, failed, finished)
					if finished {
						finishSummary.Store(&out)
					}
				}, nil
			}
			tools, err := agenttools.NewToolset(m.Runtime, h, opts)
			if err != nil {
				return engine.APIToolTurn{}, err
			}
			if _, loaded := m.agentMCP.active.LoadOrStore(in.RunID, agentMCPSession{ctx: sessionCtx, tools: tools, epoch: a.leaseEpoch}); loaded {
				return engine.APIToolTurn{}, fmt.Errorf("A subscription agent session is already active")
			}
			defer m.agentMCP.active.Delete(in.RunID)
			req := a.request(in)
			req.CompiledPacket, req.LocalSystemPrompt = a.Packet, ""
			req.UserPrompt, req.MaxSteps = subscriptionAgentToolNote+"\n\n"+a.Brief, agentTurnLimit(in)
			if n := len(req.History); n > 1 && req.History[n-1].Role == "user" {
				req.UserPrompt += "\n\n" + req.History[n-1].Content
				req.History = req.History[:n-1]
			}
			req.MCPServerURL, req.MCPToken = endpoint, token
			result, callErr := adapter.RunTurn(sessionCtx, req, func(ev engine.StreamEvent) {
				ev.Text, ev.Message = forAdapter(ev.Text), forAdapter(ev.Message)
				onEvent(ev)
			})
			var out engine.APIToolTurn
			if result != nil {
				out.Message = engine.Message{Role: "assistant", Content: forAdapter(result.Text)}
				out.FinishReason = result.FinishReason
				out.Usage = engine.CompletionUsage{InputTokens: result.InputTokens, CachedTokens: result.CachedTokens, OutputTokens: result.OutputTokens}
			}
			cancel()
			drainCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer stop()
			if err := tools.DrainMCP(drainCtx); err != nil {
				return out, &engine.EngineError{
					Code: engine.ErrCodeCleanupFailed, Summary: "Subscription agent cleanup failed.",
					Detail: fmt.Sprintf("Subscription agent tool did not stop after the session ended: %v", err), Cause: err,
				}
			}
			if callErr == nil {
				callErr = engine.ModelFinishRefusal(out.FinishReason)
			}
			if callErr != nil {
				if in.JournalVersion >= agentRecoveryJournalVersion && strings.Contains(callErr.Error(), "error_max_turns") {
					out.FinishReason = "max_turns"
				}
				failure := engine.ClassifyError(callErr, 0)
				failure.Summary, failure.Detail = forAdapter(failure.Summary), forAdapter(failure.Detail)
				return out, failure
			}
			if summary := finishSummary.Load(); summary != nil {
				out.Message = engine.Message{Role: "assistant", Content: firstNonEmpty(*summary, out.Message.Content, "Agent finished")}
			}
			if strings.TrimSpace(out.Message.Content) == "" {
				return out, workFailure(errors.New("Subscription model returned an empty response"))
			}
			return out, nil
		})
		return journalAgentSession{journalAgentTurn: turn, ToolCount: int(count.Load())}, err
	})
	for range res.ToolCount {
		nextSeq()
	}
	return res.journalAgentTurn, err
}
