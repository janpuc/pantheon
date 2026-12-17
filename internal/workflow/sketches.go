package workflow

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/router"
)

const (
	sketchMetaPrefix = "workflow_sketch:"
	sketchSystemHint = `You are Pantheon building a throwaway Sketch with a living Preview.
Return only a single raw JSON object with the keys "summary" and "files". The summary is one short sentence. The files object maps relative paths to complete file contents and must include a renderable index.html or another HTML entry file for the Preview.
Do not include secrets, process files, or prose outside the JSON object.`
)

// Sketch is a zero-ceremony throwaway artifact with a living Preview and optional Space promotion.
type Sketch struct {
	ID                   string            `json:"id"`
	AgentID              string            `json:"agent_id"`
	Name                 string            `json:"name"`
	SpaceID              string            `json:"space_id"`
	Prompt               string            `json:"prompt"`
	Model                string            `json:"model,omitempty"`
	Kind                 string            `json:"kind,omitempty"`
	Status               string            `json:"status"`
	Summary              string            `json:"summary,omitempty"`
	Files                map[string]string `json:"files,omitempty"`
	PreviewID            string            `json:"preview_id,omitempty"`
	PreviewURL           string            `json:"preview_url,omitempty"`
	ScreenshotArtifactID string            `json:"screenshot_artifact_id,omitempty"`
	PromotedSpaceID      string            `json:"promoted_space_id,omitempty"`
	PromotedCommit       string            `json:"promoted_commit,omitempty"`
	PromotedChangeID     string            `json:"promoted_change_id,omitempty"`
	PromotedSpace        *brain.Project    `json:"promoted_space,omitempty"`
	History              []string          `json:"history,omitempty"`
	CreatedAt            time.Time         `json:"created_at"`
	UpdatedAt            time.Time         `json:"updated_at"`
}

// SketchInput starts one throwaway Sketch run without a repo or Space requirement.
type SketchInput struct {
	Prompt string `json:"prompt"`
	Model  string `json:"model,omitempty"`
	Kind   string `json:"kind,omitempty"`
}

// PromoteSketchInput promotes a Sketch into a real Space with its files landed as the initial commit.
type PromoteSketchInput struct {
	SpaceID string             `json:"space_id,omitempty"`
	Name    string             `json:"name,omitempty"`
	Stage   brain.ProjectStage `json:"stage,omitempty"`
}

func playAgentName(prefix, prompt string, existing []string) string {
	return DeriveAgentName(prefix+" "+prompt, existing)
}

func uniquePlayName(base string, existing []string) string {
	used := make(map[string]bool, len(existing))
	for _, name := range existing {
		if trimmed := strings.ToLower(strings.TrimSpace(name)); trimmed != "" {
			used[trimmed] = true
		}
	}
	candidate := base
	for n := 2; used[candidate]; n++ {
		suffix := "-" + itoa(n)
		candidate = trimAgentName(base, maxAgentNameLen-len(suffix)) + suffix
	}
	return candidate
}

func playExistingNames(ctx context.Context, store *brain.Store, spaceID string) []string {
	agents, err := store.ListAgents(ctx, spaceID)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(agents))
	for _, ag := range agents {
		if ag.Name != "" {
			names = append(names, ag.Name)
		}
	}
	return names
}

func (m *Manager) resolvePlayModel(ctx context.Context, role router.Role, spaceID, explicit string) (string, string, error) {
	model := strings.TrimSpace(explicit)
	reason := "explicit model"
	if model == "" && m.Router != nil {
		dec := m.Router.ResolveRole(ctx, role, spaceID, "", "")
		model, reason = strings.TrimSpace(dec.Model), firstNonEmpty(dec.Reason, "router select")
	}
	if model == "" {
		return "", "", fmt.Errorf("no model available for %s", role)
	}
	return model, reason, nil
}

func cleanPlayFiles(raw map[string]string) map[string]string {
	out := make(map[string]string, len(raw))
	for name, content := range raw {
		clean, ok := forge.ProductPath(name)
		if !ok || clean != strings.TrimSpace(name) || forge.IsProcessFile(clean) {
			continue
		}
		out[clean] = content
	}
	return out
}

func parsePlayFiles(text string) (map[string]string, string, error) {
	trimmed := strings.TrimSpace(text)
	obj := extractJSONObject(trimmed)
	if obj != "" {
		var generated struct {
			Summary string            `json:"summary"`
			Files   map[string]string `json:"files"`
		}
		if err := json.Unmarshal([]byte(obj), &generated); err == nil && len(generated.Files) > 0 {
			if files := cleanPlayFiles(generated.Files); len(files) > 0 {
				return files, strings.TrimSpace(generated.Summary), nil
			}
		}
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "<!doctype html") || strings.HasPrefix(lower, "<html") || strings.Contains(lower, "<body") {
		return map[string]string{"index.html": trimmed}, "Generated HTML artifact", nil
	}
	if idx := strings.Index(lower, "<!doctype html"); idx >= 0 {
		return map[string]string{"index.html": strings.TrimSpace(trimmed[idx:])}, "Generated HTML artifact", nil
	}
	return nil, "", fmt.Errorf("Sketch model did not return a files bundle")
}

