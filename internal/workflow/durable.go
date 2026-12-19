package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// resumeWindow is how far back an interrupted run is still picked up.
const resumeWindow = 24 * time.Hour

// launchRun executes a dispatched run in this process. A run that is already executing here
// is not started twice.
func (m *Manager) launchRun(in RunInput) {
	if m.RunExecutor != nil {
		m.RunExecutor(in)
		return
	}
	if _, taken := m.live.LoadOrStore(in.RunID, true); taken {
		return
	}
	go func() {
		defer m.live.Delete(in.RunID)
		m.runDurably(context.Background(), in)
	}()
}

// runDurably runs every step through the journal, then follows delivery. When the run has
// ended the journal is dropped.
func (m *Manager) runDurably(ctx context.Context, in RunInput) {
	step := m.journaledStep(ctx, in.RunID)
	verdict, err := m.executeRunSteps(ctx, in, step)
	if err == nil && verdict != nil && verdict.Success {
		m.sparkToLiveStep(in, step)
		if cerr := m.followDeliveryCI(in, step, ctxSleep(ctx)); cerr != nil && ctx.Err() == nil {
			m.Logger.Warn("CI follow-up stopped", "run_id", in.RunID, "err", cerr)
		}
	}
	if run, rerr := m.Brain.Store.GetRun(ctx, in.RunID); rerr == nil && run.Status != "running" && run.Status != "queued" {
		_ = m.Brain.Store.DeleteRunJournal(context.WithoutCancel(ctx), in.RunID)
	}
}

func ctxSleep(ctx context.Context) ciSleep {
	return func(delay time.Duration) error {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
}

// journaledStep runs a step once and keeps its output under its position in the run. When the
// run is executed again after a restart, the steps that finished return what they recorded.
// A step that failed is not recorded, so it runs again.
func (m *Manager) journaledStep(ctx context.Context, runID string) stepRunner {
	var mu sync.Mutex
	seq := 0
	return func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		mu.Lock()
		seq++
		n := seq
		mu.Unlock()
		if out, recorded, ok, err := m.Brain.Store.JournalStep(ctx, runID, n); err == nil && ok && recorded == name {
			return out, nil
		}
		out, err := fn(ctx)
		if err != nil {
			return out, err
		}
		if jerr := m.Brain.Store.RecordJournalStep(ctx, runID, n, name, out); jerr != nil && ctx.Err() == nil {
			m.Logger.Warn("could not journal a step", "run_id", runID, "step", name, "err", jerr)
		}
		return out, nil
	}
}

// ResumeRuns picks up runs that a restart interrupted. A run is resumed only when its agent
// lease has expired, so a run that another process is executing is left alone. Called at
// startup and then on a timer.
func (m *Manager) ResumeRuns(ctx context.Context) (int, error) {
	runs, err := m.Brain.Store.ListResumableRuns(ctx, time.Now().UTC().Add(-resumeWindow), 20)
	if err != nil {
		return 0, err
	}
	resumed := 0
	for _, r := range runs {
		if _, executing := m.live.Load(r.RunID); executing {
			continue
		}
		if ag, aerr := m.Brain.Store.GetAgent(ctx, r.RunID); aerr == nil && ag.LeaseUntil != nil && ag.LeaseUntil.After(time.Now()) {
			continue
		}
		var in RunInput
		if json.Unmarshal([]byte(r.Input), &in) != nil || strings.TrimSpace(in.RunID) == "" {
			continue
		}
		m.Logger.Info("resuming an interrupted run", "run_id", in.RunID, "space_id", in.ProjectID)
		m.launchRun(in)
		resumed++
	}
	return resumed, nil
}
