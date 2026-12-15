package protocol

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/notify"
	"github.com/janpuc/pantheon/internal/workflow"
)

// StorePushAdapter bridges brain.Store to notify.PushSubscriptionStore without introducing circular imports.
type StorePushAdapter struct {
	Store *brain.Store
}

func (a StorePushAdapter) ListPushSubscriptions(ctx context.Context) ([]notify.PushSubscription, error) {
	recs, err := a.Store.ListPushSubscriptionRecords(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]notify.PushSubscription, 0, len(recs))
	for _, r := range recs {
		out = append(out, notify.PushSubscription{
			ID:        r.ID,
			Endpoint:  r.Endpoint,
			P256DH:    r.P256DH,
			Auth:      r.Auth,
			UserAgent: r.UserAgent,
			CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

func (a StorePushAdapter) DeletePushSubscription(ctx context.Context, endpoint string) error {
	return a.Store.DeletePushSubscription(ctx, endpoint)
}

func (s *Server) handleShipInbox(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("id")
	var opts workflow.ShipCardOptions
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&opts)
	}
	res, task, err := s.Workflows.ShipInboxCard(r.Context(), taskID, opts)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) && task == nil {
			writeErr(w, http.StatusNotFound, fmt.Errorf("inbox card %q not found", taskID))
			return
		}
		status := http.StatusBadRequest
		if res != nil && len(res.Secrets) > 0 {
			status = http.StatusUnprocessableEntity
		}
		writeJSON(w, status, map[string]any{
			"error": err.Error(),
			"ship":  res,
			"task":  task,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ship": res,
		"task": task,
	})
}

func (s *Server) handleUpdateProjectRepos(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	var req struct {
		Repos []brain.ProjectRepo `json:"repos"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	proj, err := s.Brain.Store.UpdateProjectRepos(r.Context(), projectID, req.Repos)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "project", "id": proj.ID, "repos": len(proj.Manifest.Repos)})
	writeJSON(w, http.StatusOK, map[string]any{"project": proj})
}

func (s *Server) handleSplitProject(w http.ResponseWriter, r *http.Request) {
	sourceID := r.PathValue("id")
	var req brain.SplitProjectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.Brain.Store.SplitProject(r.Context(), sourceID, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.Broker.Publish("STATE_DELTA", map[string]any{
		"entity":     "project",
		"split_from": sourceID,
		"new_id":     res.NewProject.ID,
	})
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleBrainCompact(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Threshold int `json:"threshold"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	res, err := s.Brain.AutoCompact(r.Context(), req.Threshold)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetVAPIDPublicKey(w http.ResponseWriter, r *http.Request) {
	if s.WebPush == nil || s.WebPush.Keys.PublicKey == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":       false,
			"public_key":    "",
			"subscriptions": 0,
		})
		return
	}
	subs, _ := s.Brain.Store.ListPushSubscriptionRecords(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":       true,
		"public_key":    s.WebPush.Keys.PublicKey,
		"subject":       s.WebPush.Keys.Subject,
		"subscriptions": len(subs),
	})
}

func (s *Server) handlePushSubscribe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256DH string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		P256DH string `json:"p256dh"`
		Auth   string `json:"auth"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	p256dh := strings.TrimSpace(req.Keys.P256DH)
	if p256dh == "" {
		p256dh = strings.TrimSpace(req.P256DH)
	}
	authSecret := strings.TrimSpace(req.Keys.Auth)
	if authSecret == "" {
		authSecret = strings.TrimSpace(req.Auth)
	}
	rec := &brain.PushSubscriptionRecord{
		Endpoint:  strings.TrimSpace(req.Endpoint),
		P256DH:    p256dh,
		Auth:      authSecret,
		UserAgent: r.UserAgent(),
	}
	if rec.Endpoint == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("endpoint is required"))
		return
	}
	u, err := url.Parse(rec.Endpoint)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || strings.TrimSpace(u.Hostname()) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("push endpoint must be a valid https:// URL"))
		return
	}
	if err := codemode.ValidatePublicURL(r.Context(), rec.Endpoint); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid push endpoint: %w", err))
		return
	}
	if rec.P256DH == "" || rec.Auth == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("p256dh and auth keys are required"))
		return
	}
	if err := s.Brain.Store.UpsertPushSubscription(r.Context(), rec); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	subs, _ := s.Brain.Store.ListPushSubscriptionRecords(r.Context())
	writeJSON(w, http.StatusCreated, map[string]any{
		"subscribed":    true,
		"id":            rec.ID,
		"subscriptions": len(subs),
	})
}

func (s *Server) handlePushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	endpoint := strings.TrimSpace(r.URL.Query().Get("endpoint"))
	if endpoint == "" && r.Body != nil {
		var req struct {
			Endpoint string `json:"endpoint"`
		}
		if json.NewDecoder(r.Body).Decode(&req) == nil {
			endpoint = strings.TrimSpace(req.Endpoint)
		}
	}
	if endpoint == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("endpoint is required"))
		return
	}
	if err := s.Brain.Store.DeletePushSubscription(r.Context(), endpoint); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	subs, _ := s.Brain.Store.ListPushSubscriptionRecords(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"unsubscribed":  true,
		"subscriptions": len(subs),
	})
}

func (s *Server) handlePushTest(w http.ResponseWriter, r *http.Request) {
	if s.WebPush == nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("web push is not initialized"))
		return
	}
	subs, _ := s.Brain.Store.ListPushSubscriptionRecords(r.Context())
	if len(subs) == 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("no push subscriptions registered yet"))
		return
	}
	if err := s.WebPush.Notify(r.Context(), "Pantheon Push Ready", "Native Web Push notifications are active.", s.PublicURL); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sent":          true,
		"subscriptions": len(subs),
	})
}
