package codemode

import (
	"context"
	"testing"
	"time"
)

func BenchmarkExecuteCodePooled(b *testing.B) {
	ctx := context.Background()
	eng := NewEngine(nil, nil, nil)
	defer eng.Close()

	eng.WarmPool()
	deadline := time.Now().Add(10 * time.Second)
	for eng.PoolReadyCount() < DefaultIsolatePoolSize && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	req := ExecRequest{Code: `const xs = [1, 2, 3, 4, 5]; return xs.reduce((a, b) => a + b, 0);`}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := eng.ExecuteCode(ctx, req)
		if err != nil {
			b.Fatalf("ExecuteCode: %v", err)
		}
		if res.Result != float64(15) {
			b.Fatalf("unexpected result: %#v", res.Result)
		}
	}
}
