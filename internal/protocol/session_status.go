package protocol

import (
	"context"
	"math"
	"net/http"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/janpuc/pantheon/internal/engine"
)

const ClientTimezoneHeader = "X-Client-Timezone"

type clientLocationKey struct{}

// ClientLocation returns the validated location attached to a request, or UTC when unknown.
func ClientLocation(r *http.Request) *time.Location {
	if loc, ok := r.Context().Value(clientLocationKey{}).(*time.Location); ok {
		return loc
	}
	if loc := loadClientLocation(r.Header.Get(ClientTimezoneHeader)); loc != nil {
		return loc
	}
	return time.UTC
}

func loadClientLocation(zone string) *time.Location {
	zone = strings.TrimSpace(zone)
	if zone == "" || zone == "Local" || len(zone) > 255 {
		return nil
	}
	loc, _ := time.LoadLocation(zone)
	return loc
}

func (s *Server) rememberClientLocation(r *http.Request, session, body string) *time.Location {
	loc := loadClientLocation(body)
	if loc == nil {
		loc = loadClientLocation(r.Header.Get(ClientTimezoneHeader))
	}
	if loc != nil {
		s.clientZones.Store(session, loc)
		return loc
	}
	if saved, ok := s.clientZones.Load(session); ok {
		return saved.(*time.Location)
	}
	if loc := loadClientLocation(s.DefaultTimezone); loc != nil {
		return loc
	}
	return time.UTC
}

func (s *Server) requestWithClientLocation(r *http.Request, session, body string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), clientLocationKey{}, s.rememberClientLocation(r, session, body)))
}

func mouthLocalTime(ctx context.Context, fallback string) string {
	loc, _ := ctx.Value(clientLocationKey{}).(*time.Location)
	if loc == nil {
		loc = loadClientLocation(fallback)
	}
	if loc == nil {
		loc = time.UTC
	}
	return "The client's local time is " + time.Now().In(loc).Format("2006-01-02 15:04 MST") + " (" + loc.String() + ")."
}

// ContextMeter measures recorded input tokens against the selected model's context window.
type ContextMeter struct {
	InputTokens int `json:"input_tokens"`
	Window      int `json:"window"`
	Pct         int `json:"pct"`
}

const defaultContextWindow = 128_000

// ContextForTurn builds the same meter for the status snapshot and the completed turn.
func (s *Server) ContextForTurn(model string, inputTokens int) ContextMeter {
	window := defaultContextWindow
	if mc, ok := s.Router.ModelConfigFor(model); ok && mc.ContextWindow > 0 {
		window = mc.ContextWindow
	}
	inputTokens = max(0, inputTokens)
	return ContextMeter{InputTokens: inputTokens, Window: window, Pct: int(math.Round(min(100, 100*float64(inputTokens)/float64(window))))}
}

func (s *Server) refreshMouthContexts(ctx context.Context) {
	ticker := time.NewTicker(statusRefreshEvery)
	defer ticker.Stop()
	for ctx.Err() == nil {
		readCtx, cancel := context.WithTimeout(ctx, statusRefreshEvery)
		inputs, err := s.Brain.Store.MouthContextInputs(readCtx)
		cancel()
		if err == nil {
			contexts := make(map[statusScope]ContextMeter, len(inputs))
			for _, input := range inputs {
				contexts[statusScope{input.SessionID, input.SpaceID}] = s.ContextForTurn(input.Model, contextTokenCount(input.ContextTokens, input.InputTokens))
			}
			s.status.contexts.Store(&contexts)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) chatResultPayload(res *engine.TurnResult) any {
	copy := *res
	copy.CostUSD = roundUSD(copy.CostUSD)
	return struct {
		*engine.TurnResult
		Context ContextMeter `json:"context"`
	}{&copy, s.ContextForTurn(res.Model, contextTokenCount(res.ContextTokens, res.InputTokens))}
}

func contextTokenCount(contextTokens, inputTokens int) int {
	if contextTokens > 0 {
		return contextTokens
	}
	return inputTokens
}
