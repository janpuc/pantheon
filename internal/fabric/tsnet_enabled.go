//go:build tsnet

package fabric

import (
	"context"
	"strings"
)

// TSNetNode is the build-tagged hook for an embedded tailscale.com/tsnet.Server node.
// When tailscale.com/tsnet is added to go.mod, attach &tsnet.Server{Hostname, AuthKey, Dir}
// inside StartTSNet and close it in Close().
type TSNetNode struct {
	cfg    TSNetConfig
	status TSNetStatus
}

// TSNetStatusFor returns the TSNetStatus for cfg when built with -tags tsnet.
func TSNetStatusFor(cfg TSNetConfig) TSNetStatus {
	host := strings.TrimSpace(cfg.Hostname)
	if host == "" {
		return TSNetStatus{
			Enabled:  false,
			Compiled: true,
		}
	}
	return TSNetStatus{
		Enabled:  true,
		Compiled: true,
		Hostname: host,
		Note:     "embedded tsnet hook compiled. Wire tailscale.com/tsnet.Server to join tailnet",
	}
}

// StartTSNet initializes the build-tagged embedded Tailscale hook.
func StartTSNet(_ context.Context, cfg TSNetConfig) (*TSNetNode, error) {
	return &TSNetNode{
		cfg:    cfg,
		status: TSNetStatusFor(cfg),
	}, nil
}

// Status returns the current TSNetStatus of the embedded node hook.
func (n *TSNetNode) Status() TSNetStatus {
	if n == nil {
		return TSNetStatus{Enabled: false, Compiled: true}
	}
	return n.status
}

// Close shuts down the embedded Tailscale node hook cleanly.
func (n *TSNetNode) Close() error { return nil }
