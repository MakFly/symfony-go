// Package event is the Symfony Go equivalent of the EventDispatcher component.
//
// In Symfony an event is identified by a name (usually the event class name)
// and listeners are callables. In Go the event is identified by its type, so
// a listener is a plain typed function and a typo in an event name cannot
// compile:
//
//	d := event.NewDispatcher()
//	event.Listen(d, func(e *OrderPlaced) error { ...; return nil }, event.Priority(10))
//	err := event.Dispatch(d, &OrderPlaced{ID: 42})
//
// Listeners run in descending priority order (default 0), then in
// registration order. A listener returning an error aborts the dispatch and
// the error is returned to the dispatching code, the way an exception thrown
// by a PHP listener bubbles up.
package event

import (
	"fmt"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// Stoppable is implemented by events whose propagation can be stopped.
// Symfony: StoppableEventInterface. Embed [Propagation] to get it for free.
type Stoppable interface {
	IsPropagationStopped() bool
}

// Propagation can be embedded in an event struct to make it [Stoppable].
// Symfony: the base Event class.
type Propagation struct {
	stopped bool
}

// StopPropagation prevents the listeners that have not run yet from running.
func (p *Propagation) StopPropagation() { p.stopped = true }

// IsPropagationStopped reports whether StopPropagation was called.
func (p *Propagation) IsPropagationStopped() bool { return p.stopped }

// Subscriber groups several listeners in one service.
// Symfony: EventSubscriberInterface::getSubscribedEvents(). Instead of
// returning a map of event names, the subscriber registers its typed
// listeners itself:
//
//	func (s *MailSubscriber) Subscribe(d *event.Dispatcher) {
//		event.Listen(d, s.onOrderPlaced)
//	}
type Subscriber interface {
	Subscribe(d *Dispatcher)
}

type listener struct {
	call     func(e any) error
	priority int
	seq      int
	name     string
}

// Dispatcher registers listeners and dispatches events to them.
// It is safe for concurrent use.
type Dispatcher struct {
	mu        sync.RWMutex
	listeners map[reflect.Type][]listener
	seq       int
}

// NewDispatcher returns an empty dispatcher.
func NewDispatcher() *Dispatcher {
	return &Dispatcher{listeners: make(map[reflect.Type][]listener)}
}

type listenConfig struct {
	priority int
	name     string
}

// Option configures a listener registration.
type Option func(*listenConfig)

// Priority sets the listener priority: higher runs earlier. Default 0.
func Priority(p int) Option { return func(c *listenConfig) { c.priority = p } }

// Name overrides the listener name shown by debug:event-dispatcher. By
// default it is derived from the function.
func Name(name string) Option { return func(c *listenConfig) { c.name = name } }

// Listen registers fn for events of type E. E is normally a pointer to an
// event struct, so listeners can mutate the event.
// Symfony: EventDispatcher::addListener().
func Listen[E any](d *Dispatcher, fn func(E) error, opts ...Option) {
	if fn == nil {
		panic("event: Listen called with a nil listener")
	}
	cfg := listenConfig{}
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.name == "" {
		cfg.name = funcName(fn)
	}
	t := reflect.TypeFor[E]()

	d.mu.Lock()
	defer d.mu.Unlock()
	d.seq++
	l := listener{
		call:     func(e any) error { return fn(e.(E)) },
		priority: cfg.priority,
		seq:      d.seq,
		name:     cfg.name,
	}
	// Copy-on-write: a dispatch in progress keeps iterating its own slice.
	current := d.listeners[t]
	next := make([]listener, len(current), len(current)+1)
	copy(next, current)
	next = append(next, l)
	sort.SliceStable(next, func(i, j int) bool {
		if next[i].priority != next[j].priority {
			return next[i].priority > next[j].priority
		}
		return next[i].seq < next[j].seq
	})
	d.listeners[t] = next
}

// Dispatch calls the listeners registered for the type E with e, in priority
// order. It stops at the first listener error (returned as is) or when the
// event reports that its propagation is stopped.
// Symfony: EventDispatcher::dispatch().
func Dispatch[E any](d *Dispatcher, e E) error {
	d.mu.RLock()
	ls := d.listeners[reflect.TypeFor[E]()]
	d.mu.RUnlock()

	stoppable, _ := any(e).(Stoppable)
	for _, l := range ls {
		if stoppable != nil && stoppable.IsPropagationStopped() {
			return nil
		}
		if err := l.call(e); err != nil {
			return err
		}
	}
	return nil
}

// AddSubscriber registers every listener of s.
// Symfony: EventDispatcher::addSubscriber().
func (d *Dispatcher) AddSubscriber(s Subscriber) {
	s.Subscribe(d)
}

// HasListeners reports whether at least one listener is registered for E.
func HasListeners[E any](d *Dispatcher) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return len(d.listeners[reflect.TypeFor[E]()]) > 0
}

// ListenerInfo describes one registered listener, for debugging tools.
type ListenerInfo struct {
	Event    string // event type, e.g. "*httpkernel.RequestEvent"
	Name     string // listener function name
	Priority int
}

// Listeners returns every registered listener, grouped by event type name
// and ordered the way they are called. Symfony: debug:event-dispatcher.
func (d *Dispatcher) Listeners() []ListenerInfo {
	d.mu.RLock()
	defer d.mu.RUnlock()

	types := make([]reflect.Type, 0, len(d.listeners))
	for t := range d.listeners {
		types = append(types, t)
	}
	sort.Slice(types, func(i, j int) bool { return types[i].String() < types[j].String() })

	var out []ListenerInfo
	for _, t := range types {
		for _, l := range d.listeners[t] {
			out = append(out, ListenerInfo{Event: t.String(), Name: l.name, Priority: l.priority})
		}
	}
	return out
}

func funcName(fn any) string {
	v := reflect.ValueOf(fn)
	if v.Kind() != reflect.Func {
		return fmt.Sprintf("%T", fn)
	}
	f := runtime.FuncForPC(v.Pointer())
	if f == nil {
		return "func"
	}
	name := f.Name()
	// Method values are reported as "pkg.(*Type).method-fm".
	name = strings.TrimSuffix(name, "-fm")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return name
}
