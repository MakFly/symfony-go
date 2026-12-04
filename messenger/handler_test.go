package messenger

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func newHandlingBus(handlers *HandlerRegistry, opts ...HandleMessageOption) *MessageBus {
	return NewBus(HandleMessageMiddleware(handlers, opts...))
}

func TestHandleMessageNoHandler(t *testing.T) {
	handlers := NewHandlerRegistry()
	Handle(handlers, func(context.Context, orderPlaced) error { return nil })

	tests := []struct {
		name     string
		message  any
		wantHint string
	}{
		{"unknown type", sendEmail{}, ""},
		{"pointer instead of value", &orderPlaced{}, "dispatch a value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := newHandlingBus(handlers).Dispatch(context.Background(), tt.message)
			var noHandler *NoHandlerError
			if !errors.As(err, &noHandler) {
				t.Fatalf("err = %v, want *NoHandlerError", err)
			}
			if !strings.Contains(noHandler.Hint, tt.wantHint) || (tt.wantHint == "" && noHandler.Hint != "") {
				t.Errorf("hint = %q, want it to contain %q", noHandler.Hint, tt.wantHint)
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("%T", tt.message)) {
				t.Errorf("error %q does not name the message type", err)
			}
		})
	}

	t.Run("value instead of pointer", func(t *testing.T) {
		handlers := NewHandlerRegistry()
		Handle(handlers, func(context.Context, *orderPlaced) error { return nil })
		_, err := newHandlingBus(handlers).Dispatch(context.Background(), orderPlaced{})
		var noHandler *NoHandlerError
		if !errors.As(err, &noHandler) || !strings.Contains(noHandler.Hint, "dispatch a pointer") {
			t.Errorf("err = %v, want a hint about the pointer", err)
		}
	})

	t.Run("allowed", func(t *testing.T) {
		env, err := newHandlingBus(handlers, AllowNoHandlers()).Dispatch(context.Background(), sendEmail{})
		if err != nil {
			t.Fatalf("err = %v, want nil with AllowNoHandlers", err)
		}
		if Has[HandledStamp](env) {
			t.Error("an unhandled message carries a HandledStamp")
		}
	})
}

