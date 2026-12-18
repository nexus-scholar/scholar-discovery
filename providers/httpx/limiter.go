package httpx

import (
	"context"
	"errors"
	"math"
	"net/http"
	"sync"
	"time"
)

// Limiter is one provider's request budget. Callers reserve successive start
// slots under the mutex, so concurrent pages from the same provider are spaced
// instead of bursting. Every provider owns its own Limiter; nothing is shared
// across providers.
type Limiter struct {
	interval time.Duration
	mu       sync.Mutex
	next     time.Time

	now  func() time.Time
	wait func(context.Context, time.Duration) error
}

func NewLimiter(interval time.Duration) *Limiter {
	return &Limiter{interval: interval, now: time.Now, wait: waitFor}
}

// errReservationHorizon fails a wait fast instead of queueing it behind an
// unbounded backlog of reserved slots. It is surfaced unchanged by Wait and
// by Throttled.RoundTrip.
var errReservationHorizon = errors.New("rate limiter reservation horizon exceeded")

const (
	// maxReservationIntervals bounds a reservation queue by slot count.
	maxReservationIntervals = 100
	// minReservationHorizon bounds a reservation queue by wall-clock delay
	// for providers whose interval is small.
	minReservationHorizon = 5 * time.Minute
)

// reservationHorizon is the longest delay a new reservation may wait:
// max(100 intervals, 5 minutes). One hundred queued slots is far deeper than
// the engine's leg concurrency, and five minutes far beyond any provider
// interval in use, so legitimate callers never reach it; it exists so cancel
// churn or a rivalrous shared client cannot push the slot horizon unboundedly
// into the future and stall every later request.
func reservationHorizon(interval time.Duration) time.Duration {
	horizon := minReservationHorizon
	if interval <= 0 {
		return horizon
	}
	if interval > time.Duration(math.MaxInt64)/maxReservationIntervals {
		return time.Duration(math.MaxInt64)
	}
	if scaled := maxReservationIntervals * interval; scaled > horizon {
		horizon = scaled
	}
	return horizon
}

// Wait blocks until the caller's slot is due. A cancelled context abandons
// the wait instead of sleeping through it, and reclaims the tail slot when
// nobody reserved after the caller, so cancelled waits do not push the
// reservation horizon forward. An already-cancelled context reserves no slot
// at all. A wait whose delay would exceed the reservation horizon fails fast
// with errReservationHorizon and reserves nothing.
//
// Known limitation: cancelling a non-tail slot leaves a one-interval hole
// (callers who reserved after it already computed their delays from the
// un-reclaimed horizon). Rapid cancel churn can therefore advance the
// horizon by roughly one interval per cancelled pair until the horizon cap
// fails fast; spacing is never violated, and the horizon self-heals as
// wall-clock time passes.
func (l *Limiter) Wait(ctx context.Context) error {
	if l == nil || l.interval <= 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	now := l.now()
	slot := l.next
	if slot.Before(now) {
		slot = now
	}
	delay := slot.Sub(now)
	if delay > reservationHorizon(l.interval) {
		l.mu.Unlock()
		return errReservationHorizon
	}
	l.next = slot.Add(l.interval)
	l.mu.Unlock()

	var err error
	if delay > 0 {
		err = l.wait(ctx, delay)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		// Reclaim the tail slot if no later caller reserved after us;
		// slots reserved by others after ours are unaffected.
		l.mu.Lock()
		if l.next.Equal(slot.Add(l.interval)) {
			l.next = slot
		}
		l.mu.Unlock()
		return err
	}
	return nil
}

func waitFor(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Throttled applies one provider's Limiter before delegating to Base.
type Throttled struct {
	Base    http.RoundTripper
	Limiter *Limiter
}

// Throttle wraps a transport with one provider's request budget.
func Throttle(base http.RoundTripper, interval time.Duration) *Throttled {
	if base == nil {
		base = http.DefaultTransport
	}
	return &Throttled{Base: base, Limiter: NewLimiter(interval)}
}

func (t *Throttled) RoundTrip(request *http.Request) (*http.Response, error) {
	if t.Limiter != nil {
		if err := t.Limiter.Wait(request.Context()); err != nil {
			return nil, err
		}
	}
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(request)
}
