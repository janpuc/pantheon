package codemode

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCycle5WebClientSafeIPDialingUTF8AndSearchHTTPStatus(t *testing.T) {
	ctx := context.Background()

	// 1. Safe IP dialing: resolves DNS once and dials the verified IP literal directly (no TOCTOU rebinding).
	var lookups int
	var dialedAddrs []string
	dialSentinel := errors.New("stop after recording dialed addr")
	wc := &WebClient{
		lookupIPAddr: func(_ context.Context, host string) ([]net.IPAddr, error) {
			lookups++
			if host == "rebind.example" {
				return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
			}
			if host == "mixed.example" {
				return []net.IPAddr{
					{IP: net.ParseIP("93.184.216.34")},
					{IP: net.ParseIP("10." + "0.0.5")},
				}, nil
			}
			return nil, errors.New("unexpected host " + host)
		},
		dialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialedAddrs = append(dialedAddrs, addr)
			return nil, dialSentinel
		},
	}
	client := wc.buildClient()
	tr := client.Transport.(*http.Transport)

	_, err := tr.DialContext(ctx, "tcp", "rebind.example:443")
	if !errors.Is(err, dialSentinel) {
		t.Fatalf("expected dialSentinel, got %v", err)
	}
	if lookups != 1 {
		t.Fatalf("expected exactly 1 DNS lookup inside DialContext, got %d", lookups)
	}
	if len(dialedAddrs) != 1 || dialedAddrs[0] != "93.184.216.34:443" {
		t.Fatalf("expected direct dial to verified IP literal 93.184.216.34:443, got %v", dialedAddrs)
	}

	// Mixed public + private DNS response must be rejected BEFORE any dial.
	dialedAddrs = nil
	if _, err := tr.DialContext(ctx, "tcp", "mixed.example:443"); err == nil || !strings.Contains(err.Error(), "blocked IP") {
		t.Fatalf("expected blocked IP error for mixed DNS response, got %v", err)
	}
	if len(dialedAddrs) != 0 {
		t.Fatalf("must not dial when any resolved IP is blocked, dialed %v", dialedAddrs)
	}

	// Internal cluster suffix must be rejected before dialing.
	if _, err := tr.DialContext(ctx, "tcp", "agentgateway.ai.svc:8080"); err == nil || !strings.Contains(err.Error(), "blocked internal host") {
		t.Fatalf("expected blocked internal host error, got %v", err)
	}

	// 2. Fetch rune-safe UTF-8 truncation never splits multi-byte characters.
	utf8Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("αβγδεζηθικ"))
	}))
	defer utf8Srv.Close()

	localWC := &WebClient{AllowPrivateForT: true}
	res, err := localWC.Fetch(ctx, utf8Srv.URL, 5)
	if err != nil {
		t.Fatalf("Fetch UTF-8: %v", err)
	}
	if !res.Truncated || res.Text != "αβγδε" || !utf8.ValidString(res.Text) {
		t.Fatalf("expected valid rune-truncated 'αβγδε' (truncated=true), got %q (valid=%v truncated=%v)", res.Text, utf8.ValidString(res.Text), res.Truncated)
	}

	// 3. Search returns clear HTTP <status> error on non-2xx responses instead of JSON decode error.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream overloaded", http.StatusServiceUnavailable)
	}))
	defer errSrv.Close()

	searchWC := &WebClient{SearchURL: errSrv.URL, AllowPrivateForT: true}
	if _, err := searchWC.Search(ctx, "pantheon", 3); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("expected clear HTTP 503 error from Search, got %v", err)
	}
}
