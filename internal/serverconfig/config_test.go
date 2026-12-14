package serverconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadBrainAndRolesConfigWithEnvOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `roles:
  chat:
    primary: sub/provider/model-a
  microTask: local/small-model
brain:
  embedUrl: http://embed.local:8080/v1/
  embedModel: my-embed-v1
  rerankUrl: http://rerank.local:8080/v1/
  rerankModel: my-rerank-v1
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Roles.Chat.Primary != "sub/provider/model-a" || cfg.Roles.MicroTask != "local/small-model" {
		t.Fatalf("unexpected roles: %+v", cfg.Roles)
	}
	if cfg.Brain.EmbedURL != "http://embed.local:8080/v1" || cfg.Brain.EmbedModel != "my-embed-v1" {
		t.Fatalf("unexpected embed config: %+v", cfg.Brain)
	}
	if cfg.Brain.RerankURL != "http://rerank.local:8080/v1" || cfg.Brain.RerankModel != "my-rerank-v1" {
		t.Fatalf("unexpected rerank config: %+v", cfg.Brain)
	}

	overridden := ApplyEnv(cfg, func(k string) string {
		switch k {
		case "PANTHEON_EMBED_MODEL":
			return "override-embed"
		case "PANTHEON_RERANK_MODEL":
			return "override-rerank"
		default:
			return ""
		}
	})
	if overridden.Brain.EmbedModel != "override-embed" || overridden.Brain.RerankModel != "override-rerank" {
		t.Fatalf("env override failed: %+v", overridden.Brain)
	}
}
