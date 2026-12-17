package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

const (
	arenaMetaPrefix = "workflow_arena:"
	arenaSystemHint = `You are Pantheon building one creative Arena variant for Jan to compare side by side.
Return only a single raw JSON object with the keys "summary" and "files". The summary is one short sentence. The files object maps relative paths to complete file contents and must include a renderable index.html or another HTML entry file for the Living Preview.
Make this variant visually and functionally distinct, and do not include secrets, process files, or prose outside the JSON object.`
)

// ArenaInput configures an N-way creative Arena across distinct model families.
type ArenaInput struct {
	SpaceID string   `json:"space_id"`
	Prompt  string   `json:"prompt"`
	Models  []string `json:"models,omitempty"`
	Count   int      `json:"count,omitempty"`
}

// ArenaVariant is one parallel child Agent in an Arena with its own Living Preview.
type ArenaVariant struct {
	AgentID              string            `json:"agent_id"`
	Label                string            `json:"label"`
	Name                 string            `json:"name"`
	Model                string            `json:"model"`
	Family               string            `json:"family"`
	Status               string            `json:"status"`
	Summary              string            `json:"summary,omitempty"`
	PreviewID            string            `json:"preview_id,omitempty"`
	PreviewURL           string            `json:"preview_url,omitempty"`
	ScreenshotArtifactID string            `json:"screenshot_artifact_id,omitempty"`
	ForgeChangeID        string            `json:"forge_change_id,omitempty"`
	Commit               string            `json:"commit,omitempty"`
	Files                map[string]string `json:"files,omitempty"`
}

