package httpx

import (
	"context"
	"errors"
	"math"
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestLimiterSpacesRequests(t *testing.T) {
	current := time.Unix(0, 0)
	delays := []time.Duration{}
	limiter := NewLimiter(3 * time.Second)
	limiter.now = func() time.Time { return current }
	limiter.wait = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		current = current.Add(delay)
		return nil
	}
	for range 3 {
		if err := limiter.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(delays) != 2 || delays[0] != 3*time.Second || delays[1] != 3*time.Second {
		t.Fatalf("delays = %v", delays)
	}
}

func TestLimiterHonoursCancellation(t *testing.T) {
	limiter := NewLimiter(time.Hour)
	if err := limiter.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	if err := limiter.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("the limiter slept instead of honouring cancellation")
	}
}

func TestLimiterCancelledWaitReclaimsTailSlot(t *testing.T) {
	current := time.Unix(0, 0)
	limiter := NewLimiter(10 * time.Second)
	delays := []time.Duration{}
	failNextWait := false
	limiter.now = func() time.Time { return current }
	limiter.wait = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		if failNextWait {
			failNextWait = false
			return context.Canceled
		}
		current = current.Add(delay)
		return nil
	}
	// First caller takes the immediate slot.
	if err := limiter.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Second caller reserves t0+10s and is cancelled during the wait; as the
	// tail reservation it must hand its slot back.
	failNextWait = true
	if err := limiter.Wait(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if want := current.Add(10 * time.Second); !limiter.next.Equal(want) {
		t.Fatalf("next = %v, want reclaimed slot %v", limiter.next, want)
	}
	// Third caller reuses the reclaimed slot: delay is one interval, not two.
	if err := limiter.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(delays) != 2 || delays[0] != 10*time.Second || delays[1] != 10*time.Second {
		t.Fatalf("delays = %v, want [10s 10s] (cancelled wait must not advance the horizon)", delays)
	}
}

// Pins the documented non-tail limitation: cancelling a wait whose slot
// is no longer the tail leaves a one-interval hole (later reservations
// already computed their delays), bounded by the horizon fail-fast.
func TestLimiterNonTailCancelLeavesBoundedHole(t *testing.T) {
	current := time.Unix(0, 0)
	limiter := NewLimiter(10 * time.Second)
	delays := []time.Duration{}
	failNextWait := false
	limiter.now = func() time.Time { return current }
	limiter.wait = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		if failNextWait {
			failNextWait = false
			// A later caller reserves the slot after ours, then our wait
			// is cancelled: ours is no longer the tail, so no reclaim.
			if err := limiter.Wait(context.Background()); err != nil {
				t.Fatalf("nested wait: %v", err)
			}
			return context.Canceled
		}
		current = current.Add(delay)
		return nil
	}
	if err := limiter.Wait(context.Background()); err != nil { // slot t0
		t.Fatal(err)
	}
	failNextWait = true
	if err := limiter.Wait(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	// Nested caller took t0+20s; the t0+10s slot is a hole. The next
	// caller therefore waits until t0+30s (10s from the nested save), not
	// the reclaimed t0+10s a tail cancel would have freed.
	if err := limiter.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(delays) != 3 || delays[0] != 10*time.Second || delays[1] != 20*time.Second || delays[2] != 10*time.Second {
		t.Fatalf("delays = %v, want [10s 20s 10s] (non-tail hole preserved)", delays)
	}
	if want := time.Unix(0, 0).Add(40 * time.Second); !limiter.next.Equal(want) {
		t.Fatalf("next = %v, want %v", limiter.next, want)
	}
}

func TestLimiterAlreadyCancelledDoesNotReserve(t *testing.T) {
	current := time.Unix(0, 0)
	limiter := NewLimiter(time.Hour)
	delays := []time.Duration{}
	limiter.now = func() time.Time { return current }
	limiter.wait = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		current = current.Add(delay)
		return nil
	}
	if err := limiter.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := limiter.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if want := time.Unix(0, 0).Add(time.Hour); !limiter.next.Equal(want) {
		t.Fatalf("next = %v, want %v (already-cancelled wait reserved a slot)", limiter.next, want)
	}
	// The next live caller waits exactly one interval, not two.
	if err := limiter.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(delays) != 1 || delays[0] != time.Hour {
		t.Fatalf("delays = %v, want [1h0m0s]", delays)
	}
}

