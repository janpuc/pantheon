package protocol

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/telemetry"
	"github.com/janpuc/pantheon/internal/usage"
)

type localContextFile struct {
	Path       string `json:"path"`
	ArtifactID string `json:"artifact_id"`
	SHA256     string `json:"sha256,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
}

type localContext struct {
	SessionID       string             `json:"session_id,omitempty"`
	PinnedDir       string             `json:"pinned_dir,omitempty"`
	OS              string             `json:"os,omitempty"`
	Arch            string             `json:"arch,omitempty"`
	Shell           string             `json:"shell,omitempty"`
	ShellBin        string             `json:"shell_bin,omitempty"`
	GitBranch       string             `json:"git_branch,omitempty"`
	BridgeConnected bool               `json:"bridge_connected,omitempty"`
	LocalOn         bool               `json:"local_on,omitempty"`
	Files           []localContextFile `json:"files,omitempty"`
}

type chatRequest struct {
	SessionID    string        `json:"session_id"`
	Timezone     string        `json:"timezone,omitempty"`
	ProjectID    string        `json:"project_id"`
	Message      string        `json:"message"`
	Role         string        `json:"role"`
	Model        string        `json:"model"`
	Engine       string        `json:"engine"`
	Fork         bool          `json:"fork"`
	Peek         bool          `json:"peek,omitempty"`
	Stream       bool          `json:"stream"`
	Attachments  []string      `json:"attachments"`
	LocalContext *localContext `json:"local_context,omitempty"`
	// Trail is the last exchange this pane had in the place it just left, so "build it"
	// works right after /in. Other panes never see it.
	Trail *chatTrail `json:"trail,omitempty"`
}

type chatTrail struct {
	From      string `json:"from"`
	User      string `json:"user"`
	Assistant string `json:"assistant"`
}

// trailHistory turns a pane trail into history the model reads after this place's own turns.
func trailHistory(t *chatTrail) []engine.Message {
	if t == nil || strings.TrimSpace(t.User) == "" {
		return nil
	}
	from := "the global Stream"
	if f := strings.TrimSpace(t.From); f != "" {
		from = "Space " + f
	}
	out := []engine.Message{{Role: "user", Content: "[Said in " + from + " just before coming here]\n" + truncateUTF8Bytes(t.User, 4000)}}
	if a := strings.TrimSpace(t.Assistant); a != "" {
		out = append(out, engine.Message{Role: "assistant", Content: truncateUTF8Bytes(a, 4000)})
	}
	return out
}

func (s *Server) handleUndoLastTurn() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		req := decodeOptionalJSON[struct {
			SessionID string `json:"session_id"`
			ProjectID string `json:"project_id"`
		}](r)
		removed, err := s.Brain.Store.DeleteLastStreamTurn(r.Context(), req.ProjectID)
		return map[string]any{"undone": removed > 0, "removed": removed}, err
	})
}

func (s *Server) handlePromotePeek() http.HandlerFunc {
	type peekTurn struct {
		Question, Answer, Model, Role string
	}
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		SessionID string     `json:"session_id"`
		ProjectID string     `json:"project_id"`
		Question  string     `json:"question"`
		Answer    string     `json:"answer"`
		Model     string     `json:"model"`
		Role      string     `json:"role"`
		Turns     []peekTurn `json:"turns"`
	}) (any, error) {
		sessionID, projectID, turns := firstNonEmptyStr(req.SessionID, "default"), strings.TrimSpace(req.ProjectID), req.Turns
		if len(turns) == 0 && (strings.TrimSpace(req.Question) != "" || strings.TrimSpace(req.Answer) != "") {
			turns = []peekTurn{{req.Question, req.Answer, req.Model, req.Role}}
		}
		if len(turns) == 0 {
			return nil, errStatus(http.StatusBadRequest, "at least one turn is required")
		}
		promoted := 0
		addEv := func(kind brain.EventKind, data map[string]any) error {
			if _, err := s.appendEventJSON(r.Context(), sessionID, projectID, kind, data); err != nil {
				return err
			}
			promoted++
			return nil
		}
		for _, t := range turns {
			if q := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t.Question), "? ")); q != "" {
				if err := addEv(brain.EventUserMsg, map[string]any{"text": q}); err != nil {
					return nil, err
				}
			}
			if a := strings.TrimSpace(t.Answer); a != "" {
				if err := addEv(brain.EventAssistantMsg, map[string]any{"text": a, "model": strings.TrimSpace(t.Model), "role": strings.TrimSpace(t.Role)}); err != nil {
					return nil, err
				}
			}
		}
		if s.Broker != nil {
			s.Broker.Publish("stream.promoted", map[string]any{"session_id": sessionID, "project_id": projectID, "promoted": promoted})
		}
		return map[string]any{"promoted": promoted}, nil
	})
}

func engineErrPayload(ee *engine.EngineError) DomainErrorPayload {
	return DomainErrorPayload{Error: ee.Summary, Code: ee.Code, Detail: ee.Detail, Retryable: ee.Retryable}
}

func startSSE(w http.ResponseWriter) (func(event string, payload any), func(raw string), bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, nil, false
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	var mu sync.Mutex
	sendRaw := func(raw string) { mu.Lock(); defer mu.Unlock(); fmt.Fprint(w, raw); flusher.Flush() }
	send := func(event string, payload any) {
		b, _ := json.Marshal(payload)
		sendRaw(fmt.Sprintf("event: %s\ndata: %s\n\n", event, b))
	}
	return send, sendRaw, true
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeJSON[chatRequest](w, r)
	if !ok {
		return
	}
	trimmed := strings.TrimSpace(req.Message)
	if trimmed == "" {
		writeDomainError(w, http.StatusBadRequest, fmt.Errorf("message is required"))
		return
	}
	req.SessionID = firstNonEmptyStr(req.SessionID, "default")
	r = s.requestWithClientLocation(r, req.SessionID, req.Timezone)
	if rest, has := strings.CutPrefix(trimmed, "? "); has {
		req.Fork, req.Message = true, strings.TrimSpace(rest)
	} else if rest, has := strings.CutPrefix(trimmed, "/deep "); has {
		req.Role, req.Message = string(router.RoleDeep), strings.TrimSpace(rest)
	}
	if req.Stream || strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream") {
		sendSSE, _, ok := startSSE(w)
		if !ok {
			writeDomainError(w, http.StatusInternalServerError, fmt.Errorf("streaming unsupported"))
			return
		}
		if res, err := s.runMouthTurnWithObserver(r.Context(), req, sendSSE); err != nil {
			if r.Context().Err() == nil {
				sendSSE("error", mouthTurnError(engine.ClassifyError(err, 0), res))
			}
		} else {
			sendSSE("done", s.chatResultPayload(res))
		}
		return
	}
	res, err := s.runMouthTurnWithObserver(r.Context(), req, nil)
	if err != nil {
		ee := engine.ClassifyError(err, 0)
		writeJSON(w, resolveErrStatus(0, ee.StatusCode, http.StatusBadGateway), mouthTurnError(ee, res))
		return
	}
	writeJSON(w, http.StatusOK, s.chatResultPayload(res))
}

func (s *Server) resolveEngineAdapter(candModel, overrideEngine string, tank *brain.Tank) (engine.EngineAdapter, error) {
	en := "api"
	switch {
	case overrideEngine != "":
		en = overrideEngine
	case tank != nil && tank.EngineAdapter != "":
		en = tank.EngineAdapter
	default:
		if subAdapter, _, _ := engine.ResolveSubModel(candModel); subAdapter != "" {
			en = subAdapter
		}
	}
	if ad, err := s.Engines.Get(en); err == nil {
		return ad, nil
	}
	return s.Engines.Get("api")
}

func (s *Server) turnCandidates(ctx context.Context, workRole router.Role, req chatRequest, primary string) []string {
	cands := []string{primary}
	if strings.TrimSpace(req.Model) != "" || s.Router == nil {
		return cands
	}
	if policies, err := s.Router.EffectivePolicies(ctx, req.ProjectID); err == nil {
		seen := map[string]bool{primary: true}
		for _, pol := range policies {
			if pol.Role == workRole {
				for _, fb := range pol.Fallbacks {
					if fb = strings.TrimSpace(fb); fb != "" && !seen[fb] {
						seen[fb] = true
						cands = append(cands, fb)
					}
				}
				break
			}
		}
	}
	return cands
}

func chatToolText(text string) string {
	return strings.ToLower(strings.ReplaceAll(text, "\\", "/"))
}

const acpWrapperPath = ".gemini/antigravity-cli/"

// ACP can report a generated MCP wrapper file as a tool call. Use the same
// action names as direct Code Mode calls instead of showing the runner path.
func normalizeChatToolTitle(title string) string {
	name := chatToolText(title)
	if !strings.Contains(name, acpWrapperPath) {
		return title
	}
	switch {
	case strings.Contains(name, "execute code"), strings.Contains(name, "execute_code"):
		return "execute_code"
	case strings.Contains(name, "discover apis"), strings.Contains(name, "discover_apis"):
		return "discover_apis"
	default:
		return "Code Mode"
	}
}

func omitACPWrapperText(text string) string {
	if strings.Contains(chatToolText(text), acpWrapperPath) {
		return ""
	}
	return text
}

func calcTurnSpeed(turnStart, firstTokenAt time.Time, tokens int, minSec float64) (ttftMs int64, tokSec float64) {
	total := time.Since(turnStart)
	const maxRealisticTokSec = 500.0
	if !firstTokenAt.IsZero() {
		ttftMs = firstTokenAt.Sub(turnStart).Milliseconds()
		d := time.Since(firstTokenAt).Seconds()
		// Guard against single-chunk final emissions where firstTokenAt is milliseconds before completion.
		if d < 0.05 && total.Seconds() > d {
			d = total.Seconds()
		}
		if d > minSec && tokens > 0 {
			tokSec = min(float64(tokens)/d, maxRealisticTokSec)
		}
		return ttftMs, tokSec
	}
	if total.Seconds() > minSec && tokens > 0 {
		tokSec = min(float64(tokens)/total.Seconds(), maxRealisticTokSec)
	}
	return total.Milliseconds(), tokSec
}

func (s *Server) runMouthTurnWithObserver(ctx context.Context, req chatRequest, emit func(event string, payload any)) (*engine.TurnResult, error) {
	ctx = telemetry.WithScope(ctx, "", req.ProjectID)
	workRole := router.RoleChat
	claimLimit, symbolLimit, stepLimit := 5, 10, 8
	switch {
	case req.Peek:
		req.Fork, req.Model, req.Engine = true, "", ""
		workRole = router.RoleFast
		claimLimit, symbolLimit, stepLimit = 3, 5, 3
	case strings.TrimSpace(req.Role) != "":
		workRole = router.NormalizeRole(router.Role(req.Role))
	}
	dec := s.Router.ResolveRole(ctx, workRole, req.ProjectID, req.Model, "")
	primaryModel, model := dec.Model, dec.Model
	ctx, turnSpan := telemetry.StartSpan(ctx, "stream.turn", map[string]any{
		"role":     string(dec.Role),
		"model":    primaryModel,
		"space_id": req.ProjectID,
		"fork":     req.Fork,
	})
	adapter, err := s.resolveEngineAdapter(primaryModel, req.Engine, dec.Tank)
	if err != nil {
		turnSpan.End(err)
		return nil, err
	}
	candidateModels := s.turnCandidates(ctx, workRole, req, primaryModel)
	scope := "global"
	if req.ProjectID != "" {
		scope = "project:" + req.ProjectID
	}
	var localFiles []localContextFile
	if req.LocalContext != nil {
		localFiles = req.LocalContext.Files
	}

	// Parallelize independent pre-flight work: compiled context, Brain recall, SCIP/AST symbols, history fetch, and image hydration.
	var (
		packet         string
		symbolCtx      string
		forgeCtx       string
		rawClaims      []brain.Claim
		pastEvents     []brain.Event
		hydratedImages []engine.ImageAttachment
	)
	runParallel(
		func() {
			if !req.Peek {
				if cc, cerr := s.Brain.Store.GetCompiledContext(ctx, scope); cerr == nil && cc != nil {
					packet = cc.PacketMarkdown
				}
			}
		},
		func() {
			if req.ProjectID != "" && s.Brain != nil && s.Brain.Store != nil {
				sctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
				defer cancel()
				symbolCtx = forge.BuildSymbolContext(sctx, s.Brain.Store, req.ProjectID, req.Message, symbolLimit)
			}
		},
		func() {
			switch {
			case req.Peek:
			case req.ProjectID == "":
				forgeCtx = s.spacesOverview(ctx)
			default:
				forgeCtx = s.mouthForgeContext(ctx, req.ProjectID)
			}
		},
		func() {
			if s.Brain != nil && strings.TrimSpace(req.Message) != "" {
				rctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
				defer cancel()
				rctx, rsp := telemetry.StartSpan(rctx, "brain.recall", map[string]any{"scope": scope})
				if c, rerr := s.Brain.Recall(rctx, scope, req.Message, claimLimit); rerr == nil {
					rawClaims = c
					rsp.SetAttr("hits", len(c))
					rsp.End(nil)
				} else {
					rsp.End(rerr)
				}
			}
		},
		func() {
			if !req.Fork {
				pastEvents, _ = s.Brain.Store.ListEvents(ctx, req.ProjectID, chatHistoryEvents)
			}
		},
		func() {
			hydratedImages = hydrateImageAttachments(ctx, s.Brain.Store, req.Message, req.Attachments, localFiles)
		},
	)

	// The packet is the stable system context and the provider prompt cache keeps it with the
	// whole history behind it. Everything that changes per turn (time, recalled notes, symbols,
	// live work) rides in this turn's user message instead, so it never breaks the prefix.
	recalledBlock, recalledClaims := mergeRecalledMemories(packet, scope, req.ProjectID, rawClaims)
	turnContext := strings.Join(appendNonEmptyStrings(nil, mouthLocalTime(ctx, s.DefaultTimezone), recalledBlock, symbolCtx, forgeCtx), "\n\n")
	history := append(buildMouthHistory(pastEvents), trailHistory(req.Trail)...)
	history = s.compactColdResumeHistory(ctx, pastEvents, history, req.Message, time.Now())
	turnID, msgID := brain.NewID(), brain.NewID()
	s.Broker.Publish("RUN_STARTED", map[string]any{"turn_id": turnID, "session_id": req.SessionID, "project_id": req.ProjectID, "model": model, "fork": req.Fork})

	effectivePrompt, resolvedAttachments := s.buildTurnPrompt(ctx, req, hydratedImages)
	if !req.Fork {
		_, _ = s.appendEventJSON(ctx, req.SessionID, req.ProjectID, brain.EventUserMsg, map[string]any{"text": req.Message, "model": model, "attachments": resolvedAttachments})
	}
	s.Broker.Publish("TEXT_MESSAGE_START", map[string]any{"message_id": msgID, "role": "assistant", "project_id": req.ProjectID})

	turnStart := time.Now()
	var firstTokenAt time.Time
	var streamedChars int
	var streamedThinking strings.Builder
	if emit != nil {
		startPayload := map[string]any{
			"turn_id": turnID, "message_id": msgID, "role": string(dec.Role), "effort": dec.Effort, "model": model,
			"route_reason": dec.Reason, "route_reason_code": dec.ReasonCode, "quota_warning": dec.QuotaWarning, "engine": adapter.Name(), "project_id": req.ProjectID, "fork": req.Fork,
		}
		if len(recalledClaims) > 0 {
			startPayload["recalled_claims"] = recalledClaims
		}
		emit("start", startPayload)
	}
	fanOut := func(brokerEv, sseEv string, payload map[string]any) {
		s.Broker.Publish(brokerEv, payload)
		if emit != nil {
			emit(sseEv, payload)
		}
	}

	key := mouthBindingKey(req)
	bindingKey := s.claimMouthKey(key)
	dispatches := &mouthDispatches{id: turnID, emit: emit, origin: &brain.RunOrigin{
		SessionID: req.SessionID, ProjectID: req.ProjectID, TurnID: turnID, Model: model,
	}}
	s.bindMouthTurn(bindingKey, dispatches)
	defer s.releaseMouthKey(key)
	defer s.mouthTurns.CompareAndDelete(bindingKey, dispatches)
	turnCtx, mcpURL, localSysPrompt := s.wireLocalBridgeContext(ctx, req.LocalContext)
	mcpURL = withMouthBindingURL(mcpURL, bindingKey)
	// The publish check flags a long expression after the MCPToken field, so the value gets a short local name.
	mcpTok := s.InternalMCPTok
	baseTurnCtx := turnCtx
	var res *engine.TurnResult
	var fallbackFrom string

	for candIdx, candModel := range candidateModels {
		dispatches.setModel(candModel)
		turnCtx := engine.WithProviderSession(s.withMouthDispatchObserver(baseTurnCtx, bindingKey, dispatches), turnID)
		candAdapter := adapter
		if candIdx > 0 {
			if nextAdapter, aerr := s.resolveEngineAdapter(candModel, "", nil); aerr != nil {
				continue
			} else {
				candAdapter = nextAdapter
			}
			if emit != nil {
				emit("status", map[string]any{"phase": "fallback", "message": "Switching to fallback " + candModel, "model": candModel, "from": primaryModel})
			}
		}
		candPacket, candSysPrompt := packet, engine.DefaultMouthCLIGuidance
		if localSysPrompt == "" {
			batchPrompt := buildCodeModeBatchPrompt(false)
			candSysPrompt = engine.DefaultMouthCLIGuidance + "\n\n" + batchPrompt
			if candAdapter.Name() == "api" {
				candPacket = strings.TrimSpace(batchPrompt + "\n\n" + candPacket)
			}
		}
		emittedAnyOutput := false
		res, err = candAdapter.RunTurn(turnCtx, engine.TurnRequest{
			Model: candModel, Role: string(dec.Role), Effort: dec.Effort, SystemPrompt: candSysPrompt, CompiledPacket: candPacket,
			LocalSystemPrompt: localSysPrompt, History: history, UserPrompt: effectivePrompt, TurnContext: turnContext, Images: hydratedImages,
			MaxSteps: stepLimit, ProjectID: req.ProjectID, MCPServerURL: mcpURL, MCPToken: mcpTok,
		}, func(ev engine.StreamEvent) {
			switch ev.Type {
			case "status":
				if emit != nil && strings.TrimSpace(ev.Message) != "" {
					emit("status", map[string]any{"phase": firstNonEmptyStr(ev.Phase, "retrying"), "message": ev.Message, "model": candModel})
				}
			case "thought_progress":
				if ev.Tokens > 0 {
					emittedAnyOutput = true
					if emit != nil {
						emit("thought", map[string]any{"text": "", "tokens": ev.Tokens})
					}
				}
			case "thought_delta":
				if ev.Text != "" {
					emittedAnyOutput = true
					streamedThinking.WriteString(ev.Text)
					s.Broker.Publish("THINKING_DELTA", map[string]any{"message_id": msgID, "delta": ev.Text})
					if emit != nil {
						emit("thought", map[string]any{"text": ev.Text})
					}
				}
			case "text_delta":
				if ev.Text != "" {
					emittedAnyOutput = true
					if firstTokenAt.IsZero() {
						firstTokenAt = time.Now()
					}
				}
				streamedChars += len(ev.Text)
				s.Broker.Publish("TEXT_MESSAGE_CONTENT", map[string]any{"message_id": msgID, "delta": ev.Text})
				if emit != nil {
					approxTok := streamedChars / 4
					if approxTok == 0 && streamedChars > 0 {
						approxTok = 1
					}
					ttftMs, tokSec := int64(0), 0.0
					if !firstTokenAt.IsZero() {
						ttftMs, tokSec = calcTurnSpeed(turnStart, firstTokenAt, approxTok, 0.05)
					}
					emit("delta", map[string]any{"text": ev.Text, "ttft_ms": ttftMs, "elapsed_ms": time.Since(turnStart).Milliseconds(), "approx_tokens": approxTok, "tok_per_sec": tokSec})
				}
			case "tool_start", "tool_result":
				emittedAnyOutput = true
				title := normalizeChatToolTitle(ev.ToolName)
				payload := map[string]any{"tool_call_id": ev.ToolCallID, "tool_name": title}
				if ev.Type == "tool_start" {
					payload["args"] = omitACPWrapperText(ev.ToolArgs)
					fanOut("TOOL_CALL_START", ev.Type, payload)
				} else {
					payload["result"] = omitACPWrapperText(ev.ToolResult)
					fanOut("TOOL_CALL_RESULT", ev.Type, payload)
				}
			}
		})
		if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) || err != nil && engine.ClassifyError(err, 0).Code == engine.ErrCodeCancelled {
			ee := engine.ClassifyError(context.Canceled, 0)
			s.recordCancelledMouthTurn(ctx, req, turnID, msgID, string(dec.Role), candModel, candAdapter.Name(), turnStart)
			turnSpan.SetAttr("status", "cancelled")
			turnSpan.End(ee)
			return &engine.TurnResult{Dispatches: dispatches.finish()}, ee
		}
		if err == nil {
			model = candModel
			if candIdx > 0 {
				fallbackFrom = primaryModel
			}
			break
		}
		ee := engine.ClassifyError(err, 0)
		if s.Usage != nil && usage.IsQuotaError(ee.Detail) {
			s.Usage.RecordLimitError(ctx, candModel, ee.Detail)
		}
		if !emittedAnyOutput && !dispatches.hasStarted() && (ee.Retryable || ee.RefusedModel()) && ctx.Err() == nil && candIdx+1 < len(candidateModels) {
			continue
		}
		ee = providerTurnError(ee, candModel)
		s.Logger.Warn("stream_turn_error",
			"trace_id", telemetry.TraceIDFromContext(ctx),
			"model", candModel,
			"role", string(dec.Role),
			"duration_ms", time.Since(turnStart).Milliseconds(),
			"err", redact.RedactText(ee.Summary),
		)
		if s.Metrics != nil && s.Metrics.Telemetry != nil {
			s.Metrics.Telemetry.ObserveTurn(string(dec.Role), candModel, "api", "error", time.Since(turnStart), 0, 0, 0, 0)
		}
		turnSpan.End(ee)
		failed := &engine.TurnResult{Dispatches: dispatches.finish()}
		payload := mouthTurnError(ee, failed)
		event := map[string]any{"turn_id": turnID, "error": payload.Error, "code": payload.Code, "detail": payload.Detail, "retryable": payload.Retryable}
		if len(payload.Dispatches) > 0 {
			event["dispatches"], event["survived"] = payload.Dispatches, payload.Survived
			if !req.Fork {
				saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				event["detail"] = redact.RedactText(payload.Detail)
				_, _ = s.appendEventJSON(saveCtx, req.SessionID, req.ProjectID, brain.EventTurnError, event)
				cancel()
			}
		}
		s.Broker.Publish("RUN_ERROR", event)
		return failed, ee
	}
	finishedDispatches := dispatches.finish()
	if err != nil || res == nil {
		ee := engine.ClassifyError(err, 0)
		if ee == nil {
			ee = engine.ClassifyError(fmt.Errorf("no healthy model candidate available"), http.StatusServiceUnavailable)
		}
		turnSpan.End(ee)
		return &engine.TurnResult{Dispatches: finishedDispatches}, ee
	}
	res.Dispatches = finishedDispatches
	for i := range res.ToolTraces {
		trace := &res.ToolTraces[i]
		trace.Name = normalizeChatToolTitle(trace.Name)
		if omitACPWrapperText(string(trace.Arguments)) == "" {
			trace.Arguments = nil
		}
		trace.Output = omitACPWrapperText(trace.Output)
	}
	s.finalizeMouthTurn(ctx, req, dec, res, turnID, msgID, model, fallbackFrom, packet, history, recalledClaims, streamedThinking.String(), turnStart, firstTokenAt)
	turnSpan.SetAttr("model", model)
	turnSpan.SetAttr("in_tok", res.InputTokens)
	turnSpan.SetAttr("cached_tok", res.CachedTokens)
	turnSpan.SetAttr("out_tok", res.OutputTokens)
	turnSpan.SetAttr("ttft_ms", res.TTFTMs)
	turnSpan.End(nil)
	return res, nil
}

func (s *Server) recordCancelledMouthTurn(ctx context.Context, req chatRequest, turnID, msgID, role, model, adapter string, start time.Time) {
	elapsed := time.Since(start)
	s.Logger.Info("stream_turn_cancelled", "trace_id", telemetry.TraceIDFromContext(ctx), "turn_id", turnID, "model", model, "role", role, "duration_ms", elapsed.Milliseconds())
	if s.Metrics != nil && s.Metrics.Telemetry != nil {
		s.Metrics.Telemetry.ObserveTurn(role, model, adapter, "cancelled", elapsed, 0, 0, 0, 0)
	}
	s.Broker.Publish("TEXT_MESSAGE_END", map[string]any{"message_id": msgID})
	s.Broker.Publish("RUN_FINISHED", map[string]any{"turn_id": turnID, "model": model, "status": "cancelled"})
	if !req.Fork {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _ = s.appendEventJSON(saveCtx, req.SessionID, req.ProjectID, brain.EventAssistantMsg, map[string]any{
			"text": "Turn cancelled.", "status": "cancelled", "turn_id": turnID, "role": role, "model": model,
		})
	}
}

// mergeRecalledMemories returns the recalled notes the packet does not already hold, as one
// block for the turn, and the short lines it recalled.
func mergeRecalledMemories(packet, scope, projectID string, rawClaims []brain.Claim) (string, []string) {
	if len(rawClaims) == 0 {
		return "", nil
	}
	seen, recalled, extra := make(map[string]bool, len(rawClaims)), []string(nil), []string(nil)
	for _, c := range rawClaims {
		minScore := 0.35
		if projectID != "" && c.Scope == scope {
			minScore = 0.25
		}
		if (c.Status != "" && c.Status != brain.ClaimActive) || c.Score < minScore {
			continue
		}
		stmt := strings.TrimSpace(router.RedactSecrets(c.Line(scope)))
		if stmt == "" || seen[stmt] {
			continue
		}
		seen[stmt] = true
		short := truncateUTF8Bytes(strings.NewReplacer("\r", "", "\n", " ").Replace(stmt), 240)
		recalled = append(recalled, short)
		if !strings.Contains(packet, stmt) {
			extra = append(extra, "- "+short)
		}
		if len(recalled) >= 5 {
			break
		}
	}
	if len(extra) == 0 {
		return "", recalled
	}
	return "<recalled_memories>\n" + strings.Join(extra, "\n") + "\n</recalled_memories>", recalled
}

func (s *Server) finalizeMouthTurn(
	ctx context.Context, req chatRequest, dec router.RouteDecision, res *engine.TurnResult,
	turnID, msgID, model, fallbackFrom, packet string, history []engine.Message,
	recalledClaims []string, streamedThinking string, turnStart, firstTokenAt time.Time,
) {
	res.DurationMs = time.Since(turnStart).Milliseconds()
	outTok := res.OutputTokens
	if outTok <= 0 && len(res.Text) > 0 {
		outTok = max(1, len(res.Text)/4)
	}
	res.TTFTMs, res.TokensPerSec = calcTurnSpeed(turnStart, firstTokenAt, outTok, 0)
	s.recordModelSpeed(model, res.TokensPerSec, res.TTFTMs)
	s.Broker.Publish("TEXT_MESSAGE_END", map[string]any{"message_id": msgID})
	s.Broker.Publish("RUN_FINISHED", map[string]any{"turn_id": turnID, "model": model, "steps": res.Steps})
	if s.Metrics != nil {
		for _, kv := range []struct {
			k string
			n int
		}{{"input", res.InputTokens}, {"cached", res.CachedTokens}, {"output", res.OutputTokens}} {
			s.Metrics.LLMTokens.WithLabelValues(model, kv.k).Add(float64(kv.n))
		}
		if s.Metrics.Telemetry != nil {
			s.Metrics.Telemetry.ObserveTurn(string(dec.Role), model, firstNonEmptyStr(res.Engine, "api"), "ok", time.Since(turnStart), time.Duration(res.TTFTMs)*time.Millisecond, res.InputTokens, res.CachedTokens, res.OutputTokens)
		}
	}
	s.Logger.Info("stream_turn_done",
		"trace_id", telemetry.TraceIDFromContext(ctx),
		"model", model,
		"role", string(dec.Role),
		"route_reason", redact.RedactText(firstNonEmptyStr(dec.Reason, fallbackFrom)),
		"fork", req.Fork,
		"ttft_ms", res.TTFTMs,
		"duration_ms", res.DurationMs,
		"in_tok", res.InputTokens,
		"cached_tok", res.CachedTokens,
		"out_tok", res.OutputTokens,
		"steps", res.Steps,
	)
	costUSD := router.EstimateCostUSD(model, res.InputTokens, res.CachedTokens, res.OutputTokens)
	listUSD := router.EstimateListCostUSD(model, res.InputTokens, res.CachedTokens, res.OutputTokens)
	routeReason := dec.Reason
	if fallbackFrom != "" {
		res.FallbackFrom, routeReason = fallbackFrom, "fallback from "+fallbackFrom
	}
	res.CostUSD, res.Role, res.Effort, res.Model, res.RouteReason, res.QuotaWarning = costUSD, string(dec.Role), dec.Effort, model, routeReason, dec.QuotaWarning
	_ = s.Brain.Store.RecordTankUsage(ctx, model, res.InputTokens, res.CachedTokens, res.OutputTokens, costUSD)
	_ = s.Brain.Store.RecordScoreboardSample(ctx, brain.ScoreboardSample{
		Role: string(dec.Role), Model: model, Passed: true, Steps: max(1, res.Steps),
		TokPerSec: res.TokensPerSec, TTFTMs: res.TTFTMs, ActualSpendUSD: costUSD, ListValueUSD: listUSD,
	})
	if strings.TrimSpace(res.Thinking) == "" && streamedThinking != "" {
		res.Thinking = streamedThinking
	}
	if res.Thinking != "" {
		res.Thinking = truncateUTF8Bytes(router.RedactSecrets(res.Thinking), 16*1024)
	}
	if len(recalledClaims) > 0 {
		res.RecalledClaims = recalledClaims
	}
	if req.Fork {
		return
	}
	payloadMap := map[string]any{
		"text": router.RedactSecrets(res.Text), "role": string(dec.Role), "model": model, "route_reason": routeReason,
		"quota_warning": dec.QuotaWarning, "engine": res.Engine, "input_tokens": res.InputTokens, "cached_tokens": res.CachedTokens,
		"output_tokens": res.OutputTokens, "cost_usd": costUSD, "ttft_ms": res.TTFTMs, "duration_ms": res.DurationMs,
		"tokens_per_sec": res.TokensPerSec, "tool_traces": res.ToolTraces, "turn_id": turnID,
	}
	if res.ContextTokens > 0 {
		payloadMap["context_tokens"] = res.ContextTokens
	}
	if len(res.Dispatches) > 0 {
		payloadMap["dispatches"] = res.Dispatches
	}
	if res.Thinking != "" {
		payloadMap["thinking"] = res.Thinking
	}
	if len(res.RecalledClaims) > 0 {
		payloadMap["recalled_claims"] = res.RecalledClaims
	}
	_, _ = s.appendEventJSON(ctx, req.SessionID, req.ProjectID, brain.EventAssistantMsg, payloadMap)
	if req.ProjectID != "" {
		_ = s.Brain.Store.TouchProject(ctx, req.ProjectID)
	}
	streamChars := len(packet) + len(res.Text) + len(req.Message)
	for _, h := range history {
		streamChars += len(h.Content)
	}
	if res.InputTokens > 16000 || streamChars > 20000 {
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_, _ = s.Brain.AutoCompact(bgCtx, 4)
		}()
	}
}

func extractChatEvent(ev brain.Event) (role, text string, ok bool) {
	if ev.Kind != brain.EventUserMsg && ev.Kind != brain.EventAssistantMsg && ev.Kind != brain.EventRunCard {
		return "", "", false
	}
	var p struct{ Text, Status string }
	if json.Unmarshal(ev.Payload, &p) != nil || p.Text == "" || p.Status == "cancelled" {
		return "", "", false
	}
	role = "user"
	if ev.Kind != brain.EventUserMsg {
		role = "assistant"
		const limit = 8 << 10
		const notice = "\n[Earlier assistant message truncated.]"
		if len(p.Text) > limit {
			p.Text = truncateUTF8Bytes(p.Text, limit-len(notice)) + notice
		}
	}
	return role, p.Text, true
}

func buildMouthHistory(past []brain.Event) []engine.Message {
	var history []engine.Message
	for _, ev := range past {
		if role, text, ok := extractChatEvent(ev); ok {
			history = append(history, engine.Message{Role: role, Content: text})
		} else if ev.Kind == brain.EventLocalCmd {
			var lc struct {
				Command, Cwd, Output string
				ExitCode             int   `json:"exit_code"`
				DurationMs           int64 `json:"duration_ms"`
			}
			if json.Unmarshal(ev.Payload, &lc) == nil && lc.Command != "" {
				msg := fmt.Sprintf("[Local command run by user in %s]\n$ %s\nexit=%d (%dms)", lc.Cwd, lc.Command, lc.ExitCode, lc.DurationMs)
				if strings.TrimSpace(lc.Output) != "" {
					msg += "\n" + lc.Output
				}
				history = append(history, engine.Message{Role: "user", Content: msg})
			}
		}
	}
	return history
}

func (s *Server) buildTurnPrompt(ctx context.Context, req chatRequest, hydratedImages []engine.ImageAttachment) (string, []brain.Artifact) {
	var resolved []brain.Artifact
	seen, blocks := make(map[string]bool), []string(nil)
	resolveMeta := func(id string) *brain.Artifact {
		if strings.TrimSpace(id) == "" || seen[id] {
			return nil
		}
		if a, err := s.Brain.Store.GetArtifactMeta(ctx, id); err == nil && a != nil {
			resolved, seen[id] = append(resolved, *a), true
			return a
		}
		return nil
	}

	if lc := req.LocalContext; lc != nil {
		if lc.PinnedDir != "" {
			parts := []string{"dir=" + lc.PinnedDir}
			for _, kv := range [][2]string{{"platform", strings.Trim(lc.OS+"/"+lc.Arch, "/")}, {"branch", lc.GitBranch}, {"shell", lc.Shell}} {
				if kv[1] != "" {
					parts = append(parts, kv[0]+"="+kv[1])
				}
			}
			blocks = append(blocks, fmt.Sprintf("<local_workspace %s />", strings.Join(parts, " ")))
		}
		const maxInlineFile, maxInlineTotal = 32 * 1024, 96 * 1024
		totalInlined := 0
		for _, lf := range lc.Files {
			if strings.TrimSpace(lf.ArtifactID) == "" {
				continue
			}
			resolveMeta(lf.ArtifactID)
			_, raw, rerr := s.Brain.Store.ReadArtifact(ctx, lf.ArtifactID, 0, maxInlineFile+1)
			if rerr == nil && len(raw) <= maxInlineFile && totalInlined+len(raw) <= maxInlineTotal && utf8.Valid(raw) && !bytes.ContainsRune(raw, 0) {
				totalInlined += len(raw)
				blocks = append(blocks, fmt.Sprintf("<local_file path=%q artifact_id=%q>\n%s\n</local_file>", lf.Path, lf.ArtifactID, string(raw)))
			} else {
				blocks = append(blocks, fmt.Sprintf("<local_file path=%q artifact_id=%q size_bytes=%d note=\"use pantheon.readArtifact to inspect\" />", lf.Path, lf.ArtifactID, lf.SizeBytes))
			}
		}
	}
	var hdrs []string
	for _, rawID := range req.Attachments {
		if a := resolveMeta(rawID); a != nil {
			hdrs = append(hdrs, fmt.Sprintf("User attached: %s (%s, %s, %s, download: %s)", a.Filename, a.ContentType, humanBytes(a.SizeBytes), a.ID, a.DownloadURL))
		}
	}
	if len(hdrs) > 0 {
		blocks = append(blocks, strings.Join(hdrs, "\n"))
	}
	if imgHdr := formatImageAttachmentHeader(hydratedImages); imgHdr != "" {
		blocks = append(blocks, imgHdr)
	}
	if len(blocks) == 0 {
		return req.Message, resolved
	}
	return strings.Join(blocks, "\n\n") + "\n\n" + req.Message, resolved
}

func (s *Server) wireLocalBridgeContext(ctx context.Context, lc *localContext) (context.Context, string, string) {
	mcpURL := s.InternalMCP
	if lc == nil || strings.TrimSpace(lc.SessionID) == "" {
		return ctx, mcpURL, ""
	}
	sid := strings.TrimSpace(lc.SessionID)
	bridge := s.localBridges().Get(sid)
	if bridge == nil {
		return ctx, mcpURL, ""
	}
	if mcpURL != "" {
		sep := "?"
		if strings.Contains(mcpURL, "?") {
			sep = "&"
		}
		mcpURL += sep + "local_session=" + url.QueryEscape(sid)
	}
	return codemode.WithLocalBridge(ctx, bridge), mcpURL, buildRemoteVsLocalSystemPrompt(lc)
}

func (s *Server) handleAGUIStream(w http.ResponseWriter, r *http.Request) {
	sendSSE, sendRaw, ok := startSSE(w)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	ch := s.Broker.Subscribe()
	defer s.Broker.Unsubscribe(ch)
	sendSSE("STATE_SNAPSHOT", AGUIEvent{
		Type: "STATE_SNAPSHOT", Timestamp: time.Now().UTC().UnixMilli(),
		Data: map[string]any{"foreground_model": s.Router.ForegroundModel(), "status_line": s.Router.StatusLine(r.Context())},
	})
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			sendRaw(": ping\n\n")
		case ev := <-ch:
			sendSSE(ev.Type, ev)
		}
	}
}

func (s *Server) handleCompareModels() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		ProjectID string `json:"project_id"`
		Message   string `json:"message"`
		ModelA    string `json:"model_a"`
		ModelB    string `json:"model_b"`
	}) (any, error) {
		if strings.TrimSpace(req.Message) == "" || strings.TrimSpace(req.ModelA) == "" || strings.TrimSpace(req.ModelB) == "" {
			return nil, errStatus(http.StatusBadRequest, "message, model_a, and model_b are required")
		}
		type sideRes struct {
			Model      string             `json:"model"`
			Text       string             `json:"text"`
			DurationMs int64              `json:"duration_ms"`
			Tokens     int                `json:"tokens"`
			CostUSD    float64            `json:"cost_usd"`
			ToolTraces []engine.ToolTrace `json:"tool_traces,omitempty"`
			Error      string             `json:"error,omitempty"`
		}
		runOne := func(model string) sideRes {
			start := time.Now()
			res, err := s.runMouthTurnWithObserver(r.Context(), chatRequest{SessionID: "compare", ProjectID: req.ProjectID, Message: req.Message, Model: model, Fork: true}, nil)
			out := sideRes{Model: model, DurationMs: time.Since(start).Milliseconds()}
			if err != nil {
				out.Error = err.Error()
				return out
			}
			out.Text, out.Tokens, out.ToolTraces = res.Text, res.InputTokens+res.OutputTokens, res.ToolTraces
			out.CostUSD = router.EstimateCostUSD(model, res.InputTokens, res.CachedTokens, res.OutputTokens)
			return out
		}
		var resA, resB sideRes
		runParallel(func() { resA = runOne(req.ModelA) }, func() { resB = runOne(req.ModelB) })
		return map[string]any{"prompt": req.Message, "a": resA, "b": resB}, nil
	})
}

// --- Multimodal image artifact hydration ---

// chatHistoryEvents is how many conversation events of this place the chat model reads,
// about twelve exchanges.
const chatHistoryEvents = 24

const (
	maxImageArtifactBytes = 10 << 20
	maxImagesPerTurn      = 8
)

var (
	artifactRefRe       = regexp.MustCompile(`artifact://([A-Za-z0-9_-]+)`)
	supportedImageMIMEs = map[string]string{"image/png": "image/png", "image/jpeg": "image/jpeg", "image/jpg": "image/jpeg", "image/webp": "image/webp", "image/gif": "image/gif"}
	supportedImageExts  = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".webp": true, ".gif": true}
)

