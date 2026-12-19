package protocol

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
)

const mouthBindingParam = "mouth_binding"

var mouthBindingSecret = sync.OnceValue(rand.Text)

func mouthBindingKey(req chatRequest) string {
	h := hmac.New(sha256.New, []byte(mouthBindingSecret()))
	fmt.Fprintf(h, "%q|%q|%t", req.SessionID, req.ProjectID, req.Fork)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// mouthBindingState tracks the live turns per base key so two overlapping turns of the
// same session never share one live binding.
type mouthBindingState struct {
	mu      sync.Mutex
	live    map[string]int
	counter map[string]int
}

// claimMouthKey reserves the binding key of a turn. The first live turn of a session keeps
// the stable key, so the MCP URL and the Claude warm standby stay reusable. A turn that
// starts while another one is live gets a numbered key, so every MCP request is
// attributed to the turn that sent it.
func (s *Server) claimMouthKey(base string) string {
	s.mouthBinding.mu.Lock()
	defer s.mouthBinding.mu.Unlock()
	if s.mouthBinding.live == nil {
		s.mouthBinding.live = map[string]int{}
		s.mouthBinding.counter = map[string]int{}
	}
	live := s.mouthBinding.live[base]
	s.mouthBinding.live[base] = live + 1
	if live == 0 {
		return base
	}
	s.mouthBinding.counter[base]++
	return fmt.Sprintf("%s-%d", base, s.mouthBinding.counter[base])
}

// releaseMouthKey frees the slot of a finished turn.
func (s *Server) releaseMouthKey(base string) {
	s.mouthBinding.mu.Lock()
	defer s.mouthBinding.mu.Unlock()
	if s.mouthBinding.live[base] <= 1 {
		delete(s.mouthBinding.live, base)
		delete(s.mouthBinding.counter, base)
		return
	}
	s.mouthBinding.live[base]--
}

func withMouthBindingURL(rawURL, key string) string {
	if rawURL == "" {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	q.Set(mouthBindingParam, key)
	u.RawQuery = q.Encode()
	return u.String()
}

type mouthDispatches struct {
	id      string
	origin  *brain.RunOrigin
	emit    func(string, any)
	mu      sync.Mutex
	closed  bool
	started []engine.TurnDispatch
}

func (s *Server) bindMouthTurn(key string, turn *mouthDispatches) {
	if old, loaded := s.mouthTurns.Swap(key, turn); loaded {
		s.Logger.Warn("stream_turn_binding_replaced", "turn_id", turn.id, "previous_turn_id", old.(*mouthDispatches).id)
	}
}

func (s *Server) observeMouthDispatches(ctx context.Context, key string) context.Context {
	active, ok := s.mouthTurns.Load(key)
	if !ok {
		return ctx
	}
	return s.withMouthDispatchObserver(ctx, key, active.(*mouthDispatches))
}

func (t *mouthDispatches) setModel(model string) {
	t.mu.Lock()
	if t.origin != nil {
		copied := *t.origin
		copied.Model = model
		t.origin = &copied
	}
	t.mu.Unlock()
}

func (t *mouthDispatches) currentOrigin() *brain.RunOrigin {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.origin == nil {
		return nil
	}
	copied := *t.origin
	return &copied
}

func (s *Server) withMouthDispatchObserver(ctx context.Context, key string, turn *mouthDispatches) context.Context {
	ctx = codemode.WithRunOrigin(ctx, turn.currentOrigin())
	ctx = codemode.WithNavigation(ctx, func(target codemode.NavigationTarget) error {
		turn.mu.Lock()
		defer turn.mu.Unlock()
		if active, ok := s.mouthTurns.Load(key); !ok || active != turn || turn.closed || turn.emit == nil || ctx.Err() != nil {
			return fmt.Errorf("navigation requires an open Stream")
		}
		if target.SpaceID != "" {
			if _, err := s.Brain.Store.GetProject(ctx, target.SpaceID); err != nil {
				return fmt.Errorf("Space %q not found", target.SpaceID)
			}
		} else if _, err := s.Brain.Store.GetRun(ctx, target.RunID); err != nil {
			return fmt.Errorf("Agent %q not found", target.RunID)
		}
		turn.emit("navigate", target)
		return nil
	})
	return codemode.WithRunDispatchObserver(ctx, func(ctx context.Context, run *brain.Run) {
		dispatch := engine.TurnDispatch{RunID: run.ID, SpaceID: run.ProjectID, Model: run.Model}
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if ch, err := s.Brain.Store.GetForgeChangeByRun(readCtx, run.ID); err == nil {
			dispatch.ChangeID, dispatch.ShortID, dispatch.Title = ch.ID, ch.ShortID, ch.Title
			dispatch.Number, dispatch.DisplayID = ch.Number, ch.DisplayID
		}
		turn.mu.Lock()
		defer turn.mu.Unlock()
		if current, ok := s.mouthTurns.Load(key); !ok || current != turn || turn.closed {
			return
		}
		if len(turn.started) > 0 {
			first := turn.started[0]
			card := brain.RunCard{RunID: first.RunID, SpaceID: first.SpaceID, State: "forked", ForkKind: "parallel", RelatedRunID: run.ID, Model: run.Model, Text: "Another agent started a parallel build."}
			if err := s.Brain.Store.AppendRunCard(readCtx, turn.origin, "parallel-"+run.ID, card); err != nil {
				s.Logger.Warn("could not post parallel build", "run_id", run.ID, "err", err)
			}
		}
		turn.started = append(turn.started, dispatch)
		if turn.emit != nil {
			turn.emit("dispatch", dispatch)
		}
	})
}

func (t *mouthDispatches) hasStarted() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.started) > 0
}

func (t *mouthDispatches) finish() []engine.TurnDispatch {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	return slices.Clone(t.started)
}

type mouthTurnErrorPayload struct {
	DomainErrorPayload
	Dispatches []engine.TurnDispatch `json:"dispatches,omitempty"`
	Survived   string                `json:"survived,omitempty"`
}

func mouthTurnError(ee *engine.EngineError, res *engine.TurnResult) mouthTurnErrorPayload {
	payload := mouthTurnErrorPayload{DomainErrorPayload: engineErrPayload(ee)}
	if res != nil && len(res.Dispatches) > 0 {
		payload.Dispatches = res.Dispatches
		first := res.Dispatches[0]
		ref := firstNonEmptyStr(first.ChangeID, first.RunID)
		if first.DisplayID != "" {
			ref = first.SpaceID + " " + first.DisplayID
		}
		payload.Survived = "Your build was sent before that and is still running as " + ref + "."
	}
	return payload
}
