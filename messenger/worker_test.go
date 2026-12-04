package messenger

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MakFly/symfony-go/messenger/messengertest"
)

// workerFixture wires a bus routing orderPlaced to an in-memory "async"
// transport, with an in-memory failure transport, all on a fake clock.
type workerFixture struct {
	t        *testing.T
	clock    *messengertest.FakeClock
	async    *InMemoryTransport
	failed   *InMemoryTransport
	handlers *HandlerRegistry
	bus      *MessageBus
}

func newWorkerFixture(t *testing.T, transportOpts ...InMemoryOption) *workerFixture {
	t.Helper()
	clock := newClock()
	transportOpts = append([]InMemoryOption{InMemoryClock(clock)}, transportOpts...)
	f := &workerFixture{
		t:        t,
		clock:    clock,
		async:    NewInMemoryTransport(transportOpts...),
		failed:   NewInMemoryTransport(transportOpts...),
		handlers: NewHandlerRegistry(),
	}
	routing := NewRouting()
	Route[orderPlaced](routing, "async")
	f.bus = NewBus(
		AddBusNameStampMiddleware("default"),
		SendMessageMiddleware(routing, SenderMap{"async": f.async}),
		HandleMessageMiddleware(f.handlers),
	)
	return f
}

// worker returns a worker on the async transport. The one-hour time limit is
// a safety net: on the fake clock an idle worker reaches it instantly, so a
// test whose stop condition is never met fails instead of hanging.
func (f *workerFixture) worker(opts ...WorkerOption) *Worker {
	return f.workerOn(map[string]Receiver{"async": f.async}, opts...)
}

func (f *workerFixture) workerOn(receivers map[string]Receiver, opts ...WorkerOption) *Worker {
	base := []WorkerOption{
		WithClock(f.clock),
		WithLogger(discardLogger()),
		WithTimeLimit(time.Hour),
		WithDefaultRetryStrategy(NewMultiplierRetryStrategy(3, time.Second, 2, 0, 0)),
	}
	return NewWorker(receivers, f.bus, append(base, opts...)...)
}

func (f *workerFixture) dispatch(message any, stamps ...Stamp) {
	f.t.Helper()
	if _, err := f.bus.Dispatch(context.Background(), message, stamps...); err != nil {
		f.t.Fatalf("Dispatch: %v", err)
	}
}

func (f *workerFixture) run(w *Worker) {
	f.t.Helper()
	if err := w.Run(context.Background()); err != nil {
		f.t.Fatalf("Run: %v", err)
	}
}

// immediateRetries retries without delay, so that WithStopWhenEmpty can be
// used to run a message to its conclusion.
func immediateRetries(maxRetries int) WorkerOption {
	return WithDefaultRetryStrategy(NewMultiplierRetryStrategy(maxRetries, 0, 1, 0, 0))
}

type failureRecord struct {
	err       error
	willRetry bool
}

func recordFailures(into *[]failureRecord) WorkerOption {
	return OnMessageFailed(func(_ context.Context, _ Envelope, err error, willRetry bool) {
		*into = append(*into, failureRecord{err: err, willRetry: willRetry})
	})
}

func willRetryFlags(records []failureRecord) []bool {
	flags := make([]bool, len(records))
	for i, r := range records {
		flags[i] = r.willRetry
	}
	return flags
}

func TestWorkerPoisonMessageGoesToFailureTransportAfterBoundedRetries(t *testing.T) {
	f := newWorkerFixture(t)
	attempts := 0
	Handle(f.handlers, func(context.Context, orderPlaced) error {
		attempts++
		return fmt.Errorf("attempt %d: %w", attempts, errBoom)
	}, HandlerName("poison"))
	f.dispatch(orderPlaced{ID: 1})

	var failures []failureRecord
	var retried []Envelope
	start := f.clock.Now()
	f.run(f.worker(
		WithFailureTransport(f.failed),
		recordFailures(&failures),
		OnMessageRetried(func(_ context.Context, env Envelope) { retried = append(retried, env) }),
	))

	// One delivery and three retries, never more, however long it runs.
	if attempts != 4 {
		t.Fatalf("the handler ran %d times, want 4 (1 + 3 retries)", attempts)
	}
	if got, want := willRetryFlags(failures), []bool{true, true, true, false}; !reflect.DeepEqual(got, want) {
		t.Errorf("willRetry = %v, want %v", got, want)
	}
	if elapsed := f.clock.Now().Sub(start); elapsed != time.Hour {
		t.Errorf("worker ran %v of fake time, want it to reach the time limit", elapsed)
	}

	var delays []time.Duration
	var counts []int
	for _, env := range retried {
		delay, _ := Last[DelayStamp](env)
		delays = append(delays, delay.Delay)
		counts = append(counts, RetryCount(env))
		if !Has[ErrorDetailsStamp](env) || Has[ReceivedStamp](env) {
			t.Errorf("retry envelope stamps = %#v", env.Stamps())
		}
	}
	if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}; !reflect.DeepEqual(delays, want) {
		t.Errorf("retry delays = %v, want %v", delays, want)
	}
	if want := []int{1, 2, 3}; !reflect.DeepEqual(counts, want) {
		t.Errorf("retry counts = %v, want %v", counts, want)
	}

	// Every delivery was removed from the transport once its copy was stored.
	if got := len(f.async.Rejected()); got != 4 {
		t.Errorf("%d rejected, want 4", got)
	}
	if len(f.async.Pending()) != 0 || len(f.async.Acknowledged()) != 0 {
		t.Errorf("pending=%d acknowledged=%d, want 0 and 0", len(f.async.Pending()), len(f.async.Acknowledged()))
	}

	parked := f.failed.Pending()
	if len(parked) != 1 {
		t.Fatalf("failure transport holds %d messages, want 1", len(parked))
	}
	env := parked[0]
	if env.Message() != (orderPlaced{ID: 1}) {
		t.Errorf("parked message = %#v", env.Message())
	}
	details, ok := Last[ErrorDetailsStamp](env)
	if !ok || !strings.Contains(details.Message, "poison: attempt 4: boom") || details.ErrorType != "*fmt.wrapError" || details.OccurredAt.IsZero() {
		t.Errorf("ErrorDetailsStamp = %+v", details)
	}
	if got := len(All[ErrorDetailsStamp](env)); got != 1 {
		t.Errorf("%d ErrorDetailsStamps, want only the last one", got)
	}
	if origin, _ := Last[SentToFailureTransportStamp](env); origin.OriginalReceiverName != "async" {
		t.Errorf("SentToFailureTransportStamp = %+v", origin)
	}
	if Has[RedeliveryStamp](env) || Has[DelayStamp](env) || Has[ReceivedStamp](env) || Has[ConsumedByWorkerStamp](env) {
		t.Errorf("a parked message must start afresh, stamps = %#v", env.Stamps())
	}
	if bus, _ := Last[BusNameStamp](env); bus.BusName != "default" {
		t.Errorf("BusNameStamp = %+v, want it kept", bus)
	}
}

