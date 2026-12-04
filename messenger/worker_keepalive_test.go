package messenger

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MakFly/symfony-go/messenger/messengertest"
)

// observedFileTransport records the keep-alives the worker sends, with the
// time of the transport's clock at which each one started.
type observedFileTransport struct {
	*FileTransport
	clock *messengertest.FakeClock

	mu        sync.Mutex
	succeeded []time.Time
	failures  int
}

func (o *observedFileTransport) Keepalive(ctx context.Context, env Envelope) error {
	started := o.clock.Now()
	err := o.FileTransport.Keepalive(ctx, env)
	o.mu.Lock()
	defer o.mu.Unlock()
	if ctx.Err() != nil {
		// Interrupted by the worker: the message is done.
		return err
	}
	if err != nil {
		o.failures++
	} else {
		o.succeeded = append(o.succeeded, started)
	}
	return err
}

// waitForKeepaliveAt waits, in real time, for a keep-alive that started at
// or after at. The worker sends them every few milliseconds.
func (o *observedFileTransport) waitForKeepaliveAt(t *testing.T, at time.Time) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		o.mu.Lock()
		n := len(o.succeeded)
		last := time.Time{}
		if n > 0 {
			last = o.succeeded[n-1]
		}
		o.mu.Unlock()
		if !last.Before(at) && n > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Errorf("no keep-alive was sent for %v", at)
}

