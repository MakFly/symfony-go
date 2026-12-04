package messenger

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func tracingMiddleware(name string, trace *[]string) Middleware {
	return MiddlewareFunc(func(ctx context.Context, env Envelope, next Next) (Envelope, error) {
		*trace = append(*trace, name+":before")
		env, err := next(ctx, env)
		*trace = append(*trace, name+":after")
		return env, err
	})
}

func TestBusRejectsNilMessage(t *testing.T) {
	called := false
	bus := NewBus(MiddlewareFunc(func(ctx context.Context, env Envelope, next Next) (Envelope, error) {
		called = true
		return next(ctx, env)
	}))
	for name, message := range map[string]any{"nil": nil, "empty envelope": Envelope{}} {
		t.Run(name, func(t *testing.T) {
			if _, err := bus.Dispatch(context.Background(), message); !errors.Is(err, ErrNilMessage) {
				t.Errorf("err = %v, want ErrNilMessage", err)
			}
		})
	}
	if called {
		t.Error("a nil message reached the middleware")
	}
}

func TestBusRunsMiddlewareInOrder(t *testing.T) {
	var trace []string
	bus := NewBus(tracingMiddleware("a", &trace), nil, tracingMiddleware("b", &trace))

	env, err := bus.Dispatch(context.Background(), orderPlaced{ID: 1}, BusNameStamp{BusName: "x"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a:before", "b:before", "b:after", "a:after"}
	if !reflect.DeepEqual(trace, want) {
		t.Errorf("trace = %v, want %v", trace, want)
	}
	if _, ok := Last[BusNameStamp](env); !ok {
		t.Error("the stamps given to Dispatch are missing")
	}
}

func TestBusMiddlewareCanStopTheStack(t *testing.T) {
	var trace []string
	stop := MiddlewareFunc(func(_ context.Context, env Envelope, _ Next) (Envelope, error) {
		return env, errBoom
	})
	bus := NewBus(stop, tracingMiddleware("never", &trace))
	if _, err := bus.Dispatch(context.Background(), orderPlaced{}); !errors.Is(err, errBoom) {
		t.Errorf("err = %v, want errBoom", err)
	}
	if len(trace) != 0 {
		t.Errorf("the stack continued: %v", trace)
	}
}

func TestBusAcceptsAnEnvelope(t *testing.T) {
	bus := NewBus()
	in := NewEnvelope(orderPlaced{ID: 3}, DelayStamp{})
	out, err := bus.Dispatch(context.Background(), in, SentStamp{SenderName: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out.Message().(orderPlaced); !ok {
		t.Fatalf("the envelope was nested: message is %T", out.Message())
	}
	if len(out.Stamps()) != 2 {
		t.Errorf("stamps = %v, want the original one and the added one", out.Stamps())
	}
}

func TestAddBusNameStampMiddleware(t *testing.T) {
	bus := NewBus(AddBusNameStampMiddleware("command.bus"))

	env, err := bus.Dispatch(context.Background(), orderPlaced{})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := Last[BusNameStamp](env); got.BusName != "command.bus" {
		t.Errorf("BusName = %q", got.BusName)
	}

	// A redelivered message keeps the bus it was first dispatched on.
	env, _ = bus.Dispatch(context.Background(), orderPlaced{}, BusNameStamp{BusName: "event.bus"})
	if got := All[BusNameStamp](env); len(got) != 1 || got[0].BusName != "event.bus" {
		t.Errorf("stamps = %v, want the original bus name only", got)
	}
}

func TestRoutableBus(t *testing.T) {
	record := func(name string, seen *[]string) Bus {
		return BusFunc(func(_ context.Context, message any, stamps ...Stamp) (Envelope, error) {
			*seen = append(*seen, name)
			return NewEnvelope(message, stamps...), nil
		})
	}
	var seen []string
	bus := NewRoutableBus(record("fallback", &seen), map[string]Bus{"events": record("events", &seen)})

	if _, err := bus.Dispatch(context.Background(), orderPlaced{}, BusNameStamp{BusName: "events"}); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Dispatch(context.Background(), orderPlaced{}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seen, []string{"events", "fallback"}) {
		t.Errorf("dispatched on %v", seen)
	}

	t.Run("unknown bus", func(t *testing.T) {
		_, err := bus.Dispatch(context.Background(), orderPlaced{}, BusNameStamp{BusName: "gone"})
		if err == nil || !strings.Contains(err.Error(), `"gone"`) {
			t.Errorf("err = %v, want an error naming the bus", err)
		}
	})
	t.Run("no fallback", func(t *testing.T) {
		_, err := NewRoutableBus(nil, nil).Dispatch(context.Background(), orderPlaced{})
		if err == nil {
			t.Error("want an error without BusNameStamp and without fallback")
		}
	})
}
