package forge

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/fabric"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/zeebo/blake3"
	"k8s.io/client-go/rest"
)

// FreezeInput configures a Freeze-Time checkpoint capture for a Forge Change.
type FreezeInput struct {
	StepNum       int          `json:"step_num"`
	NodeName      string       `json:"node_name,omitempty"`
	Namespace     string       `json:"namespace,omitempty"`
	PodName       string       `json:"pod_name,omitempty"`
	ContainerName string       `json:"container_name,omitempty"`
	RestConfig    *rest.Config `json:"-"`
}

// FreezeResult bundles the updated ForgeChange and the created or restored ForgeCheckpoint.
type FreezeResult struct {
	Change     *brain.ForgeChange     `json:"change"`
	Checkpoint *brain.ForgeCheckpoint `json:"checkpoint"`
}

// ForkInput configures a Time-Travel "Fork Here" diamond branch from an existing Forge Change.
type ForkInput struct {
	StepNum    int    `json:"step_num"`
	Model      string `json:"model"`
	Title      string `json:"title"`
	PromptNote string `json:"prompt_note"`
}

// CheckpointSnapshot is the durable JSON workspace state captured inside ForgeCheckpoint.StateJSON.
type CheckpointSnapshot struct {
	SpaceID        string            `json:"space_id"`
	ChangeID       string            `json:"change_id"`
	CommitID       string            `json:"commit_id,omitempty"`
	JJOpID         string            `json:"jj_op_id,omitempty"`
	StepNum        int               `json:"step_num"`
	Title          string            `json:"title"`
	Summary        string            `json:"summary,omitempty"`
	Files          map[string]string `json:"files,omitempty"`
	DeletedFiles   []string          `json:"deleted_files,omitempty"`
	NodeName       string            `json:"node_name,omitempty"`
	FallbackReason string            `json:"fallback_reason,omitempty"`
	CRIUBytes      int               `json:"criu_bytes,omitempty"`
}

// FreezeChange captures a durable Freeze-Time checkpoint (attempting kubelet CRIU if pod details
// are supplied, and always recording a durable workspace JSON snapshot), stores the content-addressed
// BLAKE3 payload in blobs when non-nil, records the ForgeCheckpoint, and marks the change frozen.
func (m *Manager) FreezeChange(ctx context.Context, changeID string, blobs *fabric.BlobStore, in FreezeInput) (*FreezeResult, error) {
	if m.Store == nil {
		return nil, errors.New("forge store is not configured")
	}
	ch, err := m.Store.GetForgeChange(ctx, changeID)
	if err != nil {
		return nil, err
	}

	if ch.Status != brain.ForgeStatusReady {
		return nil, fmt.Errorf("Only ready changes can be frozen: %w", brain.ErrStateChanged)
	}
	commitID := strings.TrimSpace(ch.CommitID)
	if commitID == "" {
		if head, headErr := m.HeadCommit(ctx, ch.SpaceID); headErr == nil {
			commitID = head
		}
	}
	jjOpID := firstNonEmptyStr(ch.PostLandOpID, ch.PreLandOpID, commitID)

	kind := "workspace"
	var criuData []byte
	var fallbackReason string
	if strings.TrimSpace(in.NodeName) != "" || strings.TrimSpace(in.PodName) != "" || in.RestConfig != nil {
		criuRes, _ := runtime.TryKubeletCRIUCheckpoint(ctx, in.RestConfig, in.NodeName, in.Namespace, in.PodName, in.ContainerName)
		if criuRes.Kind == "criu" && len(criuRes.Data) > 0 {
			kind = "criu"
			criuData = criuRes.Data
		} else {
			fallbackReason = criuRes.FallbackReason
		}
	}

	snap := CheckpointSnapshot{
		SpaceID:        ch.SpaceID,
		ChangeID:       ch.ChangeID,
		CommitID:       commitID,
		JJOpID:         jjOpID,
		StepNum:        in.StepNum,
		Title:          ch.Title,
		Summary:        ch.Summary,
		Files:          cloneFiles(ch.Files),
		DeletedFiles:   ch.DeletedFiles,
		NodeName:       strings.TrimSpace(in.NodeName),
		FallbackReason: fallbackReason,
		CRIUBytes:      len(criuData),
	}
	stateBytes, err := json.Marshal(snap)
	if err != nil {
		return nil, fmt.Errorf("marshal checkpoint snapshot: %w", err)
	}

	blobPayload := stateBytes
	if kind == "criu" && len(criuData) > 0 {
		blobPayload = criuData
	}

	var blake3Hash string
	var sizeBytes int64
	if blobs != nil {
		meta, err := blobs.Put(ctx, bytes.NewReader(blobPayload), 0)
		if err != nil {
			return nil, fmt.Errorf("store checkpoint blob: %w", err)
		}
		blake3Hash = meta.Hash
		sizeBytes = meta.SizeBytes
	} else {
		sum := blake3.Sum256(blobPayload)
		blake3Hash = hex.EncodeToString(sum[:])
		sizeBytes = int64(len(blobPayload))
	}

	cp := &brain.ForgeCheckpoint{
		ChangeID:   ch.ID,
		RunID:      ch.RunID,
		StepNum:    in.StepNum,
		Kind:       kind,
		Blake3Hash: blake3Hash,
		JJOpID:     jjOpID,
		CommitID:   commitID,
		StateJSON:  string(stateBytes),
		SizeBytes:  sizeBytes,
	}
	if err := m.Store.CreateForgeCheckpoint(ctx, cp); err != nil {
		return nil, fmt.Errorf("record forge checkpoint: %w", err)
	}

	ch.Status = brain.ForgeStatusFrozen
	if err := m.Store.SaveForgeChange(ctx, ch, brain.ForgeStatusReady); err != nil {
		return nil, fmt.Errorf("mark forge change frozen: %w", err)
	}

	return &FreezeResult{
		Change:     ch,
		Checkpoint: cp,
	}, nil
}

