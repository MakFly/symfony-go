package messenger

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestRoutingTransportsFor(t *testing.T) {
	routing := NewRouting()
	Route[orderPlaced](routing, "async")
	Route[orderPlaced](routing, "audit", "async")
	Route[domainEvent](routing, "events")
	Route[userRegistered](routing, "async")

	tests := []struct {
		name    string
		message any
		want    []string
	}{
		{"exact type, routes merged without duplicates", orderPlaced{}, []string{"async", "audit"}},
		{"exact type before interface", userRegistered{}, []string{"async", "events"}},
		{"pointer is another type", &orderPlaced{}, nil},
		{"no route", sendEmail{}, nil},
		{"nil message", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := routing.TransportsFor(tt.message); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("TransportsFor = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("default is a fallback only", func(t *testing.T) {
		routing.Default("catch-all")
		if got := routing.TransportsFor(sendEmail{}); !reflect.DeepEqual(got, []string{"catch-all"}) {
			t.Errorf("unrouted message = %v, want the default", got)
		}
		if got := routing.TransportsFor(orderPlaced{}); !reflect.DeepEqual(got, []string{"async", "audit"}) {
			t.Errorf("routed message = %v, the default must not be added", got)
		}
	})

	if got := (*Routing)(nil).TransportsFor(orderPlaced{}); got != nil {
		t.Errorf("nil routing = %v, want nothing", got)
	}
}

func newSendingBus(routing *Routing, senders SenderLocator, handled *[]any) *MessageBus {
	handlers := NewHandlerRegistry()
	Handle(handlers, func(_ context.Context, m any) error {
		*handled = append(*handled, m)
		return nil
	})
	return NewBus(SendMessageMiddleware(routing, senders), HandleMessageMiddleware(handlers))
}

func TestSendMiddlewareUnknownTransportSendsNothing(t *testing.T) {
	routing := NewRouting()
	Route[orderPlaced](routing, "async", "missing")
	async := NewInMemoryTransport()
	var handled []any
	bus := newSendingBus(routing, SenderMap{"async": async, "nil": nil}, &handled)

	_, err := bus.Dispatch(context.Background(), orderPlaced{})
	var unknown *UnknownTransportError
	if !errors.As(err, &unknown) || unknown.TransportName != "missing" {
		t.Fatalf("err = %v, want *UnknownTransportError for missing", err)
	}
	if len(async.Sent()) != 0 {
		t.Error("the message was sent to the first transport although the second is unknown")
	}
	if len(handled) != 0 {
		t.Error("the message was handled locally")
	}

	_, err = bus.Dispatch(context.Background(), orderPlaced{}, TransportNamesStamp{Names: []string{"nil"}})
	if !errors.As(err, &unknown) {
		t.Errorf("a nil sender in the map must be unknown, err = %v", err)
	}
}

func TestSendMiddlewarePartialFailureIsReported(t *testing.T) {
	routing := NewRouting()
	Route[orderPlaced](routing, "first", "broken", "last")
	first, last := NewInMemoryTransport(), NewInMemoryTransport()
	var handled []any
	bus := newSendingBus(routing, SenderMap{"first": first, "broken": failingSender{err: errBoom}, "last": last}, &handled)

	_, err := bus.Dispatch(context.Background(), orderPlaced{})
	var sendErr *SendFailedError
	if !errors.As(err, &sendErr) {
		t.Fatalf("err = %v, want *SendFailedError", err)
	}
	if sendErr.TransportName != "broken" || !reflect.DeepEqual(sendErr.AlreadySent, []string{"first"}) || !errors.Is(err, errBoom) {
		t.Errorf("error = %+v", sendErr)
	}
	if !strings.Contains(err.Error(), "already sent to first") {
		t.Errorf("error %q does not say what was already sent", err)
	}
	if len(first.Sent()) != 1 || len(last.Sent()) != 0 {
		t.Errorf("sent: first=%d last=%d, want 1 and 0", len(first.Sent()), len(last.Sent()))
	}
	if len(handled) != 0 {
		t.Error("the message was handled locally")
	}
}

func TestSendMiddleware(t *testing.T) {
	routing := NewRouting()
	Route[orderPlaced](routing, "async")
	async, other := NewInMemoryTransport(), NewInMemoryTransport()
	var handled []any
	bus := newSendingBus(routing, SenderMap{"async": async, "other": other}, &handled)

	t.Run("routed message is sent and not handled", func(t *testing.T) {
		env, err := bus.Dispatch(context.Background(), orderPlaced{ID: 1})
		if err != nil {
			t.Fatal(err)
		}
		if sent, _ := Last[SentStamp](env); sent.SenderName != "async" {
			t.Errorf("SentStamp = %+v", sent)
		}
		if !Has[TransportMessageIDStamp](env) {
			t.Error("the envelope returned by the transport was dropped")
		}
		if len(async.Sent()) != 1 || len(handled) != 0 {
			t.Errorf("sent=%d handled=%d, want 1 and 0", len(async.Sent()), len(handled))
		}
	})

	t.Run("unrouted message is handled", func(t *testing.T) {
		handled = nil
		env, err := bus.Dispatch(context.Background(), sendEmail{})
		if err != nil {
			t.Fatal(err)
		}
		if len(handled) != 1 || Has[SentStamp](env) {
			t.Errorf("handled=%d stamps=%v", len(handled), env.Stamps())
		}
	})

	t.Run("received message is not sent again", func(t *testing.T) {
		handled = nil
		before := len(async.Sent())
		if _, err := bus.Dispatch(context.Background(), orderPlaced{}, ReceivedStamp{TransportName: "async"}); err != nil {
			t.Fatal(err)
		}
		if len(async.Sent()) != before || len(handled) != 1 {
			t.Errorf("sent=%d handled=%d, want it handled and not sent", len(async.Sent())-before, len(handled))
		}
	})

	t.Run("TransportNamesStamp overrides the routing", func(t *testing.T) {
		before := len(async.Sent())
		if _, err := bus.Dispatch(context.Background(), orderPlaced{}, TransportNamesStamp{Names: []string{"other", "other"}}); err != nil {
			t.Fatal(err)
		}
		if len(async.Sent()) != before || len(other.Sent()) != 1 {
			t.Errorf("async=%d other=%d, want 0 and 1", len(async.Sent())-before, len(other.Sent()))
		}
	})

	t.Run("empty TransportNamesStamp handles synchronously", func(t *testing.T) {
		handled = nil
		before := len(async.Sent())
		if _, err := bus.Dispatch(context.Background(), orderPlaced{}, TransportNamesStamp{}); err != nil {
			t.Fatal(err)
		}
		if len(async.Sent()) != before || len(handled) != 1 {
			t.Error("want the message handled and not sent")
		}
	})
}

func TestSyncTransportHandlesImmediately(t *testing.T) {
	handlers := NewHandlerRegistry()
	var from string
	HandleResult(handlers, func(context.Context, orderPlaced) (int, error) { return 7, nil })
	Handle(handlers, func(context.Context, sendEmail) error { return errBoom })

	routing := NewRouting()
	routing.Default("sync")
	var bus *MessageBus
	sync, err := NewTransportFromDSN("sync://", TransportOptions{
		Name: "sync",
		Bus: BusFunc(func(ctx context.Context, message any, stamps ...Stamp) (Envelope, error) {
			return bus.Dispatch(ctx, message, stamps...)
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	spy := MiddlewareFunc(func(ctx context.Context, env Envelope, next Next) (Envelope, error) {
		if received, ok := Last[ReceivedStamp](env); ok {
			from = received.TransportName
		}
		return next(ctx, env)
	})
	bus = NewBus(SendMessageMiddleware(routing, SenderMap{"sync": sync}), spy, HandleMessageMiddleware(handlers))

	env, err := bus.Dispatch(context.Background(), orderPlaced{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Result[int](env); err != nil || got != 7 {
		t.Errorf("Result = %d, %v; the sync transport must return the handled envelope", got, err)
	}
	if from != "sync" {
		t.Errorf("handled with ReceivedStamp from %q, want sync", from)
	}

	if _, err := bus.Dispatch(context.Background(), sendEmail{}); !errors.Is(err, errBoom) {
		t.Errorf("err = %v, want the handler error to reach the dispatcher", err)
	}

	if _, err := sync.Get(context.Background()); !errors.Is(err, ErrSyncTransportReceive) {
		t.Errorf("Get err = %v, want ErrSyncTransportReceive", err)
	}
	if err := sync.Ack(context.Background(), env); !errors.Is(err, ErrSyncTransportReceive) {
		t.Errorf("Ack err = %v", err)
	}
	if err := sync.Reject(context.Background(), env); !errors.Is(err, ErrSyncTransportReceive) {
		t.Errorf("Reject err = %v", err)
	}
}

func TestSenderLocatorFuncAndErrors(t *testing.T) {
	routing := NewRouting()
	Route[orderPlaced](routing, "lazy")
	transport := NewInMemoryTransport()
	locator := SenderLocatorFunc(func(name string) (Sender, bool) {
		if name == "lazy" {
			return transport, true
		}
		return nil, false
	})
	var handled []any
	if _, err := newSendingBus(routing, locator, &handled).Dispatch(context.Background(), orderPlaced{}); err != nil {
		t.Fatal(err)
	}
	if len(transport.Sent()) != 1 {
		t.Error("the message was not sent through the SenderLocatorFunc")
	}

	// A nil locator knows no transport.
	_, err := newSendingBus(routing, nil, &handled).Dispatch(context.Background(), orderPlaced{})
	if err == nil || !strings.Contains(err.Error(), `transport "lazy"`) || !strings.Contains(err.Error(), "messenger.orderPlaced") {
		t.Errorf("err = %v, want it to name the transport and the message", err)
	}

	plain := &SendFailedError{TransportName: "async", Err: errBoom}
	if got := plain.Error(); !strings.Contains(got, `"async"`) || strings.Contains(got, "already sent") {
		t.Errorf("error = %q", got)
	}
	if _, err := NewSyncTransport(nil).Send(context.Background(), NewEnvelope(orderPlaced{})); err == nil {
		t.Error("a sync transport without bus must fail")
	}
}

func TestRouteRegistrationMistakesPanic(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("want a panic for a nil *Routing")
		}
	}()
	Route[orderPlaced](nil, "async")
}
