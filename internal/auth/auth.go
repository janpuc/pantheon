package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const sessionCookieName = "pantheon_session"

// Config controls authentication mode (token or oidc) and optional dual bearer fallback.
type Config struct {
	Mode         string // token, oidc, none
	BearerToken  string
	IssuerURL    string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	SessionKey   string
}

// Identity describes an authenticated caller.
type Identity struct {
	Subject string   `json:"subject"`
	Email   string   `json:"email,omitempty"`
	Name    string   `json:"name,omitempty"`
	Method  string   `json:"method"` // oidc, token, anonymous
}

type contextKey struct{}

// FromContext retrieves the authenticated identity from request context.
func FromContext(ctx context.Context) (*Identity, bool) {
	id, ok := ctx.Value(contextKey{}).(*Identity)
	return id, ok
}

// Authenticator enforces OIDC (Pocket-ID) and/or Bearer token authentication.
type Authenticator struct {
	cfg        Config
	sessionKey []byte
	provider   *oidc.Provider
	verifier   *oidc.IDTokenVerifier
	oauth2Cfg  *oauth2.Config
}

// New initializes the Authenticator. OIDC discovery runs asynchronously or lazily if the issuer is starting up.
func New(ctx context.Context, cfg Config) (*Authenticator, error) {
	if cfg.Mode == "" {
		if cfg.IssuerURL != "" && cfg.ClientID != "" {
			cfg.Mode = "oidc"
		} else if cfg.BearerToken != "" {
			cfg.Mode = "token"
		} else {
			cfg.Mode = "none"
		}
	}
	key := []byte(cfg.SessionKey)
	if len(key) < 32 {
		sum := sha256.Sum256([]byte(cfg.SessionKey + cfg.ClientSecret + cfg.BearerToken + "pantheon-session-key"))
		key = sum[:]
	}

	a := &Authenticator{
		cfg:        cfg,
		sessionKey: key,
	}
	if cfg.Mode == "oidc" && cfg.IssuerURL != "" {
		// Try initial discovery; tolerate transient startup delay by allowing lazy init on login.
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = a.initOIDC(dctx)
	}
	return a, nil
}

func (a *Authenticator) initOIDC(ctx context.Context) error {
	if a.provider != nil {
		return nil
	}
	provider, err := oidc.NewProvider(ctx, a.cfg.IssuerURL)
	if err != nil {
		return err
	}
	a.provider = provider
	a.verifier = provider.Verifier(&oidc.Config{ClientID: a.cfg.ClientID})
	a.oauth2Cfg = &oauth2.Config{
		ClientID:     a.cfg.ClientID,
		ClientSecret: a.cfg.ClientSecret,
		RedirectURL:  a.cfg.RedirectURL,
		Endpoint:     provider.Endpoint(),
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}
	return nil
}

// Mode returns the active auth mode.
func (a *Authenticator) Mode() string { return a.cfg.Mode }

// Middleware authenticates API requests using Bearer token or signed OIDC session cookie.
func (a *Authenticator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.Mode == "none" {
			ctx := context.WithValue(r.Context(), contextKey{}, &Identity{Subject: "local", Name: "Operator", Method: "anonymous"})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		// 1. Check Bearer token header (supports CLI and automation in both token and oidc modes).
		if authz := r.Header.Get("Authorization"); strings.HasPrefix(authz, "Bearer ") {
			tok := strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
			if a.cfg.BearerToken != "" && hmac.Equal([]byte(tok), []byte(a.cfg.BearerToken)) {
				ctx := context.WithValue(r.Context(), contextKey{}, &Identity{Subject: "token-operator", Name: "Operator", Method: "token"})
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
		}
		// 2. Check query token for SSE/EventSource clients that cannot set custom headers.
		if qtok := r.URL.Query().Get("token"); qtok != "" && a.cfg.BearerToken != "" {
			if hmac.Equal([]byte(qtok), []byte(a.cfg.BearerToken)) {
				ctx := context.WithValue(r.Context(), contextKey{}, &Identity{Subject: "token-operator", Name: "Operator", Method: "token"})
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
		}

		// 3. Check signed OIDC session cookie.
		if c, err := r.Cookie(sessionCookieName); err == nil {
			if id, ok := a.verifySessionCookie(c.Value); ok {
				ctx := context.WithValue(r.Context(), contextKey{}, id)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":     "unauthorized",
			"auth_mode": a.cfg.Mode,
			"login_url": "/api/v1/auth/oidc/login",
		})
	})
}

// HandleAuthInfo reports current authentication status and mode to the PWA.
func (a *Authenticator) HandleAuthInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var id *Identity
	if a.cfg.Mode == "none" {
		id = &Identity{Subject: "local", Name: "Operator", Method: "anonymous"}
	} else if c, err := r.Cookie(sessionCookieName); err == nil {
		if parsed, ok := a.verifySessionCookie(c.Value); ok {
			id = parsed
		}
	} else if authz := r.Header.Get("Authorization"); strings.HasPrefix(authz, "Bearer ") {
		tok := strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
		if a.cfg.BearerToken != "" && hmac.Equal([]byte(tok), []byte(a.cfg.BearerToken)) {
			id = &Identity{Subject: "token-operator", Name: "Operator", Method: "token"}
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"mode":          a.cfg.Mode,
		"authenticated": id != nil,
		"identity":      id,
		"login_url":     "/api/v1/auth/oidc/login",
	})
}

