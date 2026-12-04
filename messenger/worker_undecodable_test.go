package messenger

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type legacyRefund struct {
	Ref string `json:"ref"`
}

// A message this build cannot decode is parked raw in the failure transport.
// Once a build that knows its type replays it from there, it is handled as
// on the transport it came from: the handlers restricted to that transport
// run, instead of being skipped while the message is acknowledged.
func TestWorkerUndecodableMessageReplayedFromFailureTransportKeepsItsOrigin(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	asyncDir, failedDir := t.TempDir(), t.TempDir()

	newer := newTestRegistry(t)
	mustRegister(t, RegisterMessage[legacyRefund](newer, "legacy_refund"))
	newSerializer, oldSerializer := NewJSONSerializer(newer), NewJSONSerializer(newTestRegistry(t))
	open := func(dir string, serializer Serializer) *FileTransport {
		transport, err := NewFileTransport(dir, serializer, FileClock(clock))
		if err != nil {
			t.Fatal(err)
		}
		return transport
	}
	if _, err := open(asyncDir, newSerializer).Send(ctx, NewEnvelope(legacyRefund{Ref: "r-1"})); err != nil {
		t.Fatal(err)
	}

	// The old build consumes "async": it cannot decode the message.
	old := NewWorker(map[string]Receiver{"async": open(asyncDir, oldSerializer)}, NewBus(HandleMessageMiddleware(NewHandlerRegistry())),
		WithClock(clock), WithLogger(discardLogger()), WithStopWhenEmpty(), WithFailureTransport(open(failedDir, oldSerializer)))
	if err := old.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := listDir(t, filepath.Join(failedDir, fileQueueDir)); len(got) != 1 {
		t.Fatalf("failure spool = %v, want the parked message", got)
	}

	// The new build retries the failure transport (messenger:failed:retry).
	var ran []string
	handlers := NewHandlerRegistry()
	Handle(handlers, func(context.Context, legacyRefund) error {
		ran = append(ran, "audit")
		return nil
	}, HandlerName("audit"))
	Handle(handlers, func(context.Context, legacyRefund) error {
		ran = append(ran, "refund")
		return nil
	}, HandlerName("refund"), FromTransport("async"))
	failed := open(failedDir, newSerializer)
	var failures []failureRecord
	retry := NewWorker(map[string]Receiver{"failed": failed}, NewBus(HandleMessageMiddleware(handlers)),
		WithClock(clock), WithLogger(discardLogger()), WithFailureTransport(failed), WithLimit(1), recordFailures(&failures))
	if err := retry.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ran, []string{"audit", "refund"}) {
		t.Errorf("handlers run = %v, want audit and refund: the handler restricted to async was skipped", ran)
	}
	if len(failures) != 0 {
		t.Errorf("the replay failed: %v", failures[0].err)
	}
	if got := listDir(t, filepath.Join(failedDir, fileQueueDir)); len(got) != 0 {
		t.Errorf("failure spool = %v, want nothing", got)
	}
}

func TestInMemoryTransportSendRawMessageKeepsTheOrigin(t *testing.T) {
	ctx := context.Background()
	serializer := NewJSONSerializer(newTestRegistry(t))
	decodable, err := serializer.Encode(NewEnvelope(orderPlaced{ID: 1}))
	if err != nil {
		t.Fatal(err)
	}
	failed := NewInMemoryTransport(InMemorySerializer(serializer))
	for _, payload := range [][]byte{decodable, []byte("garbage")} {
		if err := failed.SendRawMessage(ctx, RawMessage{Payload: payload, Reason: "r", OriginalReceiverName: "async"}); err != nil {
			t.Fatal(err)
		}
	}
	// A plain SendRaw carries no origin.
	if err := failed.SendRaw(ctx, []byte("garbage"), "r"); err != nil {
		t.Fatal(err)
	}
	pending := failed.Pending()
	if len(pending) != 3 {
		t.Fatalf("pending = %d", len(pending))
	}
	if pending[0].Message() != (orderPlaced{ID: 1}) {
		t.Errorf("message = %#v", pending[0].Message())
	}
	if _, ok := pending[1].Message().(UndecodableMessage); !ok {
		t.Errorf("message = %#v", pending[1].Message())
	}
	for i, want := range []string{"async", "async", ""} {
		origin, _ := Last[SentToFailureTransportStamp](pending[i])
		if origin.OriginalReceiverName != want {
			t.Errorf("message %d: origin = %q, want %q", i, origin.OriginalReceiverName, want)
		}
	}
}

