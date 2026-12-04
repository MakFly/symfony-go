package messenger

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
)

// HandlerOption configures a handler registration.
type HandlerOption func(*handlerOptions)

type handlerOptions struct {
	name          string
	fromTransport string
	priority      int
}

// HandlerName sets the handler's name, which identifies it in HandledStamp
// and HandlerFailedError. Names decide which handlers are skipped when a
// partially handled message is redelivered, so they must be stable across
// deployments.
//
// The default is the function's name as reported by the runtime, such as
// "app/mail.SendWelcome" or "app/mail.(*Mailer).Handle", which is stable. An
// anonymous function has no stable name (the runtime numbers it by its
// position in the source), and neither has a handler whose name had to be
// made unique with a "#2" suffix: the HandledStamp of such a handler is kept
// in memory but not serialized, so after a retry through a durable transport
// the handler runs again instead of risking that another handler is skipped
// in its place. Name anonymous handlers explicitly when a message has several
// handlers.
func HandlerName(name string) HandlerOption {
	return func(o *handlerOptions) { o.name = name }
}

// FromTransport restricts the handler to messages received from the named
// transport. A message handled synchronously, without having been received
// from any transport, runs the handler as well. A message replayed from the
// failure transport counts as received from the transport it failed on (its
// SentToFailureTransportStamp).
//
// Symfony: #[AsMessageHandler(fromTransport: 'async')].
func FromTransport(transport string) HandlerOption {
	return func(o *handlerOptions) { o.fromTransport = transport }
}

// Priority orders the handlers of a message: higher runs first, the default
// is 0 and handlers of equal priority run in registration order.
//
// Symfony: #[AsMessageHandler(priority: 10)].
func Priority(priority int) HandlerOption {
	return func(o *handlerOptions) { o.priority = priority }
}

// HandlerInfo describes a registered handler.
type HandlerInfo struct {
	// Name is the unique name of the handler.
	Name string
	// MessageType is the message type the handler was registered for.
	MessageType string
	// FromTransport is the transport restriction, empty when there is none.
	FromTransport string
	// Priority is the handler's priority.
	Priority int
}

type handlerEntry struct {
	info    HandlerInfo
	msgType reflect.Type
	seq     int
	// volatileName is set when the name is not stable across builds.
	volatileName bool
	invoke       func(ctx context.Context, message any) (any, error)
}

// HandlerRegistry maps message types to their handlers. It is safe for
// concurrent use, although handlers are normally registered at start-up.
//
// Symfony: HandlersLocator, filled from #[AsMessageHandler].
type HandlerRegistry struct {
	mu     sync.RWMutex
	exact  map[reflect.Type][]*handlerEntry
	ifaces []*handlerEntry
	names  map[string]struct{}
	seq    int
}

// NewHandlerRegistry returns an empty registry.
func NewHandlerRegistry() *HandlerRegistry {
	return &HandlerRegistry{
		exact: make(map[reflect.Type][]*handlerEntry),
		names: make(map[string]struct{}),
	}
}

// Handle registers handler for messages of type M. M is matched against the
// exact dynamic type of the message: a handler for Foo does not receive *Foo.
// When M is an interface type the handler receives every message that
// implements it, so Handle[any] registers a catch-all handler.
//
// Several handlers may be registered for the same message; all of them run.
// Handle panics when r or handler is nil, which is a wiring mistake.
func Handle[M any](r *HandlerRegistry, handler func(ctx context.Context, message M) error, opts ...HandlerOption) {
	if handler == nil {
		panic("messenger: Handle called with a nil handler")
	}
	r.register(reflect.TypeFor[M](), funcName(handler), opts, func(ctx context.Context, message any) (any, error) {
		m, ok := message.(M)
		if !ok {
			return nil, fmt.Errorf("messenger: handler for %s cannot handle a %T", reflect.TypeFor[M](), message)
		}
		return nil, handler(ctx, m)
	})
}

// HandleResult is Handle for a handler that returns a value. The value is
// stored in the HandledStamp added to the envelope and can be read with
// Result.
func HandleResult[M, R any](r *HandlerRegistry, handler func(ctx context.Context, message M) (R, error), opts ...HandlerOption) {
	if handler == nil {
		panic("messenger: HandleResult called with a nil handler")
	}
	r.register(reflect.TypeFor[M](), funcName(handler), opts, func(ctx context.Context, message any) (any, error) {
		m, ok := message.(M)
		if !ok {
			return nil, fmt.Errorf("messenger: handler for %s cannot handle a %T", reflect.TypeFor[M](), message)
		}
		result, err := handler(ctx, m)
		if err != nil {
			return nil, err
		}
		return result, nil
	})
}