func TestWorkerRetryPolicies(t *testing.T) {
	tests := []struct {
		name         string
		handlerErr   func(attempt int) error
		opts         []WorkerOption
		wantAttempts int
		wantParked   int
	}{
		{
			name:         "unrecoverable error is not retried",
			handlerErr:   func(int) error { return UnrecoverableError(errBoom) },
			opts:         []WorkerOption{immediateRetries(3)},
			wantAttempts: 1,
			wantParked:   1,
		},
		{
			name:         "recoverable error is retried past the strategy but not forever",
			handlerErr:   func(int) error { return RecoverableError(errBoom) },
			opts:         []WorkerOption{immediateRetries(1), WithRecoverableRetryLimit(5)},
			wantAttempts: 6,
			wantParked:   1,
		},
		{
			name:         "recoverable error with the limit disabled obeys the strategy",
			handlerErr:   func(int) error { return RecoverableError(errBoom) },
			opts:         []WorkerOption{immediateRetries(2), WithRecoverableRetryLimit(0)},
			wantAttempts: 3,
			wantParked:   1,
		},
		{
			name:         "nil strategy disables retries",
			handlerErr:   func(int) error { return errBoom },
			opts:         []WorkerOption{WithDefaultRetryStrategy(nil)},
			wantAttempts: 1,
			wantParked:   1,
		},
		{
			name:         "per transport strategy wins over the default",
			handlerErr:   func(int) error { return errBoom },
			opts:         []WorkerOption{immediateRetries(5), WithRetryStrategy("async", NewMultiplierRetryStrategy(1, 0, 1, 0, 0))},
			wantAttempts: 2,
			wantParked:   1,
		},
		{
			name: "success after a retry is not parked",
			handlerErr: func(attempt int) error {
				if attempt < 3 {
					return errBoom
				}
				return nil
			},
			opts:         []WorkerOption{immediateRetries(3)},
			wantAttempts: 3,
			wantParked:   0,
		},
		{
			name:         "panic is a failure like another",
			handlerErr:   func(int) error { panic("nil map write") },
			opts:         []WorkerOption{immediateRetries(1)},
			wantAttempts: 2,
			wantParked:   1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newWorkerFixture(t)
			attempts := 0
			Handle(f.handlers, func(context.Context, orderPlaced) error {
				attempts++
				return tt.handlerErr(attempts)
			})
			f.dispatch(orderPlaced{ID: 1})

			opts := append([]WorkerOption{WithFailureTransport(f.failed), WithStopWhenEmpty()}, tt.opts...)
			f.run(f.worker(opts...))

			if attempts != tt.wantAttempts {
				t.Errorf("the handler ran %d times, want %d", attempts, tt.wantAttempts)
			}
			if got := len(f.failed.Pending()); got != tt.wantParked {
				t.Errorf("failure transport holds %d messages, want %d", got, tt.wantParked)
			}
			if got := len(f.async.Pending()); got != 0 {
				t.Errorf("%d messages left in the transport, want 0", got)
			}
		})
	}
}

func TestWorkerRecoversHandlerPanicAndKeepsWorking(t *testing.T) {
	f := newWorkerFixture(t)
	var handled []int
	Handle(f.handlers, func(_ context.Context, m orderPlaced) error {
		if m.ID == 1 {
			var index map[string]int
			index["boom"] = 1 // panics
		}
		handled = append(handled, m.ID)
		return nil
	})
	f.dispatch(orderPlaced{ID: 1})
	f.dispatch(orderPlaced{ID: 2})

	var failures []failureRecord
	f.run(f.worker(WithFailureTransport(f.failed), WithStopWhenEmpty(), WithDefaultRetryStrategy(nil), recordFailures(&failures)))

	if !reflect.DeepEqual(handled, []int{2}) {
		t.Errorf("handled = %v, want the message after the panic to be handled", handled)
	}
	if len(failures) != 1 {
		t.Fatalf("got %d failures, want 1", len(failures))
	}
	var panicErr *PanicError
	if !errors.As(failures[0].err, &panicErr) {
		t.Fatalf("failure = %v, want a *PanicError", failures[0].err)
	}
	parked := f.failed.Pending()
	if len(parked) != 1 {
		t.Fatalf("failure transport holds %d messages, want 1", len(parked))
	}
	details, _ := Last[ErrorDetailsStamp](parked[0])
	if !strings.Contains(details.Message, "assignment to entry in nil map") || !strings.Contains(details.Stack, "worker_test.go") {
		t.Errorf("ErrorDetailsStamp = %+v, want the panic message and its stack", details)
	}
}

func TestWorkerRecoversPanickingMiddleware(t *testing.T) {
	f := newWorkerFixture(t)
	bus := NewBus(MiddlewareFunc(func(context.Context, Envelope, Next) (Envelope, error) {
		panic(errBoom)
	}))
	if _, err := f.async.Send(context.Background(), NewEnvelope(orderPlaced{ID: 1})); err != nil {
		t.Fatal(err)
	}
	var failures []failureRecord
	w := NewWorker(map[string]Receiver{"async": f.async}, bus,
		WithClock(f.clock), WithLogger(discardLogger()), WithStopWhenEmpty(),
		WithDefaultRetryStrategy(nil), WithFailureTransport(f.failed), recordFailures(&failures))
	f.run(w)

	if len(failures) != 1 || !errors.Is(failures[0].err, errBoom) {
		t.Fatalf("failures = %+v, want the panic value as the failure", failures)
	}
	if len(f.failed.Pending()) != 1 || len(f.async.Rejected()) != 1 {
		t.Errorf("parked=%d rejected=%d, want 1 and 1", len(f.failed.Pending()), len(f.async.Rejected()))
	}
}

func TestWorkerDropsFailedMessageWithoutFailureTransport(t *testing.T) {
	f := newWorkerFixture(t)
	Handle(f.handlers, func(context.Context, orderPlaced) error { return errBoom })
	f.dispatch(orderPlaced{ID: 1})

	var logs bytes.Buffer
	var failures []failureRecord
	f.run(f.worker(WithStopWhenEmpty(), immediateRetries(1), recordFailures(&failures),
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))))

	if got, want := willRetryFlags(failures), []bool{true, false}; !reflect.DeepEqual(got, want) {
		t.Errorf("willRetry = %v, want %v", got, want)
	}
	if len(f.async.Pending()) != 0 || len(f.async.Rejected()) != 2 {
		t.Errorf("pending=%d rejected=%d, want 0 and 2", len(f.async.Pending()), len(f.async.Rejected()))
	}
	// Losing a message must at least be loud.
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "the message is dropped") {
		t.Errorf("dropping a message was not logged as an error:\n%s", logs.String())
	}
}

