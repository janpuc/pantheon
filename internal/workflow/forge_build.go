package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
)

var (
	errNoChangedFiles = errors.New("The model returned no changed product files")
	errInvalidBundle  = errors.New("Invalid generated file bundle")
	errRunGone        = errors.New("Run no longer exists")
)

func (m *Manager) installForgeTree(ctx context.Context, h runtime.SandboxHandle, spaceID, commit string) error {
	reader, writer := io.Pipe()
	archiveErr := make(chan error, 1)
	go func() {
		err := m.Forge.WriteWorkerTree(ctx, spaceID, commit, writer)
		_ = writer.CloseWithError(err)
		archiveErr <- err
	}()
	res, err := m.Runtime.Exec(ctx, h, []string{"tar", "-xf", "-"}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 90 * time.Second, Stdin: reader})
	_ = reader.Close()
	streamErr := <-archiveErr
	if err != nil || res.ExitCode != 0 {
		return fmt.Errorf("Could not unpack the Forge base (exit %d): %v %s", res.ExitCode, err, res.Stderr)
	}
	return streamErr
}

// restoreWorkerBase reverts paths from the previous attempt so verification matches what Land can publish.
func (m *Manager) restoreWorkerBase(ctx context.Context, h runtime.SandboxHandle, spaceID string, repo workerCheckout, previous map[string]string) error {
	if repo.Commit == "" || len(previous) == 0 {
		return nil
	}
	paths := mapKeys(previous)
	base, err := m.readWorkerBase(ctx, h, spaceID, repo, paths)
	if err != nil {
		return fmt.Errorf("read the Forge base for the sandbox restore: %w", err)
	}
	for _, relPath := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		clean := filepath.Clean(relPath)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) || clean == "." || forge.IsProcessFile(clean) {
			continue
		}
		fullPath := filepath.Join(h.WorkDir, clean)
		content, inBase := base[relPath]
		if !inBase {
			if res, err := m.Runtime.Exec(ctx, h, []string{"rm", "-f", fullPath}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 15 * time.Second}); err != nil || res.ExitCode != 0 {
				return fmt.Errorf("remove the leftover file %s failed (exit %d): %s %s %v", relPath, res.ExitCode, res.Stdout, res.Stderr, err)
			}
			continue
		}
		cmd := []string{"sh", "-c", `mkdir -p "$1" && cat > "$2"`, "_", filepath.Dir(fullPath), fullPath}
		opts := runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second, Stdin: strings.NewReader(content)}
		if res, err := m.Runtime.Exec(ctx, h, cmd, opts); err != nil || res.ExitCode != 0 {
			return fmt.Errorf("restore the base file %s failed (exit %d): %s %s %v", relPath, res.ExitCode, res.Stdout, res.Stderr, err)
		}
	}
	return nil
}

func (m *Manager) nextConfiguredModel(ctx context.Context, spaceID, role, current string, failed map[string]bool, wrap bool) string {
	if m.Router == nil {
		return ""
	}
	policies, err := m.Router.EffectivePolicies(ctx, spaceID)
	if err != nil {
		return ""
	}
	for _, p := range policies {
		if string(p.Role) != role || !p.Enabled {
			continue
		}
		candidates := append([]string{p.PrimaryModel}, p.Fallbacks...)
		if i := slices.Index(candidates, current); i >= 0 {
			if wrap {
				candidates = slices.Concat(candidates[i+1:], candidates[:i])
			} else {
				candidates = candidates[i+1:]
			}
		}
		for _, model := range candidates {
			if model == "" || strings.EqualFold(model, current) || failed[strings.ToLower(model)] || (role != string(router.RoleDeep) && m.Router.IsFrontier(model)) {
				continue
			}
			if role == string(router.RoleCode) {
				if pool := m.Router.PoolForModel(model); pool != "" {
					if limit := m.Router.PoolConcurrencyLimit(pool); limit > 0 && m.Router.ActiveRunsInPool(ctx, pool) >= limit {
						continue
					}
				}
			}
			return model
		}
	}
	return ""
}

func verifiedBuildSummary(summary string, n int, sensors []brain.SensorVerdict) string {
	summary = strings.TrimSpace(summary)
	lower := strings.ToLower(summary)
	if summary != "" && !strings.ContainsAny(summary, "—–;…") && !strings.Contains(summary, "...") &&
		!strings.Contains(lower, "unverified") && !strings.Contains(lower, "verif") && !strings.Contains(lower, "not run") && !strings.Contains(lower, "not test") {
		return summary
	}
	for _, sensor := range sensors {
		if sensor.Passed {
			return fmt.Sprintf("Updated %d files and passed verification.", n)
		}
	}
	return fmt.Sprintf("Updated %d files. No verification sensors passed.", n)
}

