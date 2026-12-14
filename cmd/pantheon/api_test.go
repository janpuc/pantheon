package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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

func TestExecuteAPIAutoMethodFieldsAndFormatting(t *testing.T) {
	var gotMethod, gotPath, gotAuth string
	var gotBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/endpoints":
			_, _ = w.Write([]byte(`{"endpoints":[{"method":"GET","path":"/api/v1/status","summary":"Server status"}]}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"nested":{"a":1}}`))
		}
	}))
	defer srv.Close()

	client := &apiClient{baseURL: srv.URL, token: "secret-tok", http: srv.Client()}

	// 1. Auto-POST with -f string and -F typed fields, piped compact JSON output.
	opts, err := parseAPIArgs([]string{"runs", "-f", "project_id=demo", "-F", "count=3", "-F", "enabled=true"})
	if err != nil {
		t.Fatalf("parseAPIArgs: %v", err)
	}
	var out bytes.Buffer
	if err := executeAPI(client, opts, strings.NewReader(""), &out, false); err != nil {
		t.Fatalf("executeAPI: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/v1/runs" || gotAuth != "Bearer secret-tok" {
		t.Fatalf("unexpected request: %s %s auth=%q", gotMethod, gotPath, gotAuth)
	}
	if gotBody["project_id"] != "demo" || gotBody["count"] != float64(3) || gotBody["enabled"] != true {
		t.Fatalf("unexpected typed body: %#v", gotBody)
	}
	if strings.TrimSpace(out.String()) != `{"ok":true,"nested":{"a":1}}` {
		t.Fatalf("expected compact JSON when piped, got %q", out.String())
	}

	// 2. Explicit PUT method + pretty TTY output.
	opts, err = parseAPIArgs([]string{"PUT", "superpowers/harvest", "-F", "enabled=false"})
	if err != nil {
		t.Fatalf("parseAPIArgs PUT: %v", err)
	}
	out.Reset()
	if err := executeAPI(client, opts, strings.NewReader(""), &out, true); err != nil {
		t.Fatalf("executeAPI PUT: %v", err)
	}
	if gotMethod != http.MethodPut || gotPath != "/api/v1/superpowers/harvest" {
		t.Fatalf("expected PUT /api/v1/superpowers/harvest, got %s %s", gotMethod, gotPath)
	}
	if !strings.Contains(out.String(), "\n  \"ok\": true") {
		t.Fatalf("expected pretty-printed JSON on TTY, got %q", out.String())
	}

	// 3. Stdin --input -.
	opts, err = parseAPIArgs([]string{"brain/recall", "--input", "-"})
	if err != nil {
		t.Fatalf("parseAPIArgs --input: %v", err)
	}
	out.Reset()
	gotBody = nil
	if err := executeAPI(client, opts, strings.NewReader(`{"query":"postgres"}`), &out, false); err != nil {
		t.Fatalf("executeAPI --input: %v", err)
	}
	if gotMethod != http.MethodPost || gotBody["query"] != "postgres" {
		t.Fatalf("expected POST with stdin JSON, got %s %#v", gotMethod, gotBody)
	}

	// 4. --list queries GET /api/v1/endpoints and renders table on TTY.
	opts, err = parseAPIArgs([]string{"--list"})
	if err != nil {
		t.Fatalf("parseAPIArgs --list: %v", err)
	}
	out.Reset()
	if err := executeAPI(client, opts, strings.NewReader(""), &out, true); err != nil {
		t.Fatalf("executeAPI --list: %v", err)
	}
	if !strings.Contains(out.String(), "GET") || !strings.Contains(out.String(), "/api/v1/status") || !strings.Contains(out.String(), "Server status") {
		t.Fatalf("expected endpoint table output, got %q", out.String())
	}
}
