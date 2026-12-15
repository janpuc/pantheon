package protocol

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

func TestCycle7PushSubscribeRejectsNonHTTPSPrivateAndMissingKeys(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:   brain.NewEngine(store, "", ""),
		Router:  router.New(store, "gemini/gemini-4-neon"),
		Auth:    au,
		Broker:  NewBroker(),
		Version: "v1.16.7-test",
	}
	h := srv.Handler()

	cases := []struct {
		name string
		body string
	}{
		{"plain http", `{"endpoint":"http://web.push.apple.com/sub","keys":{"p256dh":"pub","auth":"sec"}}`},
		{"localhost ip", `{"endpoint":"https://127.0.0.1/push","keys":{"p256dh":"pub","auth":"sec"}}`},
		{"http localhost", `{"endpoint":"http://127.0.0.1:8080/push","keys":{"p256dh":"pub","auth":"sec"}}`},
		{"cloud metadata ip", `{"endpoint":"https://169.254.169.254/latest","keys":{"p256dh":"pub","auth":"sec"}}`},
		{"internal cluster svc", `{"endpoint":"https://agentgateway.ai.svc.cluster.local/push","keys":{"p256dh":"pub","auth":"sec"}}`},
		{"missing p256dh", `{"endpoint":"https://93.184.216.34/push","keys":{"p256dh":"","auth":"sec"}}`},
		{"missing auth", `{"endpoint":"https://93.184.216.34/push","keys":{"p256dh":"pub","auth":""}}`},
		{"empty endpoint", `{"endpoint":"","keys":{"p256dh":"pub","auth":"sec"}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/v1/push/subscribe", bytes.NewBufferString(tc.body)))
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("%s: expected 400, got %d body=%s", tc.name, rr.Code, rr.Body.String())
			}
		})
	}
}