func previewPlayFiles(files map[string]string, title, summary string) map[string]string {
	out := maps.Clone(files)
	if out == nil {
		out = map[string]string{}
	}
	for name := range out {
		low := strings.ToLower(name)
		if strings.HasSuffix(low, ".html") || strings.HasSuffix(low, ".htm") {
			return out
		}
	}
	heading := html.EscapeString(firstNonEmpty(title, "Pantheon Sketch"))
	body := html.EscapeString(firstNonEmpty(summary, "This sketch has no HTML entry file yet."))
	out["index.html"] = "<!doctype html><html><head><meta charset=\"utf-8\"><title>" + heading + "</title></head><body><h1>" + heading + "</h1><p>" + body + "</p></body></html>"
	return out
}

func (m *Manager) publishPlayPreview(ctx context.Context, agentID, spaceID string, files map[string]string, title, summary string) (*brain.Preview, error) {
	if m.Brain == nil || m.Brain.Store == nil {
		return nil, fmt.Errorf("brain store is not configured")
	}
	files = previewPlayFiles(files, title, summary)
	bundle, err := json.Marshal(map[string]any{"files": files})
	if err != nil {
		return nil, err
	}
	blobs, err := m.previewBlobStore()
	if err != nil {
		return nil, err
	}
	meta, err := blobs.Put(ctx, bytes.NewReader(bundle), maxStaticPreviewBytes)
	if err != nil {
		return nil, fmt.Errorf("store preview blob: %w", err)
	}
	p := &brain.Preview{
		AgentID: agentID, SpaceID: spaceID, Kind: "static", URL: "/preview/" + agentID + "/",
		Status: "ready", BlobHash: meta.Hash,
	}
	if existing, err := m.Brain.Store.GetActivePreviewForAgent(ctx, agentID, ""); err == nil && existing != nil {
		p.ID, p.CreatedAt = existing.ID, existing.CreatedAt
	}
	if err := m.Brain.Store.UpsertPreview(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

func (m *Manager) callPlayModel(ctx context.Context, model, role, system, user string) (string, error) {
	comp, err := m.completeForWorkflow(ctx, model, role, system, user)
	if err != nil {
		return "", err
	}
	if comp == nil || strings.TrimSpace(comp.Text) == "" {
		return "", fmt.Errorf("model returned an empty response")
	}
	return comp.Text, nil
}

func saveSketchMeta(ctx context.Context, store *brain.Store, sk *Sketch) error {
	raw, err := json.Marshal(sk)
	if err != nil {
		return err
	}
	return store.SetMeta(ctx, sketchMetaPrefix+sk.ID, string(raw))
}

// StartSketch runs one throwaway Sketch Agent, publishes its Living Preview, and holds for Jan's reaction.
func (m *Manager) StartSketch(ctx context.Context, in SketchInput) (*Sketch, error) {
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return nil, fmt.Errorf("prompt is required")
	}
	if m.Brain == nil || m.Brain.Store == nil {
		return nil, fmt.Errorf("brain store is not configured")
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "" {
		kind = "static"
	}
	if kind != "static" && kind != "dynamic" {
		return nil, fmt.Errorf("sketch kind must be static or dynamic")
	}
	model, reason, err := m.resolvePlayModel(ctx, router.RoleCode, "", in.Model)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	id := brain.NewID()
	scratchID := "sketch-" + id
	existing := playExistingNames(ctx, m.Brain.Store, "")
	name := uniquePlayName(playAgentName("sketch", prompt, existing), existing)
	agent := &brain.Agent{
		ID: id, SpaceID: scratchID, Name: name, Purpose: "sketch", Intent: prompt,
		Status: "running", Model: model, StartedAt: now,
	}
	if err := m.Brain.Store.CreateAgent(ctx, agent); err != nil {
		return nil, err
	}
	startData, _ := json.Marshal(map[string]any{
		"agent_id": id, "name": name, "purpose": "sketch", "intent": prompt, "model": model, "route_reason": reason,
	})
	_, _ = m.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: scratchID, AgentID: id, RunID: id, Kind: brain.EventAgentStarted, Data: startData})

	failSketch := func(runErr error) (*Sketch, error) {
		_ = m.Brain.Store.UpdateAgentRunInfo(ctx, id, name, "sketch", prompt, model, "failed")
		finishData, _ := json.Marshal(map[string]any{"agent_id": id, "status": "failed", "error": runErr.Error()})
		_, _ = m.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: scratchID, AgentID: id, RunID: id, Kind: brain.EventAgentFinished, Data: finishData})
		return nil, runErr
	}

	text, err := m.callPlayModel(ctx, model, string(router.RoleCode), sketchSystemHint, "Sketch prompt: "+prompt)
	if err != nil {
		return failSketch(err)
	}
	files, summary, err := parsePlayFiles(text)
	if err != nil {
		return failSketch(err)
	}
	preview, err := m.publishPlayPreview(ctx, id, scratchID, files, name, summary)
	if err != nil {
		return failSketch(err)
	}
	sk := &Sketch{
		ID: id, AgentID: id, Name: name, SpaceID: scratchID, Prompt: prompt, Model: model, Kind: kind,
		Status: "active", Summary: summary, Files: files, PreviewID: preview.ID, PreviewURL: preview.URL,
		ScreenshotArtifactID: preview.ArtifactID, CreatedAt: now, UpdatedAt: time.Now().UTC(),
	}
	if err := saveSketchMeta(ctx, m.Brain.Store, sk); err != nil {
		return nil, err
	}
	_ = m.Brain.Store.UpdateAgentRunInfo(ctx, id, name, "sketch", prompt, model, "waiting")
	waitData, _ := json.Marshal(map[string]any{
		"agent_id": id, "status": "waiting", "wait_reason": "Waiting for your reaction", "preview_url": preview.URL,
	})
	_, _ = m.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: scratchID, AgentID: id, RunID: id, Kind: brain.EventAgentWaiting, Data: waitData})
	return sk, nil
}

