package workflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/fabric"
	"github.com/janpuc/pantheon/internal/runtime"
)

const (
	maxStaticPreviewFiles     = 200
	maxStaticPreviewFileBytes = 2 << 20
	maxStaticPreviewBytes     = 8 << 20
)

type previewSourceFile struct {
	key string
	rel string
}

type previewState struct {
	blobsOnce sync.Once
	blobsErr  error
	holds     sync.Map
	pages     pageChecks
}

var previewStateInitMu sync.Mutex

func (m *Manager) ensurePreviewState() *previewState {
	previewStateInitMu.Lock()
	defer previewStateInitMu.Unlock()
	if m.previewState == nil {
		m.previewState = &previewState{}
	}
	return m.previewState
}

func (m *Manager) previewHeld(runID string) bool {
	previewStateInitMu.Lock()
	state := m.previewState
	previewStateInitMu.Unlock()
	if state == nil {
		return false
	}
	_, ok := state.holds.Load(runID)
	return ok
}

func (m *Manager) previewBlobStore() (*fabric.BlobStore, error) {
	state := m.ensurePreviewState()
	state.blobsOnce.Do(func() {
		if m.Blobs != nil {
			return
		}
		dir := strings.TrimSpace(os.Getenv("PANTHEON_BLOBS_DIR"))
		if dir == "" {
			dir = filepath.Join(os.TempDir(), "pantheon-blobs")
		}
		bs, err := fabric.NewBlobStore(dir, fabric.IrohConfig{})
		if err != nil {
			state.blobsErr = err
			return
		}
		m.Blobs = bs
	})
	return m.Blobs, state.blobsErr
}

func previewScreenshotEnabled(req agenttools.PreviewRequest) bool {
	return req.CaptureScreenshot == nil || *req.CaptureScreenshot
}

func cleanPreviewPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ".", nil
	}
	if strings.ContainsRune(trimmed, '\x00') || strings.Contains(trimmed, `\`) {
		return "", agenttools.PolicyRefusal("preview path must be a relative workspace path")
	}
	clean := path.Clean(trimmed)
	if clean == "." {
		return ".", nil
	}
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", agenttools.PolicyRefusal("preview path must stay inside the workspace")
	}
	for part := range strings.SplitSeq(clean, "/") {
		if part == ".git" || part == "node_modules" {
			return "", agenttools.PolicyRefusal("preview path cannot include %s", part)
		}
	}
	return clean, nil
}

func isStaticPreviewFile(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".html", ".htm", ".css", ".js", ".mjs", ".svg", ".json":
		return true
	}
	return false
}

func (m *Manager) publishAgentPreview(ctx context.Context, in RunInput, h runtime.SandboxHandle, req agenttools.PreviewRequest) (agenttools.PreviewResult, error) {
	if m.Brain == nil || m.Brain.Store == nil {
		return agenttools.PreviewResult{}, fmt.Errorf("brain store is not configured")
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = "static"
	}
	if kind != "static" && kind != "dynamic" {
		return agenttools.PreviewResult{}, fmt.Errorf("preview kind must be static or dynamic")
	}
	agentID := firstNonEmpty(strings.TrimSpace(in.RunID), strings.TrimSpace(h.ID))
	if agentID == "" {
		return agenttools.PreviewResult{}, fmt.Errorf("agent id is required")
	}
	p := &brain.Preview{AgentID: agentID, SpaceID: strings.TrimSpace(in.ProjectID), Kind: kind, URL: "/preview/" + agentID + "/"}
	if existing, err := m.Brain.Store.GetActivePreviewForAgent(ctx, agentID, ""); err == nil && existing != nil {
		p.ID, p.CreatedAt = existing.ID, existing.CreatedAt
	}
	var pageURL, checkURL string
	switch kind {
	case "static":
		files, entryRel, err := m.collectStaticPreviewFiles(ctx, h, req)
		if err != nil {
			return agenttools.PreviewResult{}, err
		}
		bundle, err := json.Marshal(map[string]any{"files": files})
		if err != nil {
			return agenttools.PreviewResult{}, err
		}
		blobs, err := m.previewBlobStore()
		if err != nil {
			return agenttools.PreviewResult{}, err
		}
		meta, err := blobs.Put(ctx, bytes.NewReader(bundle), maxStaticPreviewBytes)
		if err != nil {
			return agenttools.PreviewResult{}, fmt.Errorf("store static preview blob: %w", err)
		}
		p.BlobHash = meta.Hash
		if entryRel != "" {
			checkURL = (&url.URL{Scheme: "file", Path: path.Join(h.WorkDir, entryRel)}).String()
			if previewScreenshotEnabled(req) {
				pageURL = checkURL
			}
		}
	case "dynamic":
		if req.Port <= 0 || req.Port > 65535 {
			return agenttools.PreviewResult{}, fmt.Errorf("dynamic preview requires a port between 1 and 65535")
		}
		targetURL, err := m.previewTargetURL(ctx, h, req.Port)
		if err != nil {
			return agenttools.PreviewResult{}, err
		}
		held := h
		held.HoldForPreview = true
		sandboxJSON, err := json.Marshal(held)
		if err != nil {
			return agenttools.PreviewResult{}, err
		}
		expires := time.Now().UTC().Add(brain.DefaultPreviewTTL)
		p.TargetURL, p.SandboxJSON, p.ExpiresAt = targetURL, sandboxJSON, &expires
		m.ensurePreviewState().holds.Store(agentID, held)
		checkURL = targetURL
		if previewScreenshotEnabled(req) {
			pageURL = targetURL
		}
	}
	if checkURL != "" {
		m.ensurePreviewState().pages.byAgent.Store(agentID, checkURL)
	}
	if pageURL != "" {
		if artID := m.capturePreviewScreenshot(ctx, in, h, pageURL); artID != "" {
			p.ArtifactID = artID
		}
	}
	if err := m.Brain.Store.UpsertPreview(ctx, p); err != nil {
		if kind == "dynamic" {
			m.ensurePreviewState().holds.Delete(agentID)
		}
		return agenttools.PreviewResult{}, err
	}
	return agenttools.PreviewResult{
		ID: p.ID, Kind: p.Kind, URL: p.URL, BlobHash: p.BlobHash,
		TargetURL: p.TargetURL, ScreenshotArtifactID: p.ArtifactID,
	}, nil
}

func (m *Manager) collectStaticPreviewFiles(ctx context.Context, h runtime.SandboxHandle, req agenttools.PreviewRequest) (map[string]string, string, error) {
	if m.Runtime == nil {
		return nil, "", fmt.Errorf("worker runtime is not configured")
	}
	var sources []previewSourceFile
	if len(req.Files) > 0 {
		var cleaned []string
		for _, raw := range req.Files {
			rel, err := cleanPreviewPath(raw)
			if err != nil {
				return nil, "", err
			}
			if rel != "." && isStaticPreviewFile(rel) {
				cleaned = append(cleaned, rel)
			}
		}
		slices.Sort(cleaned)
		cleaned = slices.Compact(cleaned)
		if len(cleaned) == 0 {
			return nil, "", fmt.Errorf("no static preview files were selected")
		}
		common := path.Dir(cleaned[0])
		for _, rel := range cleaned[1:] {
			if path.Dir(rel) != common {
				common = "."
				break
			}
		}
		for _, rel := range cleaned {
			key := rel
			if common != "." {
				key = strings.TrimPrefix(rel, common+"/")
			}
			sources = append(sources, previewSourceFile{key: key, rel: rel})
		}
	} else {
		root, err := cleanPreviewPath(req.Path)
		if err != nil {
			return nil, "", err
		}
		listScript := `root="$1"; if [ -d "$root" ]; then find "$root" -type f -print; elif [ -f "$root" ]; then printf '%s\n' "$root"; else exit 2; fi`
		res, err := m.Runtime.Exec(ctx, h, []string{"sh", "-ec", listScript, "_", root}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second})
		if err != nil || res.ExitCode != 0 {
			return nil, "", fmt.Errorf("could not list static preview files")
		}
		var rels []string
		for line := range strings.SplitSeq(res.Stdout, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			rel, err := cleanPreviewPath(strings.TrimPrefix(line, "./"))
			if err != nil || !isStaticPreviewFile(rel) {
				continue
			}
			rels = append(rels, rel)
		}
		slices.Sort(rels)
		rels = slices.Compact(rels)
		if len(rels) == 0 {
			return nil, "", fmt.Errorf("no static preview files found")
		}
		if len(rels) > maxStaticPreviewFiles {
			rels = rels[:maxStaticPreviewFiles]
		}
		singleFile := root != "." && len(rels) == 1 && rels[0] == root
		dirPrefix := ""
		if root != "." && !singleFile {
			dirPrefix = strings.TrimSuffix(root, "/") + "/"
		}
		for _, rel := range rels {
			key := rel
			if singleFile {
				key = path.Base(rel)
			} else if dirPrefix != "" {
				key = strings.TrimPrefix(rel, dirPrefix)
			}
			if key == "" || key == "." || strings.HasPrefix(key, "../") {
				continue
			}
			sources = append(sources, previewSourceFile{key: key, rel: rel})
		}
	}
	if len(sources) == 0 {
		return nil, "", fmt.Errorf("no static preview files found")
	}
	files := make(map[string]string, len(sources))
	total, entryRel := 0, ""
	for _, src := range sources {
		data, err := m.readPreviewFile(ctx, h, src.rel)
		if err != nil {
			return nil, "", err
		}
		total += len(data)
		if total > maxStaticPreviewBytes {
			return nil, "", fmt.Errorf("static preview bundle exceeds %d bytes", maxStaticPreviewBytes)
		}
		files[src.key] = string(data)
		low := strings.ToLower(src.key)
		if entryRel == "" && low == "index.html" {
			entryRel = src.rel
		}
		if entryRel == "" && (strings.HasSuffix(low, ".html") || strings.HasSuffix(low, ".htm")) {
			entryRel = src.rel
		}
	}
	return files, entryRel, nil
}

func (m *Manager) readPreviewFile(ctx context.Context, h runtime.SandboxHandle, rel string) ([]byte, error) {
	script := `f="$1"; [ -f "$f" ] || exit 2; size=$(wc -c < "$f"); [ "$size" -le "$2" ] || exit 3; base64 "$f" | tr -d '\n'`
	res, err := m.Runtime.Exec(ctx, h, []string{"sh", "-ec", script, "_", rel, strconv.Itoa(maxStaticPreviewFileBytes)}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second})
	if err != nil || res.ExitCode != 0 {
		return nil, fmt.Errorf("could not read preview file %q", rel)
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(res.Stdout))
	if err != nil {
		return nil, fmt.Errorf("could not decode preview file %q", rel)
	}
	return data, nil
}

func (m *Manager) previewTargetURL(ctx context.Context, h runtime.SandboxHandle, port int) (string, error) {
	if m.Runtime == nil {
		return "", fmt.Errorf("worker runtime is not configured")
	}
	if h.Driver == "local" || m.Runtime.Driver() == "local" {
		return "http://localhost:" + strconv.Itoa(port), nil
	}
	resolver, ok := m.Runtime.(runtime.PodIPResolver)
	if !ok {
		return "", fmt.Errorf("worker runtime %s does not expose sandbox pod IPs", m.Runtime.Driver())
	}
	ip, err := resolver.PodIP(ctx, h)
	if err != nil {
		return "", fmt.Errorf("resolve preview sandbox pod IP: %w", err)
	}
	if strings.TrimSpace(ip) == "" {
		return "", fmt.Errorf("preview sandbox has no pod IP")
	}
	return "http://" + net.JoinHostPort(ip, strconv.Itoa(port)), nil
}

func (m *Manager) capturePreviewScreenshot(ctx context.Context, in RunInput, h runtime.SandboxHandle, pageURL string) string {
	if m.Runtime == nil || strings.TrimSpace(pageURL) == "" {
		return ""
	}
	script := `set -eu
bin="${CHROME_BIN:-}"
if [ -z "$bin" ]; then
  for candidate in chromium-browser chromium google-chrome; do
    if command -v "$candidate" >/dev/null 2>&1; then bin=$(command -v "$candidate"); break; fi
  done
fi
[ -n "$bin" ] || exit 127
out="/tmp/pantheon-preview-$$.png"
trap 'rm -f "$out"' EXIT
"$bin" --headless --no-sandbox --disable-gpu --disable-dev-shm-usage --hide-scrollbars --allow-file-access-from-files --window-size=1280,800 --screenshot="$out" "$1" >/dev/null 2>&1
[ -s "$out" ] || exit 1
base64 "$out" | tr -d '\n'
`
	res, err := m.Runtime.Exec(ctx, h, []string{"sh", "-ec", script, "_", pageURL}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 45 * time.Second})
	if err != nil || res.ExitCode != 0 {
		return ""
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(res.Stdout))
	if err != nil || len(data) == 0 {
		return ""
	}
	art, err := m.Brain.Store.SaveFileArtifact(ctx, in.ProjectID, in.RunID, "preview.png", "image/png", data)
	if err != nil {
		return ""
	}
	return art.ID
}
