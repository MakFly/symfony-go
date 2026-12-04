package messenger

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// Routing maps message types to the names of the transports they are sent
// to. A message without route is handled synchronously. It is safe for
// concurrent use.
//
// Symfony: the framework.messenger.routing configuration (SendersLocator).
type Routing struct {
	mu       sync.RWMutex
	exact    map[reflect.Type][]string
	ifaces   []interfaceRoute
	fallback []string
}

type interfaceRoute struct {
	iface      reflect.Type
	transports []string
}

// NewRouting returns an empty routing table.
func NewRouting() *Routing {
	return &Routing{exact: make(map[reflect.Type][]string)}
}

// Route sends messages of type M to the named transports. When M is an
// interface type the route applies to every message implementing it. Calling
// Route again for the same M adds transports. Route panics when r is nil.
func Route[M any](r *Routing, transports ...string) {
	if r == nil {
		panic("messenger: Route called with a nil *Routing")
	}
	t := reflect.TypeFor[M]()
	r.mu.Lock()
	defer r.mu.Unlock()
	if t.Kind() != reflect.Interface {
		r.exact[t] = appendUnique(r.exact[t], transports...)
		return
	}
	for i := range r.ifaces {
		if r.ifaces[i].iface == t {
			r.ifaces[i].transports = appendUnique(r.ifaces[i].transports, transports...)
			return
		}
	}
	r.ifaces = append(r.ifaces, interfaceRoute{iface: t, transports: appendUnique(nil, transports...)})
}

// Default sets the transports of the messages no route matches, the
// counterpart of the '*' routing key. Unlike Symfony's '*', it is a fallback:
// it is not added to the transports of a message that has a route.
func (r *Routing) Default(transports ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fallback = appendUnique(nil, transports...)
}

// TransportsFor returns the transports a message is routed to, without
// duplicates: the transports of its exact type first, then those of the
// interface routes it satisfies in registration order, and the Default
// transports when nothing else matched.
func (r *Routing) TransportsFor(message any) []string {
	if r == nil || message == nil {
		return nil
	}
	t := reflect.TypeOf(message)
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := appendUnique(nil, r.exact[t]...)
	for _, route := range r.ifaces {
		if t.Implements(route.iface) {
			names = appendUnique(names, route.transports...)
		}
	}
	if len(names) == 0 {
		names = slices.Clone(r.fallback)
	}
	return names
}

func appendUnique(dst []string, names ...string) []string {
	for _, name := range names {
		if !slices.Contains(dst, name) {
			dst = append(dst, name)
		}
	}
	return dst
}

// SenderLocator finds a Sender by transport name.
//
// Symfony: the senders service locator of SendersLocator.
type SenderLocator interface {
	Get(name string) (Sender, bool)
}

// SenderMap is a SenderLocator backed by a map. It must not be modified once
// in use.
type SenderMap map[string]Sender

// Get implements SenderLocator.
func (m SenderMap) Get(name string) (Sender, bool) {
	s, ok := m[name]
	return s, ok && s != nil
}

// SenderLocatorFunc adapts a function to the SenderLocator interface, for
// transports that are created lazily.
type SenderLocatorFunc func(name string) (Sender, bool)

// Get implements SenderLocator.
func (f SenderLocatorFunc) Get(name string) (Sender, bool) { return f(name) }

type sendMiddleware struct {
	routing *Routing
	senders SenderLocator
}

// SendMessageMiddleware returns the middleware that sends a message to the
// transports it is routed to. A sent message is not handled locally: the
// stack stops and the envelope is returned with one SentStamp per transport.
// A message without route, or an envelope carrying a ReceivedStamp (it is
// being consumed), continues down the stack to be handled.
//
// A TransportNamesStamp overrides the routing. The senders are all resolved
// before the first Send, so an unknown transport name fails before anything
// is sent. When a message goes to several transports and one Send fails, the
// previous ones are not undone: see SendFailedError.
//
// Symfony: SendMessageMiddleware.
func SendMessageMiddleware(routing *Routing, senders SenderLocator) Middleware {
	return &sendMiddleware{routing: routing, senders: senders}
}

func (m *sendMiddleware) Handle(ctx context.Context, env Envelope, next Next) (Envelope, error) {
	if Has[ReceivedStamp](env) {
		return next(ctx, env)
	}
	var names []string
	if forced, ok := Last[TransportNamesStamp](env); ok {
		names = appendUnique(nil, forced.Names...)
	} else {
		names = m.routing.TransportsFor(env.Message())
	}
	if len(names) == 0 {
		return next(ctx, env)
	}

	senders := make([]Sender, len(names))
	for i, name := range names {
		var sender Sender
		if m.senders != nil {
			sender, _ = m.senders.Get(name)
		}
		if sender == nil {
			return env, &UnknownTransportError{TransportName: name, MessageType: fmt.Sprintf("%T", env.Message())}
		}
		senders[i] = sender
	}
	for i, name := range names {
		sent, err := senders[i].Send(ctx, env.With(SentStamp{SenderName: name}))
		if err != nil {
			return env, &SendFailedError{TransportName: name, AlreadySent: slices.Clone(names[:i]), Err: err}
		}
		env = sent
	}
	return env, nil
}

// UnknownTransportError is returned when a message is routed to a transport
// the SenderLocator does not know.
type UnknownTransportError struct {
	TransportName string
	MessageType   string
}

// Error implements error.
func (e *UnknownTransportError) Error() string {
	return fmt.Sprintf("messenger: message %s is routed to transport %q, which is not configured", e.MessageType, e.TransportName)
}

// SendFailedError is returned when sending a message to a transport failed.
// AlreadySent lists the transports that accepted the message before the
// failure; dispatching the message again duplicates it there.
type SendFailedError struct {
	TransportName string
	AlreadySent   []string
	Err           error
}

// Error implements error.
func (e *SendFailedError) Error() string {
	if len(e.AlreadySent) > 0 {
		return fmt.Sprintf("messenger: sending to transport %q failed (already sent to %s): %v",
			e.TransportName, strings.Join(e.AlreadySent, ", "), e.Err)
	}
	return fmt.Sprintf("messenger: sending to transport %q failed: %v", e.TransportName, e.Err)
}

// Unwrap returns the transport error.
func (e *SendFailedError) Unwrap() error { return e.Err }
