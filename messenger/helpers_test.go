package messenger

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/messenger/messengertest"
)

type orderPlaced struct {
	ID int `json:"id"`
}

type sendEmail struct {
	To string `json:"to"`
}

type domainEvent interface {
	EventName() string
}

type userRegistered struct {
	Email string `json:"email"`
}

func (userRegistered) EventName() string { return "user.registered" }

type traceStamp struct {
	TraceID string `json:"trace_id"`
}

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

func newClock() *messengertest.FakeClock { return messengertest.NewFakeClock(time.Time{}) }

func newTestRegistry(t *testing.T) *TypeRegistry {
	t.Helper()
	registry := NewTypeRegistry()
	mustRegister(t, RegisterMessage[orderPlaced](registry, "order_placed"))
	mustRegister(t, RegisterMessage[sendEmail](registry, "send_email"))
	mustRegister(t, RegisterMessage[userRegistered](registry, "user_registered"))
	return registry
}

func mustRegister(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("registration failed: %v", err)
	}
}

// failingSender is a Sender that always fails.
type failingSender struct{ err error }

func (s failingSender) Send(_ context.Context, env Envelope) (Envelope, error) { return env, s.err }

// recordingSender is a Sender that only records.
type recordingSender struct {
	mu   sync.Mutex
	sent []Envelope
}

func (s *recordingSender) Send(_ context.Context, env Envelope) (Envelope, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, env)
	return env, nil
}

func (s *recordingSender) envelopes() []Envelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Envelope(nil), s.sent...)
}

// scriptedReceiver is a Receiver (not a Sender) returning prepared batches.
type scriptedReceiver struct {
	mu       sync.Mutex
	batches  [][]Envelope
	getErr   error
	ackErr   error
	acked    []Envelope
	rejected []Envelope
}

func (r *scriptedReceiver) Get(context.Context) ([]Envelope, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return nil, r.getErr
	}
	if len(r.batches) == 0 {
		return nil, nil
	}
	batch := r.batches[0]
	r.batches = r.batches[1:]
	return batch, nil
}

func (r *scriptedReceiver) Ack(_ context.Context, env Envelope) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ackErr != nil {
		return r.ackErr
	}
	r.acked = append(r.acked, env)
	return nil
}

func (r *scriptedReceiver) Reject(_ context.Context, env Envelope) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rejected = append(r.rejected, env)
	return nil
}

func (r *scriptedReceiver) counts() (acked, rejected int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.acked), len(r.rejected)
}

var errBoom = errors.New("boom")
