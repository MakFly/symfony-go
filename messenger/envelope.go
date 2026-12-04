package messenger

import "slices"

// Stamp is a piece of metadata attached to an Envelope. Any value can be a
// stamp; the built-in ones are plain structs used by value. Stamps are shared
// between copies of an envelope and must be treated as immutable.
//
// Symfony: StampInterface.
type Stamp interface{}

// Envelope wraps a message with its stamps. It is immutable: With and the
// package-level WithoutAll return a modified copy, so an Envelope can be
// shared between goroutines.
//
// Symfony: Envelope.
type Envelope struct {
	message any
	stamps  []Stamp
}

// NewEnvelope wraps message with the given stamps. When message is already an
// Envelope (or a non-nil *Envelope) the stamps are added to it instead of
// nesting envelopes, like Symfony's Envelope::wrap.
func NewEnvelope(message any, stamps ...Stamp) Envelope {
	switch m := message.(type) {
	case Envelope:
		return m.With(stamps...)
	case *Envelope:
		if m == nil {
			return Envelope{}.With(stamps...)
		}
		return m.With(stamps...)
	}
	return Envelope{message: message}.With(stamps...)
}

// Message returns the wrapped message.
func (e Envelope) Message() any { return e.message }

// Stamps returns a copy of the stamps, in the order they were added.
func (e Envelope) Stamps() []Stamp { return slices.Clone(e.stamps) }

// With returns a copy of the envelope with the stamps appended. Nil stamps
// are ignored.
func (e Envelope) With(stamps ...Stamp) Envelope {
	n := 0
	for _, s := range stamps {
		if s != nil {
			n++
		}
	}
	if n == 0 {
		return e
	}
	out := make([]Stamp, len(e.stamps), len(e.stamps)+n)
	copy(out, e.stamps)
	for _, s := range stamps {
		if s != nil {
			out = append(out, s)
		}
	}
	return Envelope{message: e.message, stamps: out}
}

// Last returns the most recently added stamp of type S. S is usually a stamp
// struct type; when it is an interface type, any stamp implementing it
// matches.
//
// Symfony: $envelope->last(DelayStamp::class).
func Last[S Stamp](e Envelope) (S, bool) {
	for i := len(e.stamps) - 1; i >= 0; i-- {
		if s, ok := e.stamps[i].(S); ok {
			return s, true
		}
	}
	var zero S
	return zero, false
}

// All returns every stamp of type S, oldest first.
//
// Symfony: $envelope->all(HandledStamp::class).
func All[S Stamp](e Envelope) []S {
	var out []S
	for _, stamp := range e.stamps {
		if s, ok := stamp.(S); ok {
			out = append(out, s)
		}
	}
	return out
}

// Has reports whether the envelope carries at least one stamp of type S.
func Has[S Stamp](e Envelope) bool {
	_, ok := Last[S](e)
	return ok
}

// WithoutAll returns a copy of the envelope without any stamp of type S.
//
// Symfony: $envelope->withoutAll(DelayStamp::class).
func WithoutAll[S Stamp](e Envelope) Envelope {
	if !Has[S](e) {
		return e
	}
	out := make([]Stamp, 0, len(e.stamps))
	for _, stamp := range e.stamps {
		if _, ok := stamp.(S); !ok {
			out = append(out, stamp)
		}
	}
	return Envelope{message: e.message, stamps: out}
}
