package protocol

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
)

func TestStreamAndSuggestUseDistinctProviderSessions(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	const chat, fast, micro = "opencode-go/chat-test", "opencode-go/fast-test", "opencode-go/micro-test"
	type request struct{ model, session string }
	requests := make(chan request, 8)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		requests <- request{payload.Model, r.Header.Get("x-opencode-session")}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"Done"}}]}`)
	}))
	defer provider.Close()
	srv.Engines = engine.NewRegistry(engine.NewAPIAdapter(provider.URL, "", nil))
	srv.Router.SetRolesConfig(router.RolesConfig{
		Chat: router.RoleConfig{Primary: chat}, Fast: router.RoleConfig{Primary: fast}, MicroTask: micro,
	})
	if err := srv.Router.SeedConfiguredModels(t.Context(), provider.URL, "", []router.ModelConfig{
		{ID: chat, Tier: router.TierWorkhorse}, {ID: fast, Tier: router.TierFast}, {ID: micro, Tier: router.TierMicro},
	}); err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for _, tc := range []struct{ path, body, model string }{
		{"chat", `{"message":"Build a sample"}`, chat},
		{"chat", `{"message":"What changed?","peek":true}`, fast},
		{"suggest", `{"prefix":"check the "}`, micro},
		{"suggest", `{"prefix":"check the ","mode":"next_step"}`, micro},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/"+tc.path, strings.NewReader(tc.body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.path, rec.Code, rec.Body.String())
		}
		select {
		case req := <-requests:
			if req.model != tc.model || req.session == "" || seen[req.session] {
				t.Fatalf("%s unexpected provider request %+v", tc.model, req)
			}
			seen[req.session] = true
		default:
			t.Fatalf("%s did not reach provider", tc.model)
		}
	}
}
