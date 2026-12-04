package messenger

import (
	"reflect"
	"testing"
	"time"
)

func TestEnvelopeWithReturnsIndependentCopies(t *testing.T) {
	base := NewEnvelope(orderPlaced{ID: 1}, BusNameStamp{BusName: "a"})
	// Two branches from the same envelope must not share a backing array.
	left := base.With(DelayStamp{Delay: time.Second})
	right := base.With(SentStamp{SenderName: "async"})

	if got := len(base.Stamps()); got != 1 {
		t.Fatalf("base has %d stamps, want 1", got)
	}
	if _, ok := Last[DelayStamp](right); ok {
		t.Error("right branch sees the stamp added to the left branch")
	}
	if _, ok := Last[SentStamp](left); ok {
		t.Error("left branch sees the stamp added to the right branch")
	}
	if got, ok := Last[DelayStamp](left); !ok || got.Delay != time.Second {
		t.Errorf("left branch lost its DelayStamp: %v %v", got, ok)
	}
}

func TestEnvelopeStampsReturnsACopy(t *testing.T) {
	env := NewEnvelope(orderPlaced{}, BusNameStamp{BusName: "a"})
	stamps := env.Stamps()
	stamps[0] = BusNameStamp{BusName: "tampered"}
	if got, _ := Last[BusNameStamp](env); got.BusName != "a" {
		t.Errorf("mutating Stamps() changed the envelope: %q", got.BusName)
	}
}

func TestNewEnvelopeDoesNotNest(t *testing.T) {
	inner := NewEnvelope(orderPlaced{ID: 7}, BusNameStamp{BusName: "a"})

	tests := []struct {
		name    string
		message any
	}{
		{"value", inner},
		{"pointer", &inner},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := NewEnvelope(tt.message, DelayStamp{Delay: time.Minute})
			if msg, ok := env.Message().(orderPlaced); !ok || msg.ID != 7 {
				t.Fatalf("message = %#v, want the inner message", env.Message())
			}
			if got := len(env.Stamps()); got != 2 {
				t.Errorf("got %d stamps, want 2", got)
			}
		})
	}

	if env := NewEnvelope((*Envelope)(nil)); env.Message() != nil {
		t.Errorf("a nil *Envelope must give an empty envelope, got message %#v", env.Message())
	}
}

func TestEnvelopeIgnoresNilStamps(t *testing.T) {
	env := NewEnvelope(orderPlaced{}, nil, BusNameStamp{BusName: "a"}, nil).With(nil)
	if got := len(env.Stamps()); got != 1 {
		t.Errorf("got %d stamps, want 1", got)
	}
}

func TestStampQueries(t *testing.T) {
	env := NewEnvelope(orderPlaced{},
		HandledStamp{HandlerName: "first"},
		DelayStamp{Delay: time.Second},
		HandledStamp{HandlerName: "second"},
	)

	if last, ok := Last[HandledStamp](env); !ok || last.HandlerName != "second" {
		t.Errorf("Last = %v, %v; want the most recent stamp", last, ok)
	}
	if _, ok := Last[SentStamp](env); ok {
		t.Error("Last found a stamp that is not there")
	}
	var names []string
	for _, s := range All[HandledStamp](env) {
		names = append(names, s.HandlerName)
	}
	if !reflect.DeepEqual(names, []string{"first", "second"}) {
		t.Errorf("All = %v, want oldest first", names)
	}
	if All[SentStamp](env) != nil {
		t.Error("All of a missing stamp type must be empty")
	}
	if !Has[DelayStamp](env) || Has[SentStamp](env) {
		t.Error("Has is wrong")
	}

	without := WithoutAll[HandledStamp](env)
	if Has[HandledStamp](without) || !Has[DelayStamp](without) {
		t.Errorf("WithoutAll removed the wrong stamps: %v", without.Stamps())
	}
	if !Has[HandledStamp](env) {
		t.Error("WithoutAll modified the original envelope")
	}
	if got := RetryCount(env); got != 0 {
		t.Errorf("RetryCount without stamp = %d, want 0", got)
	}
	if got := RetryCount(env.With(RedeliveryStamp{RetryCount: 2})); got != 2 {
		t.Errorf("RetryCount = %d, want 2", got)
	}
}

func TestLastWithInterfaceType(t *testing.T) {
	type named interface{ Name() string }
	env := NewEnvelope(orderPlaced{}, namedStamp("x"), DelayStamp{})
	got, ok := Last[named](env)
	if !ok || got.Name() != "x" {
		t.Errorf("Last by interface = %v, %v", got, ok)
	}
}

type namedStamp string

func (s namedStamp) Name() string { return string(s) }
