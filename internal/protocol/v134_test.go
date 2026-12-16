package protocol

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestV134BlobsFreezeForkSyncAndPasskey(t *testing.T) {
	const tok = "crown-secret-token"
	_, handler := newTestForgeServer(t, tok)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	doReq := func(method, path string, body []byte, headers map[string]string) (*http.Response, []byte) {
		t.Helper()
		var r io.Reader
		if body != nil {
			r = bytes.NewReader(body)
		}
		req, err := http.NewRequest(method, ts.URL+path, r)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp, out
	}

	// 1. BLAKE3 blob upload, dedupe HEAD, Range GET, and X-Blake3 verification.
	payload := []byte("pantheon-v2-immortal-crown-blake3-blob-content")
	resp, raw := doReq(http.MethodPut, "/api/v1/blobs", payload, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("PUT /api/v1/blobs status=%d body=%s", resp.StatusCode, string(raw))
	}
	var meta struct {
		Hash         string `json:"hash"`
		SizeBytes    int64  `json:"size_bytes"`
		Deduplicated bool   `json:"deduplicated"`
	}
	_ = json.Unmarshal(raw, &meta)
	if len(meta.Hash) != 64 || meta.SizeBytes != int64(len(payload)) || meta.Deduplicated {
		t.Fatalf("unexpected blob meta: %+v", meta)
	}

	resp, _ = doReq(http.MethodHead, "/api/v1/blobs/"+meta.Hash, nil, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Blake3") != meta.Hash {
		t.Fatalf("HEAD /api/v1/blobs failed status=%d x-blake3=%q", resp.StatusCode, resp.Header.Get("X-Blake3"))
	}

	resp, raw = doReq(http.MethodPut, "/api/v1/blobs", payload, nil)
	_ = json.Unmarshal(raw, &meta)
	if resp.StatusCode != http.StatusCreated || !meta.Deduplicated {
		t.Fatalf("expected deduplicated=true on second upload, got %+v", meta)
	}

	resp, raw = doReq(http.MethodGet, "/api/v1/blobs/"+meta.Hash, nil, map[string]string{"Range": "bytes=0-7"})
	if resp.StatusCode != http.StatusPartialContent || string(raw) != "pantheon" {
		t.Fatalf("Range GET failed status=%d body=%q", resp.StatusCode, string(raw))
	}

	// 2. Freeze, Checkpoints, Resume, and Fork Here on a ForgeChange.
	doReq(http.MethodPost, "/api/v1/projects", []byte(`{"id":"crown-space","name":"Crown Space"}`), map[string]string{"Content-Type": "application/json"})
	resp, raw = doReq(http.MethodPost, "/api/v1/forge/changes", []byte(`{"space_id":"crown-space","title":"Base change","status":"ready","files":{"main.go":"package main\nfunc main(){}\n"}}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("sync change failed status=%d body=%s", resp.StatusCode, string(raw))
	}
	var ch brain.ForgeChange
	_ = json.Unmarshal(raw, &ch)

	resp, raw = doReq(http.MethodPost, "/api/v1/forge/changes/"+ch.ID+"/freeze", []byte(`{"step_num":2}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"frozen"`) {
		t.Fatalf("freeze failed status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, raw = doReq(http.MethodGet, "/api/v1/forge/changes/"+ch.ID+"/checkpoints", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"workspace"`) {
		t.Fatalf("checkpoints list failed status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, raw = doReq(http.MethodPost, "/api/v1/forge/changes/"+ch.ID+"/resume", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"ready"`) {
		t.Fatalf("resume failed status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, raw = doReq(http.MethodPost, "/api/v1/forge/changes/"+ch.ID+"/fork", []byte(`{"step_num":2,"model":"claude-opus","title":"Forked Opus Branch"}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusCreated || !strings.Contains(string(raw), ch.ID) {
		t.Fatalf("fork failed status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 3. Offline-first /api/v1/sync/snapshot with ETag -> 304 Not Modified.
	resp, raw = doReq(http.MethodGet, "/api/v1/sync/snapshot", nil, nil)
	etag := resp.Header.Get("ETag")
	if resp.StatusCode != http.StatusOK || etag == "" || !strings.Contains(string(raw), "crown-space") {
		t.Fatalf("sync snapshot failed status=%d etag=%q body=%s", resp.StatusCode, etag, string(raw))
	}
	resp, _ = doReq(http.MethodGet, "/api/v1/sync/snapshot", nil, map[string]string{"If-None-Match": etag})
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified on matching ETag, got %d", resp.StatusCode)
	}

	// 4. WebAuthn Passkey login/begin (unauthenticated public route) + register/begin (authenticated).
	unauthResp, err := http.Post(ts.URL+"/api/v1/auth/passkey/login/begin", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	unauthBody, _ := io.ReadAll(unauthResp.Body)
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusOK || !strings.Contains(string(unauthBody), `"challenge_id"`) || !strings.Contains(string(unauthBody), `"prf"`) {
		t.Fatalf("passkey login/begin failed status=%d body=%s", unauthResp.StatusCode, string(unauthBody))
	}

	resp, raw = doReq(http.MethodPost, "/api/v1/auth/passkey/register/begin", []byte(`{"name":"TouchID"}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"publicKey"`) {
		t.Fatalf("passkey register/begin failed status=%d body=%s", resp.StatusCode, string(raw))
	}
}
