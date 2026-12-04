package httpclient

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"
)

// Retry is a retry policy: how many times a failed request is sent again,
// and how long to wait before each. Symfony: retry_failed and
// GenericRetryStrategy, whose defaults [DefaultRetry] follows.
//
// What is retried:
//
//   - 423, 425, 429, 502 and 503 answers, for every request: the service
//     says it did not process it;
//   - 500, 504, 507 and 510 answers, and failures to get an answer
//     (connection error, timeout), only for requests that are safe to send
//     twice: GET, HEAD, PUT, DELETE, OPTIONS, TRACE, and those marked
//     [Idempotent]. A POST that timed out may have been processed.
//
// Other 4xx answers, a response over the size limit, an open circuit and a
// cancelled context are never retried.
type Retry struct {
	// MaxRetries is the number of attempts after the first one. Zero
	// disables retries.
	MaxRetries int
	// Delay is the wait before the first retry.
	Delay time.Duration
	// Multiplier grows the wait at each retry: Delay, Delay×Multiplier,
	// Delay×Multiplier²… Values below 1 are read as 1.
	Multiplier float64
	// MaxDelay caps the wait, including the one a service asks for with a
	// Retry-After header. Zero means no cap.
	MaxDelay time.Duration
	// Jitter spreads the wait randomly by this fraction (0.1: ±10%), so
	// that clients which failed together do not retry together.
	Jitter float64
}

// DefaultRetry retries three times, after about 1, 2 and 4 seconds.
var DefaultRetry = Retry{MaxRetries: 3, Delay: time.Second, Multiplier: 2, MaxDelay: 30 * time.Second, Jitter: 0.1}

// WithRetry enables retries. Symfony: retry_failed.
func WithRetry(policy Retry) Option {
	return func(c *Client) error {
		if policy.MaxRetries < 0 || policy.Delay < 0 || policy.MaxDelay < 0 || policy.Jitter < 0 || policy.Jitter > 1 {
			return errors.New("httpclient: invalid retry policy")
		}
		c.retry = policy
		return nil
	}
}

func idempotentMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

// retryable reports whether a failed attempt may be sent again. status is 0
// when no answer was obtained.
func (p Retry) retryable(method string, idempotent bool, status int, err error) bool {
	if errors.Is(err, ErrResponseTooLarge) {
		return false
	}
	switch status {
	case http.StatusLocked, http.StatusTooEarly, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable:
		return true
	case 0, http.StatusInternalServerError, http.StatusGatewayTimeout, http.StatusInsufficientStorage, http.StatusNotExtended:
		return idempotent || idempotentMethod(method)
	}
	return false
}

// delay returns the wait before the retry following the given attempt
// (1 for the first). An answer carrying Retry-After decides, within MaxDelay.
func (p Retry) delay(attempt int, resp *Response, now time.Time, random func() float64) time.Duration {
	if resp != nil {
		if after, ok := retryAfter(resp.Header.Get("Retry-After"), now); ok {
			if p.MaxDelay > 0 && after > p.MaxDelay {
				return p.MaxDelay
			}
			return after
		}
	}
	multiplier := math.Max(p.Multiplier, 1)
	wait := float64(p.Delay) * math.Pow(multiplier, float64(attempt-1))
	if p.Jitter > 0 {
		wait *= 1 + p.Jitter*(2*random()-1)
	}
	// Compare as floats: a large exponent overflows time.Duration.
	if p.MaxDelay > 0 && wait > float64(p.MaxDelay) {
		return p.MaxDelay
	}
	if wait > float64(math.MaxInt64) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(wait)
}

// retryAfter parses a Retry-After header: a number of seconds or a date.
func retryAfter(value string, now time.Time) (time.Duration, bool) {
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 {
			return 0, false
		}
		if seconds > int64(math.MaxInt64/int64(time.Second)) {
			return time.Duration(math.MaxInt64), true
		}
		return time.Duration(seconds) * time.Second, true
	}
	if at, err := http.ParseTime(value); err == nil {
		if wait := at.Sub(now); wait > 0 {
			return wait, true
		}
		return 0, true
	}
	return 0, false
}
