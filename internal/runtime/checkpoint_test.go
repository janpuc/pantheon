package runtime

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/client-go/rest"
)

func TestTryKubeletCRIUCheckpointSuccess(t *testing.T) {
	wantArchive := []byte("fake-criu-checkpoint-tar-archive-payload")
	var gotMethod, gotPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(wantArchive)
	}))
	defer srv.Close()

	cfg := &rest.Config{Host: srv.URL}
	res, err := TryKubeletCRIUCheckpoint(context.Background(), cfg, "node-1", "pantheon", "worker-pod-1", "worker")
	if err != nil {
		t.Fatalf("TryKubeletCRIUCheckpoint unexpected err: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q, want POST", gotMethod)
	}
	wantPath := "/api/v1/nodes/node-1/proxy/checkpoint/pantheon/worker-pod-1/worker"
	if gotPath != wantPath {
		t.Fatalf("path = %q, want %q", gotPath, wantPath)
	}
	if res.Kind != "criu" || res.NodeName != "node-1" || !bytes.Equal(res.Data, wantArchive) {
		t.Fatalf("unexpected CRIU result: kind=%q node=%q dataLen=%d", res.Kind, res.NodeName, len(res.Data))
	}
}

func TestTryKubeletCRIUCheckpointGracefulFallbacks(t *testing.T) {
	ctx := context.Background()

	// 1. Nil rest.Config
	res, err := TryKubeletCRIUCheckpoint(ctx, nil, "node-1", "default", "pod-1", "worker")
	if err != nil || res.Kind != "workspace" || res.FallbackReason == "" {
		t.Fatalf("nil restCfg fallback failed: res=%+v err=%v", res, err)
	}

	// 2. Missing podName / nodeName
	res, err = TryKubeletCRIUCheckpoint(ctx, &rest.Config{Host: "http://127.0.0.1:1"}, "", "default", "pod-1", "worker")
	if err != nil || res.Kind != "workspace" || res.FallbackReason == "" {
		t.Fatalf("empty nodeName fallback failed: res=%+v err=%v", res, err)
	}

	// 3. Unsupported kubelet (HTTP 404 / 501)
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "ContainerCheckpoint feature gate disabled", http.StatusNotFound)
	}))
	defer srv404.Close()

	res, err = TryKubeletCRIUCheckpoint(ctx, &rest.Config{Host: srv404.URL}, "node-1", "default", "pod-1", "worker")
	if err != nil || res.Kind != "workspace" || !strings.Contains(res.FallbackReason, "HTTP 404") {
		t.Fatalf("HTTP 404 fallback failed: res=%+v err=%v", res, err)
	}

	// 4. HTTP 200 with empty body
	srvEmpty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srvEmpty.Close()

	res, err = TryKubeletCRIUCheckpoint(ctx, &rest.Config{Host: srvEmpty.URL}, "node-1", "default", "pod-1", "worker")
	if err != nil || res.Kind != "workspace" || !strings.Contains(res.FallbackReason, "empty body") {
		t.Fatalf("empty body fallback failed: res=%+v err=%v", res, err)
	}
}