func TestWorkerNeverRejectsBeforeACopyIsStored(t *testing.T) {
	brokenRetry := WithRetrySender("async", failingSender{err: errors.New("disk full")})
	brokenFailure := WithFailureTransport(failingSender{err: errors.New("failure transport down")})

	tests := []struct {
		name         string
		opts         func(f *workerFixture) []WorkerOption
		wantInFlight bool
		wantParked   int
	}{
		{
			name: "retry cannot be stored: parked in the failure transport",
			opts: func(f *workerFixture) []WorkerOption {
				return []WorkerOption{brokenRetry, WithFailureTransport(f.failed)}
			},
			wantParked: 1,
		},
		{
			name:         "retry cannot be stored and no failure transport: left unacknowledged",
			opts:         func(*workerFixture) []WorkerOption { return []WorkerOption{brokenRetry} },
			wantInFlight: true,
		},
		{
			name:         "retry and failure transport both down: left unacknowledged",
			opts:         func(*workerFixture) []WorkerOption { return []WorkerOption{brokenRetry, brokenFailure} },
			wantInFlight: true,
		},
		{
			name: "failure transport down: left unacknowledged",
			opts: func(*workerFixture) []WorkerOption {
				return []WorkerOption{WithDefaultRetryStrategy(nil), brokenFailure}
			},
			wantInFlight: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newWorkerFixture(t)
			Handle(f.handlers, func(context.Context, orderPlaced) error { return errBoom })
			f.dispatch(orderPlaced{ID: 1})

			var failures []failureRecord
			opts := append([]WorkerOption{WithStopWhenEmpty(), immediateRetries(3), recordFailures(&failures)}, tt.opts(f)...)
			f.run(f.worker(opts...))

			if got, want := willRetryFlags(failures), []bool{false}; !reflect.DeepEqual(got, want) {
				t.Errorf("willRetry = %v, want %v", got, want)
			}
			if got := len(f.failed.Pending()); got != tt.wantParked {
				t.Errorf("failure transport holds %d messages, want %d", got, tt.wantParked)
			}
			rejected := len(f.async.Rejected())
			if tt.wantInFlight && rejected != 0 {
				t.Errorf("the message was rejected although no copy of it exists")
			}
			if !tt.wantInFlight && rejected != 1 {
				t.Errorf("%d rejected, want 1", rejected)
			}
			if len(f.async.Acknowledged()) != 0 {
				t.Error("a failed message was acknowledged")
			}
		})
	}
}

func TestWorkerWithoutRetrySenderUsesFailureTransport(t *testing.T) {
	f := newWorkerFixture(t)
	attempts := 0
	Handle(f.handlers, func(context.Context, orderPlaced) error {
		attempts++
		return errBoom
	})
	// A receiver that is not a Sender cannot take the retry.
	receiver := &scriptedReceiver{batches: [][]Envelope{{NewEnvelope(orderPlaced{ID: 1})}}}
	f.run(f.workerOn(map[string]Receiver{"readonly": receiver}, WithFailureTransport(f.failed), WithStopWhenEmpty()))

	if attempts != 1 {
		t.Errorf("the handler ran %d times, want 1", attempts)
	}
	if acked, rejected := receiver.counts(); acked != 0 || rejected != 1 {
		t.Errorf("acked=%d rejected=%d, want 0 and 1", acked, rejected)
	}
	parked := f.failed.Pending()
	if len(parked) != 1 {
		t.Fatalf("failure transport holds %d messages, want 1", len(parked))
	}
	if origin, _ := Last[SentToFailureTransportStamp](parked[0]); origin.OriginalReceiverName != "readonly" {
		t.Errorf("origin = %+v", origin)
	}
}

func TestWorkerRetrySkipsHandlersThatAlreadySucceeded(t *testing.T) {
	// The transport serializes, as a durable one does: the HandledStamp has
	// to survive the wire for the skip to work.
	f := newWorkerFixture(t, InMemorySerializer(NewJSONSerializer(newTestRegistry(t))))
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
	}, HandlerName("notify-customer"))
	f.dispatch(orderPlaced{ID: 1})

	f.run(f.worker(WithFailureTransport(f.failed), WithStopWhenEmpty(), immediateRetries(3)))

	if charged != 1 {
		t.Errorf("the handler that succeeded ran %d times, want exactly 1", charged)
	}
	if notified != 2 {
		t.Errorf("the handler that failed ran %d times, want 2", notified)
	}
	if len(f.async.Acknowledged()) != 1 || len(f.failed.Pending()) != 0 {
		t.Errorf("acknowledged=%d parked=%d, want 1 and 0", len(f.async.Acknowledged()), len(f.failed.Pending()))
	}
}

func TestWorkerFinishesTheMessageInFlightOnShutdown(t *testing.T) {
	tests := []struct {
		name         string
		handlerErr   error
		wantAcked    int
		wantRejected int
		wantPending  int
	}{
		{"handled", nil, 1, 0, 1},
		// The retry copy must be stored and the original removed even though
		// the stop was requested: 1 untouched message + 1 retry copy.
		{"failed", errBoom, 0, 1, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newWorkerFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var started []int
			Handle(f.handlers, func(handlerCtx context.Context, m orderPlaced) error {
				started = append(started, m.ID)
				cancel() // the stop signal arrives while the message is handled
				if err := handlerCtx.Err(); err != nil {
					t.Errorf("the handler context was cancelled by the shutdown: %v", err)
				}
				return tt.handlerErr
			})
			f.dispatch(orderPlaced{ID: 1})
			f.dispatch(orderPlaced{ID: 2})

			stopped := false
			w := f.worker(WithFailureTransport(f.failed), OnWorkerStopped(func(context.Context) { stopped = true }))
			if err := w.Run(ctx); err != nil {
				t.Fatalf("Run = %v, want nil on a graceful stop", err)
			}

			if !reflect.DeepEqual(started, []int{1}) {
				t.Errorf("messages started = %v, want only the one in flight", started)
			}
			if got := len(f.async.Acknowledged()); got != tt.wantAcked {
				t.Errorf("%d acknowledged, want %d", got, tt.wantAcked)
			}
			if got := len(f.async.Rejected()); got != tt.wantRejected {
				t.Errorf("%d rejected, want %d", got, tt.wantRejected)
			}
			if got := len(f.async.Pending()); got != tt.wantPending {
				t.Errorf("%d pending, want %d", got, tt.wantPending)
			}
			if !stopped {
				t.Error("OnWorkerStopped was not called")
			}
		})
	}
}

func TestWorkerStop(t *testing.T) {
	f := newWorkerFixture(t)
	handled := 0
	Handle(f.handlers, func(context.Context, orderPlaced) error {
		handled++
		return nil
	})
	for id := range 3 {
		f.dispatch(orderPlaced{ID: id})
	}
	var w *Worker
	w = f.worker(OnMessageHandled(func(context.Context, Envelope) { w.Stop() }))
	w.Stop() // not running: no effect
	f.run(w)
	if handled != 1 {
		t.Errorf("handled %d messages, want Stop to end the run after the first", handled)
	}
	// The worker can run again.
	w = f.worker(WithStopWhenEmpty())
	f.run(w)
	if handled != 3 {
		t.Errorf("handled %d messages, want 3 after the second run", handled)
	}
}

