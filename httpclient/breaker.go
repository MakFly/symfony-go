package httpclient

import (
	"errors"
	"sync"
	"time"
)

// ErrCircuitOpen is returned, without sending anything, while the circuit
// breaker of the client is open.
var ErrCircuitOpen = errors.New("httpclient: the circuit breaker is open")

// Breaker configures a circuit breaker: after FailureThreshold failures in
// a row, the client stops calling the service for OpenFor and fails at once
// with [ErrCircuitOpen]. A failing dependency then costs its callers nothing
// instead of a timeout each, and gets room to recover.
//
// After OpenFor one request is let through as a probe: if it succeeds the
// circuit closes, otherwise it opens for OpenFor again.
//
// A failure is an attempt that got no answer or a 5xx one. A 4xx answer is
// the service working, and a request cancelled by its caller says nothing.
// Symfony has no equivalent.
type Breaker struct {
	FailureThreshold int
	OpenFor          time.Duration
}

// WithCircuitBreaker protects the service with a circuit breaker.
func WithCircuitBreaker(config Breaker) Option {
	return func(c *Client) error {
		if config.FailureThreshold < 1 || config.OpenFor <= 0 {
			return errors.New("httpclient: a circuit breaker needs a FailureThreshold of at least 1 and a positive OpenFor")
		}
		c.breaker = &breaker{config: config}
		return nil
	}
}

type breaker struct {
	config Breaker

	mu        sync.Mutex
	failures  int
	openUntil time.Time
	open      bool
	probing   bool
}

// allow reports whether a request may be sent now. A nil breaker allows
// everything.
func (b *breaker) allow(now time.Time) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.open {
		return nil
	}
	if now.Before(b.openUntil) || b.probing {
		return ErrCircuitOpen
	}
	// Half-open: this request is the probe, the others keep failing fast
	// until its outcome is known.
	b.probing = true
	return nil
}

// record registers the outcome of an attempt that allow let through.
func (b *breaker) record(now time.Time, success bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if success {
		b.failures, b.open, b.probing = 0, false, false
		return
	}
	b.failures++
	if b.probing || b.failures >= b.config.FailureThreshold {
		b.open, b.probing = true, false
		b.openUntil = now.Add(b.config.OpenFor)
	}
}

// abandon releases a request that allow let through and whose outcome is
// unknown: the next request becomes the probe.
func (b *breaker) abandon() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.probing = false
}
