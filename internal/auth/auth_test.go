package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func newMockOIDCServer(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 srv.URL,
				"authorization_endpoint": srv.URL + "/authorize",
				"token_endpoint":         srv.URL + "/token",
				"jwks_uri":               srv.URL + "/jwks",
			})
		case "/jwks":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"keys":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHandleAuthInfoStaleCookieFallsBackToBearer(t *testing.T) {
	a, err := New(context.Background(), Config{
		Mode:        "token",
		BearerToken: "secret-bearer-token",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "stale.invalid-signature"})
	req.Header.Set("Authorization", "Bearer secret-bearer-token")
	rr := httptest.NewRecorder()
	a.HandleAuthInfo(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	var out struct {
		Authenticated bool      `json:"authenticated"`
		Identity      *Identity `json:"identity"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.Authenticated || out.Identity == nil || out.Identity.Method != "token" {
		t.Fatalf("expected stale cookie to fall back to valid Bearer token, got %+v", out)
	}
}

func TestOIDCLoginCallbackLogoutCookiesAndRaceSafety(t *testing.T) {
	oidcSrv := newMockOIDCServer(t)

	// Start with an empty context without pre-init so lazy initOIDC runs concurrently under -race.
	a := &Authenticator{
		cfg: Config{
			Mode:         "oidc",
			IssuerURL:    oidcSrv.URL,
			ClientID:     "pantheon-test",
			ClientSecret: "secret",
			RedirectURL:  "https://pantheon.example.com/api/v1/auth/oidc/callback",
		},
		sessionKey: []byte("0123456789abcdef0123456789abcdef"),
	}

	// 1. Concurrent HandleOIDCLogin calls trigger lazy initOIDC safely with -race and set Secure + Lax cookie.
	var wg sync.WaitGroup
	var firstStateCookie *http.Cookie
	var mu sync.Mutex
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "http://pantheon.example.com/api/v1/auth/oidc/login", nil)
			req.Header.Set("X-Forwarded-Proto", "https")
			rr := httptest.NewRecorder()
			a.HandleOIDCLogin(rr, req)
			if rr.Code != http.StatusFound {
				t.Errorf("expected 302 redirect from login, got %d: %s", rr.Code, rr.Body.String())
				return
			}
			for _, c := range rr.Result().Cookies() {
				if c.Name == "pantheon_oidc_state" {
					if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
						t.Errorf("expected Secure+HttpOnly+Lax state cookie, got %+v", c)
					}
					mu.Lock()
					if firstStateCookie == nil {
						firstStateCookie = c
					}
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	if firstStateCookie == nil {
		t.Fatalf("expected pantheon_oidc_state cookie to be set")
	}

	// 2. Callback with empty code rejects with HTTP 400 and clears pantheon_oidc_state immediately.
	stateVal := strings.SplitN(firstStateCookie.Value, "|", 2)[0]
	cbReq := httptest.NewRequest(http.MethodGet, "http://pantheon.example.com/api/v1/auth/oidc/callback?state="+stateVal+"&code=", nil)
	cbReq.Header.Set("X-Forwarded-Proto", "https")
	cbReq.AddCookie(firstStateCookie)
	cbRR := httptest.NewRecorder()
	a.HandleOIDCCallback(cbRR, cbReq)
	if cbRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on empty code, got %d: %s", cbRR.Code, cbRR.Body.String())
	}
	clearedState := false
	for _, c := range cbRR.Result().Cookies() {
		if c.Name == "pantheon_oidc_state" && c.MaxAge < 0 && c.Secure && c.SameSite == http.SameSiteLaxMode {
			clearedState = true
		}
	}
	if !clearedState {
		t.Fatalf("expected pantheon_oidc_state cookie cleared (MaxAge=-1, Secure, Lax), got %+v", cbRR.Result().Cookies())
	}

	// 3. Callback with mismatched state returns HTTP 400.
	badStateReq := httptest.NewRequest(http.MethodGet, "http://pantheon.example.com/api/v1/auth/oidc/callback?state=wrong&code=abc", nil)
	badStateReq.AddCookie(firstStateCookie)
	badStateRR := httptest.NewRecorder()
	a.HandleOIDCCallback(badStateRR, badStateReq)
	if badStateRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on mismatched state, got %d", badStateRR.Code)
	}

	// 4. HandleLogout clears pantheon_session with Secure + SameSiteLaxMode under X-Forwarded-Proto: https.
	loReq := httptest.NewRequest(http.MethodPost, "http://pantheon.example.com/api/v1/auth/logout", nil)
	loReq.Header.Set("X-Forwarded-Proto", "https")
	loRR := httptest.NewRecorder()
	a.HandleLogout(loRR, loReq)
	if loRR.Code != http.StatusNoContent {
		t.Fatalf("expected 204 from logout, got %d", loRR.Code)
	}
	clearedSession := false
	for _, c := range loRR.Result().Cookies() {
		if c.Name == sessionCookieName && c.MaxAge < 0 && c.HttpOnly && c.Secure && c.SameSite == http.SameSiteLaxMode {
			clearedSession = true
		}
	}
	if !clearedSession {
		t.Fatalf("expected session cookie cleared with Secure+HttpOnly+Lax, got %+v", loRR.Result().Cookies())
	}
}
