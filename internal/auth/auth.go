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
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	sessionCookieName = "pantheon_session"
	stateCookieName   = "pantheon_oidc_state"
	loginURL          = "/api/v1/auth/oidc/login"
)

// Config controls authentication mode (token or oidc) and optional dual bearer fallback.
type Config struct {
	Mode, BearerToken, IssuerURL, ClientID, ClientSecret, RedirectURL, SessionKey string
}

// Identity describes an authenticated caller.
type Identity struct {
	Subject string `json:"subject"`
	Email   string `json:"email,omitempty"`
	Name    string `json:"name,omitempty"`
	Method  string `json:"method"` // oidc, token, anonymous
}

type contextKey struct{}

// IdentityFromContext retrieves the authenticated caller identity attached by Middleware.
func IdentityFromContext(ctx context.Context) *Identity {
	if ctx == nil {
		return nil
	}
	id, _ := ctx.Value(contextKey{}).(*Identity)
	return id
}

// Authenticator enforces OIDC (Pocket-ID) and/or Bearer token authentication.
type Authenticator struct {
	cfg        Config
	sessionKey []byte
	oidcMu     sync.Mutex
	provider   *oidc.Provider
	verifier   *oidc.IDTokenVerifier
	oauth2Cfg  *oauth2.Config
}

// New initializes the Authenticator. OIDC discovery runs asynchronously or lazily if the issuer is starting up.
func New(ctx context.Context, cfg Config) (*Authenticator, error) {
	if cfg.Mode == "" {
		switch {
		case cfg.IssuerURL != "" && cfg.ClientID != "":
			cfg.Mode = "oidc"
		case cfg.BearerToken != "":
			cfg.Mode = "token"
		default:
			cfg.Mode = "none"
		}
	}
	key := []byte(cfg.SessionKey)
	if len(key) < 32 {
		sum := sha256.Sum256([]byte(cfg.SessionKey + cfg.ClientSecret + cfg.BearerToken + "pantheon-session-key"))
		key = sum[:]
	}
	a := &Authenticator{cfg: cfg, sessionKey: key}
	if cfg.Mode == "oidc" && cfg.IssuerURL != "" {
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, _, _ = a.ensureOIDC(dctx)
	}
	return a, nil
}

func setCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge int) {
	secure := r != nil && (r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode, MaxAge: maxAge,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *Authenticator) ensureOIDC(ctx context.Context) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	a.oidcMu.Lock()
	defer a.oidcMu.Unlock()
	if a.provider != nil && a.oauth2Cfg != nil && a.verifier != nil {
		return a.oauth2Cfg, a.verifier, nil
	}
	provider, err := oidc.NewProvider(ctx, a.cfg.IssuerURL)
	if err != nil {
		return nil, nil, err
	}
	a.provider = provider
	a.verifier = provider.Verifier(&oidc.Config{ClientID: a.cfg.ClientID})
	a.oauth2Cfg = &oauth2.Config{
		ClientID: a.cfg.ClientID, ClientSecret: a.cfg.ClientSecret, RedirectURL: a.cfg.RedirectURL,
		Endpoint: provider.Endpoint(), Scopes: []string{oidc.ScopeOpenID, "profile", "email"},
	}
	return a.oauth2Cfg, a.verifier, nil
}

// Mode returns the active auth mode.
func (a *Authenticator) Mode() string { return a.cfg.Mode }

func (a *Authenticator) matchToken(tok string) bool {
	return a.cfg.BearerToken != "" && tok != "" && hmac.Equal([]byte(tok), []byte(a.cfg.BearerToken))
}

func (a *Authenticator) resolveIdentity(r *http.Request, allowQuery bool) *Identity {
	if _, ok := DeployGitCredential(r); ok {
		return nil
	}
	if a.cfg.Mode == "none" {
		return &Identity{Subject: "local", Name: "Operator", Method: "anonymous"}
	}
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && a.matchToken(strings.TrimSpace(tok)) {
		return &Identity{Subject: "token-operator", Name: "Operator", Method: "token"}
	}
	if user, pass, ok := r.BasicAuth(); ok && (a.matchToken(strings.TrimSpace(pass)) || a.matchToken(strings.TrimSpace(user))) {
		return &Identity{Subject: "token-operator", Name: "Operator", Method: "token"}
	}
	if allowQuery && a.matchToken(r.URL.Query().Get("token")) {
		return &Identity{Subject: "token-operator", Name: "Operator", Method: "token"}
	}
	if c, err := r.Cookie(sessionCookieName); err == nil {
		if id, ok := a.verifySessionCookie(c.Value); ok {
			return id
		}
	}
	return nil
}

// Middleware authenticates API requests using Bearer token or signed OIDC session cookie.
func (a *Authenticator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := a.resolveIdentity(r, true); id != nil {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), contextKey{}, id)))
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized", "auth_mode": a.cfg.Mode, "login_url": loginURL})
	})
}

// HandleAuthInfo reports current authentication status and mode to the PWA.
func (a *Authenticator) HandleAuthInfo(w http.ResponseWriter, r *http.Request) {
	id := a.resolveIdentity(r, false)
	writeJSON(w, http.StatusOK, map[string]any{"mode": a.cfg.Mode, "authenticated": id != nil, "identity": id, "login_url": loginURL})
}

