package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/redact"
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
	if streamErr != nil {
		return streamErr
	}
	m.prepareWarmWebDeps(ctx, h)
	return nil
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

func (m *Manager) backgroundFailoverAllowed(purpose, currentModel, candidate string) bool {
	if m.Router == nil || !router.IsBackgroundPurpose(purpose) {
		return true
	}
	if blocked, _ := m.Router.BackgroundModelBlocked(candidate); blocked {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(purpose), "harvest") {
		currentPool := m.Router.PoolForModel(currentModel)
		if currentPool != "" && !strings.EqualFold(m.Router.PoolForModel(candidate), currentPool) {
			return false
		}
	}
	return true
}

func (m *Manager) nextConfiguredModel(ctx context.Context, spaceID, purpose, role, current string, failed map[string]bool, wrap bool) string {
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
		tier := m.Router.ModelTier(current)
		for _, model := range candidates {
			if model == "" || strings.EqualFold(model, current) || failed[strings.ToLower(model)] ||
				m.Router.ModelTier(model) != tier || (role != string(router.RoleDeep) && m.Router.IsFrontier(model)) {
				continue
			}
			if !m.backgroundFailoverAllowed(purpose, current, model) {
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

func workFailure(err error) *engine.EngineError {
	detail := redact.RedactText(err.Error())
	return &engine.EngineError{Code: engine.ErrCodeWorkError, Summary: detail, Detail: detail, Cause: err}
}

func classifyGenerationFailure(err error) *engine.EngineError {
	if errors.Is(err, errInvalidBundle) || errors.Is(err, errNoChangedFiles) {
		return workFailure(err)
	}
	return engine.ClassifyError(err, 0)
}

func failoverOutcome(next string, atLimit bool) string {
	switch {
	case next != "":
		return "Pantheon switched to the next model"
	case atLimit:
		return "Pantheon reached the model failover limit"
	default:
		return "Pantheon had no eligible model left"
	}
}

func (m *Manager) showFailoverOutcome(ctx context.Context, runID, stepName, summary string) {
	if stepName == "" {
		return
	}
	steps, err := m.Brain.Store.ListRunSteps(ctx, runID)
	if err != nil {
		m.Logger.Warn("could not load failed generation step", "run_id", runID, "err", err)
		return
	}
	for _, step := range slices.Backward(steps) {
		if step.StepName == stepName && step.Status == "failed" {
			if step.Summary != summary {
				step.Summary = summary
				m.saveAndEmitStep(ctx, "RUN_STEP_DONE", &step)
			}
			return
		}
	}
}

var (
	failureTimestamp = regexp.MustCompile(`\b(?:\d{4}[-/]\d{2}[-/]\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?|\d{2}:\d{2}:\d{2}(?:\.\d+)?)\b`)
	failureTempPath  = regexp.MustCompile(`/(?:private/)?(?:tmp|var/tmp|var/folders|dev/shm)/[^\s"'):,]+`)
	failureAddress   = regexp.MustCompile(`\b(?:0x[0-9a-fA-F]+|(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?)\b|\[[0-9a-fA-F:]*:[0-9a-fA-F:]+\](?::\d+)?`)
	failureDuration  = regexp.MustCompile(`\b(?:\d+(?:\.\d+)?[ \t]?(?:ns|us|µs|ms|s|m|h))+\b`)
)

func normalizeFailureIdentity(text string) string {
	text = failureTimestamp.ReplaceAllString(text, "")
	text = failureTempPath.ReplaceAllString(text, "<temp>")
	text = failureAddress.ReplaceAllString(text, "<address>")
	text = failureDuration.ReplaceAllString(text, "")
	return strings.Join(strings.Fields(text), " ")
}

func sensorFailureSignature(v brain.SensorVerdict) string {
	var tests []string
	header, _, _ := strings.Cut(v.Output, "\n")
	for line := range strings.SplitSeq(v.Output, "\n") {
		line = strings.TrimSpace(line)
		if names, ok := strings.CutPrefix(line, "Failed: "); ok && strings.Contains(header, " tests failed") {
			for name := range strings.SplitSeq(names, ", ") {
				if !strings.HasSuffix(name, " (package)") {
					tests = append(tests, name)
				}
			}
			break
		}
		if name, ok := strings.CutPrefix(line, "--- FAIL: "); ok {
			if fields := strings.Fields(name); len(fields) > 0 {
				tests = append(tests, fields[0])
			}
		}
	}
	identity := ""
	if len(tests) > 0 {
		slices.Sort(tests)
		identity = strings.Join(slices.Compact(tests), ", ")
	} else {
		identity = normalizeFailureIdentity(v.Output)
	}
	return fmt.Sprintf("%q (exit %d): %s", v.Name, v.ExitCode, identity)
}

func sensorFailureIssue(v brain.SensorVerdict) string {
	for line := range strings.SplitSeq(v.Output, "\n") {
		if names, ok := strings.CutPrefix(line, "Failed: "); ok {
			return names
		}
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "--- FAIL: "); ok {
			if test, _, _ := strings.Cut(name, " "); test != "" {
				return test
			}
		}
	}
	line, _, _ := strings.Cut(strings.TrimSpace(v.Output), "\n")
	if line != "" {
		return v.Name + ": " + line
	}
	return fmt.Sprintf("%s (exit %d)", v.Name, v.ExitCode)
}

func stalledBuildSummary(issue string) string {
	issue = strings.Join(strings.Fields(issue), " ")
	if issue == "" {
		return "The build did not pass verification."
	}
	if runes := []rune(issue); len(runes) > 200 {
		issue = strings.TrimSpace(string(runes[:200]))
	}
	return "The build is stuck on " + strings.TrimRight(issue, ".!?") + "."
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
	dec := m.Router.ResolveRoleWithContext(ctx, router.RoleFast, in.Purpose, in.ProjectID, "", "")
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
	if forge.TitleIsRefusalOrChatter(res.Text) || forge.TitleIsRefusalOrChatter(title) || len(strings.Fields(title)) < 3 {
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