func TestLimiterReservationHorizonFailsFast(t *testing.T) {
	current := time.Unix(0, 0)
	limiter := NewLimiter(time.Second) // horizon: max(100s, 5m) = 5m
	var waits int
	limiter.now = func() time.Time { return current }
	limiter.wait = func(_ context.Context, _ time.Duration) error {
		waits++
		return nil
	}

	// A backlog whose head delay exceeds the horizon reserves nothing.
	limiter.next = current.Add(6 * time.Minute)
	if err := limiter.Wait(context.Background()); !errors.Is(err, errReservationHorizon) {
		t.Fatalf("err = %v, want errReservationHorizon", err)
	}
	if !limiter.next.Equal(current.Add(6 * time.Minute)) {
		t.Fatalf("next = %v, want unchanged backlog", limiter.next)
	}
	if waits != 0 {
		t.Fatalf("wait called %d times, want 0 (fail fast, do not queue)", waits)
	}

	// A delay exactly at the horizon is still admitted...
	limiter.next = current.Add(5 * time.Minute)
	if err := limiter.Wait(context.Background()); err != nil {
		t.Fatalf("err = %v, want nil at the horizon boundary", err)
	}
	if waits != 1 {
		t.Fatalf("waits = %d, want 1", waits)
	}
	// ...and the following slot is now beyond it.
	if err := limiter.Wait(context.Background()); !errors.Is(err, errReservationHorizon) {
		t.Fatalf("err = %v, want errReservationHorizon beyond the boundary", err)
	}
}

func TestReservationHorizonBound(t *testing.T) {
	if got := reservationHorizon(time.Second); got != 5*time.Minute {
		t.Fatalf("reservationHorizon(1s) = %v, want 5m floor", got)
	}
	if got := reservationHorizon(10 * time.Minute); got != 1000*time.Minute {
		t.Fatalf("reservationHorizon(10m) = %v, want 100 intervals", got)
	}
	if got := reservationHorizon(time.Duration(math.MaxInt64)); got != time.Duration(math.MaxInt64) {
		t.Fatalf("reservationHorizon(MaxInt64) = %v, want saturated max", got)
	}
}

func TestThrottledSurfacesHorizonWithoutSending(t *testing.T) {
	base := &countingTransport{}
	throttled := Throttle(base, time.Second)
	throttled.Limiter.next = time.Now().Add(10 * time.Minute)
	request, err := http.NewRequest(http.MethodGet, "https://example.org/query", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := throttled.RoundTrip(request); !errors.Is(err, errReservationHorizon) {
		t.Fatalf("err = %v, want errReservationHorizon", err)
	}
	if base.requests != 0 {
		t.Fatalf("a horizon-refused request reached the transport: %d", base.requests)
	}
}

func TestLimiterConcurrentWaitersStaySpaced(t *testing.T) {
	limiter := NewLimiter(10 * time.Millisecond)
	const waiters = 20
	var wg sync.WaitGroup
	errs := make(chan error, waiters)
	started := time.Now()
	for range waiters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- limiter.Wait(context.Background())
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// The last reserved slot is (waiters-1) intervals out; timers never fire
	// meaningfully early, so elapsed bounds the spacing from below.
	if elapsed := time.Since(started); elapsed < 170*time.Millisecond {
		t.Fatalf("elapsed = %v, want >= ~%v for %d waiters spaced 10ms apart", elapsed, (waiters-1)*10*time.Millisecond, waiters)
	}
}

func TestLimiterWithoutIntervalIsFree(t *testing.T) {
	limiter := NewLimiter(0)
	limiter.now = func() time.Time {
		t.Fatal("the clock was read for an unlimited budget")
		return time.Time{}
	}
	if err := limiter.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	var missing *Limiter
	if err := missing.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

type countingTransport struct{ requests int }

func (c *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.requests++
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

func TestThrottledWaitsBeforeDelegating(t *testing.T) {
	current := time.Unix(0, 0)
	delays := []time.Duration{}
	base := &countingTransport{}
	throttled := Throttle(base, 2*time.Second)
	throttled.Limiter.now = func() time.Time { return current }
	throttled.Limiter.wait = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		current = current.Add(delay)
		return nil
	}
	request, err := http.NewRequest(http.MethodGet, "https://example.org/query", nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := throttled.RoundTrip(request); err != nil {
			t.Fatal(err)
		}
	}
	if base.requests != 2 {
		t.Fatalf("requests = %d", base.requests)
	}
	if len(delays) != 1 || delays[0] != 2*time.Second {
		t.Fatalf("delays = %v", delays)
	}
}

func TestThrottledDoesNotSendCancelledRequests(t *testing.T) {
	base := &countingTransport{}
	throttled := Throttle(base, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.org/query", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := throttled.RoundTrip(request); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if base.requests != 0 {
		t.Fatalf("a cancelled request reached the transport: %d", base.requests)
	}
}