func (r *HandlerRegistry) register(t reflect.Type, defaultName string, opts []HandlerOption, invoke func(context.Context, any) (any, error)) {
	if r == nil {
		panic("messenger: handler registered on a nil *HandlerRegistry")
	}
	var o handlerOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	name, volatile := o.name, false
	if name == "" {
		name, volatile = defaultName, isAnonymousFuncName(defaultName)
	}
	if name == "" {
		name, volatile = t.String(), true
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	// Names must be unique: a HandledStamp names the handler to skip on
	// redelivery, and a duplicate would skip a handler that never ran.
	unique := name
	for n := 2; ; n++ {
		if _, taken := r.names[unique]; !taken {
			break
		}
		// The suffix depends on the registration order.
		unique, volatile = fmt.Sprintf("%s#%d", name, n), true
	}
	r.names[unique] = struct{}{}
	r.seq++
	entry := &handlerEntry{
		info: HandlerInfo{
			Name:          unique,
			MessageType:   t.String(),
			FromTransport: o.fromTransport,
			Priority:      o.priority,
		},
		msgType:      t,
		seq:          r.seq,
		volatileName: volatile,
		invoke:       invoke,
	}
	if t.Kind() == reflect.Interface {
		r.ifaces = append(r.ifaces, entry)
		return
	}
	r.exact[t] = append(r.exact[t], entry)
}

// Handlers lists the registered handlers in registration order.
func (r *HandlerRegistry) Handlers() []HandlerInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entries := make([]*handlerEntry, 0, len(r.ifaces))
	for _, list := range r.exact {
		entries = append(entries, list...)
	}
	entries = append(entries, r.ifaces...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].seq < entries[j].seq })
	out := make([]HandlerInfo, len(entries))
	for i, e := range entries {
		out[i] = e.info
	}
	return out
}

// lookup returns the handlers for a message of dynamic type t, highest
// priority first.
func (r *HandlerRegistry) lookup(t reflect.Type) []*handlerEntry {
	r.mu.RLock()
	out := append([]*handlerEntry(nil), r.exact[t]...)
	for _, e := range r.ifaces {
		if t.Implements(e.msgType) {
			out = append(out, e)
		}
	}
	r.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].info.Priority != out[j].info.Priority {
			return out[i].info.Priority > out[j].info.Priority
		}
		return out[i].seq < out[j].seq
	})
	return out
}

// hint explains the most common reason for a missing handler: the message was
// dispatched as a pointer and the handler registered for the value, or the
// reverse.
func (r *HandlerRegistry) hint(t reflect.Type) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if t.Kind() == reflect.Pointer {
		if len(r.exact[t.Elem()]) > 0 {
			return fmt.Sprintf("a handler is registered for %s: dispatch a value or register the handler for %s", t.Elem(), t)
		}
		return ""
	}
	if ptr := reflect.PointerTo(t); len(r.exact[ptr]) > 0 {
		return fmt.Sprintf("a handler is registered for %s: dispatch a pointer or register the handler for %s", ptr, t)
	}
	return ""
}

func funcName(fn any) string {
	v := reflect.ValueOf(fn)
	if v.Kind() != reflect.Func || v.IsNil() {
		return ""
	}
	f := runtime.FuncForPC(v.Pointer())
	if f == nil {
		return ""
	}
	return strings.TrimSuffix(f.Name(), "-fm")
}

