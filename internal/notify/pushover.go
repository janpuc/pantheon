package notify

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/httpclient"
)

// Notifier dispatches concise operator alerts only for HumanGate cards and finished worker builds.
type Notifier interface {
	Notify(ctx context.Context, title, message, linkURL string) error
}

// Pushover sends alerts via the Pushover REST API when Token and UserKey are configured.
type Pushover struct {
	Token      string
	UserKey    string
	Endpoint   string
	HTTPClient *http.Client
}

// NewPushover creates a Pushover notifier. Returns nil if either token or userKey is empty.
func NewPushover(token, userKey string) *Pushover {
	token, userKey = strings.TrimSpace(token), strings.TrimSpace(userKey)
	if token == "" || userKey == "" {
		return nil
	}
	return &Pushover{
		Token:      token,
		UserKey:    userKey,
		Endpoint:   "https://api.pushover.net/1/messages.json",
		HTTPClient: httpclient.New(8 * time.Second),
	}
}

// Notify delivers one concise Pushover notification.
func (p *Pushover) Notify(ctx context.Context, title, message, linkURL string) error {
	if p == nil || p.Token == "" || p.UserKey == "" {
		return nil
	}
	form := url.Values{
		"token":   {p.Token},
		"user":    {p.UserKey},
		"title":   {title},
		"message": {message},
	}
	if linkURL != "" {
		form.Set("url", linkURL)
		form.Set("url_title", "Open in Pantheon")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := p.HTTPClient
	if client == nil {
		client = httpclient.New(8 * time.Second)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("pushover returned HTTP %d", resp.StatusCode)
	}
	return nil
}
