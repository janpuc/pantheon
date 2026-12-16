package protocol

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
)

func (s *Server) webauthn() *auth.WebAuthnManager {
	s.webauthnOnce.Do(func() {
		if s.WebAuthn == nil {
			s.WebAuthn = auth.NewWebAuthnManager()
		}
	})
	return s.WebAuthn
}

func (s *Server) resolveWebAuthnOrigin(r *http.Request) (rpID, origin string) {
	if org := strings.TrimSpace(r.Header.Get("Origin")); org != "" {
		if u, err := url.Parse(org); err == nil && u.Host != "" {
			host := u.Host
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			return host, u.Scheme + "://" + u.Host
		}
	}
	if s.PublicURL != "" {
		if u, err := url.Parse(s.PublicURL); err == nil && u.Host != "" {
			host := u.Host
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			return host, u.Scheme + "://" + u.Host
		}
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = "localhost"
	}
	rp := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		rp = h
	}
	return rp, scheme + "://" + host
}

func (s *Server) handlePasskeyRegisterBegin() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		req := decodeOptionalJSON[struct {
			Name string `json:"name"`
		}](r)
		rpID, origin := s.resolveWebAuthnOrigin(r)
		userID, userName := "operator", "operator"
		if id := auth.IdentityFromContext(r.Context()); id != nil {
			userID = firstNonEmptyStr(id.Subject, userID)
			userName = firstNonEmptyStr(id.Email, id.Name, userID)
		}
		if strings.TrimSpace(req.Name) != "" {
			userName = strings.TrimSpace(req.Name)
		}
		opts, err := s.webauthn().BeginRegister(userID, userName, rpID, origin)
		if err != nil {
			return nil, wrapErr(http.StatusInternalServerError, err)
		}
		return map[string]any{"challenge_id": opts.Challenge, "publicKey": opts}, nil
	})
}

func (s *Server) handlePasskeyRegisterFinish() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, req auth.RegisterFinishRequest) (any, error) {
		rpID, origin := s.resolveWebAuthnOrigin(r)
		if id := auth.IdentityFromContext(r.Context()); id != nil && strings.TrimSpace(req.UserID) == "" {
			req.UserID = firstNonEmptyStr(id.Subject, "operator")
		}
		cred, err := s.webauthn().FinishRegister(r.Context(), s.Brain.Store, req, rpID, origin)
		if err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		return map[string]any{"credential": cred}, nil
	})
}

func (s *Server) handlePasskeyLoginBegin() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		rpID, origin := s.resolveWebAuthnOrigin(r)
		opts, err := s.webauthn().BeginLogin(r.Context(), s.Brain.Store, rpID, origin)
		if err != nil {
			return nil, wrapErr(http.StatusInternalServerError, err)
		}
		return map[string]any{"challenge_id": opts.Challenge, "publicKey": opts}, nil
	})
}

func (s *Server) handlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeJSON[auth.LoginFinishRequest](w, r)
	if !ok {
		return
	}
	rpID, origin := s.resolveWebAuthnOrigin(r)
	id, cred, err := s.webauthn().FinishLogin(r.Context(), s.Brain.Store, req, rpID, origin)
	if err != nil {
		writeDomainError(w, http.StatusUnauthorized, err)
		return
	}
	if s.Auth != nil {
		s.Auth.IssueSessionCookie(w, r, id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "identity": id, "credential": cred})
}

func (s *Server) handleListPasskeys() http.HandlerFunc {
	return listEP("credentials", func(r *http.Request) ([]brain.PasskeyCredential, error) {
		userID := ""
		if id := auth.IdentityFromContext(r.Context()); id != nil && id.Subject != "" && id.Method != "anonymous" && id.Method != "token" {
			userID = id.Subject
		}
		return s.Brain.Store.ListPasskeyCredentials(r.Context(), userID)
	})
}

func (s *Server) handleDeletePasskey() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := strings.TrimSpace(r.PathValue("id"))
		if err := s.Brain.Store.DeletePasskeyCredential(r.Context(), id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "passkey", id, http.StatusNotFound)
			}
			return nil, err
		}
		return map[string]any{"deleted": true, "id": id}, nil
	})
}

// handleSyncSnapshot returns a compact, ETag-versioned snapshot for 0ms offline-first PWA hydration.
func (s *Server) handleSyncSnapshot(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	spaces, _ := s.Brain.Store.ListProjects(ctx)
	changes, _ := s.Brain.Store.ListForgeChanges(ctx, "", "", 80)
	events, _ := s.Brain.Store.ListEvents(ctx, firstNonEmptyStr(r.URL.Query().Get("session_id"), "default"), r.URL.Query().Get("project_id"), 60)
	status := s.buildStatusPayload(ctx, false)

	snap := map[string]any{
		"version":       s.Version,
		"zero_url":      s.ZeroURL,
		"spaces":        nonNil(spaces),
		"forge_changes": nonNil(changes),
		"events":        nonNil(events),
		"status":        status,
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		writeDomainError(w, http.StatusInternalServerError, err)
		return
	}
	sum := sha256.Sum256(raw)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if strings.TrimSpace(r.Header.Get("If-None-Match")) == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}