// GetSketch loads one persisted Sketch by ID.
func (m *Manager) GetSketch(ctx context.Context, sketchID string) (*Sketch, error) {
	sketchID = strings.TrimSpace(sketchID)
	if sketchID == "" {
		return nil, sql.ErrNoRows
	}
	raw, err := m.Brain.Store.GetMeta(ctx, sketchMetaPrefix+sketchID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw) == "" {
		return nil, sql.ErrNoRows
	}
	var sk Sketch
	if err := json.Unmarshal([]byte(raw), &sk); err != nil {
		return nil, err
	}
	return &sk, nil
}

// ListSketches returns all persisted Sketches ordered newest first.
func (m *Manager) ListSketches(ctx context.Context) ([]Sketch, error) {
	entries, err := m.Brain.Store.ListMetaPrefix(ctx, sketchMetaPrefix)
	if err != nil {
		return nil, err
	}
	out := make([]Sketch, 0, len(entries))
	for _, raw := range entries {
		var sk Sketch
		if json.Unmarshal([]byte(raw), &sk) == nil && sk.ID != "" {
			out = append(out, sk)
		}
	}
	slices.SortFunc(out, func(a, b Sketch) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// IterateSketch runs a follow-up generation on the Sketch and updates its living Preview.
func (m *Manager) IterateSketch(ctx context.Context, sketchID, message string) (*Sketch, error) {
	message = strings.TrimSpace(message)
	if message == "" {
		return nil, fmt.Errorf("message is required")
	}
	sk, err := m.GetSketch(ctx, sketchID)
	if err != nil {
		return nil, err
	}
	if sk.Status != "active" {
		return nil, fmt.Errorf("sketch %s is %s", sk.ID, sk.Status)
	}
	current, _ := json.Marshal(sk.Files)
	user := fmt.Sprintf("Iterate on this Sketch.\nInstruction: %s\nCurrent files JSON:\n%s\nReturn only the complete updated files JSON object with summary and files.", message, string(current))
	text, err := m.callPlayModel(ctx, sk.Model, string(router.RoleCode), sketchSystemHint, user)
	if err != nil {
		return nil, err
	}
	generated, summary, err := parsePlayFiles(text)
	if err != nil {
		return nil, err
	}
	files := maps.Clone(sk.Files)
	if files == nil {
		files = map[string]string{}
	}
	for name, content := range generated {
		files[name] = content
	}
	preview, err := m.publishPlayPreview(ctx, sk.AgentID, sk.SpaceID, files, sk.Name, summary)
	if err != nil {
		return nil, err
	}
	sk.Files = files
	if summary != "" {
		sk.Summary = summary
	}
	sk.PreviewID, sk.PreviewURL, sk.ScreenshotArtifactID = preview.ID, preview.URL, preview.ArtifactID
	sk.History = append(sk.History, message)
	sk.UpdatedAt = time.Now().UTC()
	if err := saveSketchMeta(ctx, m.Brain.Store, sk); err != nil {
		return nil, err
	}
	stepData, _ := json.Marshal(map[string]any{
		"agent_id": sk.AgentID, "tool": "sketch_iterate", "status": "done", "summary": firstNonEmpty(summary, message), "preview_url": preview.URL,
	})
	_, _ = m.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: sk.SpaceID, AgentID: sk.AgentID, RunID: sk.AgentID, Kind: brain.EventAgentStep, Data: stepData})
	return sk, nil
}