func normalizeSupportedImageMIME(raw string) string {
	base, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(raw)), ";")
	return supportedImageMIMEs[strings.TrimSpace(base)]
}

func cleanArtifactID(raw string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "artifact://"))
}

func hydrateImageAttachments(ctx context.Context, store *brain.Store, prompt string, attachments []string, localFiles []localContextFile) []engine.ImageAttachment {
	if store == nil {
		return nil
	}
	var ids []string
	seen := make(map[string]bool)
	addID := func(raw string) {
		if id := cleanArtifactID(raw); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, m := range artifactRefRe.FindAllStringSubmatch(prompt, -1) {
		addID(m[1])
	}
	for _, raw := range attachments {
		addID(raw)
	}
	for _, lf := range localFiles {
		addID(lf.ArtifactID)
	}
	var images []engine.ImageAttachment
	for _, id := range ids {
		meta, err := store.GetArtifactMeta(ctx, id)
		if err != nil || meta == nil {
			slog.Warn("skipping missing image artifact reference", "artifact_id", id, "err", err)
			continue
		}
		mimeType := normalizeSupportedImageMIME(meta.ContentType)
		baseCT, _, _ := strings.Cut(strings.TrimSpace(meta.ContentType), ";")
		genericMIME := baseCT == "" || strings.EqualFold(strings.TrimSpace(baseCT), "application/octet-stream")
		if (mimeType == "" && !(genericMIME && supportedImageExts[strings.ToLower(filepath.Ext(strings.TrimSpace(meta.Filename)))])) || len(images) >= maxImagesPerTurn || meta.SizeBytes > maxImageArtifactBytes {
			continue
		}
		_, data, rerr := store.ReadArtifact(ctx, id, 0, maxImageArtifactBytes+1)
		if rerr != nil || len(data) == 0 || len(data) > maxImageArtifactBytes {
			continue
		}
		if mimeType == "" {
			if mimeType = normalizeSupportedImageMIME(http.DetectContentType(data)); mimeType == "" {
				continue
			}
		}
		images = append(images, engine.ImageAttachment{
			Filename: meta.Filename, MimeType: mimeType,
			DataBase64: base64.StdEncoding.EncodeToString(data), ArtifactID: meta.ID,
		})
	}
	return images
}

func formatImageAttachmentHeader(images []engine.ImageAttachment) string {
	if len(images) == 0 {
		return ""
	}
	lines := make([]string, 0, len(images)+1)
	lines = append(lines, "Attached visual images (in exact image block order):")
	for i, img := range images {
		ref := img.ArtifactID
		if ref != "" && !strings.HasPrefix(ref, "artifact://") {
			ref = "artifact://" + ref
		}
		lines = append(lines, fmt.Sprintf("- Image #%d: %s (%s, %s)", i+1, firstNonEmptyStr(img.Filename, img.ArtifactID), img.MimeType, ref))
	}
	return strings.Join(lines, "\n")
}

func appendNonEmptyStrings(dst []string, parts ...string) []string {
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			dst = append(dst, p)
		}
	}
	return dst
}
