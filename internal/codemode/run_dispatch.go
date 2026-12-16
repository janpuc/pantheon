package codemode

import (
	"context"

	"github.com/janpuc/pantheon/internal/brain"
)

type runDispatchObserverKey struct{}

// WithRunDispatchObserver attaches an observer to successful startRun calls in this context.
func WithRunDispatchObserver(ctx context.Context, observe func(context.Context, *brain.Run)) context.Context {
	return context.WithValue(ctx, runDispatchObserverKey{}, observe)
}

func observeRunDispatch(ctx context.Context, run *brain.Run) {
	if observe, ok := ctx.Value(runDispatchObserverKey{}).(func(context.Context, *brain.Run)); ok {
		observe(ctx, run)
	}
}
