package discovery

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRetryWaitUsesLargerOfBackoffAndHintCapped(t *testing.T) {
	engine := &Engine{RetryDelay: func(attempt int) time.Duration {
		return time.Duration(attempt) * 100 * time.Millisecond
	}}
	cases := []struct {
		name    string
		attempt int
		hint    time.Duration
		want    time.Duration
	}{
		{"no hint uses engine backoff", 1, 0, 100 * time.Millisecond},
		{"hint below backoff uses backoff", 2, 10 * time.Millisecond, 200 * time.Millisecond},
		{"hint above backoff wins", 1, 250 * time.Millisecond, 250 * time.Millisecond},
		{"absurd hint is capped", 1, time.Hour, maxRetryWait},
		{"negative hint is ignored", 1, -time.Second, 100 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := engine.retryWait(tc.attempt, tc.hint); got != tc.want {
				t.Fatalf("retryWait(%d, %v) = %v, want %v", tc.attempt, tc.hint, got, tc.want)
			}
		})
	}
	if maxRetryWait != 30*time.Second {
		t.Fatalf("maxRetryWait = %v, want the documented 30s bound", maxRetryWait)
	}

	// A custom backoff above the bound is capped too, so no single wait can
	// stall a run regardless of its source.
	long := &Engine{RetryDelay: func(int) time.Duration { return 2 * time.Minute }}
	if got := long.retryWait(1, 0); got != maxRetryWait {
		t.Fatalf("retryWait with 2m backoff = %v, want capped %v", got, maxRetryWait)
	}

	negative := &Engine{RetryDelay: func(int) time.Duration { return -time.Second }}
	if got := negative.retryWait(1, -time.Second); got != 0 {
		t.Fatalf("retryWait with negative delays = %v, want 0", got)
	}

	// Default backoff (no RetryDelay) is attempt*250ms.
	def := &Engine{}
	if got := def.retryWait(2, 0); got != 500*time.Millisecond {
		t.Fatalf("default retryWait(2, 0) = %v, want 500ms", got)
	}
	if got := def.retryWait(1, 10*time.Millisecond); got != 250*time.Millisecond {
		t.Fatalf("default retryWait(1, 10ms) = %v, want 250ms", got)
	}
}

func TestProviderErrorRetryAfterJSON(t *testing.T) {
	failure := &ProviderError{
		Provider: "open", Code: CodeRateLimited, Status: 429,
		Message: "open rate limited the request (HTTP 429)", Retryable: true,
		RetryAfter: 2500 * time.Millisecond,
	}
	raw, err := json.Marshal(failure)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"retry_after_ms":2500`) {
		t.Fatalf("marshaled error = %s, want retry_after_ms:2500", raw)
	}
	var decoded ProviderError
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.RetryAfter != 2500*time.Millisecond || decoded.Code != CodeRateLimited || !decoded.Retryable || decoded.Status != 429 {
		t.Fatalf("round trip = %+v", decoded)
	}

	// Absent, zero and negative hints serialize without the field, and
	// sub-millisecond hints truncate to whole milliseconds.
	plain, err := json.Marshal(&ProviderError{Provider: "open", Code: CodeTemporary, Message: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "retry_after") {
		t.Fatalf("hint-free error marshaled with retry_after: %s", plain)
	}
	for _, tc := range []struct {
		name string
		hint time.Duration
		want string // substring expected, "" means the field must be absent
	}{
		{"zero", 0, ""},
		{"negative", -time.Second, ""},
		{"sub-millisecond", 1500 * time.Microsecond, `"retry_after_ms":1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(&ProviderError{Provider: "open", Message: "x", RetryAfter: tc.hint})
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" && strings.Contains(string(raw), "retry_after") {
				t.Fatalf("marshaled = %s, want no retry_after field", raw)
			}
			if tc.want != "" && !strings.Contains(string(raw), tc.want) {
				t.Fatalf("marshaled = %s, want %s", raw, tc.want)
			}
		})
	}

	// A stored hint too large for a Duration saturates on decode.
	var huge ProviderError
	if err := json.Unmarshal([]byte(`{"provider":"open","code":"rate_limited","message":"x","retry_after_ms":9223372036854775807}`), &huge); err != nil {
		t.Fatal(err)
	}
	if huge.RetryAfter <= 0 {
		t.Fatalf("huge retry_after_ms decoded to %v, want a saturated positive wait", huge.RetryAfter)
	}
}

// A provider Retry-After hint far above the cap must not make the engine
// sleep for the capped 30s when the context is cancelled: the wait is
// interrupted promptly and the leg records cancellation.
func TestRunRetryAfterWaitIsInterruptedByCancellation(t *testing.T) {
	provider := testProvider("open", Capabilities{MaxPageSize: 10, MaxRecords: 100})
	provider.errors = []error{
		&ProviderError{Provider: "open", Code: CodeRateLimited, Status: 429, Message: "slow down", Retryable: true, RetryAfter: time.Hour},
	}
	engine := testEngine(provider) // RetryDelay returns 0; the hint drives the wait.
	plan, _ := engine.Plan(Request{Purpose: PurposeHarvest, Query: testQuery(), Limit: 10})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Result, 1)
	go func() { done <- engine.Run(ctx, plan) }()

	deadline := time.Now().Add(2 * time.Second)
	for {
		provider.mu.Lock()
		calls := len(provider.calls)
		provider.mu.Unlock()
		if calls >= 1 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("provider was never called")
		}
		time.Sleep(5 * time.Millisecond)
	}
	started := time.Now()
	cancel()
	select {
	case result := <-done:
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Fatalf("cancellation took %v to interrupt the retry wait", elapsed)
		}
		if result.Status != RunCancelled || result.Legs[0].Status != LegCancelled {
			t.Fatalf("cancellation during retry wait not recorded: %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run did not return after cancellation")
	}
	provider.mu.Lock()
	calls := len(provider.calls)
	provider.mu.Unlock()
	if calls != 1 {
		t.Fatalf("provider calls = %d, want exactly the pre-cancel attempt", calls)
	}
}
