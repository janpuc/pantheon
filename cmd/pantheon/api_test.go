package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testOpenAPISpec = `{
  "openapi": "3.1.0",
  "info": {"title": "Pantheon API", "version": "v1.7.0"},
  "paths": {
    "/api/v1/status": {
      "get": {
        "operationId": "status.get",
        "tags": ["status"],
        "summary": "Control plane status"
      }
    },
    "/api/v1/runs/{id}/steer": {
      "post": {
        "operationId": "runs.steer",
        "tags": ["runs"],
        "summary": "Inject a mid-run steering note",
        "parameters": [
          {"name": "id", "in": "path", "required": true, "description": "Run ID", "schema": {"type": "string"}}
        ],
        "requestBody": {
          "required": true,
          "content": {
            "application/json": {
              "schema": {
                "type": "object",
                "required": ["message"],
                "properties": {
                  "message": {"type": "string", "description": "Steering instruction"}
                }
              }
            }
          }
        }
      }
    },
    "/api/v1/runs": {
      "get": {
        "operationId": "runs.list",
        "tags": ["runs"],
        "summary": "List worker runs",
        "parameters": [
          {"name": "project_id", "in": "query", "schema": {"type": "string"}},
          {"name": "limit", "in": "query", "schema": {"type": "integer"}}
        ]
      }
    },
    "/api/v1/inbox/{id}/ship": {
      "post": {
        "operationId": "inbox.ship",
        "tags": ["inbox"],
        "summary": "Scan for secrets and open a GitHub pull request",
        "parameters": [
          {"name": "id", "in": "path", "required": true, "description": "Inbox task ID", "schema": {"type": "string"}}
        ],
        "requestBody": {
          "content": {
            "application/json": {
              "schema": {
                "type": "object",
                "properties": {
                  "draft": {"type": "boolean", "description": "Open pull request as draft"},
                  "base_branch": {"type": "string", "description": "Base branch"}
                }
              }
            }
          }
        }
      }
    },
    "/api/v1/superpowers/harvest": {
      "put": {
        "operationId": "harvest.set",
        "tags": ["harvest"],
        "summary": "Update spare-quota harvest policy",
        "requestBody": {
          "content": {
            "application/json": {
              "schema": {
                "type": "object",
                "properties": {
                  "enabled": {"type": "boolean", "description": "Enable harvesting"},
                  "min_remaining_pct": {"type": "number", "description": "Minimum remaining pct"}
                }
              }
            }
          }
        }
      }
    }
  }
}`

