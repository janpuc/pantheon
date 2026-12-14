package notify

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type memPushStore struct {
	subs    []PushSubscription
	deleted []string
}

func (m *memPushStore) ListPushSubscriptions(context.Context) ([]PushSubscription, error) {
	return m.subs, nil
}

func (m *memPushStore) DeletePushSubscription(_ context.Context, endpoint string) error {
	m.deleted = append(m.deleted, endpoint)
	return nil
}

func TestWebPushEncryptVAPIDAndPruneExpired(t *testing.T) {
	keys, err := GenerateVAPIDKeys("mailto:test@example.com")
	if err != nil {
		t.Fatalf("GenerateVAPIDKeys: %v", err)
	}
	if keys.PublicKey == "" || keys.PrivateKey == "" {
		t.Fatalf("expected non-empty VAPID keys")
	}

	// Generate valid client subscription keys (P-256 + 16-byte auth).
	uaPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authSecret := make([]byte, 16)
	_, _ = rand.Read(authSecret)
	p256dh := base64.RawURLEncoding.EncodeToString(uaPriv.PublicKey().Bytes())
	authB64 := base64.RawURLEncoding.EncodeToString(authSecret)

	var gotAuth, gotEncoding string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/gone") {
			w.WriteHeader(http.StatusGone)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotEncoding = r.Header.Get("Content-Encoding")
		w.WriteHeader(http.StatusCreated)
	}))
	defer ts.Close()

	store := &memPushStore{
		subs: []PushSubscription{
			{ID: "1", Endpoint: ts.URL + "/ok", P256DH: p256dh, Auth: authB64},
			{ID: "2", Endpoint: ts.URL + "/gone", P256DH: p256dh, Auth: authB64},
		},
	}

	wp := NewWebPushNotifier(keys, store)
	if err := wp.Notify(context.Background(), "Pantheon Ready", "Verified build complete", "https://example.com"); err != nil {
		t.Fatalf("WebPush Notify failed: %v", err)
	}
	if !strings.HasPrefix(gotAuth, "vapid t=") || !strings.Contains(gotAuth, ", k="+keys.PublicKey) {
		t.Fatalf("unexpected VAPID Authorization header: %q", gotAuth)
	}
	if gotEncoding != "aes128gcm" {
		t.Fatalf("expected aes128gcm Content-Encoding, got %q", gotEncoding)
	}
	if len(store.deleted) != 1 || store.deleted[0] != ts.URL+"/gone" {
		t.Fatalf("expected expired 410 subscription to be pruned, got %v", store.deleted)
	}
}
