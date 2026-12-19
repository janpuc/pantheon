//go:build e2e

package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestRedPNGBase64(t *testing.T) (raw []byte, b64 string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	red := color.RGBA{R: 255, G: 0, B: 0, A: 255}
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, red)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	raw = buf.Bytes()
	return raw, base64.StdEncoding.EncodeToString(raw)
}

func TestRemoteSubRequestImagesJSONRoundTrip(t *testing.T) {
	_, b64 := makeTestRedPNGBase64(t)
	orig := RemoteSubRequest{
		Adapter:    "acp",
		Model:      "sub/agy/gemini-4-neon",
		UserPrompt: "What color is this?",
		Images: []ImageAttachment{
			{Filename: "red.png", MimeType: "image/png", DataBase64: b64, ArtifactID: "01IMG1"},
		},
	}
	wire, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("marshal RemoteSubRequest: %v", err)
	}
	var decoded RemoteSubRequest
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatalf("unmarshal RemoteSubRequest: %v", err)
	}
	if len(decoded.Images) != 1 || decoded.Images[0].MimeType != "image/png" || decoded.Images[0].DataBase64 != b64 || decoded.Images[0].ArtifactID != "01IMG1" {
		t.Fatalf("unexpected decoded images: %+v", decoded.Images)
	}

	var received RemoteSubRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode server request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&TurnResult{Engine: "acp", Model: received.Model, Text: "red"})
	}))
	defer ts.Close()

	adapter := NewRemoteSubAdapter("acp", ts.URL, "", "")
	res, err := adapter.RunTurn(context.Background(), TurnRequest{
		Model:      "sub/agy/gemini-4-neon",
		UserPrompt: "What color is this?",
		Images:     orig.Images,
	}, nil)
	if err != nil {
		t.Fatalf("RemoteSubAdapter.RunTurn: %v", err)
	}
	if res.Text != "red" || len(received.Images) != 1 || received.Images[0].DataBase64 != b64 {
		t.Fatalf("expected forwarded image payload, got res=%+v received=%+v", res, received.Images)
	}
}

func TestACPPromptBlocksMultimodal(t *testing.T) {
	_, b64 := makeTestRedPNGBase64(t)
	blocks := buildACPPromptBlocks("Describe both images", []ImageAttachment{
		{Filename: "one.png", MimeType: "image/png", DataBase64: b64},
		{Filename: "two.webp", MimeType: "image/webp", DataBase64: b64},
	})
	if len(blocks) != 3 {
		t.Fatalf("expected 3 ACP content blocks (1 text + 2 images), got %d", len(blocks))
	}
	raw, err := json.Marshal(blocks)
	if err != nil {
		t.Fatalf("marshal ACP blocks: %v", err)
	}
	var parsed []map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal ACP blocks: %v", err)
	}
	if parsed[0]["type"] != "text" || parsed[0]["text"] != "Describe both images" {
		t.Fatalf("unexpected text block: %+v", parsed[0])
	}
	if parsed[1]["type"] != "image" || parsed[1]["mimeType"] != "image/png" || parsed[1]["data"] != b64 {
		t.Fatalf("unexpected image block 1: %+v", parsed[1])
	}
	if parsed[2]["type"] != "image" || parsed[2]["mimeType"] != "image/webp" || parsed[2]["data"] != b64 {
		t.Fatalf("unexpected image block 2: %+v", parsed[2])
	}
}

