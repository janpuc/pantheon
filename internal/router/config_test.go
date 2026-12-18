package router

import "testing"

func TestLegacyGooglePoolNormalizesForRecognizedModels(t *testing.T) {
	clean := SanitizeModelsConfig([]ModelConfig{
		{ID: "sub/agy/gemini-demo", Pool: "google"},
		{ID: "sub/agy/claude-demo", Pool: "google"},
		{ID: "sub/google-ai-ultra/gemini-demo", Pool: "google"},
		{ID: "sub/agy/unknown-alias", Pool: "google"},
		{ID: "sub/claude/claude-demo", Pool: "google"},
	})
	if len(clean) != 5 {
		t.Fatalf("got %d models, want 5", len(clean))
	}
	want := map[string]string{
		"sub/agy/gemini-demo":             "google-gemini",
		"sub/agy/claude-demo":             "google-claude-gpt",
		"sub/google-ai-ultra/gemini-demo": "google-ai-ultra",
		"sub/agy/unknown-alias":           "google",
		"sub/claude/claude-demo":          "google",
	}
	for _, mc := range clean {
		if got := mc.Pool; got != want[mc.LogicalModel()] {
			t.Errorf("%s pool = %q, want %q", mc.LogicalModel(), got, want[mc.LogicalModel()])
		}
	}
}

func TestLegacyGooglePoolKeepsExplicitOtherPools(t *testing.T) {
	clean := SanitizeModelsConfig([]ModelConfig{
		{ID: "sub/agy/gemini-demo", Pool: "claude"},
		{ID: "minimax/minimax-text", Pool: "minimax"},
	})
	if len(clean) != 2 || clean[0].Pool != "claude" || clean[1].Pool != "minimax" {
		t.Fatalf("explicit pools were rewritten: %+v", clean)
	}
}
