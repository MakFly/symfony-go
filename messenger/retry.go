package messenger

import (
	"errors"
	"math"
	"math/rand/v2"
	"time"
)

// RetryStrategy decides whether and when a failed message is retried.
// Implementations must be safe for concurrent use.
//
// Symfony: RetryStrategyInterface.
type RetryStrategy interface {
	// IsRetryable reports whether the message may be retried once more. The
	// number of retries already made is RetryCount(env).
	IsRetryable(env Envelope, err error) bool
	// WaitingTime returns how long to wait before the next retry.
	WaitingTime(env Envelope, err error) time.Duration
}

// Defaults of the retry strategy, the same as Symfony's.
const (
	DefaultMaxRetries      = 3
	DefaultRetryDelay      = time.Second
	DefaultRetryMultiplier = 2.0
	DefaultRetryJitter     = 0.1
)

type multiplierRetryStrategy struct {
	maxRetries int
	delay      time.Duration
	multiplier float64
	maxDelay   time.Duration
	jitter     float64
	// random returns a number in [0, 1); replaced in tests.
	random func() float64
}

// NewMultiplierRetryStrategy returns a strategy retrying a message at most
// maxRetries times, waiting delay before the first retry and multiplier times
// longer before each following one: with 1s and 2, the waits are 1s, 2s, 4s.
// A maxDelay above zero caps the wait; zero means no cap. jitter, between 0
// and 1, randomizes each wait by up to that fraction in either direction so
// that messages failing together are not retried together.
//
// Out-of-range arguments are brought back into range rather than rejected: a
// negative maxRetries, delay or maxDelay counts as 0, a multiplier below 1 (or
// NaN) as 1, and jitter is clamped to [0, 1].
//
// Symfony: MultiplierRetryStrategy, whose defaults are 3, 1s, 2, 0 and 0.1.
func NewMultiplierRetryStrategy(maxRetries int, delay time.Duration, multiplier float64, maxDelay time.Duration, jitter float64) RetryStrategy {
	if !(multiplier >= 1) {
		multiplier = 1
	}
	if !(jitter >= 0) {
		jitter = 0
	}
	return &multiplierRetryStrategy{
		maxRetries: max(maxRetries, 0),
		delay:      max(delay, 0),
		multiplier: multiplier,
		maxDelay:   max(maxDelay, 0),
		jitter:     min(jitter, 1),
		random:     rand.Float64,
	}
}

// DefaultRetryStrategy returns Symfony's default strategy: three retries
// after about 1s, 2s and 4s.
func DefaultRetryStrategy() RetryStrategy {
	return NewMultiplierRetryStrategy(DefaultMaxRetries, DefaultRetryDelay, DefaultRetryMultiplier, 0, DefaultRetryJitter)
}

func (s *multiplierRetryStrategy) IsRetryable(env Envelope, _ error) bool {
	return RetryCount(env) < s.maxRetries
}

func (s *multiplierRetryStrategy) WaitingTime(env Envelope, _ error) time.Duration {
	if s.delay == 0 {
		// Not 0 × +Inf, which is NaN, once the power overflows.
		return 0
	}
	retries := max(RetryCount(env), 0)
	wait := float64(s.delay) * math.Pow(s.multiplier, float64(retries))
	// An overflowed wait gets no jitter: +Inf − Inf is NaN, which would
	// escape the cap below.
	if s.jitter > 0 && !math.IsInf(wait, 0) {
		wait += wait * s.jitter * (2*s.random() - 1)
	}
	if s.maxDelay > 0 && wait > float64(s.maxDelay) {
		return s.maxDelay
	}
	// The multiplication overflows quickly; saturate instead of wrapping
	// around to a negative wait.
	if math.IsNaN(wait) || wait >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(math.Ceil(max(wait, 0)))
}

type unrecoverableError struct{ err error }

func (e *unrecoverableError) Error() string { return e.err.Error() }
func (e *unrecoverableError) Unwrap() error { return e.err }

type recoverableError struct{ err error }

func (e *recoverableError) Error() string { return e.err.Error() }
func (e *recoverableError) Unwrap() error { return e.err }

// UnrecoverableError marks err as a failure that retrying cannot fix, such as
// a message that is invalid. The worker does not retry the message and sends
// it straight to the failure transport. It returns nil when err is nil.
//
// Symfony: UnrecoverableMessageHandlingException.
func UnrecoverableError(err error) error {
	if err == nil {
		return nil
	}
	return &unrecoverableError{err: err}
}

// RecoverableError marks err as a temporary failure. The worker retries the
// message even when the retry strategy would give up, up to the limit set
// with WithRecoverableRetryLimit: unlike Symfony's, the retries are not
// infinite. It returns nil when err is nil.
//
// Symfony: RecoverableMessageHandlingException.
func RecoverableError(err error) error {
	if err == nil {
		return nil
	}
	return &recoverableError{err: err}
}

// IsUnrecoverable reports whether err, or an error it wraps, was marked with
// UnrecoverableError.
func IsUnrecoverable(err error) bool {
	var target *unrecoverableError
	return errors.As(err, &target)
}

// IsRecoverable reports whether err, or an error it wraps, was marked with
// RecoverableError.
func IsRecoverable(err error) bool {
	var target *recoverableError
	return errors.As(err, &target)
}

type retryDecision int

const (
	// retryPerStrategy leaves the decision to the RetryStrategy.
	retryPerStrategy retryDecision = iota
	// retryForced retries past the strategy's limit.
	retryForced
	// retryNever goes straight to the failure transport.
	retryNever
)

// classifyFailure applies Symfony's rules (SendFailedMessageForRetryListener)
// to an error returned by the bus. A marker on the error itself, or on an
// error wrapping the HandlerFailedError, wins. For a HandlerFailedError, one
// recoverable handler error forces the retry, and the message is
// unrecoverable only when every handler error is.
func classifyFailure(err error) retryDecision {
	for current := err; current != nil; current = errors.Unwrap(current) {
		switch e := current.(type) {
		case *recoverableError:
			return retryForced
		case *unrecoverableError:
			return retryNever
		case *MessageDecodingFailedError:
			return retryNever
		case *HandlerFailedError:
			if len(e.Failures) == 0 {
				return retryPerStrategy
			}
			allUnrecoverable := true
			for _, failure := range e.Failures {
				if IsRecoverable(failure.Err) {
					return retryForced
				}
				if !IsUnrecoverable(failure.Err) {
					allUnrecoverable = false
				}
			}
			if allUnrecoverable {
				return retryNever
			}
			return retryPerStrategy
		}
	}
	// Not a plain chain (errors.Join and the like): fall back to a search of
	// the whole tree.
	if IsRecoverable(err) {
		return retryForced
	}
	if IsUnrecoverable(err) {
		return retryNever
	}
	return retryPerStrategy
}