func promoteSpaceID(sk *Sketch, requested string) string {
	if id := strings.TrimSpace(requested); id != "" {
		return id
	}
	for _, candidate := range []string{slugify(sk.Name), slugify(sk.Prompt), "sketch-" + strings.ToLower(sk.ID[:min(8, len(sk.ID))])} {
		if candidate != "" && forge.ValidSpaceID(candidate) {
			return candidate
		}
	}
	return ""
}

// PromoteSketch transactionally promotes a Sketch into a real Space with its files landed in Forge.
func (m *Manager) PromoteSketch(ctx context.Context, sketchID string, in PromoteSketchInput) (*Sketch, error) {
	sk, err := m.GetSketch(ctx, sketchID)
	if err != nil {
		return nil, err
	}
	if sk.Status == "discarded" {
		return nil, fmt.Errorf("sketch %s was discarded", sk.ID)
	}
	if len(sk.Files) == 0 {
		return nil, fmt.Errorf("sketch %s has no files to promote", sk.ID)
	}
	if m.Forge == nil {
		return nil, fmt.Errorf("Forge is not configured for promotion")
	}
	spaceID := promoteSpaceID(sk, in.SpaceID)
	if !forge.ValidSpaceID(spaceID) {
		return nil, fmt.Errorf("invalid Space id %q", spaceID)
	}
	stage := in.Stage
	if !brain.ValidStage(stage) {
		stage = brain.StageBuilding
	}
	name := firstNonEmpty(strings.TrimSpace(in.Name), sk.Name, spaceID)
	if _, err := m.Forge.EnsureRepo(ctx, spaceID); err != nil {
		return nil, err
	}
	ch, err := m.Forge.SyncChange(ctx, &brain.ForgeChange{
		SpaceID: spaceID, Title: "Promote " + sk.Name, Summary: firstNonEmpty(sk.Summary, sk.Prompt),
		Status: brain.ForgeStatusReady, Files: maps.Clone(sk.Files),
	})
	if err != nil {
		return nil, err
	}
	res, err := m.Forge.LandChange(ctx, ch.ID)
	if err != nil {
		return nil, err
	}
	commit := firstNonEmpty(res.Change.PostLandOpID, res.Change.CommitID)
	project := &brain.Project{ID: spaceID, Name: name, Stage: stage}
	events := []brain.OrderedEventInput{
		{SpaceID: spaceID, Kind: brain.EventSpaceCreated},
		{SpaceID: spaceID, Kind: brain.EventSpaceStage},
	}
	if _, err := m.Brain.Store.UpsertProjectWithOrderedEvents(ctx, project, events); err != nil {
		return nil, err
	}
	sk.Status = "promoted"
	sk.PromotedSpaceID = spaceID
	sk.PromotedCommit = commit
	sk.PromotedChangeID = res.Change.ID
	sk.UpdatedAt = time.Now().UTC()
	if saved, perr := m.Brain.Store.GetProject(ctx, spaceID); perr == nil {
		sk.PromotedSpace = saved
	}
	if err := saveSketchMeta(ctx, m.Brain.Store, sk); err != nil {
		return nil, err
	}
	return sk, nil
}

// DiscardSketch expires the Sketch Preview and marks it discarded.
func (m *Manager) DiscardSketch(ctx context.Context, sketchID string) (*Sketch, error) {
	sk, err := m.GetSketch(ctx, sketchID)
	if err != nil {
		return nil, err
	}
	previewID := strings.TrimSpace(sk.PreviewID)
	if previewID == "" {
		if p, perr := m.Brain.Store.GetActivePreviewForAgent(ctx, sk.AgentID, ""); perr == nil && p != nil {
			previewID = p.ID
		}
	}
	if previewID != "" {
		if _, err := m.Brain.Store.ExpirePreview(ctx, previewID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	sk.Status = "discarded"
	sk.UpdatedAt = time.Now().UTC()
	if err := saveSketchMeta(ctx, m.Brain.Store, sk); err != nil {
		return nil, err
	}
	_ = m.Brain.Store.UpdateAgentRunInfo(ctx, sk.AgentID, sk.Name, "sketch", sk.Prompt, sk.Model, "abandoned")
	return sk, nil
}