// HandleOIDCLogin redirects browsers to Pocket-ID / OIDC provider with PKCE.
func (a *Authenticator) HandleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Mode != "oidc" {
		http.Error(w, "OIDC is not enabled", http.StatusBadRequest)
		return
	}
	if err := a.initOIDC(r.Context()); err != nil {
		http.Error(w, fmt.Sprintf("OIDC discovery failed: %v", err), http.StatusServiceUnavailable)
		return
	}
	state := randomToken(24)
	verifier := oauth2.GenerateVerifier()
	http.SetCookie(w, &http.Cookie{
		Name:     "pantheon_oidc_state",
		Value:    state + "|" + verifier,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600,
	})
	url := a.oauth2Cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))
	http.Redirect(w, r, url, http.StatusFound)
}

// HandleOIDCCallback exchanges the authorization code, verifies the ID token, and sets a signed session cookie.
func (a *Authenticator) HandleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Mode != "oidc" {
		http.Error(w, "OIDC is not enabled", http.StatusBadRequest)
		return
	}
	if err := a.initOIDC(r.Context()); err != nil {
		http.Error(w, fmt.Sprintf("OIDC discovery failed: %v", err), http.StatusServiceUnavailable)
		return
	}
	stateCookie, err := r.Cookie("pantheon_oidc_state")
	if err != nil {
		http.Error(w, "missing OIDC state cookie", http.StatusBadRequest)
		return
	}
	parts := strings.SplitN(stateCookie.Value, "|", 2)
	if len(parts) != 2 || parts[0] != r.URL.Query().Get("state") {
		http.Error(w, "invalid OIDC state", http.StatusBadRequest)
		return
	}
	code := r.URL.Query().Get("code")
	token, err := a.oauth2Cfg.Exchange(r.Context(), code, oauth2.VerifierOption(parts[1]))
	if err != nil {
		http.Error(w, fmt.Sprintf("OIDC token exchange failed: %v", err), http.StatusUnauthorized)
		return
	}
	rawID, ok := token.Extra("id_token").(string)
	if !ok {
		http.Error(w, "missing id_token", http.StatusUnauthorized)
		return
	}
	idToken, err := a.verifier.Verify(r.Context(), rawID)
	if err != nil {
		http.Error(w, fmt.Sprintf("invalid id_token: %v", err), http.StatusUnauthorized)
		return
	}
	var claims struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	}
	_ = idToken.Claims(&claims)
	id := &Identity{
		Subject: idToken.Subject,
		Email:   claims.Email,
		Name:    claims.Name,
		Method:  "oidc",
	}
	signed := a.signSessionCookie(id)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    signed,
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   7 * 24 * 3600,
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

// HandleLogout clears the session cookie.
func (a *Authenticator) HandleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
	w.WriteHeader(http.StatusNoContent)
}

type sessionPayload struct {
	Identity Identity `json:"identity"`
	Exp      int64    `json:"exp"`
}

func (a *Authenticator) signSessionCookie(id *Identity) string {
	payload, _ := json.Marshal(sessionPayload{
		Identity: *id,
		Exp:      time.Now().UTC().Add(7 * 24 * time.Hour).Unix(),
	})
	enc := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, a.sessionKey)
	mac.Write([]byte(enc))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return enc + "." + sig
}

func (a *Authenticator) verifySessionCookie(val string) (*Identity, bool) {
	parts := strings.SplitN(val, ".", 2)
	if len(parts) != 2 {
		return nil, false
	}
	mac := hmac.New(sha256.New, a.sessionKey)
	mac.Write([]byte(parts[0]))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[1]), []byte(expected)) {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, false
	}
	var sp sessionPayload
	if err := json.Unmarshal(raw, &sp); err != nil {
		return nil, false
	}
	if time.Now().UTC().Unix() > sp.Exp {
		return nil, false
	}
	return &sp.Identity, true
}

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
