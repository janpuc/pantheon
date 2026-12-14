package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/gitship"
)

// ShipCardOptions customizes Approve & Ship PR creation for an Inbox Artifact Card.
type ShipCardOptions struct {
	RepoURL    string `json:"repo_url,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
	BranchName string `json:"branch_name,omitempty"`
	Title      string `json:"title,omitempty"`
	Draft      bool   `json:"draft,omitempty"`
}

// ShipInboxCard runs the pre-PR secret scan on a verified Inbox card's bundle artifact,
// opens a GitHub Pull Request (or returns a clean dry-run summary if no token is configured),
// and records PR provenance on the Inbox card, Project Resume Header, and Brain.
func (m *Manager) ShipInboxCard(ctx context.Context, taskID string, opts ShipCardOptions) (*gitship.ShipResult, *brain.Task, error) {
	task, err := m.Brain.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	if task.Card == nil {
		return nil, nil, fmt.Errorf("task %s has no inbox card to ship", taskID)
	}
	if task.Card.ArtifactID == "" {
		return nil, nil, fmt.Errorf("inbox card %s has no verified file bundle artifact", taskID)
	}

	_, rawBundle, err := m.Brain.Store.ReadArtifact(ctx, task.Card.ArtifactID, 0, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("read bundle artifact %s: %w", task.Card.ArtifactID, err)
	}
	var bundle struct {
		RunID   string                `json:"run_id"`
		RepoURL string                `json:"repo_url"`
		Branch  string                `json:"branch"`
		Summary string                `json:"summary"`
		Files   map[string]string     `json:"files"`
		Sensors []brain.SensorVerdict `json:"sensors"`
	}
	if err := json.Unmarshal(rawBundle, &bundle); err != nil {
		return nil, nil, fmt.Errorf("decode bundle artifact: %w", err)
	}
	if len(bundle.Files) == 0 {
		return nil, nil, fmt.Errorf("bundle artifact %s contains no files", task.Card.ArtifactID)
	}

	repoURL := strings.TrimSpace(opts.RepoURL)
	baseBranch := strings.TrimSpace(opts.BaseBranch)
	if repoURL == "" {
		repoURL = strings.TrimSpace(bundle.RepoURL)
	}
	if baseBranch == "" {
		baseBranch = strings.TrimSpace(bundle.Branch)
	}
	if proj, perr := m.Brain.Store.GetProject(ctx, task.ProjectID); perr == nil && proj != nil {
		if repoURL == "" {
			if proj.RepoURL != "" {
				repoURL = proj.RepoURL
			} else if len(proj.Manifest.Repos) > 0 {
				repoURL = proj.Manifest.Repos[0].URL
			}
		}
		if baseBranch == "" {
			if proj.DefaultBranch != "" {
				baseBranch = proj.DefaultBranch
			} else if len(proj.Manifest.Repos) > 0 && proj.Manifest.Repos[0].DefaultBranch != "" {
				baseBranch = proj.Manifest.Repos[0].DefaultBranch
			}
		}
	}
	if baseBranch == "" {
		baseBranch = "main"
	}

	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = strings.TrimPrefix(task.Title, "Verified build ready: ")
		if title == "" {
			title = fmt.Sprintf("Pantheon build for %s", task.ProjectID)
		}
	}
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

	body := formatPRBody(task, bundle.Sensors)
	shipper := m.Shipper
	if shipper == nil {
		shipper = gitship.NewShipper("")
	}
	res, err := shipper.Ship(ctx, gitship.ShipRequest{
		RepoURL:       repoURL,
		BaseBranch:    baseBranch,
		BranchName:    branchName,
		Title:         title,
		Body:          body,
		CommitMessage: title,
		Files:         bundle.Files,
		Draft:         opts.Draft,
	})
	if err != nil {
		return res, task, err
	}

	task.Card.ShipBranch = res.Branch
	task.Card.CommitSHA = res.CommitSHA
	if res.PRURL != "" {
		task.Card.PRURL = res.PRURL
		task.Card.PRNumber = res.PRNumber
		task.Status = brain.TaskStatusDone
		task.Card.ChosenOption = "approve"
		if task.Card.DecisionNotes == "" {
			task.Card.DecisionNotes = fmt.Sprintf("Shipped PR #%d", res.PRNumber)
		}
	}
	_ = m.Brain.Store.UpdateTask(ctx, task)

	if res.PRURL != "" {
		_ = m.Brain.Store.UpdateProjectStage(ctx, task.ProjectID, brain.StageMaintaining, "")
		_ = m.Brain.Retain(ctx, &brain.Claim{
			Scope:      "project:" + task.ProjectID,
			Layer:      brain.LayerDecision,
			Statement:  fmt.Sprintf("Shipped verified build to %s (PR #%d on branch %s).", res.PRURL, res.PRNumber, res.Branch),
			Provenance: brain.ClaimProvenance{CommitSHA: res.CommitSHA, PRNum: res.PRNumber, SourceURL: res.PRURL},
			Confidence: 0.98,
		})
		m.RefreshProjectResume(ctx, task.ProjectID,
			fmt.Sprintf("Shipped PR #%d (%s) from verified run %s.", res.PRNumber, res.PRURL, task.Card.RunID),
			task.Card.ArtifactID,
			"Review and merge the open pull request.",
		)
	}
	m.emit("INBOX_UPDATED", map[string]any{
		"task_id":    task.ID,
		"project_id": task.ProjectID,
		"pr_url":     res.PRURL,
		"pr_number":  res.PRNumber,
		"dry_run":    res.DryRun,
	})
	return res, task, nil
}

func formatPRBody(task *brain.Task, sensors []brain.SensorVerdict) string {
	var b strings.Builder
	b.WriteString("## Summary\n\n")
	if task.Card != nil && task.Card.Summary != "" {
		b.WriteString(task.Card.Summary + "\n\n")
	} else {
		b.WriteString(task.Brief + "\n\n")
	}
	if len(sensors) > 0 {
		b.WriteString("## Verification Sensors\n\n")
		for _, s := range sensors {
			status := "PASS"
			if !s.Passed {
				status = fmt.Sprintf("FAIL (exit %d)", s.ExitCode)
			}
			b.WriteString(fmt.Sprintf("- `%s`: %s (%dms)\n", s.Name, status, s.DurationMs))
		}
		b.WriteString("\n")
	}
	if task.Card != nil && task.Card.Audit != nil {
		b.WriteString("## Cross-Family Audit\n\n")
		b.WriteString(fmt.Sprintf("- Model: `%s` (%s)\n", task.Card.Audit.Model, task.Card.Audit.RouteReason))
		b.WriteString(fmt.Sprintf("- Verdict: %s\n\n", task.Card.Audit.Summary))
	}
	b.WriteString("Pre-PR secret scan passed cleanly.\n")
	return b.String()
}
