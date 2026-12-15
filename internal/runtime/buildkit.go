package runtime

import (
	"context"
	"net"
	"strings"
	"time"
)

const buildKitProbeTimeout = 1500 * time.Millisecond

// BuildKitStatus reports connectivity and latency for a rootless BuildKit daemon.
type BuildKitStatus struct {
	Enabled   bool   `json:"enabled"`
	Host      string `json:"host,omitempty"`
	Reachable bool   `json:"reachable"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

// ProbeBuildKit checks TCP (or unix) reachability of a BuildKit daemon with a 1.5s timeout.
func ProbeBuildKit(ctx context.Context, host string) BuildKitStatus {
	raw := strings.TrimSpace(host)
	if raw == "" {
		return BuildKitStatus{Enabled: false}
	}

	network, addr := normalizeBuildKitEndpoint(raw)
	probeCtx, cancel := context.WithTimeout(ctx, buildKitProbeTimeout)
	defer cancel()

	dialer := &net.Dialer{Timeout: buildKitProbeTimeout}
	start := time.Now()
	conn, err := dialer.DialContext(probeCtx, network, addr)
	latencyMs := time.Since(start).Milliseconds()
	if err != nil {
		return BuildKitStatus{
			Enabled:   true,
			Host:      raw,
			Reachable: false,
			LatencyMs: latencyMs,
			Error:     err.Error(),
		}
	}
	_ = conn.Close()
	return BuildKitStatus{
		Enabled:   true,
		Host:      raw,
		Reachable: true,
		LatencyMs: latencyMs,
	}
}

func normalizeBuildKitEndpoint(raw string) (network, addr string) {
	addr = strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(addr, "unix://"):
		return "unix", strings.TrimPrefix(addr, "unix://")
	case strings.HasPrefix(addr, "tcp://"):
		addr = strings.TrimPrefix(addr, "tcp://")
	case strings.HasPrefix(addr, "tls://"):
		addr = strings.TrimPrefix(addr, "tls://")
	}
	addr = strings.TrimSuffix(addr, "/")
	if _, _, err := net.SplitHostPort(addr); err != nil {
		// Default rootless BuildKit TCP port when omitted.
		addr = net.JoinHostPort(addr, "1234")
	}
	return "tcp", addr
}