func TestNormalizeAPIPath(t *testing.T) {
	cases := map[string]string{
		"status":         "/api/v1/status",
		"/inbox":         "/api/v1/inbox",
		"/api/v1/policy": "/api/v1/policy",
		"/healthz":       "/healthz",
		"/readyz":        "/readyz",
		"runs/123/steps": "/api/v1/runs/123/steps",
	}
	for in, want := range cases {
		if got := normalizeAPIPath(in); got != want {
			t.Fatalf("normalizeAPIPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestForgeAPIChangeNumber(t *testing.T) {
	var path, space string
	const response = `{"space_id":"demo","short_id":"xyz","number":12,"display_id":"#12"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, space = r.URL.Path, r.URL.Query().Get("space_id")
		_, _ = w.Write([]byte(response))
	}))
	defer server.Close()
	client := &apiClient{baseURL: server.URL, http: server.Client()}
	op := resolvedOp{Method: http.MethodGet, Path: "/api/v1/forge/changes/{id}",
		PathParams: []openAPIParameter{{Name: "id"}}, QueryParams: []openAPIParameter{{Name: "space_id"}}}
	for _, tc := range []struct {
		ref, space string
	}{
		{"demo#12", ""},
		{"#12", "demo"},
		{"12", "demo"},
		{"chg-full", ""},
	} {
		var out bytes.Buffer
		inv := apiInvocation{}
		if tc.space != "" {
			inv.OpFlags = []opFlagToken{{Name: "space-id", Value: tc.space, HasVal: true}}
		}
		if err := executeResolvedOp(client, op, []string{tc.ref}, inv, nil, &out, true); err != nil {
			t.Fatal(err)
		}
		if path != "/api/v1/forge/changes/"+tc.ref || space != tc.space {
			t.Errorf("%q reached %q with Space %q", tc.ref, path, space)
		}
		if strings.Contains(out.String(), "xyz") || !strings.Contains(out.String(), `"display_id": "#12"`) {
			t.Errorf("unexpected formatted CLI response: %s", out.String())
		}
	}
	var out bytes.Buffer
	inv := apiInvocation{Positional: []string{"/forge/changes/demo#12"}, RawOutput: true}
	if err := executeRawPath(client, inv, nil, &out, false); err != nil || path != "/api/v1/forge/changes/demo#12" || out.String() != response {
		t.Fatalf("raw response: path=%q, out=%q, err=%v", path, out.String(), err)
	}
}

func TestOpenAPIOperationDrivenCLI(t *testing.T) {
	var gotMethod, gotPath, gotQuery, gotAuth string
	var gotBody map[string]any
	specHits := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/openapi.json" {
			specHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testOpenAPISpec))
			return
		}
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		gotBody = nil
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"nested":{"a":1}}`))
	}))
	defer srv.Close()

	client := &apiClient{baseURL: srv.URL, token: "secret-tok", http: srv.Client()}
	cacheDir := t.TempDir()

	// 1. 'pantheon api' lists grouped operations and caches OpenAPI spec.
	inv, err := parseAPIInvocation(nil)
	if err != nil {
		t.Fatalf("parse empty: %v", err)
	}
	var out bytes.Buffer
	if err := executeOpenAPI(client, inv, strings.NewReader(""), &out, true, cacheDir); err != nil {
		t.Fatalf("list ops: %v", err)
	}
	if !strings.Contains(out.String(), "runs steer") || !strings.Contains(out.String(), "inbox ship") || !strings.Contains(out.String(), "harvest set") {
		t.Fatalf("expected grouped operations in catalog, got:\n%s", out.String())
	}
	if specHits != 1 {
		t.Fatalf("expected 1 OpenAPI fetch, got %d", specHits)
	}

	// 2. 'pantheon api runs' lists actions under runs (using cached OpenAPI spec, 0 extra fetches).
	inv, _ = parseAPIInvocation([]string{"runs"})
	out.Reset()
	if err := executeOpenAPI(client, inv, strings.NewReader(""), &out, true, cacheDir); err != nil {
		t.Fatalf("list runs: %v", err)
	}
	if !strings.Contains(out.String(), "steer") || !strings.Contains(out.String(), "list") {
		t.Fatalf("expected runs actions, got:\n%s", out.String())
	}
	if specHits != 1 {
		t.Fatalf("expected cached OpenAPI spec without refetch, got hits=%d", specHits)
	}

	// 3. 'pantheon api status' runs single-action GET resource directly and formats compact JSON when piped.
	inv, _ = parseAPIInvocation([]string{"status"})
	out.Reset()
	if err := executeOpenAPI(client, inv, strings.NewReader(""), &out, false, cacheDir); err != nil {
		t.Fatalf("status: %v", err)
	}
	if gotMethod != http.MethodGet || gotPath != "/api/v1/status" || gotAuth != "Bearer secret-tok" {
		t.Fatalf("unexpected status request: %s %s auth=%q", gotMethod, gotPath, gotAuth)
	}
	if strings.TrimSpace(out.String()) != `{"ok":true,"nested":{"a":1}}` {
		t.Fatalf("expected compact JSON when piped, got %q", out.String())
	}

	// 4. 'pantheon api runs steer --help' renders live schema help.
	inv, _ = parseAPIInvocation([]string{"runs", "steer", "--help"})
	out.Reset()
	if err := executeOpenAPI(client, inv, strings.NewReader(""), &out, true, cacheDir); err != nil {
		t.Fatalf("runs steer --help: %v", err)
	}
	if !strings.Contains(out.String(), "POST /api/v1/runs/{id}/steer") || !strings.Contains(out.String(), "--message") {
		t.Fatalf("expected OpenAPI help for runs steer, got:\n%s", out.String())
	}

	// 5. Positional {id} binding + typed string/boolean/number coercion.
	inv, _ = parseAPIInvocation([]string{"inbox", "ship", "task-42", "--base-branch", "main", "--draft"})
	out.Reset()
	if err := executeOpenAPI(client, inv, strings.NewReader(""), &out, true, cacheDir); err != nil {
		t.Fatalf("inbox ship: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/v1/inbox/task-42/ship" {
		t.Fatalf("unexpected ship request: %s %s", gotMethod, gotPath)
	}
	if gotBody["draft"] != true || gotBody["base_branch"] != "main" {
		t.Fatalf("expected typed boolean draft=true and base_branch=main, got %#v", gotBody)
	}
	if !strings.Contains(out.String(), "\n  \"ok\": true") {
		t.Fatalf("expected pretty JSON on TTY, got %q", out.String())
	}

	// 6. Typed boolean + number coercion on PUT harvest set.
	inv, _ = parseAPIInvocation([]string{"harvest", "set", "--enabled", "true", "--min-remaining-pct", "40.5"})
	out.Reset()
	if err := executeOpenAPI(client, inv, strings.NewReader(""), &out, false, cacheDir); err != nil {
		t.Fatalf("harvest set: %v", err)
	}
	if gotMethod != http.MethodPut || gotPath != "/api/v1/superpowers/harvest" {
		t.Fatalf("unexpected harvest request: %s %s", gotMethod, gotPath)
	}
	if gotBody["enabled"] != true || gotBody["min_remaining_pct"] != 40.5 {
		t.Fatalf("unexpected harvest body: %#v", gotBody)
	}

	// 7. Query parameter binding on GET runs list.
	inv, _ = parseAPIInvocation([]string{"runs", "list", "--project-id", "demo", "--limit", "5"})
	out.Reset()
	if err := executeOpenAPI(client, inv, strings.NewReader(""), &out, false, cacheDir); err != nil {
		t.Fatalf("runs list: %v", err)
	}
	if gotPath != "/api/v1/runs" || !strings.Contains(gotQuery, "project_id=demo") || !strings.Contains(gotQuery, "limit=5") {
		t.Fatalf("unexpected query params: %s?%s", gotPath, gotQuery)
	}

	// 8. --dry-run prints HTTP method, URL, and JSON body without executing.
	gotPath = ""
	inv, _ = parseAPIInvocation([]string{"inbox", "ship", "--draft", "--dry-run"})
	out.Reset()
	if err := executeOpenAPI(client, inv, strings.NewReader(""), &out, true, cacheDir); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if gotPath != "" {
		t.Fatalf("dry-run must not send HTTP request, got %s", gotPath)
	}
	if !strings.Contains(out.String(), "POST "+srv.URL+"/api/v1/inbox/{id}/ship") || !strings.Contains(out.String(), `"draft": true`) {
		t.Fatalf("unexpected dry-run output:\n%s", out.String())
	}

	// 9. Raw path fallback ('pantheon api POST /inbox/t1/ship -F draft=true').
	inv, _ = parseAPIInvocation([]string{"POST", "/inbox/t1/ship", "-F", "draft=true"})
	out.Reset()
	if err := executeOpenAPI(client, inv, strings.NewReader(""), &out, false, cacheDir); err != nil {
		t.Fatalf("raw path fallback: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/v1/inbox/t1/ship" || gotBody["draft"] != true {
		t.Fatalf("unexpected raw fallback request: %s %s %#v", gotMethod, gotPath, gotBody)
	}

	// 10. --refresh bypasses cache and re-fetches /api/v1/openapi.json.
	inv, _ = parseAPIInvocation([]string{"--refresh"})
	out.Reset()
	if err := executeOpenAPI(client, inv, strings.NewReader(""), &out, false, cacheDir); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if specHits != 2 {
		t.Fatalf("expected --refresh to re-fetch OpenAPI spec, got hits=%d", specHits)
	}
}
