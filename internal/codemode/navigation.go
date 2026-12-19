package codemode

import "context"

type NavigationTarget struct {
	SpaceID string `json:"space_id,omitempty"`
	RunID   string `json:"run_id,omitempty"`
}

type navigationKey struct{}

// WithNavigation binds a client action to a single active chat turn.
func WithNavigation(ctx context.Context, emit func(NavigationTarget) error) context.Context {
	return context.WithValue(ctx, navigationKey{}, emit)
}
