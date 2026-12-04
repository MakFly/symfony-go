package messenger

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"
)

func withRetries(n int) Envelope {
	return NewEnvelope(orderPlaced{}, RedeliveryStamp{RetryCount: n})
}

func TestMultiplierRetryStrategyWaitingTime(t *testing.T) {
	tests := []struct {
		name       string
		delay      time.Duration
		multiplier float64
		maxDelay   time.Duration
		retries    int
		want       time.Duration
	}{
		{"first retry", time.Second, 2, 0, 0, time.Second},
		{"second retry", time.Second, 2, 0, 1, 2 * time.Second},
		{"third retry", time.Second, 2, 0, 2, 4 * time.Second},
		{"constant", 5 * time.Second, 1, 0, 7, 5 * time.Second},
		{"capped", time.Second, 2, 3 * time.Second, 5, 3 * time.Second},
		{"below the cap", time.Second, 2, 3 * time.Second, 1, 2 * time.Second},
		{"overflow saturates", time.Second, 2, 0, 200, math.MaxInt64},
		{"overflow is still capped", time.Second, 2, time.Hour, 200, time.Hour},
		{"zero delay", 0, 2, 0, 3, 0},
		{"negative delay counts as zero", -time.Second, 2, 0, 1, 0},
		{"multiplier below one counts as one", time.Second, 0.5, 0, 3, time.Second},
		{"NaN multiplier counts as one", time.Second, math.NaN(), 0, 3, time.Second},
		{"negative retry count counts as zero", time.Second, 2, 0, -4, time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			strategy := NewMultiplierRetryStrategy(3, tt.delay, tt.multiplier, tt.maxDelay, 0)
			if got := strategy.WaitingTime(withRetries(tt.retries), errBoom); got != tt.want {
				t.Errorf("WaitingTime = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMultiplierRetryStrategyJitter(t *testing.T) {
	tests := []struct {
		name   string
		jitter float64
		random float64
		want   time.Duration
	}{
		{"lowest", 0.1, 0, 900 * time.Millisecond},
		{"middle", 0.1, 0.5, time.Second},
		{"highest", 0.1, 1, 1100 * time.Millisecond},
		{"jitter above one is clamped", 5, 0, 0},
		{"negative jitter is ignored", -1, 0, time.Second},
		{"NaN jitter is ignored", math.NaN(), 0, time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			strategy := NewMultiplierRetryStrategy(3, time.Second, 2, 0, tt.jitter).(*multiplierRetryStrategy)
			strategy.random = func() float64 { return tt.random }
			if got := strategy.WaitingTime(withRetries(0), errBoom); got != tt.want {
				t.Errorf("WaitingTime = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("default source stays in range", func(t *testing.T) {
		strategy := DefaultRetryStrategy()
		for range 200 {
			got := strategy.WaitingTime(withRetries(1), errBoom)
			if got < 1800*time.Millisecond || got > 2200*time.Millisecond {
				t.Fatalf("WaitingTime = %v, want 2s ± 10%%", got)
			}
		}
	})
}

func TestMultiplierRetryStrategyIsRetryable(t *testing.T) {
	tests := []struct {
		maxRetries, retries int
		want                bool
	}{
		{3, 0, true},
		{3, 2, true},
		{3, 3, false},
		{3, 9, false},
		{0, 0, false},
		{-1, 0, false},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("max=%d retries=%d", tt.maxRetries, tt.retries), func(t *testing.T) {
			strategy := NewMultiplierRetryStrategy(tt.maxRetries, time.Second, 2, 0, 0)
			if got := strategy.IsRetryable(withRetries(tt.retries), errBoom); got != tt.want {
				t.Errorf("IsRetryable = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestErrorMarkers(t *testing.T) {
	if UnrecoverableError(nil) != nil || RecoverableError(nil) != nil {
		t.Error("marking a nil error must give nil")
	}
	unrecoverable := UnrecoverableError(errBoom)
	recoverable := RecoverableError(errBoom)
	if !errors.Is(unrecoverable, errBoom) || !errors.Is(recoverable, errBoom) {
		t.Error("the markers must wrap the error")
	}
	if unrecoverable.Error() != "boom" || recoverable.Error() != "boom" {
		t.Error("the markers must not change the message")
	}
	if !IsUnrecoverable(fmt.Errorf("ctx: %w", unrecoverable)) || IsUnrecoverable(recoverable) || IsUnrecoverable(errBoom) {
		t.Error("IsUnrecoverable is wrong")
	}
	if !IsRecoverable(fmt.Errorf("ctx: %w", recoverable)) || IsRecoverable(unrecoverable) || IsRecoverable(nil) {
		t.Error("IsRecoverable is wrong")
	}
}

func TestClassifyFailure(t *testing.T) {
	handlerFailed := func(errs ...error) error {
		failed := &HandlerFailedError{Envelope: NewEnvelope(orderPlaced{})}
		for i, err := range errs {
			failed.Failures = append(failed.Failures, HandlerFailure{HandlerName: fmt.Sprintf("h%d", i), Err: err})
		}
		return failed
	}
	tests := []struct {
		name string
		err  error
		want retryDecision
	}{
		{"plain error", errBoom, retryPerStrategy},
		{"unrecoverable", UnrecoverableError(errBoom), retryNever},
		{"wrapped unrecoverable", fmt.Errorf("ctx: %w", UnrecoverableError(errBoom)), retryNever},
		{"recoverable", RecoverableError(errBoom), retryForced},
		{"decoding failure", &MessageDecodingFailedError{Err: errBoom}, retryNever},
		{"no handler", &NoHandlerError{MessageType: "x"}, retryPerStrategy},
		{"panic", &PanicError{Value: "x"}, retryPerStrategy},
		{"one handler failed", handlerFailed(errBoom), retryPerStrategy},
		{"every handler unrecoverable", handlerFailed(UnrecoverableError(errBoom), UnrecoverableError(errBoom)), retryNever},
		{"one handler unrecoverable, one not", handlerFailed(UnrecoverableError(errBoom), errBoom), retryPerStrategy},
		{"one handler recoverable wins", handlerFailed(UnrecoverableError(errBoom), RecoverableError(errBoom)), retryForced},
		{"middleware marks the whole failure", UnrecoverableError(handlerFailed(errBoom)), retryNever},
		{"middleware wraps the handler failure", fmt.Errorf("mw: %w", handlerFailed(UnrecoverableError(errBoom))), retryNever},
		{"joined errors", errors.Join(errBoom, UnrecoverableError(errBoom)), retryNever},
		{"empty handler failure", handlerFailed(), retryPerStrategy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyFailure(tt.err); got != tt.want {
				t.Errorf("classifyFailure = %v, want %v", got, tt.want)
			}
		})
	}
}