// fallbackTitle is the title a change carries from the first moment: the brief
// clipped on a word boundary. It needs no model call, so dispatch never waits.
func fallbackTitle(in RunInput) string {
	fallback := forge.SanitizeChangeTitle(in.Brief, "Worker change for "+in.ProjectID)
	if in.Title != "" {
		fallback = forge.SanitizeChangeTitle(in.Title, fallback)
	}
	return fallback
}

// titleBudget bounds the title call. The fast role often thinks for a few
// seconds before it answers, so the budget is generous and runs off the
// dispatch path.
const titleBudget = 20 * time.Second

// dispatchTitle asks the fast role for a short title and falls back to the
// clipped brief when the call fails or the answer is not a usable title.
func (m *Manager) dispatchTitle(ctx context.Context, in RunInput) string {
	fallback := fallbackTitle(in)
	if m.Router == nil {
		return fallback
	}
	dec := m.Router.ResolveRole(ctx, router.RoleFast, in.ProjectID, "", "")
	if dec.Model == "" || dec.Tank == nil {
		return fallback
	}
	callCtx, cancel := context.WithTimeout(engine.WithProviderSession(ctx, in.RunID), titleBudget)
	defer cancel()
	res, err := m.completeForWorkflow(callCtx, dec.Model, string(router.RoleFast), "Write a concise change title of six to eight words and at most 48 characters. Return only the title without punctuation at the end.", in.Brief)
	if err != nil {
		return fallback
	}
	title := forge.SanitizeChangeTitle(res.Text, fallback)
	if len(strings.Fields(title)) < 3 {
		return fallback
	}
	return title
}