func TestWorkerAbandonsTheRestOfABatchOnStop(t *testing.T) {
	f := newWorkerFixture(t)
	handled := 0
	Handle(f.handlers, func(context.Context, orderPlaced) error {
		handled++
		return nil
	})
	receiver := &scriptedReceiver{batches: [][]Envelope{{
		NewEnvelope(orderPlaced{ID: 1}), NewEnvelope(orderPlaced{ID: 2}), NewEnvelope(orderPlaced{ID: 3}),
	}}}
	f.run(f.workerOn(map[string]Receiver{"batch": receiver}, WithLimit(1)))

	if handled != 1 {
		t.Errorf("handled %d messages, want 1", handled)
	}
	// The unhandled ones are neither acknowledged nor rejected: the
	// transport still owns them and redelivers them.
	if acked, rejected := receiver.counts(); acked != 1 || rejected != 0 {
		t.Errorf("acked=%d rejected=%d, want 1 and 0", acked, rejected)
	}
}

func TestWorkerUndecodableMessageIsParkedRaw(t *testing.T) {
	type legacyOrder struct {
		Ref string `json:"ref"`
	}
	ctx := context.Background()
	clock := newClock()
	asyncDir, failedDir := t.TempDir(), t.TempDir()

	// The producer knows a message type this consumer build does not.
	producerRegistry := newTestRegistry(t)
	mustRegister(t, RegisterMessage[legacyOrder](producerRegistry, "legacy_order"))
	producerSerializer := NewJSONSerializer(producerRegistry)
	consumerSerializer := NewJSONSerializer(newTestRegistry(t))

	newTransport := func(dir string, serializer Serializer) *FileTransport {
		transport, err := NewFileTransport(dir, serializer, FileClock(clock))
		if err != nil {
			t.Fatal(err)
		}
		return transport
	}
	producer := newTransport(asyncDir, producerSerializer)
	if _, err := producer.Send(ctx, NewEnvelope(legacyOrder{Ref: "top-secret-ref"})); err != nil {
		t.Fatal(err)
	}
	if _, err := producer.Send(ctx, NewEnvelope(orderPlaced{ID: 2})); err != nil {
		t.Fatal(err)
	}

	handlers := NewHandlerRegistry()
	var handled []any
	Handle(handlers, func(_ context.Context, m any) error {
		handled = append(handled, m)
		return nil
	})
	bus := NewBus(HandleMessageMiddleware(handlers))

	var logs bytes.Buffer
	var failures []failureRecord
	failed := newTransport(failedDir, consumerSerializer)
	consumer := NewWorker(map[string]Receiver{"async": newTransport(asyncDir, consumerSerializer)}, bus,
		WithClock(clock), WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
		WithFailureTransport(failed), WithStopWhenEmpty(), recordFailures(&failures))
	if err := consumer.Run(ctx); err != nil {
		t.Fatal(err)
	}

	// The worker was not stuck on the message it cannot decode.
	if !reflect.DeepEqual(handled, []any{orderPlaced{ID: 2}}) {
		t.Errorf("handled = %#v, want the valid message only", handled)
	}
	var decodingErr *MessageDecodingFailedError
	if len(failures) != 1 || failures[0].willRetry || !errors.As(failures[0].err, &decodingErr) || decodingErr.TypeName != "legacy_order" {
		t.Fatalf("failures = %+v, want one decoding failure that is not retried", failures)
	}
	for _, sub := range []string{fileQueueDir, fileProcessingDir} {
		if got := listDir(t, filepath.Join(asyncDir, sub)); len(got) != 0 {
			t.Errorf("async %s contains %v, want nothing", sub, got)
		}
	}
	if got := listDir(t, filepath.Join(failedDir, fileQueueDir)); len(got) != 1 {
		t.Fatalf("failure spool contains %v, want the raw message", got)
	}
	if strings.Contains(logs.String(), "top-secret-ref") {
		t.Errorf("the payload was written to the logs:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "legacy_order") {
		t.Errorf("the log does not say which type could not be decoded:\n%s", logs.String())
	}

	// Once a build that knows the type is deployed, the parked message is
	// consumed from the failure transport like any other.
	handled = nil
	retry := NewWorker(map[string]Receiver{"failed": newTransport(failedDir, producerSerializer)}, bus,
		WithClock(clock), WithLogger(discardLogger()), WithStopWhenEmpty())
	if err := retry.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(handled, []any{legacyOrder{Ref: "top-secret-ref"}}) {
		t.Errorf("handled = %#v, want the parked message", handled)
	}
	if got := listDir(t, filepath.Join(failedDir, fileQueueDir)); len(got) != 0 {
		t.Errorf("failure spool contains %v, want nothing", got)
	}
}

func TestWorkerUndecodableMessageWithoutRawFailureTransport(t *testing.T) {
	undecodable := NewEnvelope(UndecodableMessage{
		Payload: []byte("garbage with a secret"),
		Err:     &MessageDecodingFailedError{Err: errors.New("malformed envelope")},
	}, TransportMessageIDStamp{ID: "m-1"})

	tests := []struct {
		name         string
		failure      Sender
		wantRejected int
		wantLog      string
	}{
		{"no failure transport: dropped", nil, 1, "undecodable message is dropped"},
		{"failure transport cannot store raw payloads: dropped", &recordingSender{}, 1, "undecodable message is dropped"},
		{"raw failure transport down: left unacknowledged", brokenRawSender{}, 0, "leaving it unacknowledged"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newWorkerFixture(t)
			handled := 0
			Handle(f.handlers, func(context.Context, any) error {
				handled++
				return nil
			})
			receiver := &scriptedReceiver{batches: [][]Envelope{{undecodable}, {NewEnvelope(orderPlaced{ID: 2})}}}
			var logs bytes.Buffer
			var failures []failureRecord
			opts := []WorkerOption{WithStopWhenEmpty(), recordFailures(&failures), WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))}
			if tt.failure != nil {
				opts = append(opts, WithFailureTransport(tt.failure))
			}
			f.run(f.workerOn(map[string]Receiver{"async": receiver}, opts...))

			if handled != 1 {
				t.Errorf("handled %d messages, want only the valid one: the undecodable one must never be dispatched", handled)
			}
			if len(failures) != 1 || failures[0].willRetry {
				t.Errorf("failures = %+v, want one that is not retried", failures)
			}
			if _, rejected := receiver.counts(); rejected != tt.wantRejected {
				t.Errorf("%d rejected, want %d", rejected, tt.wantRejected)
			}
			if recorder, ok := tt.failure.(*recordingSender); ok && len(recorder.envelopes()) != 0 {
				t.Error("an undecodable message was sent as a regular envelope")
			}
			if !strings.Contains(logs.String(), tt.wantLog) || !strings.Contains(logs.String(), "id=m-1") {
				t.Errorf("log does not contain %q and the message id:\n%s", tt.wantLog, logs.String())
			}
			if strings.Contains(logs.String(), "secret") {
				t.Errorf("the payload was written to the logs:\n%s", logs.String())
			}
		})
	}
}

type brokenRawSender struct{}

func (brokenRawSender) Send(_ context.Context, env Envelope) (Envelope, error) { return env, errBoom }
func (brokenRawSender) SendRaw(context.Context, []byte, string) error          { return errBoom }