func TestHandleMessageCollectsFailuresAndKeepsRunning(t *testing.T) {
	handlers := NewHandlerRegistry()
	var ran []string
	errFirst := errors.New("first failed")
	Handle(handlers, func(context.Context, orderPlaced) error {
		ran = append(ran, "first")
		return errFirst
	}, HandlerName("first"))
	Handle(handlers, func(context.Context, orderPlaced) error {
		ran = append(ran, "second")
		return nil
	}, HandlerName("second"))
	Handle(handlers, func(context.Context, orderPlaced) error {
		ran = append(ran, "third")
		panic("third exploded")
	}, HandlerName("third"))

	env, err := newHandlingBus(handlers).Dispatch(context.Background(), orderPlaced{ID: 1})

	var failed *HandlerFailedError
	if !errors.As(err, &failed) {
		t.Fatalf("err = %v, want *HandlerFailedError", err)
	}
	if !reflect.DeepEqual(ran, []string{"first", "second", "third"}) {
		t.Errorf("handlers run = %v, want all three despite the failures", ran)
	}
	if len(failed.Failures) != 2 || failed.Failures[0].HandlerName != "first" || failed.Failures[1].HandlerName != "third" {
		t.Fatalf("failures = %+v", failed.Failures)
	}
	if !errors.Is(err, errFirst) {
		t.Error("errors.Is does not see through the HandlerFailedError")
	}
	var panicErr *PanicError
	if !errors.As(failed.Failures[1].Err, &panicErr) || panicErr.Value != "third exploded" || len(panicErr.Stack) == 0 {
		t.Errorf("the panic was not reported as a PanicError with a stack: %v", failed.Failures[1].Err)
	}
	for _, e := range []Envelope{env, failed.Envelope} {
		handled := All[HandledStamp](e)
		if len(handled) != 1 || handled[0].HandlerName != "second" {
			t.Errorf("handled stamps = %+v, want only the handler that succeeded", handled)
		}
	}
	for _, want := range []string{"first: first failed", "third: panic: third exploded"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestHandleMessageSkipsHandlersThatAlreadySucceeded(t *testing.T) {
	handlers := NewHandlerRegistry()
	calls := map[string]int{}
	fail := true
	Handle(handlers, func(context.Context, orderPlaced) error {
		calls["charge"]++
		return nil
	}, HandlerName("charge"))
	Handle(handlers, func(context.Context, orderPlaced) error {
		calls["notify"]++
		if fail {
			return errBoom
		}
		return nil
	}, HandlerName("notify"))
	bus := newHandlingBus(handlers)

	_, err := bus.Dispatch(context.Background(), orderPlaced{ID: 1})
	var failed *HandlerFailedError
	if !errors.As(err, &failed) {
		t.Fatalf("err = %v, want *HandlerFailedError", err)
	}

	// Redelivery of the envelope carried by the error.
	fail = false
	env, err := bus.Dispatch(context.Background(), failed.Envelope)
	if err != nil {
		t.Fatalf("redelivery failed: %v", err)
	}
	if calls["charge"] != 1 {
		t.Errorf("the handler that succeeded ran %d times, want 1", calls["charge"])
	}
	if calls["notify"] != 2 {
		t.Errorf("the handler that failed ran %d times, want 2", calls["notify"])
	}
	if got := len(All[HandledStamp](env)); got != 2 {
		t.Errorf("got %d HandledStamps, want 2", got)
	}

	// A fully handled message does not raise NoHandlerError when dispatched again.
	if _, err := bus.Dispatch(context.Background(), env); err != nil {
		t.Errorf("dispatching a fully handled envelope: %v", err)
	}
}

func TestHandleMessagePriorityAndRegistrationOrder(t *testing.T) {
	handlers := NewHandlerRegistry()
	var ran []string
	add := func(name string, opts ...HandlerOption) {
		Handle(handlers, func(context.Context, orderPlaced) error {
			ran = append(ran, name)
			return nil
		}, append(opts, HandlerName(name))...)
	}
	add("default-1")
	add("low", Priority(-5))
	add("high", Priority(10))
	add("default-2")

	if _, err := newHandlingBus(handlers).Dispatch(context.Background(), orderPlaced{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"high", "default-1", "default-2", "low"}
	if !reflect.DeepEqual(ran, want) {
		t.Errorf("order = %v, want %v", ran, want)
	}
}

func TestHandleMessageFromTransport(t *testing.T) {
	handlers := NewHandlerRegistry()
	var ran []string
	Handle(handlers, func(context.Context, orderPlaced) error {
		ran = append(ran, "async-only")
		return nil
	}, HandlerName("async-only"), FromTransport("async"))
	Handle(handlers, func(context.Context, orderPlaced) error {
		ran = append(ran, "any")
		return nil
	}, HandlerName("any"))
	bus := newHandlingBus(handlers)

	tests := []struct {
		name   string
		stamps []Stamp
		want   []string
	}{
		{"handled synchronously", nil, []string{"async-only", "any"}},
		{"received from its transport", []Stamp{ReceivedStamp{TransportName: "async"}}, []string{"async-only", "any"}},
		{"received from another transport", []Stamp{ReceivedStamp{TransportName: "other"}}, []string{"any"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ran = nil
			if _, err := bus.Dispatch(context.Background(), orderPlaced{}, tt.stamps...); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(ran, tt.want) {
				t.Errorf("ran = %v, want %v", ran, tt.want)
			}
		})
	}

	t.Run("only filtered handlers is no handler", func(t *testing.T) {
		handlers := NewHandlerRegistry()
		Handle(handlers, func(context.Context, orderPlaced) error { return nil }, FromTransport("async"))
		_, err := newHandlingBus(handlers).Dispatch(context.Background(), orderPlaced{}, ReceivedStamp{TransportName: "other"})
		var noHandler *NoHandlerError
		if !errors.As(err, &noHandler) {
			t.Errorf("err = %v, want *NoHandlerError", err)
		}
	})
}

func TestHandleByInterface(t *testing.T) {
	handlers := NewHandlerRegistry()
	var ran []string
	Handle(handlers, func(_ context.Context, e domainEvent) error {
		ran = append(ran, "event:"+e.EventName())
		return nil
	})
	Handle(handlers, func(_ context.Context, m any) error {
		ran = append(ran, fmt.Sprintf("any:%T", m))
		return nil
	})
	bus := newHandlingBus(handlers)

	if _, err := bus.Dispatch(context.Background(), userRegistered{}); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Dispatch(context.Background(), orderPlaced{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"event:user.registered", "any:messenger.userRegistered", "any:messenger.orderPlaced"}
	if !reflect.DeepEqual(ran, want) {
		t.Errorf("ran = %v, want %v", ran, want)
	}
}

func TestHandleResult(t *testing.T) {
	handlers := NewHandlerRegistry()
	HandleResult(handlers, func(_ context.Context, m orderPlaced) (string, error) {
		if m.ID == 0 {
			return "", errBoom
		}
		return fmt.Sprintf("order-%d", m.ID), nil
	}, HandlerName("namer"))
	bus := newHandlingBus(handlers)

	env, err := bus.Dispatch(context.Background(), orderPlaced{ID: 42})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Result[string](env)
	if err != nil || got != "order-42" {
		t.Errorf("Result = %q, %v", got, err)
	}

	t.Run("handler error", func(t *testing.T) {
		env, err := bus.Dispatch(context.Background(), orderPlaced{})
		if !errors.Is(err, errBoom) {
			t.Fatalf("err = %v, want errBoom", err)
		}
		if _, err := Result[string](env); err == nil {
			t.Error("Result of an unhandled envelope must fail")
		}
	})
	t.Run("wrong result type", func(t *testing.T) {
		if _, err := Result[int](env); err == nil || !strings.Contains(err.Error(), "namer") {
			t.Errorf("err = %v, want an error naming the handler", err)
		}
	})
	t.Run("several handlers", func(t *testing.T) {
		twice := env.With(HandledStamp{HandlerName: "other", Result: "x"})
		if _, err := Result[string](twice); err == nil {
			t.Error("Result must refuse an envelope handled twice")
		}
	})
}

func TestHandlerNames(t *testing.T) {
	handlers := NewHandlerRegistry()
	Handle(handlers, namedHandler)
	Handle(handlers, namedHandler)
	Handle(handlers, func(context.Context, sendEmail) error { return nil }, HandlerName("mailer"), Priority(3), FromTransport("async"))
	Handle(handlers, func(context.Context, sendEmail) error { return nil }, HandlerName("mailer"))

	infos := handlers.Handlers()
	if len(infos) != 4 {
		t.Fatalf("got %d handlers, want 4", len(infos))
	}
	if !strings.HasSuffix(infos[0].Name, "messenger.namedHandler") {
		t.Errorf("default name = %q, want the function name", infos[0].Name)
	}
	// Names must be unique, or a HandledStamp would skip the wrong handler.
	seen := map[string]bool{}
	for _, info := range infos {
		if seen[info.Name] {
			t.Errorf("duplicate handler name %q", info.Name)
		}
		seen[info.Name] = true
	}
	if infos[2] != (HandlerInfo{Name: "mailer", MessageType: "messenger.sendEmail", FromTransport: "async", Priority: 3}) {
		t.Errorf("info = %+v", infos[2])
	}
	if infos[3].Name != "mailer#2" {
		t.Errorf("second handler with the same name = %q, want mailer#2", infos[3].Name)
	}
}

func namedHandler(context.Context, orderPlaced) error { return nil }

func TestHandleRegistrationMistakesPanic(t *testing.T) {
	tests := map[string]func(){
		"nil handler":        func() { Handle[orderPlaced](NewHandlerRegistry(), nil) },
		"nil result handler": func() { HandleResult[orderPlaced, int](NewHandlerRegistry(), nil) },
		"nil registry":       func() { Handle(nil, namedHandler) },
	}
	for name, register := range tests {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("want a panic for a wiring mistake")
				}
			}()
			register()
		})
	}
}

