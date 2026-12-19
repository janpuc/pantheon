package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/janpuc/pantheon/internal/modelinfo"
)

func TestAPIAdapterMultiProviderDirectRoutingAndClaudeNoTemperature(t *testing.T) {
	var gwCalls, openaiCalls, openrouterCalls int
	var openaiModel, openaiAuth, openrouterModel, openrouterAuth string
	var anthropicPayload map[string]any

	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gwCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "from-gateway"}}},
		})
	}))
	defer gwSrv.Close()

	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openaiCalls++
		openaiAuth = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		openaiModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "from-openai"}}},
		})
	}))
	defer openaiSrv.Close()

	openrouterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openrouterCalls++
		openrouterAuth = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		openrouterModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "from-openrouter"}}},
		})
	}))
	defer openrouterSrv.Close()

	anthropicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anthropicPayload = nil
		_ = json.NewDecoder(r.Body).Decode(&anthropicPayload)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": " is ready"}}},
		})
	}))
	defer anthropicSrv.Close()

	api := NewAPIAdapter(gwSrv.URL, "gw-key", nil)
	api.Providers = map[string]ProviderEndpoint{
		"openai":     {BaseURL: openaiSrv.URL, APIKey: "oa-key"},
		"openrouter": {BaseURL: openrouterSrv.URL, APIKey: "or-key"},
		"anthropic":  {BaseURL: anthropicSrv.URL, APIKey: "an-key"},
	}

	// 1. Direct OpenAI provider strips "openai/" prefix by default.
	got, err := api.Complete(context.Background(), "openai/gpt-5-mini", "", "hi")
	if err != nil || got != "from-openai" || openaiCalls != 1 || openaiModel != "gpt-5-mini" || openaiAuth != "Bearer oa-key" {
		t.Fatalf("openai direct routing mismatch: got=%q err=%v calls=%d model=%q auth=%q", got, err, openaiCalls, openaiModel, openaiAuth)
	}

	// 2. OpenRouter preserves prefix by default.
	got, err = api.Complete(context.Background(), "openrouter/anthropic/claude-sonnet-5-5", "", "hi")
	if err != nil || got != "from-openrouter" || openrouterCalls != 1 || openrouterModel != "openrouter/anthropic/claude-sonnet-5-5" || openrouterAuth != "Bearer or-key" {
		t.Fatalf("openrouter routing mismatch: got=%q err=%v calls=%d model=%q auth=%q", got, err, openrouterCalls, openrouterModel, openrouterAuth)
	}

	// 3. Unmapped prefix falls back seamlessly to gateway.llmUrl.
	got, err = api.Complete(context.Background(), "gemini/gemini-4-neon", "", "hi")
	if err != nil || got != "from-gateway" || gwCalls != 1 {
		t.Fatalf("gateway fallback mismatch: got=%q err=%v calls=%d", got, err, gwCalls)
	}

	// 4. A model the config marks anthropicWire and omitTemperature omits both.
	t.Cleanup(func() { modelinfo.Load(nil) })
	modelinfo.Load(map[string]modelinfo.Info{"anthropic/claude-haiku-5-5": {Traits: modelinfo.Traits{AnthropicWire: true, OmitTemperature: true}}})
	_, err = api.CompleteSuggest(context.Background(), "anthropic/claude-haiku-5-5", "sys", "user", 16, 0.1)
	if err != nil {
		t.Fatalf("CompleteSuggest anthropic: %v", err)
	}
	if anthropicPayload["model"] != "claude-haiku-5-5" {
		t.Fatalf("expected stripped anthropic wire model 'claude-haiku-5-5', got %+v", anthropicPayload["model"])
	}
	if _, ok := anthropicPayload["temperature"]; ok {
		t.Fatalf("expected temperature omitted for Claude 5.5, got %+v", anthropicPayload)
	}
	if _, ok := anthropicPayload["chat_template_kwargs"]; ok {
		t.Fatalf("expected chat_template_kwargs omitted for Anthropic, got %+v", anthropicPayload)
	}
}