func TestWorkerFailsMessagesRedeliveredTooOftenAfterExpiredClaims(t *testing.T) {
	tests := []struct {
		name        string
		count       int
		opts        []WorkerOption
		wantHandled int
	}{
		{"at the limit: handled", 3, nil, 1},
		{"past the limit: failed without being handled", 4, nil, 0},
		{"custom limit", 1, []WorkerOption{WithMaxStaleRedeliveries(0)}, 0},
		{"limit removed", 50, []WorkerOption{WithMaxStaleRedeliveries(-1)}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newWorkerFixture(t)
			handled := 0
			Handle(f.handlers, func(context.Context, orderPlaced) error {
				handled++
				return nil
			})
			receiver := &scriptedReceiver{batches: [][]Envelope{{
				NewEnvelope(orderPlaced{ID: 1}, StaleRedeliveryStamp{Count: tt.count}),
			}}}
			var failures []failureRecord
			opts := append([]WorkerOption{WithFailureTransport(f.failed), WithStopWhenEmpty(), recordFailures(&failures)}, tt.opts...)
			f.run(f.workerOn(map[string]Receiver{"async": receiver}, opts...))

			if handled != tt.wantHandled {
				t.Fatalf("handled %d times, want %d", handled, tt.wantHandled)
			}
			acked, rejected := receiver.counts()
			if tt.wantHandled == 1 {
				if acked != 1 || len(failures) != 0 {
					t.Errorf("acked=%d failures=%d, want 1 and 0", acked, len(failures))
				}
				return
			}
			var tooMany *TooManyRedeliveriesError
			if len(failures) != 1 || failures[0].willRetry || !errors.As(failures[0].err, &tooMany) || tooMany.Count != tt.count {
				t.Fatalf("failures = %+v, want one TooManyRedeliveriesError that is not retried", failures)
			}
			parked := f.failed.Pending()
			if rejected != 1 || len(parked) != 1 {
				t.Fatalf("rejected=%d parked=%d, want 1 and 1", rejected, len(parked))
			}
			details, _ := Last[ErrorDetailsStamp](parked[0])
			if !strings.Contains(details.Message, "redelivered") || details.ErrorType != "*messenger.TooManyRedeliveriesError" {
				t.Errorf("ErrorDetailsStamp = %+v", details)
			}
		})
	}
}

func TestWorkerReceiverErrorStopsTheRun(t *testing.T) {
	f := newWorkerFixture(t)
	stopped := false
	receiver := &scriptedReceiver{getErr: errors.New("spool unreadable")}
	w := f.workerOn(map[string]Receiver{"broken": receiver}, OnWorkerStopped(func(context.Context) { stopped = true }))

	err := w.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), `transport "broken"`) || !strings.Contains(err.Error(), "spool unreadable") {
		t.Errorf("Run = %v, want an error naming the transport and the cause", err)
	}
	if !stopped {
		t.Error("OnWorkerStopped was not called")
	}

	t.Run("not when the stop was requested", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := w.Run(ctx); err != nil {
			t.Errorf("Run = %v, want nil when the context is already cancelled", err)
		}
	})
}

func TestWorkerPanickingCollaboratorStopsTheRunWithAnError(t *testing.T) {
	f := newWorkerFixture(t)
	Handle(f.handlers, func(context.Context, orderPlaced) error { return errBoom })
	f.dispatch(orderPlaced{ID: 1})

	w := f.worker(WithDefaultRetryStrategy(nil), WithFailureTransport(panickingSender{}))
	err := w.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "sender exploded") {
		t.Fatalf("Run = %v, want the panic reported as an error", err)
	}
	// The message was not removed.
	if len(f.async.Rejected()) != 0 || len(f.async.Acknowledged()) != 0 {
		t.Error("the message was removed although the worker panicked while failing it")
	}
	// The worker is usable again.
	if err := f.worker(WithStopWhenEmpty()).Run(context.Background()); err != nil {
		t.Errorf("a new run failed: %v", err)
	}
}

type panickingSender struct{}

func (panickingSender) Send(context.Context, Envelope) (Envelope, error) { panic("sender exploded") }

func TestWorkerAckFailureIsNotAMessageFailure(t *testing.T) {
	f := newWorkerFixture(t)
	handled := 0
	Handle(f.handlers, func(context.Context, orderPlaced) error {
		handled++
		return nil
	})
	receiver := &scriptedReceiver{
		batches: [][]Envelope{{NewEnvelope(orderPlaced{ID: 1})}, {NewEnvelope(orderPlaced{ID: 2})}},
		ackErr:  ErrClaimLost,
	}
	var logs bytes.Buffer
	var failures []failureRecord
	hookCalls := 0
	f.run(f.workerOn(map[string]Receiver{"async": receiver},
		WithStopWhenEmpty(), WithFailureTransport(f.failed), recordFailures(&failures),
		OnMessageHandled(func(context.Context, Envelope) { hookCalls++ }),
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))))

	if handled != 2 || hookCalls != 2 || len(failures) != 0 || len(f.failed.Pending()) != 0 {
		t.Errorf("handled=%d hooks=%d failures=%d parked=%d, want 2, 2, 0, 0", handled, hookCalls, len(failures), len(f.failed.Pending()))
	}
	if !strings.Contains(logs.String(), "handled but not acknowledged") {
		t.Errorf("the failed ack was not logged:\n%s", logs.String())
	}
}

func TestWorkerLimits(t *testing.T) {
	t.Run("message limit counts failures too", func(t *testing.T) {
		f := newWorkerFixture(t)
		var handled []int
		Handle(f.handlers, func(_ context.Context, m orderPlaced) error {
			handled = append(handled, m.ID)
			if m.ID == 1 {
				return errBoom
			}
			return nil
		})
		for id := 1; id <= 5; id++ {
			f.dispatch(orderPlaced{ID: id})
		}
		f.run(f.worker(WithLimit(3), WithDefaultRetryStrategy(nil)))
		if !reflect.DeepEqual(handled, []int{1, 2, 3}) {
			t.Errorf("handled = %v, want the first three", handled)
		}
		if got := len(f.async.Pending()); got != 2 {
			t.Errorf("%d pending, want 2", got)
		}
	})

	t.Run("failure limit", func(t *testing.T) {
		f := newWorkerFixture(t)
		var handled []int
		Handle(f.handlers, func(_ context.Context, m orderPlaced) error {
			handled = append(handled, m.ID)
			if m.ID%2 == 0 {
				return errBoom
			}
			return nil
		})
		for id := 1; id <= 6; id++ {
			f.dispatch(orderPlaced{ID: id})
		}
		f.run(f.worker(WithFailureLimit(2), WithDefaultRetryStrategy(nil), WithFailureTransport(f.failed)))
		if !reflect.DeepEqual(handled, []int{1, 2, 3, 4}) {
			t.Errorf("handled = %v, want the run to stop at the second failure", handled)
		}
	})

	t.Run("time limit caps the idle sleep", func(t *testing.T) {
		f := newWorkerFixture(t)
		start := f.clock.Now()
		f.run(f.worker(WithTimeLimit(2500*time.Millisecond), WithSleep(time.Second)))
		if elapsed := f.clock.Now().Sub(start); elapsed != 2500*time.Millisecond {
			t.Errorf("ran for %v, want exactly the time limit", elapsed)
		}
		want := []time.Duration{time.Second, time.Second, 500 * time.Millisecond}
		if got := f.clock.Sleeps(); !reflect.DeepEqual(got, want) {
			t.Errorf("sleeps = %v, want %v", got, want)
		}
	})

	t.Run("stop when empty ignores delayed messages", func(t *testing.T) {
		f := newWorkerFixture(t)
		Handle(f.handlers, func(context.Context, orderPlaced) error { return nil })
		f.dispatch(orderPlaced{ID: 1}, DelayStamp{Delay: time.Minute})
		f.run(f.worker(WithStopWhenEmpty()))
		if len(f.clock.Sleeps()) != 0 || len(f.async.Pending()) != 1 {
			t.Errorf("sleeps=%v pending=%d, want no sleep and the delayed message untouched", f.clock.Sleeps(), len(f.async.Pending()))
		}
	})
}