func TestHandlerRegistryIsSafeForConcurrentUse(t *testing.T) {
	handlers := NewHandlerRegistry()
	Handle(handlers, namedHandler)
	bus := newHandlingBus(handlers)

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			Handle(handlers, func(context.Context, sendEmail) error { return nil }, HandlerName(fmt.Sprintf("h%d", i)))
		}()
		go func() {
			defer wg.Done()
			if _, err := bus.Dispatch(context.Background(), orderPlaced{ID: i}); err != nil {
				t.Errorf("dispatch: %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestIsAnonymousFuncName(t *testing.T) {
	tests := map[string]bool{
		"github.com/acme/app/mail.SendWelcome":         false,
		"github.com/acme/app/mail.(*Mailer).Handle":    false,
		"github.com/acme/app/mail.Mailer.Handle":       false,
		"github.com/acme/app.Register.func1":           true,
		"github.com/acme/app.Register.func2.1":         true,
		"github.com/acme/app.(*Kernel).boot.func3":     true,
		"github.com/acme/app.init.func1":               true,
		"github.com/acme/app.glob..func1":              true,
		"github.com/acme/app.Register[...].func1":      true,
		"github.com/acme/app.function":                 false,
		"github.com/acme/app.Register.funcy":           false,
		"github.com/acme/v2.Handle":                    false,
		"":                                             false,
		"func":                                         false,
		"github.com/acme/app.Outer.func1.Inner":        false,
		"github.com/acme/app.Outer.func12.3.4":         true,
		"github.com/acme/app.(*T).Method.func1.gowrap": false,
	}
	for name, want := range tests {
		if got := isAnonymousFuncName(name); got != want {
			t.Errorf("isAnonymousFuncName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestHandledStampOfUnstableHandlerNameIsNotSerialized(t *testing.T) {
	handlers := NewHandlerRegistry()
	Handle(handlers, namedHandler)                                            // stable runtime name
	Handle(handlers, func(context.Context, orderPlaced) error { return nil }) // anonymous
	Handle(handlers, func(context.Context, orderPlaced) error { return nil }, HandlerName("explicit"))
	Handle(handlers, func(context.Context, orderPlaced) error { return nil }, HandlerName("explicit")) // becomes explicit#2

	env, err := newHandlingBus(handlers).Dispatch(context.Background(), orderPlaced{ID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(All[HandledStamp](env)); got != 4 {
		t.Fatalf("got %d HandledStamps in memory, want 4", got)
	}

	serializer := NewJSONSerializer(newTestRegistry(t))
	data, err := serializer.Encode(env)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := serializer.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, stamp := range All[HandledStamp](decoded) {
		names = append(names, stamp.HandlerName)
	}
	want := []string{"github.com/MakFly/symfony-go/messenger.namedHandler", "explicit"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("serialized handler names = %v, want only the stable ones %v", names, want)
	}
}