// Arena is one open creative comparison waiting for Jan's pick or remix instruction.
type Arena struct {
	ID              string         `json:"id"`
	SpaceID         string         `json:"space_id"`
	Prompt          string         `json:"prompt"`
	Status          string         `json:"status"`
	Variants        []ArenaVariant `json:"variants"`
	WinnerAgentID   string         `json:"winner_agent_id,omitempty"`
	WinnerModel     string         `json:"winner_model,omitempty"`
	RemixAgentID    string         `json:"remix_agent_id,omitempty"`
	RemixPreviewURL string         `json:"remix_preview_url,omitempty"`
	Remixes         []ArenaVariant `json:"remixes,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

// ArenaPickInput records Jan's implicit taste pick or launches a remix Agent.
type ArenaPickInput struct {
	WinnerAgentID  string   `json:"winner_agent_id,omitempty"`
	RemixPrompt    string   `json:"remix_prompt,omitempty"`
	SourceAgentIDs []string `json:"source_agent_ids,omitempty"`
}

func arenaModelFamily(model string) string {
	low := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(low, "claude") || strings.Contains(low, "anthropic"):
		return "anthropic"
	case strings.Contains(low, "gpt") || strings.Contains(low, "codex") || strings.Contains(low, "openai"):
		return "openai"
	case strings.Contains(low, "gemini") || strings.Contains(low, "google"):
		return "google"
	case strings.Contains(low, "qwen") || strings.Contains(low, "alibaba"):
		return "alibaba"
	case strings.Contains(low, "minimax"):
		return "minimax"
	case strings.Contains(low, "deepseek"):
		return "deepseek"
	}
	parts := strings.Split(low, "/")
	if len(parts) >= 2 {
		if parts[0] == "sub" && len(parts) >= 3 {
			return parts[1]
		}
		return parts[0]
	}
	return low
}

func (m *Manager) arenaCandidateModels(ctx context.Context, spaceID string, explicit []string) []string {
	candidates := make([]string, 0, len(explicit)+8)
	add := func(model string) {
		if trimmed := strings.TrimSpace(model); trimmed != "" {
			candidates = append(candidates, trimmed)
		}
	}
	for _, model := range explicit {
		add(model)
	}
	if m.Router != nil {
		for _, mc := range m.Router.ModelsConfig() {
			if !mc.IsEnabled() {
				continue
			}
			if mc.Tier == router.TierFrontier || mc.Tier == router.TierMicro {
				continue
			}
			add(mc.LogicalModel())
		}
		for _, role := range []router.Role{router.RoleCode, router.RoleReview, router.RoleChat, router.RoleDeep} {
			dec := m.Router.ResolveRole(ctx, role, spaceID, "", "")
			add(dec.Model)
		}
		if pols, err := m.Router.EffectivePolicies(ctx, spaceID); err == nil {
			for _, pol := range pols {
				add(pol.PrimaryModel)
				for _, model := range pol.Fallbacks {
					add(model)
				}
			}
		}
		for _, mc := range m.Router.ModelsConfig() {
			if mc.IsEnabled() && mc.Tier != router.TierFrontier {
				add(mc.LogicalModel())
			}
		}
	}
	return candidates
}

func selectArenaModels(ctx context.Context, m *Manager, spaceID string, explicit []string, count int) ([]string, error) {
	if count <= 0 {
		if len(explicit) > 0 {
			count = len(explicit)
		} else {
			count = 2
		}
	}
	if count < 2 {
		count = 2
	}
	if count > 3 {
		count = 3
	}
	seenFamily := map[string]bool{}
	selected := make([]string, 0, count)
	for _, model := range m.arenaCandidateModels(ctx, spaceID, explicit) {
		family := arenaModelFamily(model)
		if family == "" || seenFamily[family] {
			continue
		}
		seenFamily[family] = true
		selected = append(selected, model)
		if len(selected) == count {
			break
		}
	}
	if len(selected) < 2 {
		return nil, fmt.Errorf("arena requires at least two distinct model families")
	}
	return selected, nil
}

func variantLabel(index int) string {
	labels := []string{"A", "B", "C", "D", "E"}
	if index >= 0 && index < len(labels) {
		return labels[index]
	}
	return fmt.Sprintf("%d", index+1)
}

func saveArenaMeta(ctx context.Context, store *brain.Store, arena *Arena) error {
	raw, err := json.Marshal(arena)
	if err != nil {
		return err
	}
	return store.SetMeta(ctx, arenaMetaPrefix+arena.ID, string(raw))
}

// GetArena loads one persisted Arena by ID.
func (m *Manager) GetArena(ctx context.Context, arenaID string) (*Arena, error) {
	arenaID = strings.TrimSpace(arenaID)
	if arenaID == "" {
		return nil, sql.ErrNoRows
	}
	raw, err := m.Brain.Store.GetMeta(ctx, arenaMetaPrefix+arenaID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw) == "" {
		return nil, sql.ErrNoRows
	}
	var arena Arena
	if err := json.Unmarshal([]byte(raw), &arena); err != nil {
		return nil, err
	}
	return &arena, nil
}

func (m *Manager) runArenaVariant(ctx context.Context, spaceID, agentID, name, label, model, prompt, user string) ArenaVariant {
	now := time.Now().UTC()
	variant := ArenaVariant{AgentID: agentID, Label: label, Name: name, Model: model, Family: arenaModelFamily(model), Status: "running"}
	ag := &brain.Agent{
		ID: agentID, SpaceID: spaceID, Name: name, Purpose: "arena", Intent: prompt,
		Status: "running", Model: model, StartedAt: now,
	}
	if err := m.Brain.Store.CreateAgent(ctx, ag); err != nil {
		variant.Status = "failed"
		return variant
	}
	startData, _ := json.Marshal(map[string]any{
		"agent_id": agentID, "name": name, "purpose": "arena", "intent": prompt, "model": model, "variant": label,
	})
	_, _ = m.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: spaceID, AgentID: agentID, RunID: agentID, Kind: brain.EventAgentStarted, Data: startData})

	text, err := m.callPlayModel(ctx, model, string(router.RoleCode), arenaSystemHint, user)
	if err != nil {
		variant.Status = "failed"
		_ = m.Brain.Store.UpdateAgentRunInfo(ctx, agentID, name, "arena", prompt, model, "failed")
		finishData, _ := json.Marshal(map[string]any{"agent_id": agentID, "status": "failed", "error": err.Error()})
		_, _ = m.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: spaceID, AgentID: agentID, RunID: agentID, Kind: brain.EventAgentFinished, Data: finishData})
		return variant
	}
	files, summary, err := parsePlayFiles(text)
	if err != nil {
		variant.Status = "failed"
		_ = m.Brain.Store.UpdateAgentRunInfo(ctx, agentID, name, "arena", prompt, model, "failed")
		finishData, _ := json.Marshal(map[string]any{"agent_id": agentID, "status": "failed", "error": err.Error()})
		_, _ = m.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: spaceID, AgentID: agentID, RunID: agentID, Kind: brain.EventAgentFinished, Data: finishData})
		return variant
	}
	preview, err := m.publishPlayPreview(ctx, agentID, spaceID, files, name, summary)
	if err != nil {
		variant.Status = "failed"
		return variant
	}
	variant.Status = "ready"
	variant.Summary = summary
	variant.Files = files
	variant.PreviewID, variant.PreviewURL, variant.ScreenshotArtifactID = preview.ID, preview.URL, preview.ArtifactID
	_ = m.Brain.Store.UpdateAgentRunInfo(ctx, agentID, name, "arena", prompt, model, "waiting")
	waitData, _ := json.Marshal(map[string]any{
		"agent_id": agentID, "status": "waiting", "wait_reason": "Waiting for Jan to pick or remix", "preview_url": preview.URL, "variant": label,
	})
	_, _ = m.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: spaceID, AgentID: agentID, RunID: agentID, Kind: brain.EventAgentWaiting, Data: waitData})
	return variant
}

// StartArena launches 2 to 3 parallel child Agents on distinct model families and holds their Previews.
func (m *Manager) StartArena(ctx context.Context, in ArenaInput) (*Arena, error) {
	in.SpaceID = strings.TrimSpace(in.SpaceID)
	in.Prompt = strings.TrimSpace(in.Prompt)
	if in.SpaceID == "" || in.Prompt == "" {
		return nil, fmt.Errorf("space_id and prompt are required")
	}
	if m.Brain == nil || m.Brain.Store == nil {
		return nil, fmt.Errorf("brain store is not configured")
	}
	if _, err := m.Brain.Store.GetProject(ctx, in.SpaceID); err != nil {
		if err == sql.ErrNoRows {
			return nil, projectNotFoundError{id: in.SpaceID}
		}
		return nil, err
	}
	models, err := selectArenaModels(ctx, m, in.SpaceID, in.Models, in.Count)
	if err != nil {
		return nil, err
	}
	existing := playExistingNames(ctx, m.Brain.Store, in.SpaceID)
	names := make([]string, len(models))
	for i := range models {
		base := "arena-" + strings.ToLower(variantLabel(i))
		names[i] = uniquePlayName(base, existing)
		existing = append(existing, names[i])
	}
	now := time.Now().UTC()
	arena := &Arena{ID: brain.NewID(), SpaceID: in.SpaceID, Prompt: in.Prompt, Status: "open", CreatedAt: now, UpdatedAt: now}
	variants := make([]ArenaVariant, len(models))
	var wg sync.WaitGroup
	for i, model := range models {
		wg.Add(1)
		go func(i int, model string) {
			defer wg.Done()
			agentID := brain.NewID()
			variants[i] = m.runArenaVariant(ctx, in.SpaceID, agentID, names[i], variantLabel(i), model, in.Prompt, in.Prompt)
		}(i, model)
	}
	wg.Wait()
	ready := 0
	for _, variant := range variants {
		if variant.Status == "ready" {
			ready++
		}
	}
	if ready == 0 {
		return nil, fmt.Errorf("all arena variants failed")
	}
	arena.Variants = variants
	arena.UpdatedAt = time.Now().UTC()
	if err := saveArenaMeta(ctx, m.Brain.Store, arena); err != nil {
		return nil, err
	}
	return arena, nil
}

func findArenaVariant(arena *Arena, ref string) *ArenaVariant {
	ref = strings.TrimSpace(ref)
	if arena == nil || ref == "" {
		return nil
	}
	for i := range arena.Variants {
		v := &arena.Variants[i]
		if v.AgentID == ref || strings.EqualFold(v.Name, ref) || strings.EqualFold(v.Label, ref) {
			return v
		}
	}
	for i := range arena.Remixes {
		v := &arena.Remixes[i]
		if v.AgentID == ref || strings.EqualFold(v.Name, ref) || strings.EqualFold(v.Label, ref) {
			return v
		}
	}
	return nil
}

func remixSources(arena *Arena, ids []string) []ArenaVariant {
	if len(ids) == 0 {
		return arena.Variants
	}
	out := make([]ArenaVariant, 0, len(ids))
	for _, id := range ids {
		if variant := findArenaVariant(arena, id); variant != nil {
			out = append(out, *variant)
		}
	}
	return out
}

func remixSourcePrompt(sources []ArenaVariant) string {
	var b strings.Builder
	for _, source := range sources {
		files, _ := json.Marshal(source.Files)
		fmt.Fprintf(&b, "\nVariant %s (%s, %s): %s\nFiles JSON:\n%s\n", source.Label, source.AgentID, source.Model, source.Summary, string(files))
	}
	return b.String()
}

func (m *Manager) launchArenaRemix(ctx context.Context, arena *Arena, in ArenaPickInput) (*Arena, error) {
	sources := remixSources(arena, in.SourceAgentIDs)
	if len(sources) == 0 {
		return nil, fmt.Errorf("no source variants found for remix")
	}
	model := firstNonEmpty(sources[0].Model)
	if model == "" {
		resolved, _, err := m.resolvePlayModel(ctx, router.RoleCode, arena.SpaceID, "")
		if err != nil {
			return nil, err
		}
		model = resolved
	}
	existing := playExistingNames(ctx, m.Brain.Store, arena.SpaceID)
	name := uniquePlayName("arena-remix", existing)
	agentID := brain.NewID()
	user := fmt.Sprintf("Remix these Arena variants using Jan's instruction.\nInstruction: %s\n%s\nReturn only the complete remixed files JSON object with summary and files.", strings.TrimSpace(in.RemixPrompt), remixSourcePrompt(sources))
	variant := m.runArenaVariant(ctx, arena.SpaceID, agentID, name, "R", model, in.RemixPrompt, user)
	if variant.Status != "ready" {
		return nil, fmt.Errorf("arena remix failed")
	}
	arena.RemixAgentID = variant.AgentID
	arena.RemixPreviewURL = variant.PreviewURL
	arena.Remixes = append(arena.Remixes, variant)
	arena.Status = "remixed"
	arena.UpdatedAt = time.Now().UTC()
	if err := saveArenaMeta(ctx, m.Brain.Store, arena); err != nil {
		return nil, err
	}
	return arena, nil
}

// PickArena records an implicit compare win and promotes the winner, or launches a remix Agent.
func (m *Manager) PickArena(ctx context.Context, arenaID string, in ArenaPickInput) (*Arena, error) {
	arena, err := m.GetArena(ctx, arenaID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.RemixPrompt) != "" {
		return m.launchArenaRemix(ctx, arena, in)
	}
	if strings.TrimSpace(in.WinnerAgentID) == "" {
		return nil, fmt.Errorf("winner_agent_id or remix_prompt is required")
	}
	variant := findArenaVariant(arena, in.WinnerAgentID)
	if variant == nil {
		return nil, fmt.Errorf("arena variant %q not found", in.WinnerAgentID)
	}
	if err := m.Brain.Store.RecordCompareWin(ctx, string(router.RoleCode), variant.Model); err != nil {
		return nil, err
	}
	if m.Forge != nil && len(variant.Files) > 0 {
		ch, err := m.Forge.SyncChange(ctx, &brain.ForgeChange{
			SpaceID: arena.SpaceID, Title: "Arena pick " + variant.Name, Summary: variant.Summary,
			Status: brain.ForgeStatusReady, Files: maps.Clone(variant.Files),
		})
		if err != nil {
			return nil, err
		}
		res, err := m.Forge.LandChange(ctx, ch.ID)
		if err != nil {
			return nil, err
		}
		variant.ForgeChangeID = res.Change.ID
		variant.Commit = firstNonEmpty(res.Change.PostLandOpID, res.Change.CommitID)
		variant.Status = "picked"
		m.appendDeliveryOrderedEvent(ctx, res.Change, RunInput{RunID: variant.AgentID, ProjectID: arena.SpaceID}, brain.EventResultLanded, map[string]any{
			"base_commit": firstNonEmpty(res.Change.PreLandOpID), "candidate_commit": variant.Commit,
			"landed_commit": variant.Commit, "commit": variant.Commit, "summary": variant.Summary,
		})
	}
	arena.Status = "picked"
	arena.WinnerAgentID, arena.WinnerModel = variant.AgentID, variant.Model
	arena.UpdatedAt = time.Now().UTC()
	if err := saveArenaMeta(ctx, m.Brain.Store, arena); err != nil {
		return nil, err
	}
	return arena, nil
}