// A message that cannot be decoded, in a failure transport consumed with
// itself as failure transport (messenger:consume failed), must not be
// rewritten and received again without pause: that starves every other
// receiver of the worker. It must not be lost either.
func TestWorkerDoesNotSpinOnAnUndecodableMessageOfItsOwnFailureTransport(t *testing.T) {
	tests := []struct {
		name       string
		opts       []WorkerOption
		wantCycles int // the most receptions of the undecodable message
	}{
		{"until empty", []WorkerOption{WithStopWhenEmpty()}, 2},
		// A long-running worker sees it once per idle pause, even when
		// asked to poll without pause.
		{"for ten seconds", []WorkerOption{WithTimeLimit(10 * time.Second)}, 12},
		{"for ten seconds without pause", []WorkerOption{WithTimeLimit(10 * time.Second), WithSleep(0)}, 12},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			clock := newClock()
			serializer := NewJSONSerializer(newTestRegistry(t))
			open := func() *FileTransport {
				transport, err := NewFileTransport(t.TempDir(), serializer, FileClock(clock))
				if err != nil {
					t.Fatal(err)
				}
				return transport
			}
			failed, async := open(), open()
			if err := failed.SendRaw(ctx, []byte("garbage"), "corrupted"); err != nil {
				t.Fatal(err)
			}
			for id := 1; id <= 3; id++ {
				if _, err := async.Send(ctx, NewEnvelope(orderPlaced{ID: id})); err != nil {
					t.Fatal(err)
				}
			}
			var handled []int
			handlers := NewHandlerRegistry()
			Handle(handlers, func(_ context.Context, m orderPlaced) error {
				handled = append(handled, m.ID)
				return nil
			})

			cycles := 0
			var worker *Worker
			opts := append([]WorkerOption{
				WithClock(clock), WithLogger(discardLogger()),
				WithReceiverOrder("failed", "async"), WithFailureTransport(failed),
				OnMessageReceived(func(_ context.Context, env Envelope) {
					if _, ok := env.Message().(UndecodableMessage); ok {
						cycles++
					}
					if cycles >= 100 {
						worker.Stop() // the safety net of a test that would spin forever
					}
				}),
			}, tt.opts...)
			worker = NewWorker(map[string]Receiver{"failed": failed, "async": async}, NewBus(HandleMessageMiddleware(handlers)), opts...)
			if err := worker.Run(ctx); err != nil {
				t.Fatal(err)
			}

			if cycles > tt.wantCycles {
				t.Errorf("the undecodable message was received %d times, want at most %d", cycles, tt.wantCycles)
			}
			if !reflect.DeepEqual(handled, []int{1, 2, 3}) {
				t.Errorf("handled = %v, want the messages of the other receiver", handled)
			}
			// Not lost: still in the failure transport, as it was.
			for _, sub := range []string{fileQueueDir, fileProcessingDir} {
				if got := listDir(t, filepath.Join(failed.Dir(), sub)); sub == fileQueueDir && len(got) != 1 || sub == fileProcessingDir && len(got) != 0 {
					t.Errorf("failure spool %s = %v, want the message waiting in the queue", sub, got)
				}
			}
			envelopes, err := failed.Get(ctx)
			if err != nil || len(envelopes) != 1 {
				t.Fatalf("Get = %v, %v", envelopes, err)
			}
			if undecodable, ok := envelopes[0].Message().(UndecodableMessage); !ok || string(undecodable.Payload) != "garbage" {
				t.Errorf("parked message = %#v", envelopes[0].Message())
			}
		})
	}
}