func TestWorkerPollsReceiversByPriority(t *testing.T) {
	newTransports := func(f *workerFixture) (map[string]Receiver, func(name string, id int)) {
		transports := map[string]*InMemoryTransport{}
		receivers := map[string]Receiver{}
		for _, name := range []string{"alpha", "beta", "gamma"} {
			transports[name] = NewInMemoryTransport(InMemoryClock(f.clock))
			receivers[name] = transports[name]
		}
		send := func(name string, id int) {
			if _, err := transports[name].Send(context.Background(), NewEnvelope(orderPlaced{ID: id})); err != nil {
				t.Fatal(err)
			}
		}
		return receivers, send
	}

	tests := []struct {
		name  string
		order []string
		want  []string
	}{
		{"alphabetical by default", nil, []string{"alpha:1", "alpha:2", "beta:1", "beta:2", "gamma:1", "gamma:2"}},
		{"explicit order, the rest alphabetical", []string{"gamma", "gamma"}, []string{"gamma:1", "gamma:2", "alpha:1", "alpha:2", "beta:1", "beta:2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newWorkerFixture(t)
			receivers, send := newTransports(f)
			var got []string
			Handle(f.handlers, func(context.Context, orderPlaced) error { return nil })
			for _, name := range []string{"beta", "gamma", "alpha"} {
				send(name, 1)
				send(name, 2)
			}
			opts := []WorkerOption{WithStopWhenEmpty(), OnMessageReceived(func(_ context.Context, env Envelope) {
				received, _ := Last[ReceivedStamp](env)
				got = append(got, fmt.Sprintf("%s:%d", received.TransportName, env.Message().(orderPlaced).ID))
			})}
			if tt.order != nil {
				opts = append(opts, WithReceiverOrder(tt.order...))
			}
			f.run(f.workerOn(receivers, opts...))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("order = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("a high priority message jumps the queue", func(t *testing.T) {
		f := newWorkerFixture(t)
		receivers, send := newTransports(f)
		var got []string
		Handle(f.handlers, func(_ context.Context, m orderPlaced) error {
			if m.ID == 1 {
				send("alpha", 99) // arrives while beta is being drained
			}
			return nil
		})
		send("beta", 1)
		send("beta", 2)
		f.run(f.workerOn(receivers, WithStopWhenEmpty(), OnMessageReceived(func(_ context.Context, env Envelope) {
			received, _ := Last[ReceivedStamp](env)
			got = append(got, fmt.Sprintf("%s:%d", received.TransportName, env.Message().(orderPlaced).ID))
		})))
		if want := []string{"beta:1", "alpha:99", "beta:2"}; !reflect.DeepEqual(got, want) {
			t.Errorf("order = %v, want %v", got, want)
		}
	})
}

func TestWorkerMisconfiguration(t *testing.T) {
	f := newWorkerFixture(t)
	tests := []struct {
		name   string
		worker *Worker
		want   string
	}{
		{"no receiver", NewWorker(nil, f.bus), "no receiver"},
		{"nil receiver", NewWorker(map[string]Receiver{"async": nil}, f.bus), "no receiver"},
		{"nil bus", NewWorker(map[string]Receiver{"async": f.async}, nil), "no bus"},
		{"unknown receiver in the order", NewWorker(map[string]Receiver{"async": f.async}, f.bus, WithReceiverOrder("asink")), "asink"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.worker.Run(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Run = %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

func TestWorkerRunIsExclusive(t *testing.T) {
	f := newWorkerFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	Handle(f.handlers, func(context.Context, orderPlaced) error {
		close(entered)
		<-release
		return nil
	})
	f.dispatch(orderPlaced{ID: 1})
	w := f.worker(WithStopWhenEmpty())

	done := make(chan error, 1)
	go func() { done <- w.Run(context.Background()) }()
	<-entered
	if err := w.Run(context.Background()); !errors.Is(err, ErrWorkerRunning) {
		t.Errorf("second Run = %v, want ErrWorkerRunning", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Errorf("first Run = %v", err)
	}
}

func TestWorkerHooks(t *testing.T) {
	f := newWorkerFixture(t)
	Handle(f.handlers, func(_ context.Context, m orderPlaced) error {
		if m.ID == 2 {
			return errBoom
		}
		return nil
	})
	f.dispatch(orderPlaced{ID: 1})
	f.dispatch(orderPlaced{ID: 2})

	var events []string
	record := func(event string) func(context.Context, Envelope) {
		return func(_ context.Context, env Envelope) {
			if !Has[ReceivedStamp](env) && event != "retried" {
				t.Errorf("%s hook: the envelope has no ReceivedStamp", event)
			}
			events = append(events, fmt.Sprintf("%s:%d", event, env.Message().(orderPlaced).ID))
		}
	}
	f.run(f.worker(
		WithStopWhenEmpty(), immediateRetries(1), WithFailureTransport(f.failed),
		OnWorkerStarted(func(context.Context) { events = append(events, "started") }),
		OnWorkerStopped(func(context.Context) { events = append(events, "stopped") }),
		OnMessageReceived(record("received")),
		OnMessageHandled(record("handled")),
		OnMessageRetried(record("retried")),
		OnMessageFailed(func(_ context.Context, env Envelope, _ error, willRetry bool) {
			events = append(events, fmt.Sprintf("failed:%d:%v", env.Message().(orderPlaced).ID, willRetry))
		}),
		// A faulty observer must change nothing.
		OnMessageReceived(func(context.Context, Envelope) { panic("hook bug") }),
		OnMessageHandled(func(context.Context, Envelope) { panic("hook bug") }),
		OnMessageFailed(func(context.Context, Envelope, error, bool) { panic("hook bug") }),
		OnWorkerStarted(nil), OnMessageReceived(nil),
	))

	want := []string{
		"started",
		"received:1", "handled:1",
		"received:2", "failed:2:true", "retried:2",
		"received:2", "failed:2:false",
		"stopped",
	}
	if !reflect.DeepEqual(events, want) {
		t.Errorf("events =\n %v\nwant\n %v", events, want)
	}
	if len(f.async.Acknowledged()) != 1 || len(f.failed.Pending()) != 1 {
		t.Errorf("acknowledged=%d parked=%d, want 1 and 1 despite the panicking hooks", len(f.async.Acknowledged()), len(f.failed.Pending()))
	}
}

func TestWorkerConsumingTheFailureTransport(t *testing.T) {
	f := newWorkerFixture(t)
	fixed := false
	Handle(f.handlers, func(context.Context, orderPlaced) error {
		if fixed {
			return nil
		}
		return errBoom
	})
	f.dispatch(orderPlaced{ID: 1})
	f.run(f.worker(WithFailureTransport(f.failed), WithStopWhenEmpty(), WithDefaultRetryStrategy(nil)))
	if len(f.failed.Pending()) != 1 {
		t.Fatalf("failure transport holds %d messages, want 1", len(f.failed.Pending()))
	}

	// messenger:failed:retry while the bug is still there: the message must
	// stay parked, not vanish, and one pass must terminate.
	retry := func() {
		count, err := f.failed.MessageCount(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		f.run(f.workerOn(map[string]Receiver{"failed": f.failed},
			WithFailureTransport(f.failed), WithLimit(count), WithDefaultRetryStrategy(nil)))
	}
	retry()
	parked := f.failed.Pending()
	if len(parked) != 1 {
		t.Fatalf("after a failed retry the failure transport holds %d messages, want 1", len(parked))
	}
	if origin, _ := Last[SentToFailureTransportStamp](parked[0]); origin.OriginalReceiverName != "async" || len(All[SentToFailureTransportStamp](parked[0])) != 1 {
		t.Errorf("origin stamps = %+v, want the original receiver kept", All[SentToFailureTransportStamp](parked[0]))
	}

	fixed = true
	retry()
	if len(f.failed.Pending()) != 0 || len(f.failed.Acknowledged()) != 1 {
		t.Errorf("pending=%d acknowledged=%d, want 0 and 1 once the handler is fixed", len(f.failed.Pending()), len(f.failed.Acknowledged()))
	}
}

func TestWorkerEndToEndWithFileTransport(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	serializer := NewJSONSerializer(newTestRegistry(t))
	asyncDir, failedDir := t.TempDir(), t.TempDir()
	open := func(dir string) *FileTransport {
		transport, err := NewFileTransport(dir, serializer, FileClock(clock), FileVisibilityTimeout(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return transport
	}

	handlers := NewHandlerRegistry()
	attempts := map[int]int{}
	Handle(handlers, func(_ context.Context, m orderPlaced) error {
		attempts[m.ID]++
		switch {
		case m.ID == 2 && attempts[2] == 1:
			return errors.New("transient")
		case m.ID == 3:
			return UnrecoverableError(errors.New("invalid order"))
		}
		return nil
	})
	routing := NewRouting()
	Route[orderPlaced](routing, "async")
	newBus := func(async *FileTransport) *MessageBus {
		return NewBus(SendMessageMiddleware(routing, SenderMap{"async": async}), HandleMessageMiddleware(handlers))
	}

	// The web process dispatches and exits.
	producer := open(asyncDir)
	web := newBus(producer)
	for id := 1; id <= 3; id++ {
		env, err := web.Dispatch(ctx, orderPlaced{ID: id})
		if err != nil {
			t.Fatal(err)
		}
		if Has[HandledStamp](env) || !Has[SentStamp](env) {
			t.Fatalf("message %d was handled by the dispatcher: %#v", id, env.Stamps())
		}
	}

	// A first worker process dies right after handling message 1, before
	// the ack: the message stays claimed.
	crashed := open(asyncDir)
	envelopes, err := crashed.Get(ctx)
	if err != nil || len(envelopes) != 1 {
		t.Fatalf("Get = %v, %v", envelopes, err)
	}
	if _, err := newBus(crashed).Dispatch(ctx, envelopes[0], ReceivedStamp{TransportName: "async"}); err != nil {
		t.Fatal(err)
	}

	// A second worker process runs until the time limit.
	async := open(asyncDir)
	worker := NewWorker(map[string]Receiver{"async": async}, newBus(async),
		WithClock(clock), WithLogger(discardLogger()),
		WithFailureTransport(open(failedDir)),
		WithDefaultRetryStrategy(NewMultiplierRetryStrategy(3, time.Second, 2, 0, 0)),
		WithTimeLimit(5*time.Minute))
	if err := worker.Run(ctx); err != nil {
		t.Fatal(err)
	}

	// At-least-once: message 1 was handled twice (crash before ack), 2 was
	// retried once, 3 went straight to the failure transport.
	if want := map[int]int{1: 2, 2: 2, 3: 1}; !reflect.DeepEqual(attempts, want) {
		t.Errorf("attempts = %v, want %v", attempts, want)
	}
	for _, sub := range []string{fileQueueDir, fileProcessingDir, fileTempDir} {
		if got := listDir(t, filepath.Join(asyncDir, sub)); len(got) != 0 {
			t.Errorf("async %s contains %v, want nothing", sub, got)
		}
	}
	parked, err := open(failedDir).Get(ctx)
	if err != nil || len(parked) != 1 {
		t.Fatalf("failure spool Get = %v, %v; want one message", parked, err)
	}
	if parked[0].Message() != (orderPlaced{ID: 3}) {
		t.Errorf("parked message = %#v", parked[0].Message())
	}
	if details, _ := Last[ErrorDetailsStamp](parked[0]); !strings.Contains(details.Message, "invalid order") || details.ErrorType != "*errors.errorString" {
		t.Errorf("ErrorDetailsStamp = %+v", details)
	}
}

func TestWorkerHandlerTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		async, failed := NewInMemoryTransport(), NewInMemoryTransport()
		handlers := NewHandlerRegistry()
		Handle(handlers, func(ctx context.Context, _ orderPlaced) error {
			<-ctx.Done() // a handler stuck on a dependency that honours its context
			return ctx.Err()
		})
		if _, err := async.Send(t.Context(), NewEnvelope(orderPlaced{ID: 1})); err != nil {
			t.Fatal(err)
		}
		w := NewWorker(map[string]Receiver{"async": async}, NewBus(HandleMessageMiddleware(handlers)),
			WithLogger(discardLogger()), WithHandlerTimeout(30*time.Second), WithStopWhenEmpty(),
			WithDefaultRetryStrategy(nil), WithFailureTransport(failed))

		start := time.Now()
		if err := w.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 30*time.Second {
			t.Errorf("the handler was cancelled after %v, want 30s", elapsed)
		}
		parked := failed.Pending()
		if len(parked) != 1 {
			t.Fatalf("failure transport holds %d messages, want 1", len(parked))
		}
		if details, _ := Last[ErrorDetailsStamp](parked[0]); !strings.Contains(details.Message, "deadline exceeded") {
			t.Errorf("ErrorDetailsStamp = %+v", details)
		}
	})
}

func TestWorkerOnTheSystemClockWaitsForTheRetryDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		async := NewInMemoryTransport()
		handlers := NewHandlerRegistry()
		var handledAt []time.Duration
		start := time.Now()
		Handle(handlers, func(context.Context, orderPlaced) error {
			handledAt = append(handledAt, time.Since(start))
			if len(handledAt) < 3 {
				return errBoom
			}
			return nil
		})
		if _, err := async.Send(t.Context(), NewEnvelope(orderPlaced{ID: 1})); err != nil {
			t.Fatal(err)
		}
		w := NewWorker(map[string]Receiver{"async": async}, NewBus(HandleMessageMiddleware(handlers)),
			WithLogger(discardLogger()), WithLimit(3), WithSleep(250*time.Millisecond),
			WithDefaultRetryStrategy(NewMultiplierRetryStrategy(3, time.Second, 2, 0, 0)))
		if err := w.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		want := []time.Duration{0, time.Second, 3 * time.Second}
		if !reflect.DeepEqual(handledAt, want) {
			t.Errorf("handled at %v, want %v", handledAt, want)
		}
	})
}

func TestWorkerSleepIsInterruptedByTheStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		defer cancel()
		w := NewWorker(map[string]Receiver{"async": NewInMemoryTransport()}, NewBus(),
			WithLogger(discardLogger()), WithSleep(time.Hour))
		start := time.Now()
		if err := w.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 90*time.Second {
			t.Errorf("Run returned after %v, want the idle sleep interrupted at 90s", elapsed)
		}
	})
}

func TestSystemClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := SystemClock()
		start := clock.Now()
		if err := clock.Sleep(t.Context(), 5*time.Second); err != nil {
			t.Fatal(err)
		}
		if elapsed := clock.Now().Sub(start); elapsed != 5*time.Second {
			t.Errorf("slept %v, want 5s", elapsed)
		}
		if err := clock.Sleep(t.Context(), -time.Second); err != nil || clock.Now().Sub(start) != 5*time.Second {
			t.Errorf("a negative sleep must return at once, err = %v", err)
		}

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := clock.Sleep(ctx, time.Hour); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Sleep err = %v, want the context error", err)
		}
		if elapsed := clock.Now().Sub(start); elapsed != 6*time.Second {
			t.Errorf("an interrupted sleep lasted until %v, want 6s", elapsed)
		}
		if err := clock.Sleep(ctx, 0); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Sleep on a done context err = %v", err)
		}
	})
}

