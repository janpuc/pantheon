package runtime

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestLoopBreakerAndLocalSensors(t *testing.T) {
	lb := NewLoopBreaker(3)
	if tripped, n := lb.Record("compile error line 10", "main.go"); tripped || n != 1 {
		t.Fatalf("strike 1 unexpected: tripped=%v n=%d", tripped, n)
	}
	if tripped, n := lb.Record("compile error   line 10", "main.go"); tripped || n != 2 {
		t.Fatalf("strike 2 unexpected: tripped=%v n=%d", tripped, n)
	}
	if tripped, n := lb.Record("COMPILE ERROR line 10", "main.go"); !tripped || n != 3 {
		t.Fatalf("strike 3 should trip breaker: tripped=%v n=%d", tripped, n)
	}

	rt := &LocalRuntime{BaseDir: filepath.Join(t.TempDir(), "workspace")}
	h, err := rt.Create(context.Background(), SandboxSpec{RunID: "test-1"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	verdicts, ok := RunSensors(context.Background(), rt, h, []brain.SensorSpec{
		{Name: "echo-check", Command: []string{"sh", "-c", "echo sensor-ok"}},
	})
	if !ok || len(verdicts) != 1 || !verdicts[0].Passed {
		t.Fatalf("expected passing sensor, got ok=%v verdicts=%+v", ok, verdicts)
	}
}
