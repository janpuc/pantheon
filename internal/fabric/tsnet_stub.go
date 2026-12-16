//go:build !tsnet

package fabric

import (
	"context"
	"strings"
)

// TSNetNode represents an optional embedded Tailscale node handle.
// In default (!tsnet) builds, it operates as a zero-bloat stub.
type TSNetNode struct {
	status TSNetStatus
}

// TSNetStatusFor returns the TSNetStatus for cfg when built without the tsnet tag.
func TSNetStatusFor(cfg TSNetConfig) TSNetStatus {
	host := strings.TrimSpace(cfg.Hostname)
	if host == "" {
		return TSNetStatus{
			Enabled:  false,
			Compiled: false,
		}
	}
	return TSNetStatus{
		Enabled:  false,
		Compiled: false,
		Hostname: host,
		Note:     "rebuild with -tags tsnet to enable embedded Tailscale node",
	}
}

// StartTSNet returns a stub TSNetNode in default builds so callers can inspect status without bloat.
func StartTSNet(_ context.Context, cfg TSNetConfig) (*TSNetNode, error) {
	return &TSNetNode{status: TSNetStatusFor(cfg)}, nil
}

// Status returns the current TSNetStatus of the node.
func (n *TSNetNode) Status() TSNetStatus {
	if n == nil {
		return TSNetStatus{Enabled: false, Compiled: false}
	}
	return n.status
}

// Close is a no-op for the default !tsnet stub.
func (n *TSNetNode) Close() error { return nil }
