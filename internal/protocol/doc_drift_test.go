package protocol

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestDocsDoNotMentionRemovedOrNonexistentArtifacts enforces decision D18 in CI.
func TestDocsDoNotMentionRemovedOrNonexistentArtifacts(t *testing.T) {
	terms := []string{
		"stream_messages",
		"kv_meta",
		"role_policies",
		"usage_ledger",
		"scoreboard_events",
		"pgvector",
		"pgvectorscale",
		"hnsw",
		"diskann",
		"fts5",
		"awakeable",
		"gitship",
		"http/3",
		"http3",
		"quic",
		"tsnet",
		"zerourl",
		"criu",
		"iroh",
	}
	patterns := make([]struct {
		term string
		re   *regexp.Regexp
	}, 0, len(terms))
	for _, term := range terms {
		patterns = append(patterns, struct {
			term string
			re   *regexp.Regexp
		}{term, regexp.MustCompile(`(?i)(^|[^a-z0-9])` + regexp.QuoteMeta(term) + `([^a-z0-9]|$)`)})
	}
	files, err := filepath.Glob(filepath.Join("..", "..", "docs", "*.md"))
	if err != nil {
		t.Fatalf("glob docs: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no docs markdown files found")
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		text := string(data)
		for _, p := range patterns {
			if p.re.MatchString(text) {
				t.Errorf("%s mentions removed or nonexistent artifact %q", path, p.term)
			}
		}
	}
	t.Logf("checked %d docs files", len(files))
}