// isAnonymousFuncName reports whether a runtime function name is that of a
// function literal: "pkg.Outer.func1", "pkg.Outer.func2.1", "pkg.init.func1".
func isAnonymousFuncName(name string) bool {
	segments := strings.Split(name, ".")
	i := len(segments) - 1
	for i > 0 && isDigits(segments[i]) {
		i--
	}
	suffix, ok := strings.CutPrefix(segments[i], "func")
	return ok && isDigits(suffix)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// HandleMessageOption configures HandleMessageMiddleware.
type HandleMessageOption func(*handleMiddleware)

// AllowNoHandlers makes the middleware accept a message without handler
// instead of returning a *NoHandlerError, which suits an event bus.
//
// Symfony: the allow_no_handlers middleware option.
func AllowNoHandlers() HandleMessageOption {
	return func(m *handleMiddleware) { m.allowNoHandlers = true }
}

type handleMiddleware struct {
	handlers        *HandlerRegistry
	allowNoHandlers bool
}

// HandleMessageMiddleware returns the middleware that calls the handlers of a
// message. Every handler runs, even after another one failed; the failures
// are returned together as a *HandlerFailedError. Each success adds a
// HandledStamp, and a handler whose HandledStamp is already on the envelope
// is skipped, which is what makes the retry of a partially handled message
// safe. A panicking handler is recovered and reported as a *PanicError.
//
// Symfony: HandleMessageMiddleware.
func HandleMessageMiddleware(handlers *HandlerRegistry, opts ...HandleMessageOption) Middleware {
	if handlers == nil {
		handlers = NewHandlerRegistry()
	}
	m := &handleMiddleware{handlers: handlers}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

func (m *handleMiddleware) Handle(ctx context.Context, env Envelope, next Next) (Envelope, error) {
	message := env.Message()
	if message == nil {
		return env, ErrNilMessage
	}
	msgType := reflect.TypeOf(message)

	received, wasReceived := Last[ReceivedStamp](env)
	// A message replayed from the failure transport is handled as on the
	// transport it failed on, or the handlers restricted to that transport,
	// maybe the very ones that failed, would be skipped and the message
	// acknowledged without them. Symfony: FailedMessageProcessingMiddleware.
	if origin, ok := Last[SentToFailureTransportStamp](env); ok && wasReceived && origin.OriginalReceiverName != "" {
		received.TransportName = origin.OriginalReceiverName
	}
	alreadyHandled := make(map[string]bool)
	for _, stamp := range All[HandledStamp](env) {
		alreadyHandled[stamp.HandlerName] = true
	}

	var failures []HandlerFailure
	matched := false
	for _, entry := range m.handlers.lookup(msgType) {
		if wasReceived && entry.info.FromTransport != "" && entry.info.FromTransport != received.TransportName {
			continue
		}
		matched = true
		if alreadyHandled[entry.info.Name] {
			continue
		}
		result, err := invokeHandler(ctx, entry, message)
		if err != nil {
			failures = append(failures, HandlerFailure{HandlerName: entry.info.Name, Err: err})
			continue
		}
		env = env.With(HandledStamp{Result: result, HandlerName: entry.info.Name, volatile: entry.volatileName})
	}

	if !matched && !m.allowNoHandlers {
		return env, &NoHandlerError{MessageType: msgType.String(), Hint: m.handlers.hint(msgType)}
	}
	if len(failures) > 0 {
		return env, &HandlerFailedError{Envelope: env, Failures: failures}
	}
	return next(ctx, env)
}

func invokeHandler(ctx context.Context, entry *handlerEntry, message any) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			result, err = nil, &PanicError{Value: r, Stack: debug.Stack()}
		}
	}()
	return entry.invoke(ctx, message)
}

// Result returns the value returned by the single handler of a message
// dispatched synchronously. It fails when the envelope was not handled, was
// handled by several handlers, or when the result is not an R.
//
// Symfony: HandleTrait::handle.
func Result[R any](env Envelope) (R, error) {
	var zero R
	stamps := All[HandledStamp](env)
	switch len(stamps) {
	case 0:
		return zero, fmt.Errorf("messenger: message %T was not handled; is it routed to an asynchronous transport?", env.Message())
	case 1:
	default:
		return zero, fmt.Errorf("messenger: message %T was handled %d times, exactly one handler is expected to read a result", env.Message(), len(stamps))
	}
	result, ok := stamps[0].Result.(R)
	if !ok {
		return zero, fmt.Errorf("messenger: handler %q returned a %T, not a %s", stamps[0].HandlerName, stamps[0].Result, reflect.TypeFor[R]())
	}
	return result, nil
}

// HandlerFailure is the error of one handler.
type HandlerFailure struct {
	HandlerName string
	Err         error
}

// HandlerFailedError is returned when at least one handler of a message
// failed. Envelope is the envelope after handling: it carries a HandledStamp
// for every handler that succeeded.
//
// Symfony: HandlerFailedException.
type HandlerFailedError struct {
	Envelope Envelope
	Failures []HandlerFailure
}

// Error implements error.
func (e *HandlerFailedError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "messenger: handling %T failed", e.Envelope.Message())
	for i, f := range e.Failures {
		if i == 0 {
			b.WriteString(": ")
		} else {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%s: %v", f.HandlerName, f.Err)
	}
	return b.String()
}

// Unwrap returns the handler errors, so errors.Is and errors.As see through a
// HandlerFailedError.
//
// Symfony: HandlerFailedException::getWrappedExceptions.
func (e *HandlerFailedError) Unwrap() []error {
	errs := make([]error, len(e.Failures))
	for i, f := range e.Failures {
		errs[i] = f.Err
	}
	return errs
}

// NoHandlerError is returned when no handler is registered for a message.
//
// Symfony: NoHandlerForMessageException.
type NoHandlerError struct {
	// MessageType is the dynamic type of the message.
	MessageType string
	// Hint, when not empty, explains a likely cause.
	Hint string
}

// Error implements error.
func (e *NoHandlerError) Error() string {
	if e.Hint != "" {
		return fmt.Sprintf("messenger: no handler for message %s (%s)", e.MessageType, e.Hint)
	}
	return fmt.Sprintf("messenger: no handler for message %s", e.MessageType)
}

// PanicError is the failure reported for a handler, or a bus, that panicked.
type PanicError struct {
	// Value is the value passed to panic.
	Value any
	// Stack is the stack trace captured when the panic was recovered.
	Stack []byte
}

// Error implements error.
func (e *PanicError) Error() string {
	return fmt.Sprintf("panic: %v", e.Value)
}

// Unwrap returns the panic value when it is an error.
func (e *PanicError) Unwrap() error {
	err, _ := e.Value.(error)
	return err
}