func TestWorkerRerunsAnonymousHandlersAfterADurableRetry(t *testing.T) {
	// Without a stable name the worker cannot tell, after the envelope went
	// through a serializer, which handler already succeeded: running it again
	// (at-least-once) is the safe side, skipping another handler is not.
	f := newWorkerFixture(t, InMemorySerializer(NewJSONSerializer(newTestRegistry(t))))
	first, second := 0, 0
	Handle(f.handlers, func(context.Context, orderPlaced) error {
		first++
		return nil
	})
	Handle(f.handlers, func(context.Context, orderPlaced) error {
		second++
		if second == 1 {
			return errBoom
		}
		return nil
	})
	f.dispatch(orderPlaced{ID: 1})
	f.run(f.worker(WithFailureTransport(f.failed), WithStopWhenEmpty(), immediateRetries(3)))

	if first != 2 || second != 2 {
		t.Errorf("handlers ran %d and %d times, want 2 and 2", first, second)
	}
	if len(f.async.Acknowledged()) != 1 || len(f.failed.Pending()) != 0 {
		t.Errorf("acknowledged=%d parked=%d, want 1 and 0", len(f.async.Acknowledged()), len(f.failed.Pending()))
	}
}

func TestWorkerLogsWhenTheFailedMessageCannotBeRemoved(t *testing.T) {
	f := newWorkerFixture(t)
	Handle(f.handlers, func(context.Context, orderPlaced) error { return errBoom })
	receiver := &rejectFailingReceiver{scriptedReceiver: scriptedReceiver{batches: [][]Envelope{{NewEnvelope(orderPlaced{ID: 1})}}}}
	var logs bytes.Buffer
	f.run(f.workerOn(map[string]Receiver{"async": receiver}, WithStopWhenEmpty(), WithFailureTransport(f.failed),
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))))

	if len(f.failed.Pending()) != 1 {
		t.Errorf("failure transport holds %d messages, want 1", len(f.failed.Pending()))
	}
	if !strings.Contains(logs.String(), "could not be removed from its transport") {
		t.Errorf("the failed reject was not logged:\n%s", logs.String())
	}
}

