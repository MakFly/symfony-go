package messenger

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

// A wait that overflowed to +Inf minus an infinite jitter is NaN: it must
// still obey the cap instead of becoming a wait of 292 years.
func TestReviewRetryWaitIsCappedWhenJitterMeetsOverflow(t *testing.T) {
	for _, random := range []float64{0, 0.25, 0.5, 0.75} {
		strategy := NewMultiplierRetryStrategy(5000, time.Second, 2, time.Minute, 0.1).(*multiplierRetryStrategy)
		strategy.random = func() float64 { return random }
		if got := strategy.WaitingTime(withRetries(2000), errBoom); got != time.Minute {
			t.Errorf("random=%v: WaitingTime = %v, want the 1m cap", random, got)
		}
	}
}

// 0 × +Inf is NaN as well: no delay must stay no delay.
func TestReviewRetryZeroDelayStaysZeroWhenTheMultiplierOverflows(t *testing.T) {
	strategy := NewMultiplierRetryStrategy(5000, 0, 2, 0, 0)
	if got := strategy.WaitingTime(withRetries(2000), errBoom); got != 0 {
		t.Errorf("WaitingTime = %v (MaxInt64 = %v), want 0", got, got == math.MaxInt64)
	}
}

// A handler restricted to a transport must still run when its message is
// replayed from the failure transport: the message failed there because of
// that very handler. Symfony: FailedMessageProcessingMiddleware.
func TestReviewReplayFromFailureTransportRunsTransportRestrictedHandlers(t *testing.T) {
	f := newWorkerFixture(t)
	charged, notified := 0, 0
	Handle(f.handlers, func(context.Context, orderPlaced) error {
		charged++
		return nil
	}, HandlerName("charge-card"))
	Handle(f.handlers, func(context.Context, orderPlaced) error {
		notified++
		if notified == 1 {
			return errors.New("smtp down")
		}
		return nil
	}, HandlerName("notify-customer"), FromTransport("async"))
	f.dispatch(orderPlaced{ID: 1})

	f.run(f.worker(WithFailureTransport(f.failed), WithStopWhenEmpty(), WithDefaultRetryStrategy(nil)))
	if charged != 1 || notified != 1 || len(f.failed.Pending()) != 1 {
		t.Fatalf("charged=%d notified=%d parked=%d, want 1, 1 and 1", charged, notified, len(f.failed.Pending()))
	}

	// messenger:failed:retry
	var failures []failureRecord
	f.run(f.workerOn(map[string]Receiver{"failed": f.failed},
		WithFailureTransport(f.failed), WithLimit(1), WithDefaultRetryStrategy(nil), recordFailures(&failures)))

	if notified != 2 {
		t.Errorf("the handler that failed ran %d times, want 2: the replay acknowledged the message without running it", notified)
	}
	if charged != 1 {
		t.Errorf("the handler that succeeded ran %d times, want exactly 1", charged)
	}
	if len(failures) != 0 {
		t.Errorf("the replay failed: %v", failures[0].err)
	}
	if len(f.failed.Pending()) != 0 || len(f.failed.Acknowledged()) != 1 {
		t.Errorf("pending=%d acknowledged=%d, want 0 and 1", len(f.failed.Pending()), len(f.failed.Acknowledged()))
	}
}

// A number of seconds too large for a time.Duration must be refused whatever
// its sign: multiplied by time.Second, a large negative one wraps around to a
// positive duration and is accepted as a visibility timeout.
func TestReviewDSNDurationRejectsNegativeOverflow(t *testing.T) {
	for _, raw := range []string{"-9223372037", "-18446744073", "-9223372036854775807"} {
		if d, err := parseDSNDuration(raw); err == nil && d > 0 {
			t.Errorf("parseDSNDuration(%q) = %v, want an error or a negative duration", raw, d)
		}
		dsn := "file://" + t.TempDir() + "?visibility_timeout=" + raw
		if _, err := NewTransportFromDSN(dsn, TransportOptions{Serializer: NewJSONSerializer(nil)}); err == nil {
			t.Errorf("visibility_timeout=%s was accepted", raw)
		}
	}
}
