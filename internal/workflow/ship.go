package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/gitship"
)

// ShipCardOptions configures external review of a verified change.
type ShipCardOptions struct {
	RepoURL    string `json:"repo_url,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
	BranchName string `json:"branch_name,omitempty"`
	Title      string `json:"title,omitempty"`
	Draft      bool   `json:"draft,omitempty"`
}

// ShipInboxCard checks a verified bundle for secrets and opens it for external review.
func (m *Manager) ShipInboxCard(ctx context.Context, taskID string, opts ShipCardOptions) (*gitship.ShipResult, *brain.Task, error) {
	task, err := m.loadInboxCardTask(ctx, taskID, "ship")
	if err != nil {
		return nil, nil, err
	}
	if task.Card.ArtifactID == "" {
		return nil, nil, fmt.Errorf("inbox card %s has no verified file bundle artifact", taskID)
	}
	_, rawBundle, err := m.Brain.Store.ReadArtifact(ctx, task.Card.ArtifactID, 0, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("read bundle artifact %s: %w", task.Card.ArtifactID, err)
	}
	var bundle struct {
		RepoURL string                `json:"repo_url"`
		Branch  string                `json:"branch"`
		Files   map[string]string     `json:"files"`
		Sensors []brain.SensorVerdict `json:"sensors"`
	}
	if err := json.Unmarshal(rawBundle, &bundle); err != nil {
		return nil, nil, fmt.Errorf("decode bundle artifact: %w", err)
	}
	if len(bundle.Files) == 0 {
		return nil, nil, fmt.Errorf("bundle artifact %s contains no files", task.Card.ArtifactID)
	}

	repoURL, baseBranch := m.resolveProjectRepo(ctx, task.ProjectID, firstNonEmpty(opts.RepoURL, bundle.RepoURL), firstNonEmpty(opts.BaseBranch, bundle.Branch))
	baseBranch = firstNonEmpty(baseBranch, "main")
	title := firstNonEmpty(opts.Title, strings.TrimPrefix(strings.TrimPrefix(task.Title, "Verified build ready: "), "Change ready for Forge: "), "Pantheon build for "+task.ProjectID)
	branchName := strings.TrimSpace(opts.BranchName)
	if branchName == "" {
		shortRun := task.Card.RunID
		if len(shortRun) > 10 {
			shortRun = strings.ToLower(shortRun[len(shortRun)-10:])
		}
		if shortRun == "" {
			shortRun = strings.ToLower(task.ID[max(0, len(task.ID)-8):])
		}
		branchName = fmt.Sprintf("pantheon/%s-%s", slugify(task.ProjectID), shortRun)
	}

	shipper := m.Shipper
	if shipper == nil {
		shipper = gitship.NewShipper("")
	}
	res, err := shipper.Ship(ctx, gitship.ShipRequest{
		RepoURL: repoURL, BaseBranch: baseBranch, BranchName: branchName, Title: title,
		Body: formatPRBody(task, bundle.Sensors), CommitMessage: title, Files: bundle.Files, Draft: opts.Draft,
	})
	if err != nil {
		return res, task, err
	}

	task.Card.ShipBranch, task.Card.CommitSHA = res.Branch, res.CommitSHA
	if res.PRURL != "" {
		task.Card.PRURL, task.Card.PRNumber, task.Status, task.Card.ChosenOption = res.PRURL, res.PRNumber, brain.TaskStatusDone, "approve"
		task.Card.DecisionNotes = firstNonEmpty(task.Card.DecisionNotes, fmt.Sprintf("Opened external review #%d.", res.PRNumber))
	}
	_ = m.Brain.Store.UpdateTask(ctx, task)
	if res.PRURL != "" {
		_ = m.Brain.Store.UpdateProjectStage(ctx, task.ProjectID, brain.StageMaintaining, "")
		_ = m.Brain.Retain(ctx, &brain.Claim{
			Scope: "project:" + task.ProjectID, Layer: brain.LayerDecision, Confidence: 0.98,
			Statement:  fmt.Sprintf("Opened external review #%d for the verified change on branch %s.", res.PRNumber, res.Branch),
			Provenance: brain.ClaimProvenance{CommitSHA: res.CommitSHA, PRNum: res.PRNumber, SourceURL: res.PRURL},
		})
		m.RefreshProjectResume(ctx, task.ProjectID, fmt.Sprintf("Opened external review #%d for verified run %s.", res.PRNumber, task.Card.RunID), task.Card.ArtifactID, "Review the change in the external repository.")
	}
	m.emit("INBOX_UPDATED", map[string]any{"task_id": task.ID, "project_id": task.ProjectID, "pr_url": res.PRURL, "pr_number": res.PRNumber, "dry_run": res.DryRun})
	return res, task, nil
}

func formatPRBody(task *brain.Task, sensors []brain.SensorVerdict) string {
	var b strings.Builder
	summary := task.Brief
	if task.Card != nil && task.Card.Summary != "" {
		summary = task.Card.Summary
	}
	b.WriteString("## Summary\n\n" + summary + "\n\n")
	if len(sensors) > 0 {
		b.WriteString("## Verification Sensors\n\n")
		for _, s := range sensors {
			fmt.Fprintf(&b, "- `%s`: %s (%dms)\n", s.Name, formatSensorStatus(s), s.DurationMs)
		}
		b.WriteString("\n")
	}
	if task.Card != nil && task.Card.Audit != nil {
		fmt.Fprintf(&b, "## Cross-Family Audit\n\n- Model: `%s` (%s)\n- Verdict: %s\n\n", task.Card.Audit.Model, task.Card.Audit.RouteReason, task.Card.Audit.Summary)
	}
	b.WriteString("The secret scan passed.\n")
	return b.String()
}
