package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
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

type journalEpochKey struct{}

// withJournalEpoch attaches an atomic epoch holder so executeRunSteps can fence journal writes
// with the claimed Agent lease epoch once acquired.
func withJournalEpoch(ctx context.Context, ep *atomic.Int64) context.Context {
	return context.WithValue(ctx, journalEpochKey{}, ep)
}

func setJournalEpoch(ctx context.Context, epoch int64) {
	if ep, ok := ctx.Value(journalEpochKey{}).(*atomic.Int64); ok && ep != nil {
		ep.Store(epoch)
	}
}

// runDurably runs every step through the journal, then follows delivery. The dispatch is
// marked complete and the journal dropped only once execution, delivery and cleanup finish.
func (m *Manager) runDurably(ctx context.Context, in RunInput) {
	var epoch atomic.Int64
	ctx = withJournalEpoch(ctx, &epoch)
	step := m.journaledStepFenced(ctx, in.RunID, epoch.Load)
	verdict, err := m.executeRunSteps(ctx, in, step)
	if errors.Is(err, brain.ErrLeaseLost) {
		return
	}
	followErr := error(nil)
	if err == nil && verdict != nil && verdict.Success {
		followErr = m.sparkToLiveStep(in, step)
		if errors.Is(followErr, errLiveAwaitingLand) {
			if err := m.Brain.Store.WaitRunDispatchForLand(ctx, in.RunID); err != nil && ctx.Err() == nil {
				m.Logger.Warn("could not save pending live intent", "run_id", in.RunID, "err", err)
			}
			return
		}
		if followErr == nil {
			followErr = m.followDeliveryCI(in, step, ctxSleep(ctx))
		}
		if followErr != nil && ctx.Err() == nil {
			m.Logger.Warn("delivery follow-up stopped", "run_id", in.RunID, "err", followErr)
		}
	}
	cleanCtx := context.WithoutCancel(ctx)
	if run, rerr := m.Brain.Store.GetRun(cleanCtx, in.RunID); rerr == nil && run.Status != "running" && run.Status != "queued" && followErr == nil {
		_ = m.Brain.Store.CompleteRunDispatch(cleanCtx, in.RunID)
		_ = m.Brain.Store.DeleteRunJournal(cleanCtx, in.RunID)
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

// journaledStep runs a step once and keeps its output under its position in the run.
func (m *Manager) journaledStep(ctx context.Context, runID string) stepRunner {
	return m.journaledStepFenced(ctx, runID, nil)
}

// journaledStepFenced fails closed on read errors, step name mismatches, and write errors
// (including ErrLeaseLost), so a database hiccup or stale owner never repeats a step silently.
func (m *Manager) journaledStepFenced(ctx context.Context, runID string, epochFn func() int64) stepRunner {
	var mu sync.Mutex
	seq := 0
	return func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		mu.Lock()
		seq++
		n := seq
		mu.Unlock()
		out, recorded, ok, err := m.Brain.Store.JournalStep(ctx, runID, n)
		if err != nil {
			return nil, fmt.Errorf("read journal step %d (%s): %w", n, name, err)
		}
		if ok {
			if recorded != name {
				return nil, fmt.Errorf("journal step %d mismatch: recorded %q, want %q", n, recorded, name)
			}
			return out, nil
		}
		out, err = fn(ctx)
		if err != nil {
			return out, err
		}
		epoch := int64(0)
		if epochFn != nil {
			epoch = epochFn()
		}
		if jerr := m.Brain.Store.RecordJournalStepFenced(ctx, runID, n, name, out, epoch); jerr != nil {
			return out, fmt.Errorf("record journal step %d (%s): %w", n, name, jerr)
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