func TestAPIAdapterMultimodalOpenAIPayload(t *testing.T) {
	_, b64 := makeTestRedPNGBase64(t)
	var capturedBodies []map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode openai body: %v", err)
		}
		capturedBodies = append(capturedBodies, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"It is bright red."}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	defer ts.Close()

	adapter := NewAPIAdapter(ts.URL, "test-key", nil)
	// Test both non-streaming and streaming (with onEvent) paths.
	for _, withEvents := range []bool{false, true} {
		var cb func(StreamEvent)
		if withEvents {
			cb = func(StreamEvent) {}
		}
		res, err := adapter.RunTurn(context.Background(), TurnRequest{
			Model:      "openai/gpt-vision",
			UserPrompt: "What color is this image?",
			Images: []ImageAttachment{
				{Filename: "red.png", MimeType: "image/png", DataBase64: b64},
			},
		}, cb)
		if err != nil {
			t.Fatalf("APIAdapter.RunTurn(stream=%v): %v", withEvents, err)
		}
		if res.Text != "It is bright red." {
			t.Fatalf("unexpected reply: %q", res.Text)
		}
	}

	if len(capturedBodies) != 2 {
		t.Fatalf("expected 2 captured requests, got %d", len(capturedBodies))
	}
	wantURL := "data:image/png;base64," + b64
	for i, body := range capturedBodies {
		msgs := body["messages"].([]any)
		last := msgs[len(msgs)-1].(map[string]any)
		parts, ok := last["content"].([]any)
		if !ok || len(parts) != 2 {
			t.Fatalf("req[%d]: expected multimodal content array of length 2, got %#v", i, last["content"])
		}
		p0 := parts[0].(map[string]any)
		p1 := parts[1].(map[string]any)
		imgURL := p1["image_url"].(map[string]any)["url"].(string)
		if p0["type"] != "text" || p1["type"] != "image_url" || imgURL != wantURL {
			t.Fatalf("req[%d]: unexpected multimodal parts: p0=%+v p1=%+v", i, p0, p1)
		}
	}
}

func TestPiRPCAdapterMultimodalPayload(t *testing.T) {
	_, b64 := makeTestRedPNGBase64(t)
	tmp := t.TempDir()
	capturePath := filepath.Join(tmp, "pi-stdin.json")
	script := filepath.Join(tmp, "mock-pi-img.sh")
	body := `#!/bin/sh
read -r line
printf '%s' "$line" > "` + capturePath + `"
echo '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"red"}}'
echo '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"red"}]}]}'
sleep 2
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write mock pi: %v", err)
	}
	adapter := NewPiRPCAdapter(script)
	res, err := adapter.RunTurn(context.Background(), TurnRequest{
		Model:      "sub/google-ai-ultra/gemini-4-neon",
		UserPrompt: "What color?",
		Images: []ImageAttachment{
			{Filename: "red.png", MimeType: "image/png", DataBase64: b64},
		},
	}, nil)
	if err != nil {
		t.Fatalf("PiRPCAdapter.RunTurn: %v", err)
	}
	if res.Text != "red" {
		t.Fatalf("unexpected text: %q", res.Text)
	}
	raw, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatalf("read captured stdin: %v", err)
	}
	var rpcReq map[string]any
	if err := json.Unmarshal(raw, &rpcReq); err != nil {
		t.Fatalf("unmarshal pi stdin: %v", err)
	}
	imgs, ok := rpcReq["images"].([]any)
	if !ok || len(imgs) != 1 {
		t.Fatalf("expected 1 image in pi-rpc prompt payload, got %+v", rpcReq)
	}
	img0 := imgs[0].(map[string]any)
	if img0["type"] != "image" || img0["mimeType"] != "image/png" || img0["data"] != b64 {
		t.Fatalf("unexpected pi-rpc image entry: %+v", img0)
	}
}

func TestClaudeCLIAdapterMultimodalStreamJSON(t *testing.T) {
	t.Setenv("PANTHEON_CLAUDE_WARM_STANDBY", "0")
	_, b64 := makeTestRedPNGBase64(t)
	tmp := t.TempDir()
	captureStdin := filepath.Join(tmp, "claude-stdin.json")
	captureArgs := filepath.Join(tmp, "claude-args.txt")
	script := filepath.Join(tmp, "mock-claude-img.sh")
	body := `#!/bin/sh
printf '%s' "$*" > "` + captureArgs + `"
cat > "` + captureStdin + `"
echo '{"type":"system","subtype":"init"}'
echo '{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"Checking pixels"},{"type":"text","text":"Bright red"}]}}'
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"Bright red","usage":{"input_tokens":12,"output_tokens":4}}'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write mock claude: %v", err)
	}
	adapter := NewClaudeCLIAdapter(script)
	res, err := adapter.RunTurn(context.Background(), TurnRequest{
		Model:      "sub/claude/claude-opus-5-5",
		UserPrompt: "What color is attached?",
		Images: []ImageAttachment{
			{Filename: "red.png", MimeType: "image/png", DataBase64: b64},
		},
	}, nil)
	if err != nil {
		t.Fatalf("ClaudeCLIAdapter.RunTurn: %v", err)
	}
	if res.Text != "Bright red" || res.Thinking != "Checking pixels" {
		t.Fatalf("unexpected claude result: %+v", res)
	}
	argsRaw, _ := os.ReadFile(captureArgs)
	argsStr := string(argsRaw)
	for _, want := range []string{"--input-format stream-json", "--output-format stream-json", "--verbose"} {
		if !strings.Contains(argsStr, want) {
			t.Fatalf("expected %q in claude args, got %q", want, argsStr)
		}
	}
	stdinRaw, err := os.ReadFile(captureStdin)
	if err != nil {
		t.Fatalf("read captured stdin: %v", err)
	}
	var payload struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content []struct {
				Type   string `json:"type"`
				Text   string `json:"text"`
				Source *struct {
					Type      string `json:"type"`
					MediaType string `json:"media_type"`
					Data      string `json:"data"`
				} `json:"source"`
			} `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdinRaw), &payload); err != nil {
		t.Fatalf("unmarshal claude stream-json stdin: %v", err)
	}
	if payload.Type != "user" || len(payload.Message.Content) != 2 {
		t.Fatalf("unexpected claude stream-json input: %+v", payload)
	}
	imgBlk := payload.Message.Content[1]
	if imgBlk.Type != "image" || imgBlk.Source == nil || imgBlk.Source.Type != "base64" || imgBlk.Source.MediaType != "image/png" || imgBlk.Source.Data != b64 {
		t.Fatalf("unexpected claude image block: %+v", imgBlk)
	}
}

func TestCodexCLIAdapterMultimodalTempImageFlags(t *testing.T) {
	rawPNG, b64 := makeTestRedPNGBase64(t)
	tmp := t.TempDir()
	capturePath := filepath.Join(tmp, "img-path.txt")
	captureBytes := filepath.Join(tmp, "img-copy.png")
	script := filepath.Join(tmp, "mock-codex-img.sh")
	body := `#!/bin/sh