func (a *Authenticator) requireOIDC(w http.ResponseWriter, r *http.Request) (*oauth2.Config, *oidc.IDTokenVerifier, bool) {
	if a.cfg.Mode != "oidc" {
		http.Error(w, "OIDC is not enabled", http.StatusBadRequest)
		return nil, nil, false
	}
	oauthCfg, verifier, err := a.ensureOIDC(r.Context())
	if err != nil {
		http.Error(w, fmt.Sprintf("OIDC discovery failed: %v", err), http.StatusServiceUnavailable)
		return nil, nil, false
	}
	return oauthCfg, verifier, true
}

// HandleOIDCLogin redirects browsers to Pocket-ID / OIDC provider with PKCE.
func (a *Authenticator) HandleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	oauthCfg, _, ok := a.requireOIDC(w, r)
	if !ok {
		return
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, "failed to generate OIDC state", http.StatusInternalServerError)
		return
	}
	state, verifier := base64.RawURLEncoding.EncodeToString(b), oauth2.GenerateVerifier()
	setCookie(w, r, stateCookieName, state+"|"+verifier, 600)
	http.Redirect(w, r, oauthCfg.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

// HandleOIDCCallback exchanges the authorization code, verifies the ID token, and sets a signed session cookie.
func (a *Authenticator) HandleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	oauthCfg, verifier, ok := a.requireOIDC(w, r)
	if !ok {
		return
	}
	id, status, msg := a.completeOIDCCallback(w, r, oauthCfg, verifier)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	setCookie(w, r, sessionCookieName, a.signSessionCookie(id), 7*24*3600)
	http.Redirect(w, r, "/", http.StatusFound)
}

func (a *Authenticator) completeOIDCCallback(w http.ResponseWriter, r *http.Request, oauthCfg *oauth2.Config, verifier *oidc.IDTokenVerifier) (*Identity, int, string) {
	stateCookie, err := r.Cookie(stateCookieName)
	if err != nil {
		return nil, http.StatusBadRequest, "missing OIDC state cookie"
	}
	setCookie(w, r, stateCookieName, "", -1)
	queryState, code := strings.TrimSpace(r.URL.Query().Get("state")), strings.TrimSpace(r.URL.Query().Get("code"))
	cookieState, pkceVerifier, hasSep := strings.Cut(stateCookie.Value, "|")
	if !hasSep || cookieState == "" || queryState == "" || !hmac.Equal([]byte(cookieState), []byte(queryState)) {
		return nil, http.StatusBadRequest, "invalid OIDC state"
	}
	if code == "" {
		return nil, http.StatusBadRequest, "missing OIDC authorization code"
	}
	token, err := oauthCfg.Exchange(r.Context(), code, oauth2.VerifierOption(pkceVerifier))
	if err != nil {
		return nil, http.StatusUnauthorized, fmt.Sprintf("OIDC token exchange failed: %v", err)
	}
	rawID, ok := token.Extra("id_token").(string)
	if !ok {
		return nil, http.StatusUnauthorized, "missing id_token"
	}
	idToken, err := verifier.Verify(r.Context(), rawID)
	if err != nil {
		return nil, http.StatusUnauthorized, fmt.Sprintf("invalid id_token: %v", err)
	}
	var claims struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	}
	_ = idToken.Claims(&claims)
	return &Identity{Subject: idToken.Subject, Email: claims.Email, Name: claims.Name, Method: "oidc"}, 0, ""
}

// HandleLogout clears the session cookie.
func (a *Authenticator) HandleLogout(w http.ResponseWriter, r *http.Request) {
	setCookie(w, r, sessionCookieName, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

// IssueSessionCookie sets a signed Pantheon session cookie for id (used by OIDC and WebAuthn Passkey login).
func (a *Authenticator) IssueSessionCookie(w http.ResponseWriter, r *http.Request, id *Identity) {
	if a == nil || id == nil {
		return
	}
	setCookie(w, r, sessionCookieName, a.signSessionCookie(id), 7*24*3600)
}

type sessionPayload struct {
	Identity Identity `json:"identity"`
	Exp      int64    `json:"exp"`
}

func (a *Authenticator) cookieMAC(encoded string) string {
	mac := hmac.New(sha256.New, a.sessionKey)
	mac.Write([]byte(encoded))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *Authenticator) signSessionCookie(id *Identity) string {
	payload, _ := json.Marshal(sessionPayload{Identity: *id, Exp: time.Now().UTC().Add(7 * 24 * time.Hour).Unix()})
	enc := base64.RawURLEncoding.EncodeToString(payload)
	return enc + "." + a.cookieMAC(enc)
}

func (a *Authenticator) verifySessionCookie(val string) (*Identity, bool) {
	enc, sig, ok := strings.Cut(val, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(a.cookieMAC(enc))) {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return nil, false
	}
	var sp sessionPayload
	if err := json.Unmarshal(raw, &sp); err != nil || time.Now().UTC().Unix() > sp.Exp {
		return nil, false
	}
	return &sp.Identity, true
}
