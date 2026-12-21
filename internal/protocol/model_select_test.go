package protocol

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPerSpaceModelSelectionAndStatusOverlay(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	t.Cleanup(srv.CodeMode.Close)

	postSelect := func(body string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tanks/select", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/tanks/select %s => %d: %s", body, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode select: %v", err)
		}
		return out
	}

	getStatus := func(query string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/status"+query, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/status%s => %d: %s", query, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		return out
	}

	// 1. Set global Stream model.
	postSelect(`{"model":"gemini/gemini-4-neon"}`)
	// 2. Set Space-specific override for "pantheon" without changing global.
	sel := postSelect(`{"model":"alibaba/deepseek-v4.1-flash","project_id":"pantheon"}`)
	if sel["foreground_model"] != "alibaba/deepseek-v4.1-flash" {
		t.Fatalf("expected space model, got %#v", sel)
	}

	// 3. Global status keeps global model and exposes space_models map.
	stGlobal := getStatus("")
	if stGlobal["foreground_model"] != "gemini/gemini-4-neon" {
		t.Fatalf("global foreground_model = %#v, want gemini/gemini-4-neon", stGlobal["foreground_model"])
	}
	sm, _ := stGlobal["space_models"].(map[string]any)
	if sm["pantheon"] != "alibaba/deepseek-v4.1-flash" {
		t.Fatalf("space_models[pantheon] = %#v", sm)
	}

	// 4. Scoped status overlays foreground_model for project_id=pantheon.
	stSpace := getStatus("?project_id=pantheon")
	if stSpace["foreground_model"] != "alibaba/deepseek-v4.1-flash" {
		t.Fatalf("space status foreground_model = %#v", stSpace["foreground_model"])
	}

	// 5. Clearing Space override reverts project_id=pantheon back to global Stream default.
	postSelect(`{"project_id":"pantheon","clear":true}`)
	stCleared := getStatus("?project_id=pantheon")
	if stCleared["foreground_model"] != "gemini/gemini-4-neon" {
		t.Fatalf("cleared space foreground_model = %#v, want gemini/gemini-4-neon", stCleared["foreground_model"])
	}
}