prev=""
for arg in "$@"; do
  if [ "$prev" = "-i" ]; then
    printf '%s' "$arg" > "` + capturePath + `"
    cp "$arg" "` + captureBytes + `"
  fi
  prev="$arg"
done
echo '{"type":"item.completed","item":{"id":"i1","type":"agent_message","text":"Red square","phase":"final_answer"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":100,"output_tokens":10}}'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write mock codex: %v", err)
	}
	adapter := NewCodexCLIAdapter(script, tmp)
	res, err := adapter.RunTurn(context.Background(), TurnRequest{
		Model:      "sub/codex/gpt-6.3-astra",
		UserPrompt: "Identify color",
		Images: []ImageAttachment{
			{Filename: "red.png", MimeType: "image/png", DataBase64: b64},
		},
	}, nil)
	if err != nil {
		t.Fatalf("CodexCLIAdapter.RunTurn: %v", err)
	}
	if res.Text != "Red square" {
		t.Fatalf("unexpected codex reply: %q", res.Text)
	}
	imgPathRaw, err := os.ReadFile(capturePath)
	if err != nil || strings.TrimSpace(string(imgPathRaw)) == "" {
		t.Fatalf("expected -i <path> flag passed to codex exec, err=%v", err)
	}
	imgPath := strings.TrimSpace(string(imgPathRaw))
	copied, err := os.ReadFile(captureBytes)
	if err != nil || !bytes.Equal(copied, rawPNG) {
		t.Fatalf("expected decoded PNG bytes written to -i path (got %d bytes, want %d)", len(copied), len(rawPNG))
	}
	// Verify temporary image directory was cleaned up via defer os.RemoveAll.
	if _, err := os.Stat(imgPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp image path %q to be cleaned up after RunTurn, stat err=%v", imgPath, err)
	}
}
