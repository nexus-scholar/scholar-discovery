// Benchmark for the httpx limiter no-op path. Run manually, e.g.:
//
//	go test ./providers/httpx/ -run '^$' -bench . -benchmem
package httpx

import (
	"context"
	"testing"
)

func BenchmarkLimiterWaitZeroInterval(b *testing.B) {
	limiter := NewLimiter(0)
	ctx := context.Background()
	b.ReportAllocs()
	for range b.N {
		if err := limiter.Wait(ctx); err != nil {
			b.Fatal(err)
		}
	}
}
