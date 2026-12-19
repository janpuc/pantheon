//go:build e2e

package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
)

type bridgeTestEngine struct {
	cm              *codemode.Engine
	lastSysPrompt   string
	lastDiscoverDTS string
	lastExecOutput  any
}

func (e *bridgeTestEngine) Name() string { return "api" }

func (e *bridgeTestEngine) RunTurn(ctx context.Context, req engine.TurnRequest, _ func(engine.StreamEvent)) (*engine.TurnResult, error) {
	e.lastSysPrompt = req.LocalSystemPrompt
	dts, err := e.cm.DiscoverAPIs(ctx, "local", nil)
	if err != nil {
		return nil, err
	}
	e.lastDiscoverDTS = dts
	if codemode.LocalBridgeFromContext(ctx) != nil {
		res, err := e.cm.ExecuteCode(ctx, codemode.ExecRequest{
			Code: `const f = local.readFile("README.md"); return f.content;`,
		})
		if err != nil {
			return nil, err
		}
		e.lastExecOutput = res.Result
	}
	return &engine.TurnResult{
		Engine: "api",
		Model:  req.Model,
		Text:   "bridge-ok",
	}, nil
}

func TestLocalBridgeWSRoundtripIsolationAndLocalCmdEndpoint(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	b := brain.NewEngine(store, "", "")
	cm := codemode.NewEngine(b, nil, nil)
	eng := &bridgeTestEngine{cm: cm}
	authN, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:    b,
		Router:   router.New(store, "test/model"),
		Engines:  engine.NewRegistry(eng),
		CodeMode: cm,
		Broker:   NewBroker(),
		Auth:     authN,
		Version:  "v1.15.0-test",
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Mouth-only isolation: WITHOUT a connected bridge, local.* MUST NOT exist in discover_apis or sandbox!
	noBridgeBody, _ := json.Marshal(map[string]any{
		"message": "check local tools when disconnected",
	})
	resp, err := http.Post(ts.URL+"/api/v1/stream/chat", "application/json", bytes.NewReader(noBridgeBody))
	if err != nil {
		t.Fatalf("chat without bridge: %v", err)
	}
	resp.Body.Close()
	if strings.Contains(eng.lastDiscoverDTS, "declare const local:") {
		t.Fatalf("expected local.* absent from discover_apis when bridge disconnected, got:\n%s", eng.lastDiscoverDTS)
	}
	if eng.lastSysPrompt != "" {
		t.Fatalf("expected empty LocalSystemPrompt when bridge disconnected, got %q", eng.lastSysPrompt)
	}
	// Also verify direct CodeMode execution without LocalBridge has typeof local === "undefined".
	isoRes, err := cm.ExecuteCode(ctx, codemode.ExecRequest{Code: `return typeof local;`})
	if err != nil {
		t.Fatalf("isolated codemode exec: %v", err)
	}
	if isoRes.Result != "undefined" {
		t.Fatalf("expected typeof local === 'undefined' for workers/unbridged calls, got %v", isoRes.Result)
	}

	// 2. Connect a reverse WebSocket Local Bridge client and verify live local.readFile RPC roundtrip!
	sessionID := "sess-bridge-test"
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/v1/local/bridge?session_id=" + sessionID
	wsConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial local bridge ws: %v", err)
	}

	// Serve mock local.readFile on the client side of the reverse WebSocket.
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		for {
			var env bridgeEnvelope
			if err := wsConn.ReadJSON(&env); err != nil {
				return
			}
			if env.Type == "call" && env.Method == "readFile" {
				_ = wsConn.WriteJSON(bridgeEnvelope{
					Type:   "result",
					CallID: env.CallID,
					OK:     true,
					Result: map[string]any{
						"path":       "README.md",
						"content":    "HELLO_FROM_LOCAL_BRIDGE",
						"size_bytes": 23,
					},
				})
			}
		}
	}()

	// Wait briefly for server registration.
	deadline := time.Now().Add(2 * time.Second)
	for !srv.localBridges().Has(sessionID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !srv.localBridges().Has(sessionID) {
		t.Fatal("expected local bridge session registered")
	}

	// Interactive Mouth chat with matching session_id gets local.* + Remote-vs-Local prompt!
	withBridgeBody, _ := json.Marshal(map[string]any{
		"message": "read my local README",
		"local_context": map[string]any{
			"session_id":       sessionID,
			"pinned_dir":       "/Users/dev/demo",
			"os":               "darwin",
			"arch":             "arm64",
			"shell":            "zsh",
			"git_branch":       "main",
			"bridge_connected": true,
			"local_on":         true,
		},
	})
	resp2, err := http.Post(ts.URL+"/api/v1/stream/chat", "application/json", bytes.NewReader(withBridgeBody))
	if err != nil {
		t.Fatalf("chat with bridge: %v", err)
	}
	resp2.Body.Close()

	if !strings.Contains(eng.lastDiscoverDTS, "declare const local:") {
		t.Fatalf("expected declare const local in discover_apis when bridge active, got:\n%s", eng.lastDiscoverDTS)
	}
	if !strings.Contains(eng.lastSysPrompt, "turned local access on") || !strings.Contains(eng.lastSysPrompt, "/Users/dev/demo") {
		t.Fatalf("expected the local access system prompt block, got:\n%s", eng.lastSysPrompt)
	}
	if !strings.Contains(eng.lastSysPrompt, "Do not mention bridges") {
		t.Fatalf("expected the prohibition on mentioning bridge plumbing, got:\n%s", eng.lastSysPrompt)
	}
	fishPrompt := buildRemoteVsLocalSystemPrompt(&localContext{
		OS:        "darwin",
		Arch:      "arm64",
		Shell:     "fish",
		ShellBin:  "/opt/homebrew/bin/fish",
		PinnedDir: "/Users/dev/demo",
		GitBranch: "main",
	})
	if !strings.Contains(fishPrompt, "POSIX /bin/sh -c") || !strings.Contains(fishPrompt, "/opt/homebrew/bin/fish") || !strings.Contains(fishPrompt, "local.batchWrite") || !strings.Contains(fishPrompt, "pantheon.createProject") {
		t.Fatalf("expected fast POSIX sh guidance, fish user shell metadata, and Code Mode batch cheat-sheet, got:\n%s", fishPrompt)
	}
	if eng.lastExecOutput != "HELLO_FROM_LOCAL_BRIDGE" {
		t.Fatalf("expected local.readFile RPC result HELLO_FROM_LOCAL_BRIDGE, got %v", eng.lastExecOutput)
	}

	// 3. Disconnect cleans up the ephemeral bridge entry automatically!
	_ = wsConn.Close()
	<-clientDone
	deadline = time.Now().Add(2 * time.Second)
	for srv.localBridges().Has(sessionID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.localBridges().Has(sessionID) {
		t.Fatal("expected disconnected bridge removed from registry")
	}

	// 4. POST /api/v1/stream/local-cmd records ! command output cleanly without triggering an LLM turn,
	//    and is exposed in OpenAPI 3.1 as stream.local_cmd!
	specResp, err := http.Get(ts.URL + "/api/v1/openapi.json")
	if err != nil {
		t.Fatalf("GET openapi.json: %v", err)
	}
	var specBuf bytes.Buffer
	_, _ = specBuf.ReadFrom(specResp.Body)
	specResp.Body.Close()
	if !strings.Contains(specBuf.String(), `"stream.local_cmd"`) {
		t.Fatalf("expected stream.local_cmd in OpenAPI 3.1 spec")
	}

	cmdPayload, _ := json.Marshal(map[string]any{
		"session_id":  "default",
		"project_id":  "",
		"command":     "git status -sb",
		"cwd":         filepath.ToSlash(os.TempDir()),
		"exit_code":   0,
		"duration_ms": 18,
		"output":      "## main\n",
	})
	cmdResp, err := http.Post(ts.URL+"/api/v1/stream/local-cmd", "application/json", bytes.NewReader(cmdPayload))
	if err != nil {
		t.Fatalf("POST /api/v1/stream/local-cmd: %v", err)
	}
	cmdResp.Body.Close()
	if cmdResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /api/v1/stream/local-cmd, got %d", cmdResp.StatusCode)
	}

	events, err := store.ListEvents(ctx, "", 10)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	foundLocalCmd := false
	for _, ev := range events {
		if ev.Kind == brain.EventLocalCmd && strings.Contains(string(ev.Payload), "git status -sb") {
			foundLocalCmd = true
			break
		}
	}
	if !foundLocalCmd {
		t.Fatalf("expected EventLocalCmd persisted in WAL events, got %+v", events)
	}
}