// ResumeChange restores a frozen ForgeChange from its latest checkpoint snapshot (when present)
// and transitions its status back to ready.
func (m *Manager) ResumeChange(ctx context.Context, changeID string) (*FreezeResult, error) {
	if m.Store == nil {
		return nil, errors.New("forge store is not configured")
	}
	ch, err := m.Store.GetForgeChange(ctx, changeID)
	if err != nil {
		return nil, err
	}

	if ch.Status != brain.ForgeStatusFrozen {
		return nil, fmt.Errorf("Only frozen changes can be resumed: %w", brain.ErrStateChanged)
	}
	cp, err := m.Store.GetLatestForgeCheckpoint(ctx, ch.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	if cp != nil && strings.TrimSpace(cp.StateJSON) != "" {
		var snap CheckpointSnapshot
		if unmarshalErr := json.Unmarshal([]byte(cp.StateJSON), &snap); unmarshalErr == nil && (snap.Files != nil || len(snap.DeletedFiles) > 0) {
			ch.Files, ch.DeletedFiles = cloneFiles(snap.Files), snap.DeletedFiles
		}
	}

	ch.Status = brain.ForgeStatusReady
	if err := m.Store.SaveForgeChange(ctx, ch, brain.ForgeStatusFrozen); err != nil {
		return nil, fmt.Errorf("resume forge change: %w", err)
	}

	return &FreezeResult{
		Change:     ch,
		Checkpoint: cp,
	}, nil
}

// ForkChange creates a brand-new sibling ForgeChange branching from sourceID at or before in.StepNum,
// forming a diamond fork in the Space Change Graph. Works on any source status.
func (m *Manager) ForkChange(ctx context.Context, sourceID string, in ForkInput) (*brain.ForgeChange, error) {
	if m.Store == nil {
		return nil, errors.New("forge store is not configured")
	}
	src, err := m.Store.GetForgeChange(ctx, sourceID)
	if err != nil {
		return nil, err
	}

	forkedFiles, forkedDeletes := cloneFiles(src.Files), src.DeletedFiles
	commitID := src.CommitID

	cps, err := m.Store.ListForgeCheckpoints(ctx, src.ID, 100)
	if err != nil {
		return nil, fmt.Errorf("list checkpoints for fork: %w", err)
	}
	if chosen := selectCheckpointAtOrBefore(cps, in.StepNum); chosen != nil {
		if strings.TrimSpace(chosen.CommitID) != "" {
			commitID = chosen.CommitID
		}
		if strings.TrimSpace(chosen.StateJSON) != "" {
			var snap CheckpointSnapshot
			if unmarshalErr := json.Unmarshal([]byte(chosen.StateJSON), &snap); unmarshalErr == nil && (snap.Files != nil || len(snap.DeletedFiles) > 0) {
				forkedFiles, forkedDeletes = cloneFiles(snap.Files), snap.DeletedFiles
			}
		}
	}

	newID := brain.NewID()
	title := firstNonEmptyStr(strings.TrimSpace(in.Title), "Fork: "+strings.TrimSpace(src.Title))
	if title == "Fork:" || title == "" {
		title = "Fork: " + src.ChangeID
	}

	summaryParts := []string{
		fmt.Sprintf("Forked from %s (%s) at step %d", src.ChangeID, src.ID, in.StepNum),
	}
	if model := strings.TrimSpace(in.Model); model != "" {
		summaryParts = append(summaryParts, "model="+model)
	}
	if note := strings.TrimSpace(in.PromptNote); note != "" {
		summaryParts = append(summaryParts, note)
	}

	forked := &brain.ForgeChange{
		ID:           newID,
		SpaceID:      src.SpaceID,
		ChangeID:     strings.ToLower(newID[:min(12, len(newID))]),
		CommitID:     commitID,
		ParentIDs:    []string{src.ID},
		Title:        title,
		Summary:      strings.Join(summaryParts, " | "),
		Status:       brain.ForgeStatusReady,
		Files:        forkedFiles,
		DeletedFiles: forkedDeletes,
	}

	if len(forked.Files)+len(forked.DeletedFiles) > 0 {
		beforeSubset := make(map[string]string, len(forked.Files))
		if headFiles, headErr := m.ReadHeadFiles(ctx, forked.SpaceID); headErr == nil {
			for p := range forked.Files {
				if existing, ok := headFiles[p]; ok {
					beforeSubset[p] = existing
				}
			}
			for _, p := range forked.DeletedFiles {
				if existing, ok := headFiles[p]; ok {
					beforeSubset[p] = existing
				}
			}
		}
		diff := ComputeStructuralDiff(ctx, beforeSubset, forked.Files)
		forked.BehaviorChanged = diff.BehaviorChanged
		forked.DiffAST = diff.DiffAST
		forked.DiffText = diff.DiffText
		forked.Additions = diff.Additions
		forked.Deletions = diff.Deletions
	}

	if err := m.Store.UpsertForgeChange(ctx, forked); err != nil {
		return nil, fmt.Errorf("persist forked change: %w", err)
	}
	return forked, nil
}

func selectCheckpointAtOrBefore(cps []brain.ForgeCheckpoint, stepNum int) *brain.ForgeCheckpoint {
	var best *brain.ForgeCheckpoint
	for i := range cps {
		cp := &cps[i]
		if cp.StepNum > stepNum {
			continue
		}
		if best == nil || cp.StepNum > best.StepNum || (cp.StepNum == best.StepNum && cp.CreatedAt.After(best.CreatedAt)) {
			best = cp
		}
	}
	return best
}

func cloneFiles(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
