package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPushoverNotify(t *testing.T) {
	if p := NewPushover("", "user"); p != nil {
		t.Fatalf("expected nil pushover when token empty")
	}

	var gotTitle, gotMsg, gotURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotTitle = r.FormValue("title")
		gotMsg = r.FormValue("message")
		gotURL = r.FormValue("url")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	p := NewPushover("app-token", "user-key")
	p.Endpoint = srv.URL
	if err := p.Notify(context.Background(), "Verified build", "All sensors passed", "https://pantheon.example.com"); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if gotTitle != "Verified build" || gotMsg != "All sensors passed" || gotURL != "https://pantheon.example.com" {
		t.Fatalf("unexpected form fields: title=%q msg=%q url=%q", gotTitle, gotMsg, gotURL)
	}
}
