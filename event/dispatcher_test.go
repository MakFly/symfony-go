package event

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type orderPlaced struct {
	Propagation
	trail []string
}

type other struct{}

func TestDispatchOrdersByPriorityThenRegistration(t *testing.T) {
	d := NewDispatcher()
	add := func(label string, opts ...Option) {
		Listen(d, func(e *orderPlaced) error {
			e.trail = append(e.trail, label)
			return nil
		}, opts...)
	}
	add("first-default")
	add("low", Priority(-5))
	add("high", Priority(10))
	add("second-default")

	e := &orderPlaced{}
	if err := Dispatch(d, e); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	want := []string{"high", "first-default", "second-default", "low"}
	if !reflect.DeepEqual(e.trail, want) {
		t.Fatalf("order = %v, want %v", e.trail, want)
	}
}

func TestDispatchStopsOnPropagationStopped(t *testing.T) {
	d := NewDispatcher()
	Listen(d, func(e *orderPlaced) error {
		e.trail = append(e.trail, "a")
		e.StopPropagation()
		return nil
	})
	Listen(d, func(e *orderPlaced) error {
		e.trail = append(e.trail, "b")
		return nil
	})
	e := &orderPlaced{}
	if err := Dispatch(d, e); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.trail, []string{"a"}) {
		t.Fatalf("trail = %v", e.trail)
	}
}

func TestDispatchReturnsFirstErrorAndAborts(t *testing.T) {
	d := NewDispatcher()
	boom := errors.New("boom")
	called := false
	Listen(d, func(*orderPlaced) error { return boom })
	Listen(d, func(*orderPlaced) error { called = true; return nil })

	if err := Dispatch(d, &orderPlaced{}); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if called {
		t.Fatal("listener after the failing one must not run")
	}
}

func TestEventsAreIsolatedByType(t *testing.T) {
	d := NewDispatcher()
	n := 0
	Listen(d, func(*orderPlaced) error { n++; return nil })

	if err := Dispatch(d, &other{}); err != nil {
		t.Fatal(err)
	}
	// A value and a pointer are two distinct event types.
	if err := Dispatch(d, orderPlaced{}); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("listener called %d times for other event types", n)
	}
	if HasListeners[*other](d) || !HasListeners[*orderPlaced](d) {
		t.Fatal("HasListeners mismatch")
	}
}

type sub struct{ got int }

func (s *sub) Subscribe(d *Dispatcher) { Listen(d, s.on) }
func (s *sub) on(*orderPlaced) error   { s.got++; return nil }

func TestSubscriberAndListenersInfo(t *testing.T) {
	d := NewDispatcher()
	s := &sub{}
	d.AddSubscriber(s)
	Listen(d, func(*other) error { return nil }, Name("custom"), Priority(3))

	if err := Dispatch(d, &orderPlaced{}); err != nil {
		t.Fatal(err)
	}
	if s.got != 1 {
		t.Fatalf("subscriber called %d times", s.got)
	}

	infos := d.Listeners()
	if len(infos) != 2 {
		t.Fatalf("infos = %+v", infos)
	}
	if !strings.HasSuffix(infos[0].Name, "(*sub).on") || infos[0].Event != "*event.orderPlaced" {
		t.Fatalf("unexpected info %+v", infos[0])
	}
	if infos[1].Name != "custom" || infos[1].Priority != 3 {
		t.Fatalf("unexpected info %+v", infos[1])
	}
}

func TestListenDuringDispatchAndConcurrency(t *testing.T) {
	d := NewDispatcher()
	late := 0
	Listen(d, func(*orderPlaced) error {
		// Registering from inside a listener must not deadlock nor affect
		// the dispatch in progress.
		Listen(d, func(*other) error { late++; return nil })
		return nil
	})

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := Dispatch(d, &orderPlaced{}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if err := Dispatch(d, &other{}); err != nil {
		t.Fatal(err)
	}
	if late != 20 {
		t.Fatalf("late listeners called %d times, want 20", late)
	}
}

func TestListenNilPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	Listen[*orderPlaced](NewDispatcher(), nil)
}