type rejectFailingReceiver struct{ scriptedReceiver }

func (r *rejectFailingReceiver) Reject(context.Context, Envelope) error { return ErrClaimLost }

func TestErrorDetailsStampIsBounded(t *testing.T) {
	huge := errors.New(strings.Repeat("é", maxErrorMessageBytes))
	stamp := newErrorDetailsStamp(RecoverableError(UnrecoverableError(huge)), time.Time{})
	if len(stamp.Message) > maxErrorMessageBytes+len("…") {
		t.Errorf("message is %d bytes, want it truncated to about %d", len(stamp.Message), maxErrorMessageBytes)
	}
	if !strings.HasSuffix(stamp.Message, "…") || strings.ContainsRune(stamp.Message, '�') {
		t.Error("the truncated message must end with an ellipsis and stay valid UTF-8")
	}
	if stamp.ErrorType != "*errors.errorString" {
		t.Errorf("ErrorType = %q, want the type behind the retry markers", stamp.ErrorType)
	}
	if short := newErrorDetailsStamp(errBoom, time.Time{}); short.Message != "boom" || short.Stack != "" {
		t.Errorf("stamp = %+v", short)
	}
}

func TestWorkerRetriesItsOwnMessageNotTheOneThatFailedInside(t *testing.T) {
	// While handling an order, a middleware dispatches an e-mail on an inner
	// bus and returns that dispatch's HandlerFailedError. The envelope in the
	// error is the e-mail's: the worker must still retry the order.
	f := newWorkerFixture(t)
	innerHandlers := NewHandlerRegistry()
	Handle(innerHandlers, func(context.Context, sendEmail) error { return errBoom })
	inner := NewBus(HandleMessageMiddleware(innerHandlers))
	bus := NewBus(MiddlewareFunc(func(ctx context.Context, env Envelope, _ Next) (Envelope, error) {
		_, err := inner.Dispatch(ctx, sendEmail{To: "audit@example.com"})
		return env, err
	}))
	if _, err := f.async.Send(context.Background(), NewEnvelope(orderPlaced{ID: 1})); err != nil {
		t.Fatal(err)
	}

	w := NewWorker(map[string]Receiver{"async": f.async}, bus,
		WithClock(f.clock), WithLogger(discardLogger()), WithLimit(1),
		WithDefaultRetryStrategy(NewMultiplierRetryStrategy(3, time.Second, 2, 0, 0)))
	f.run(w)

	pending := f.async.Pending()
	if len(pending) != 1 {
		t.Fatalf("%d messages pending, want the retry copy", len(pending))
	}
	if pending[0].Message() != (orderPlaced{ID: 1}) {
		t.Errorf("the worker retried %#v instead of the message it received", pending[0].Message())
	}
	if RetryCount(pending[0]) != 1 {
		t.Errorf("RetryCount = %d, want 1", RetryCount(pending[0]))
	}
	for _, stamp := range pending[0].Stamps() {
		if _, internal := stamp.(deliveryStamp); internal {
			t.Error("the worker's internal delivery stamp leaked into the retry copy")
		}
	}
}
