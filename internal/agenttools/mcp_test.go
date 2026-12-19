package agenttools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRunToken(t *testing.T) {
	secret := []byte("Jefe")
	runID := "what do ya want for nothing?"
	token := RunToken(secret, runID)
	if token != "5bdcc146bf60754e6a042426089575c75a003f089d2739839dec58b964ec3843" ||
		!VerifyRunToken(secret, runID, token) || VerifyRunToken(secret, "other-run", token) ||
		VerifyRunToken(nil, runID, RunToken(nil, runID)) {
		t.Fatal("run token should be an HMAC bound to its run ID and a nonempty secret")
	}
}

func TestRunEpochTokenBindsEpoch(t *testing.T) {
	secret := []byte("Jefe")
	runID := "run-epoch-test"
	token := RunEpochToken(secret, runID, 1)
	if !VerifyRunEpochToken(secret, runID, 1, token) ||
		VerifyRunEpochToken(secret, runID, 2, token) ||
		VerifyRunEpochToken(secret, "other-run", 1, token) ||
		VerifyRunEpochToken(nil, runID, 1, RunEpochToken(nil, runID, 1)) ||
		VerifyRunEpochToken(secret, runID, 1, "") {
		t.Fatal("epoch token should be an HMAC bound to run ID, epoch, and a nonempty secret")
	}
}

func TestNewRunMCPHandler(t *testing.T) {
	tools, _ := localToolset(t, Options{
		QueryLogs: func(context.Context, string, int) (string, error) { return "query result", nil },
	})
	secret := []byte("test-secret")
	lookups := 0
	h := NewRunMCPHandler(func(id string) (*Toolset, bool) {
		lookups++
		return tools, id == "test-run"
	}, func(id, token string) bool { return VerifyRunToken(secret, id, token) })

	request := func(id, token, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/mcp/run/"+id, strings.NewReader(body))
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	for _, token := range []string{"", "bad-token", RunToken(secret, "other-run")} {
		before := lookups
		if rec := request("test-run", token, list); rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthorized request received HTTP %d: %s", rec.Code, rec.Body.String())
		}
		if token == "" && lookups != before {
			t.Fatalf("request without a bearer token reached lookup")
		}
	}
	if rec := request("inactive", RunToken(secret, "inactive"), list); rec.Code != http.StatusNotFound {
		t.Fatalf("inactive run received HTTP %d: %s", rec.Code, rec.Body.String())
	}

	goodToken := RunToken(secret, "test-run")
	call := func(body string, result any) {
		t.Helper()
		rec := request("test-run", goodToken, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("MCP HTTP %d: %s", rec.Code, rec.Body.String())
		}
		payload := rec.Body.String()
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
			for line := range strings.SplitSeq(payload, "\n") {
				if data, ok := strings.CutPrefix(line, "data:"); ok {
					payload = strings.TrimSpace(data)
					break
				}
			}
		}
		rpc := struct {
			Result any `json:"result"`
		}{Result: result}
		if err := json.Unmarshal([]byte(payload), &rpc); err != nil {
			t.Fatalf("decode MCP response %q: %v", payload, err)
		}
	}
	var listed struct {
		Tools []struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	call(list, &listed)
	want := make(map[string]string)
	for _, raw := range tools.schemas(func(string) bool { return true }) {
		fn := raw["function"].(map[string]any)
		params, err := json.Marshal(fn["parameters"])
		if err != nil {
			t.Fatal(err)
		}
		want[fn["name"].(string)] = string(params)
	}
	delete(want, "tools")
	delete(want, "use")
	for _, tool := range listed.Tools {
		if string(tool.InputSchema) != want[tool.Name] {
			t.Fatalf("unexpected MCP tool or mismatched schema: %s %s", tool.Name, tool.InputSchema)
		}
		delete(want, tool.Name)
	}
	if len(want) > 0 {
		t.Fatalf("MCP tools/list omitted tools: %v", want)
	}
	var finish struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent struct {
			Finished bool `json:"finished"`
		} `json:"structuredContent"`
	}
	call(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"finish","arguments":{"summary":"done"}}}`, &finish)
	if !finish.StructuredContent.Finished || len(finish.Content) != 1 || finish.Content[0].Text != "done" {
		t.Fatalf("invalid finish result: %+v", finish)
	}
}

func TestRunMCPHandlerRevalidatesBeforeToolDispatch(t *testing.T) {
	executed := false
	tools, _ := localToolset(t, Options{
		ExecCode: func(context.Context, string, map[string]func(context.Context, json.RawMessage) (string, error)) (string, error) {
			executed = true
			return "ran", nil
		},
	})
	secret := []byte("test-secret")
	verifyCalls := 0
	h := NewRunMCPHandler(func(id string) (*Toolset, bool) {
		return tools, id == "test-run"
	}, func(id, token string) bool {
		verifyCalls++
		return verifyCalls == 1 && VerifyRunToken(secret, id, token)
	})
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"code","arguments":{"script":"return 1"}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp/run/test-run", strings.NewReader(body))
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+RunToken(secret, "test-run"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if executed {
		t.Fatal("tool executed after the pre-dispatch epoch revalidation failed")
	}
	if verifyCalls < 2 {
		t.Fatalf("verify calls = %d, want outer auth and pre-dispatch revalidation", verifyCalls)
	}
	if rec.Code == http.StatusOK && !strings.Contains(strings.ToLower(rec.Body.String()), "unauthorized") && !strings.Contains(strings.ToLower(rec.Body.String()), "lease") {
		t.Fatalf("rejected call returned unexpected response HTTP %d: %s", rec.Code, rec.Body.String())
	}
}