// retitleChange replaces the clipped brief with a generated title once the fast
// role answers. The update only applies while the change still carries the
// fallback, so a title set by anyone else in the meantime wins.
func (m *Manager) retitleChange(ctx context.Context, changeID string, in RunInput) {
	if m.Router == nil || m.Brain == nil || m.Brain.Store == nil {
		return
	}
	fallback := fallbackTitle(in)
	title := m.dispatchTitle(ctx, in)
	if title == fallback {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	changed, err := m.Brain.Store.RetitleForgeChange(saveCtx, changeID, fallback, title)
	if err != nil || !changed {
		return
	}
	m.emit("FORGE_UPDATED", map[string]any{"change_id": changeID, "space_id": in.ProjectID, "title": title})
}

func summarizeSensors(sensors []brain.SensorVerdict) string {
	passed, failed, skipped := 0, 0, 0
	for _, sensor := range sensors {
		switch {
		case sensor.Status == "skipped":
			skipped++
		case sensor.Passed:
			passed++
		default:
			failed++
		}
	}
	if passed+failed == 0 {
		return "No verification sensors ran."
	}
	if skipped > 0 {
		return fmt.Sprintf("%d of %d verification sensors passed. %d skipped.", passed, passed+failed, skipped)
	}
	return fmt.Sprintf("%d of %d verification sensors passed.", passed, passed+failed)
}

// publishRejectionGate keeps an agent change that stopped on a budget while
// Forge still rejected some of its files. The user can retry or decline it.
func publishRejectionGate(in RunInput, ch *brain.ForgeChange, verdict *brain.RunVerdict, taskID string) *brain.ForgeGate {
	gate := &brain.ForgeGate{
		Question: "The build stopped on its budget and Forge cannot publish some of its files. Retry the build or decline it?",
		Causes:   []brain.ForgeGateCause{{Model: in.Model, Attempts: 1, Reason: verdict.PublishRejection}},
		Options:  []brain.ForgeGateOption{{Key: "retry", Label: "Retry", Model: in.Model}, {Key: "decline", Label: "Decline"}},
		AtStake:  "Nothing has landed. The kept change has the rejected content redacted.",
		TaskID:   taskID,
	}
	if ch.Additions+ch.Deletions > 0 {
		gate.AtStake = fmt.Sprintf("Nothing has landed. The kept change adds %d lines and removes %d lines with the rejected content redacted.", ch.Additions, ch.Deletions)
	}
	return gate
}

// budgetStopSummary names the limit that ended an agent attempt.
func budgetStopSummary(hit string, turnLimit int) string {
	switch hit {
	case "turns":
		return fmt.Sprintf("Stopped at the %d-turn limit.", turnLimit)
	case "output_tokens":
		return "Stopped at the output token budget."
	case "input_tokens":
		return "Stopped at the uncached input token budget."
	}
	return "Stopped at the run budget."
}

// budgetStopGate keeps a stopped change that did not pass verification, so the
// user can inspect it and then retry, decline or abandon it.
func budgetStopGate(in RunInput, ch *brain.ForgeChange, verdict *brain.RunVerdict, taskID string) *brain.ForgeGate {
	return &brain.ForgeGate{
		Question: "The build stopped at a limit and verification did not pass. Retry the build or decline it?",
		Causes:   []brain.ForgeGateCause{{Model: in.Model, Attempts: 1, Reason: summarizeSensors(verdict.Sensors)}},
		Options:  []brain.ForgeGateOption{{Key: "retry", Label: "Retry", Model: in.Model}, {Key: "decline", Label: "Decline"}},
		AtStake:  fmt.Sprintf("Nothing has landed. The kept change adds %d lines and removes %d lines.", ch.Additions, ch.Deletions),
		TaskID:   taskID,
	}
}

func (m *Manager) buildForgeGate(ctx context.Context, in RunInput, ch *brain.ForgeChange, taskID string) (*brain.ForgeGate, error) {
	if m.Router == nil || in.Role == string(router.RoleDeep) || m.Router.RolesConfig().EffectiveFrontierEscalation() != "gate" {
		return nil, nil
	}
	deep := m.Router.ResolveRole(ctx, router.RoleDeep, in.ProjectID, "", "")
	if !m.Router.IsFrontier(deep.Model) {
		return nil, nil
	}
	option := func(key, label string, dec router.RouteDecision) brain.ForgeGateOption {
		opt := brain.ForgeGateOption{Key: key, Label: label, Model: dec.Model, Tier: string(m.Router.ModelTier(dec.Model)), Pool: m.Router.PoolForModel(dec.Model)}
		if dec.Tank != nil {
			opt.PoolLeftPct = &dec.Tank.RemainingPct
			opt.PoolWindow = dec.Tank.WindowType
		}
		return opt
	}
	code := m.Router.ResolveRole(ctx, router.RoleCode, in.ProjectID, "", "")
	gate := &brain.ForgeGate{
		Question: fmt.Sprintf("Workhorse attempts failed. Approve escalation to Frontier tier (%s)?", deep.Model),
		Causes:   []brain.ForgeGateCause{},
		Options: []brain.ForgeGateOption{
			option("approve", "Approve Frontier", deep),
			option("retry", "Retry on Workhorse", code),
			{Key: "decline", Label: "Decline"},
		},
		AtStake: "Nothing has landed and there is no recorded diff.", TaskID: taskID,
	}
	if ch.Additions+ch.Deletions > 0 {
		gate.AtStake = fmt.Sprintf("Nothing has landed and the diff adds %d lines and removes %d lines.", ch.Additions, ch.Deletions)
	}
	steps, err := m.Brain.Store.ListRunSteps(ctx, in.RunID)
	if err != nil {
		return nil, err
	}
	attempts := make(map[string]int)
	indexes := make(map[string]int)
	for _, st := range steps {
		if st.Model == "" {
			continue
		}
		if st.Phase == "generate" {
			attempts[st.Model]++
		}
		if st.Status != "failed" || st.Phase != "generate" && st.Phase != "verify" {
			continue
		}
		reason := st.Summary
		if _, tail, ok := strings.Cut(reason, "refused the request ("); ok {
			if plain, _, ok := strings.Cut(tail, ")"); ok {
				reason = plain
			}
		}
		if i, ok := indexes[st.Model]; ok {
			gate.Causes[i].Reason = reason
		} else {
			indexes[st.Model] = len(gate.Causes)
			gate.Causes = append(gate.Causes, brain.ForgeGateCause{Model: st.Model, Reason: reason})
		}
	}
	for i := range gate.Causes {
		gate.Causes[i].Attempts = attempts[gate.Causes[i].Model]
	}
	return gate, nil
}

func (m *Manager) runStopped(ctx context.Context, id string) bool {
	return m.runStopError(ctx, id) != nil
}

func (m *Manager) runStopError(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	run, err := m.Brain.Store.GetRun(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return errRunGone
	}
	if err == nil && (run.Status == "cancelled" || run.Status == "timed_out") {
		return context.Canceled
	}
	if ch, err := m.Brain.Store.GetForgeChangeByRun(ctx, id); err == nil && ch.Status == brain.ForgeStatusAbandoned {
		return context.Canceled
	}
	return nil
}
