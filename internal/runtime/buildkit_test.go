package runtime

import (
	"context"
	"net"
	"testing"
)

func TestProbeBuildKitDisabled(t *testing.T) {
	for _, raw := range []string{"", "   "} {
		st := ProbeBuildKit(context.Background(), raw)
		if st.Enabled || st.Reachable || st.Host != "" || st.Error != "" {
			t.Fatalf("expected disabled status for %q, got %+v", raw, st)
		}
	}
}

func TestProbeBuildKitReachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer func() { _ = ln.Close() }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	addr := ln.Addr().String()
	for _, host := range []string{"tcp://" + addr, addr} {
		st := ProbeBuildKit(context.Background(), host)
		if !st.Enabled || !st.Reachable {
			t.Fatalf("expected reachable BuildKit for %q, got %+v", host, st)
		}
		if st.Host != host {
			t.Fatalf("expected Host=%q, got %q", host, st.Host)
		}
		if st.LatencyMs < 0 {
			t.Fatalf("expected LatencyMs >= 0, got %d", st.LatencyMs)
		}
		if st.Error != "" {
			t.Fatalf("expected empty Error, got %q", st.Error)
		}
	}

	_ = ln.Close()
	<-done
}

func TestProbeBuildKitUnreachable(t *testing.T) {
	// Grab an ephemeral port and close it immediately so dialing fails deterministically.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	st := ProbeBuildKit(context.Background(), "tcp://"+closedAddr)
	if !st.Enabled {
		t.Fatalf("expected Enabled=true, got %+v", st)
	}
	if st.Reachable {
		t.Fatalf("expected Reachable=false for closed port %s, got %+v", closedAddr, st)
	}
	if st.Error == "" {
		t.Fatalf("expected non-empty Error for unreachable BuildKit")
	}
}
