package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRemoteSubAdapterAndStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sub-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/status":
			_ = json.NewEncoder(w).Encode(SubRunnerStatus{
				Enabled:   true,
				Reachable: true,
				CLIs: []SubCLIStatus{
					{Name: "pi", Adapter: "pi-rpc", Installed: true, Authenticated: true},
					{Name: "claude", Adapter: "acp", Installed: true, Authenticated: false},
				},
			})
		case "/v1/turn":
			var req RemoteSubRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.MCPServerURL != "http://pantheon:8080/mcp" || req.MCPToken != "mcp-tok" {
				t.Errorf("unexpected MCP forwarding: %+v", req)
			}
			_ = json.NewEncoder(w).Encode(TurnResult{
				Engine: req.Adapter,
				Model:  req.Model,
				Text:   "Parity verified via pantheon-sub-runner.",
				Steps:  1,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st := FetchSubRunnerStatus(context.Background(), srv.URL, "sub-secret")
	if !st.Enabled || !st.Reachable || len(st.CLIs) != 2 || !st.CLIs[0].Authenticated {
		t.Fatalf("unexpected sub runner status: %+v", st)
	}

	adapter := NewRemoteSubAdapter("pi-rpc", srv.URL, "sub-secret", "pi")
	res, err := adapter.RunTurn(context.Background(), TurnRequest{
		Model:        "gemini/gemini-4-neon",
		UserPrompt:   "hello",
		MCPServerURL: "http://pantheon:8080/mcp",
		MCPToken:     "mcp-tok",
	}, nil)
	if err != nil {
		t.Fatalf("RemoteSubAdapter.RunTurn: %v", err)
	}
	if res.Text != "Parity verified via pantheon-sub-runner." {
		t.Fatalf("unexpected text: %q", res.Text)
	}
}
