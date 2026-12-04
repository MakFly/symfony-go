package messenger

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewTransportFromDSNErrors(t *testing.T) {
	serializer := NewJSONSerializer(newTestRegistry(t))
	bus := NewBus()

	tests := []struct {
		name string
		dsn  string
		opts TransportOptions
		want string
	}{
		{"not a DSN", "garbage", TransportOptions{}, "invalid transport DSN"},
		{"empty", "", TransportOptions{}, "invalid transport DSN"},
		{"unknown scheme", "amqp://guest:s3cret@localhost/%2f", TransportOptions{}, `"amqp" DSN scheme`},
		{"sync without bus", "sync://", TransportOptions{}, "TransportOptions.Bus"},
		{"sync with options", "sync://?x=1", TransportOptions{Bus: bus}, `unknown sync:// DSN option "x"`},
		{"file without serializer", "file:///tmp/spool", TransportOptions{}, "TransportOptions.Serializer"},
		{"file without directory", "file://", TransportOptions{Serializer: serializer}, "needs a directory"},
		{"file with unknown option", "file:///tmp/spool?visibilty_timeout=5", TransportOptions{Serializer: serializer}, `unknown file:// DSN option "visibilty_timeout"`},
		{"file with invalid timeout", "file:///tmp/spool?visibility_timeout=soon", TransportOptions{Serializer: serializer}, "visibility_timeout"},
		{"file with zero timeout", "file:///tmp/spool?visibility_timeout=0", TransportOptions{Serializer: serializer}, "visibility_timeout"},
		{"file with negative timeout", "file:///tmp/spool?visibility_timeout=-5m", TransportOptions{Serializer: serializer}, "visibility_timeout"},
		{"file with badly escaped path", "file:///tmp/%zz", TransportOptions{Serializer: serializer}, "invalid file:// DSN path"},
		{"in-memory serialize without serializer", "in-memory://?serialize=true", TransportOptions{}, "TransportOptions.Serializer"},
		{"in-memory with invalid boolean", "in-memory://?serialize=maybe", TransportOptions{}, "not a boolean"},
		{"in-memory with unknown option", "in-memory://?foo=1", TransportOptions{}, `unknown in-memory:// DSN option "foo"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transport, err := NewTransportFromDSN(tt.dsn, tt.opts)
			if err == nil {
				t.Fatalf("got transport %T, want an error", transport)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error %q leaks the DSN credentials", err)
			}
		})
	}
}

func TestNewTransportFromDSN(t *testing.T) {
	serializer := NewJSONSerializer(newTestRegistry(t))
	clock := newClock()

	t.Run("in-memory", func(t *testing.T) {
		transport, err := NewTransportFromDSN("in-memory://", TransportOptions{Clock: clock})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := transport.(*InMemoryTransport); !ok {
			t.Errorf("got %T", transport)
		}
	})

	t.Run("in-memory serialize", func(t *testing.T) {
		transport, err := NewTransportFromDSN("in-memory://?serialize=true", TransportOptions{Serializer: serializer})
		if err != nil {
			t.Fatal(err)
		}
		// The serializer is used: an unregistered type is refused.
		if _, err := transport.Send(context.Background(), NewEnvelope(struct{}{})); !errors.Is(err, ErrUnregisteredMessage) {
			t.Errorf("err = %v, want ErrUnregisteredMessage", err)
		}
	})

	t.Run("file", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "spool with space")
		dsn := "file://" + strings.ReplaceAll(dir, " ", "%20") + "?visibility_timeout=90"
		transport, err := NewTransportFromDSN(dsn, TransportOptions{Serializer: serializer, Clock: clock})
		if err != nil {
			t.Fatal(err)
		}
		file, ok := transport.(*FileTransport)
		if !ok {
			t.Fatalf("got %T", transport)
		}
		if file.Dir() != dir {
			t.Errorf("Dir = %q, want %q", file.Dir(), dir)
		}
		if file.visibility != 90*time.Second {
			t.Errorf("visibility = %v, want 90s", file.visibility)
		}
		if file.clock != Clock(clock) {
			t.Error("the clock option was not passed on")
		}
	})

	t.Run("file with a Go duration", func(t *testing.T) {
		transport, err := NewTransportFromDSN("file://relative/spool?visibility_timeout=15m", TransportOptions{Serializer: serializer})
		if err != nil {
			t.Fatal(err)
		}
		file := transport.(*FileTransport)
		if file.visibility != 15*time.Minute {
			t.Errorf("visibility = %v", file.visibility)
		}
		if !filepath.IsAbs(file.Dir()) || !strings.HasSuffix(filepath.ToSlash(file.Dir()), "relative/spool") {
			t.Errorf("Dir = %q, want the relative path made absolute", file.Dir())
		}
	})

	t.Run("custom factory wins", func(t *testing.T) {
		custom := NewInMemoryTransport()
		transport, err := NewTransportFromDSN("file:///ignored", TransportOptions{}, nil, stubFactory{prefix: "file://", transport: custom})
		if err != nil || transport != Transport(custom) {
			t.Errorf("got %v, %v; want the custom factory's transport", transport, err)
		}
		transport, err = NewTransportFromDSN("in-memory://", TransportOptions{}, stubFactory{prefix: "redis://", transport: custom})
		if err != nil || transport == Transport(custom) {
			t.Errorf("got %v, %v; want the built-in factory", transport, err)
		}
	})
}

type stubFactory struct {
	prefix    string
	transport Transport
}

func (f stubFactory) Supports(dsn string) bool { return strings.HasPrefix(dsn, f.prefix) }

func (f stubFactory) Create(string, TransportOptions) (Transport, error) { return f.transport, nil }

func TestInMemoryTransportUnhappyPaths(t *testing.T) {
	ctx := context.Background()
	transport := NewInMemoryTransport()

	t.Run("ack of an envelope it never saw", func(t *testing.T) {
		if err := transport.Ack(ctx, NewEnvelope(orderPlaced{})); !errors.Is(err, ErrMessageNotFound) {
			t.Errorf("err = %v, want ErrMessageNotFound", err)
		}
		if err := transport.Reject(ctx, NewEnvelope(orderPlaced{}, TransportMessageIDStamp{ID: "999"})); !errors.Is(err, ErrMessageNotFound) {
			t.Errorf("err = %v, want ErrMessageNotFound", err)
		}
	})

	t.Run("double ack", func(t *testing.T) {
		sent, err := transport.Send(ctx, NewEnvelope(orderPlaced{}))
		if err != nil {
			t.Fatal(err)
		}
		if err := transport.Ack(ctx, sent); err != nil {
			t.Fatal(err)
		}
		if err := transport.Ack(ctx, sent); !errors.Is(err, ErrMessageNotFound) {
			t.Errorf("second ack err = %v, want ErrMessageNotFound", err)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := transport.Send(cancelled, NewEnvelope(orderPlaced{})); !errors.Is(err, context.Canceled) {
			t.Errorf("Send err = %v", err)
		}
		if _, err := transport.Get(cancelled); !errors.Is(err, context.Canceled) {
			t.Errorf("Get err = %v", err)
		}
	})

	t.Run("serializing transport returns the caller's envelope", func(t *testing.T) {
		transport := NewInMemoryTransport(InMemorySerializer(NewJSONSerializer(newTestRegistry(t))))
		returned, err := transport.Send(ctx, NewEnvelope(orderPlaced{ID: 1}, SentStamp{SenderName: "async"}, BusNameStamp{BusName: "b"}))
		if err != nil {
			t.Fatal(err)
		}
		if !Has[SentStamp](returned) || !Has[TransportMessageIDStamp](returned) {
			t.Errorf("returned stamps = %#v, want the caller's stamps plus the id", returned.Stamps())
		}
		// What is stored went through the wire: process-local stamps are gone.
		stored := transport.Sent()[0]
		if Has[SentStamp](stored) || !Has[BusNameStamp](stored) || !Has[TransportMessageIDStamp](stored) {
			t.Errorf("stored stamps = %#v, want only what survives serialization", stored.Stamps())
		}
		if err := transport.Ack(ctx, returned); err != nil {
			t.Errorf("the returned envelope must identify the message: %v", err)
		}
	})

	t.Run("raw payloads", func(t *testing.T) {
		transport := NewInMemoryTransport(InMemorySerializer(NewJSONSerializer(newTestRegistry(t))))
		if err := transport.SendRaw(ctx, []byte("garbage"), "malformed envelope"); err != nil {
			t.Fatal(err)
		}
		if err := transport.SendRaw(ctx, []byte(`{"type":"order_placed","message":{"id":3}}`), "was unknown at the time"); err != nil {
			t.Fatal(err)
		}
		first, err := transport.Get(ctx)
		if err != nil || len(first) != 1 {
			t.Fatalf("Get = %v, %v", first, err)
		}
		undecodable, ok := first[0].Message().(UndecodableMessage)
		var decodingErr *MessageDecodingFailedError
		if !ok || string(undecodable.Payload) != "garbage" || !errors.As(undecodable.Err, &decodingErr) || !strings.Contains(undecodable.Err.Error(), "malformed envelope") {
			t.Errorf("message = %#v, want the raw payload and its reason", first[0].Message())
		}
		// A payload the serializer can decode by now comes back as a message.
		second, err := transport.Get(ctx)
		if err != nil || len(second) != 1 || second[0].Message() != (orderPlaced{ID: 3}) {
			t.Errorf("Get = %v, %v; want the decoded message", second, err)
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if err := transport.SendRaw(cancelled, nil, ""); !errors.Is(err, context.Canceled) {
			t.Errorf("SendRaw err = %v", err)
		}
	})

	t.Run("serializer errors surface on send", func(t *testing.T) {
		transport := NewInMemoryTransport(InMemorySerializer(NewJSONSerializer(NewTypeRegistry())))
		if _, err := transport.Send(ctx, NewEnvelope(orderPlaced{})); !errors.Is(err, ErrUnregisteredMessage) {
			t.Errorf("err = %v, want ErrUnregisteredMessage", err)
		}
		if len(transport.Sent()) != 0 {
			t.Error("a message that could not be encoded was queued")
		}
	})
}

func TestInMemoryTransport(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	transport := NewInMemoryTransport(InMemoryClock(clock))

	send := func(id int, stamps ...Stamp) {
		t.Helper()
		if _, err := transport.Send(ctx, NewEnvelope(orderPlaced{ID: id}, stamps...)); err != nil {
			t.Fatal(err)
		}
	}
	get := func() (Envelope, bool) {
		t.Helper()
		envelopes, err := transport.Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(envelopes) == 0 {
			return Envelope{}, false
		}
		if len(envelopes) != 1 {
			t.Fatalf("Get returned %d envelopes, want at most one", len(envelopes))
		}
		return envelopes[0], true
	}
	wantID := func(want int) Envelope {
		t.Helper()
		env, ok := get()
		if !ok {
			t.Fatalf("no message, want order %d", want)
		}
		if got := env.Message().(orderPlaced).ID; got != want {
			t.Fatalf("got order %d, want %d", got, want)
		}
		return env
	}

	send(1, DelayStamp{Delay: 10 * time.Second})
	send(2)
	send(3, DelayStamp{Delay: 5 * time.Second})
	send(4, TransportMessageIDStamp{ID: "stale-id-from-another-transport"})

	if count, _ := transport.MessageCount(ctx); count != 2 {
		t.Errorf("MessageCount = %d, want the 2 messages that are due", count)
	}
	if got := len(transport.Pending()); got != 4 {
		t.Errorf("Pending = %d, want 4", got)
	}

	second := wantID(2)
	fourth := wantID(4)
	if id, _ := Last[TransportMessageIDStamp](fourth); id.ID == "stale-id-from-another-transport" || len(All[TransportMessageIDStamp](fourth)) != 1 {
		t.Errorf("the transport must replace a foreign id stamp, got %v", All[TransportMessageIDStamp](fourth))
	}
	if _, ok := get(); ok {
		t.Fatal("a delayed message was delivered before it was due")
	}

	clock.Advance(5 * time.Second)
	third := wantID(3)
	if _, ok := get(); ok {
		t.Fatal("a delayed message was delivered before it was due")
	}
	clock.Advance(5 * time.Second)
	first := wantID(1)

	// A received message is reserved: it is not delivered twice.
	if _, ok := get(); ok {
		t.Fatal("a message in flight was delivered again")
	}

	for _, env := range []Envelope{second, third} {
		if err := transport.Ack(ctx, env); err != nil {
			t.Fatal(err)
		}
	}
	for _, env := range []Envelope{fourth, first} {
		if err := transport.Reject(ctx, env); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(transport.Sent()); got != 4 {
		t.Errorf("Sent = %d, want 4", got)
	}
	if got := len(transport.Acknowledged()); got != 2 {
		t.Errorf("Acknowledged = %d, want 2", got)
	}
	if got := len(transport.Rejected()); got != 2 {
		t.Errorf("Rejected = %d, want 2", got)
	}

	transport.Reset()
	if len(transport.Sent())+len(transport.Acknowledged())+len(transport.Rejected())+len(transport.Pending()) != 0 {
		t.Error("Reset left something behind")
	}
}