// A handler that runs longer than the visibility timeout keeps its message
// when keep-alive is on; without it, a second worker receives the message
// while the first one is still handling it.
func TestWorkerKeepaliveStopsASlowMessageFromBeingRedelivered(t *testing.T) {
	tests := []struct {
		name            string
		opts            []WorkerOption
		wantRedelivered bool
	}{
		{"keep-alive on", []WorkerOption{WithKeepalive(2 * time.Millisecond)}, false},
		{"keep-alive off", []WorkerOption{WithKeepalive(0)}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			clock := newClock()
			dir := t.TempDir()
			serializer := NewJSONSerializer(newTestRegistry(t))
			open := func() *FileTransport {
				transport, err := NewFileTransport(dir, serializer, FileClock(clock), FileVisibilityTimeout(time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				return transport
			}
			first := &observedFileTransport{FileTransport: open(), clock: clock}
			second := open() // another worker process on the same spool
			if _, err := first.Send(ctx, NewEnvelope(orderPlaced{ID: 1})); err != nil {
				t.Fatal(err)
			}

			keepalive := !tt.wantRedelivered
			redelivered := 0
			handlers := NewHandlerRegistry()
			Handle(handlers, func(context.Context, orderPlaced) error {
				// Two minutes of work in steps of 30 s, against a
				// visibility timeout of one minute.
				for range 4 {
					clock.Advance(30 * time.Second)
					if keepalive {
						first.waitForKeepaliveAt(t, clock.Now())
					}
					envelopes, err := second.Get(ctx)
					if err != nil {
						return err
					}
					for _, env := range envelopes {
						redelivered++
						if err := second.Ack(ctx, env); err != nil {
							return err
						}
					}
				}
				return nil
			})
			var logs safeBuffer
			worker := NewWorker(map[string]Receiver{"async": first}, NewBus(HandleMessageMiddleware(handlers)),
				append([]WorkerOption{WithClock(clock), WithLogger(slog.New(slog.NewTextHandler(&logs, nil))), WithStopWhenEmpty()}, tt.opts...)...)
			if err := worker.Run(ctx); err != nil {
				t.Fatal(err)
			}

			if got := redelivered > 0; got != tt.wantRedelivered {
				t.Fatalf("redelivered to the second worker %d times, want redelivered=%v", redelivered, tt.wantRedelivered)
			}
			if !tt.wantRedelivered {
				if strings.Contains(logs.String(), "level=WARN") || strings.Contains(logs.String(), "level=ERROR") {
					t.Errorf("unexpected warnings:\n%s", logs.String())
				}
				// The first worker still held the claim: its ack removed
				// the message, nothing is left to anyone.
				if envelopes, err := second.Get(ctx); err != nil || len(envelopes) != 0 {
					t.Errorf("Get after the ack = %v, %v; want nothing", envelopes, err)
				}
				if first.failures != 0 {
					t.Errorf("%d keep-alives failed", first.failures)
				}
			}
		})
	}
}

func TestFileTransportKeepalive(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	dir := t.TempDir()
	serializer := NewJSONSerializer(newTestRegistry(t))
	open := func() *FileTransport {
		transport, err := NewFileTransport(dir, serializer, FileClock(clock), FileVisibilityTimeout(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return transport
	}
	first, second := open(), open()
	for id := 1; id <= 2; id++ {
		if _, err := first.Send(ctx, NewEnvelope(orderPlaced{ID: id})); err != nil {
			t.Fatal(err)
		}
	}
	get := func(transport *FileTransport) Envelope {
		t.Helper()
		envelopes, err := transport.Get(ctx)
		if err != nil || len(envelopes) != 1 {
			t.Fatalf("Get = %v, %v; want one message", envelopes, err)
		}
		return envelopes[0]
	}

	// Refreshed claims survive the timeout; the message can still be
	// acknowledged with the envelope Get returned.
	kept := get(first)
	for range 3 {
		clock.Advance(50 * time.Second)
		if err := first.Keepalive(ctx, kept); err != nil {
			t.Fatalf("Keepalive: %v", err)
		}
	}
	lost := get(first)
	if lost.Message() != (orderPlaced{ID: 2}) {
		t.Fatalf("message = %v", lost.Message())
	}
	if err := first.Ack(ctx, kept); err != nil {
		t.Fatalf("Ack after keep-alives: %v", err)
	}
	if err := first.Keepalive(ctx, kept); !errors.Is(err, ErrMessageNotFound) {
		t.Errorf("Keepalive after Ack = %v, want ErrMessageNotFound", err)
	}

	// The claim of the second message expires and another worker takes it
	// over: its first holder is told.
	clock.Advance(61 * time.Second)
	if again := get(second); again.Message() != (orderPlaced{ID: 2}) {
		t.Fatalf("redelivered message = %v", again.Message())
	}
	if err := first.Keepalive(ctx, lost); !errors.Is(err, ErrMessageNotFound) {
		t.Errorf("Keepalive on a lost claim = %v, want an error wrapping ErrMessageNotFound", err)
	}
	if err := first.Keepalive(ctx, NewEnvelope(orderPlaced{ID: 3})); !errors.Is(err, ErrMessageNotFound) {
		t.Errorf("Keepalive on a foreign envelope = %v, want ErrMessageNotFound", err)
	}
}

// keepaliveReceiver is a scriptedReceiver whose keep-alive fails, or panics.
type keepaliveReceiver struct {
	scriptedReceiver
	panics bool

	calls atomicCounter
}

type atomicCounter struct {
	mu sync.Mutex
	n  int
}

func (c *atomicCounter) add() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return c.n
}

func (c *atomicCounter) get() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

func (r *keepaliveReceiver) Keepalive(ctx context.Context, _ Envelope) error {
	r.calls.add()
	if r.panics {
		panic("keep-alive exploded")
	}
	return ErrClaimLost
}

// A keep-alive that fails is logged and changes nothing else: the handler
// runs to its end, the message is acknowledged, the worker goes on, and no
// keep-alive is sent once the message is acknowledged.
func TestWorkerKeepaliveFailureIsLoggedAndHarmless(t *testing.T) {
	for _, panics := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "panic"}[panics], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				receiver := &keepaliveReceiver{panics: panics, scriptedReceiver: scriptedReceiver{batches: [][]Envelope{
					{NewEnvelope(orderPlaced{ID: 1})}, {NewEnvelope(orderPlaced{ID: 2})},
				}}}
				handled := 0
				handlers := NewHandlerRegistry()
				Handle(handlers, func(ctx context.Context, m orderPlaced) error {
					if m.ID == 1 {
						time.Sleep(35 * time.Second) // fake time: the bubble's
					}
					handled++
					return nil
				})
				var logs safeBuffer
				worker := NewWorker(map[string]Receiver{"async": receiver}, NewBus(HandleMessageMiddleware(handlers)),
					WithKeepalive(10*time.Second), WithStopWhenEmpty(), WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
				if err := worker.Run(context.Background()); err != nil {
					t.Fatal(err)
				}
				calls := receiver.calls.get()
				if calls != 3 {
					t.Errorf("%d keep-alives during 35 s at an interval of 10 s, want 3", calls)
				}
				if acked, rejected := receiver.counts(); handled != 2 || acked != 2 || rejected != 0 {
					t.Errorf("handled=%d acked=%d rejected=%d, want 2, 2, 0", handled, acked, rejected)
				}
				if !strings.Contains(logs.String(), "keep-alive") {
					t.Errorf("the failed keep-alive was not logged:\n%s", logs.String())
				}
				time.Sleep(time.Hour)
				synctest.Wait()
				if after := receiver.calls.get(); after != calls {
					t.Errorf("%d keep-alives after the message was acknowledged", after-calls)
				}
			})
		})
	}
}

// safeBuffer is a bytes.Buffer safe for the concurrent writes of a logger.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
