package messenger

import (
	"context"
	"errors"
	"fmt"
	"maps"
)

// ErrNilMessage is returned when a nil message is dispatched.
var ErrNilMessage = errors.New("messenger: cannot dispatch a nil message")

// Bus dispatches messages. The message may already be an Envelope, in which
// case the stamps are added to it.
//
// Symfony: MessageBusInterface.
type Bus interface {
	Dispatch(ctx context.Context, message any, stamps ...Stamp) (Envelope, error)
}

// BusFunc adapts a function to the Bus interface. It is handy to break the
// construction cycle between a bus and the sync transport, which needs the
// bus it is part of.
type BusFunc func(ctx context.Context, message any, stamps ...Stamp) (Envelope, error)

// Dispatch calls f.
func (f BusFunc) Dispatch(ctx context.Context, message any, stamps ...Stamp) (Envelope, error) {
	return f(ctx, message, stamps...)
}

// Next continues the middleware stack. A middleware that does not call it
// stops the stack.
//
// Symfony: StackInterface.
type Next func(ctx context.Context, env Envelope) (Envelope, error)

// Middleware processes an envelope and decides whether to call next.
//
// Symfony: MiddlewareInterface.
type Middleware interface {
	Handle(ctx context.Context, env Envelope, next Next) (Envelope, error)
}

// MiddlewareFunc adapts a function to the Middleware interface.
type MiddlewareFunc func(ctx context.Context, env Envelope, next Next) (Envelope, error)

// Handle calls f.
func (f MiddlewareFunc) Handle(ctx context.Context, env Envelope, next Next) (Envelope, error) {
	return f(ctx, env, next)
}

// MessageBus runs an envelope through an ordered list of middleware. It is
// safe for concurrent use.
//
// Symfony: MessageBus.
type MessageBus struct {
	middleware []Middleware
}

// NewBus returns a bus running the middleware in the given order. Symfony's
// default stack is AddBusNameStampMiddleware, the application middleware,
// SendMessageMiddleware, HandleMessageMiddleware. Nil entries are ignored.
func NewBus(middleware ...Middleware) *MessageBus {
	stack := make([]Middleware, 0, len(middleware))
	for _, m := range middleware {
		if m != nil {
			stack = append(stack, m)
		}
	}
	return &MessageBus{middleware: stack}
}

// Dispatch wraps message in an Envelope with the stamps and runs it through
// the middleware. It returns the envelope produced by the stack, which
// carries a HandledStamp per handler that ran or a SentStamp per transport it
// was sent to.
func (b *MessageBus) Dispatch(ctx context.Context, message any, stamps ...Stamp) (Envelope, error) {
	env := NewEnvelope(message, stamps...)
	if env.Message() == nil {
		return env, ErrNilMessage
	}
	return b.next(0)(ctx, env)
}

func (b *MessageBus) next(i int) Next {
	if i >= len(b.middleware) {
		return func(_ context.Context, env Envelope) (Envelope, error) { return env, nil }
	}
	return func(ctx context.Context, env Envelope) (Envelope, error) {
		return b.middleware[i].Handle(ctx, env, b.next(i+1))
	}
}

// AddBusNameStampMiddleware returns a middleware adding a BusNameStamp with
// busName to envelopes that do not carry one yet.
//
// Symfony: AddBusNameStampMiddleware.
func AddBusNameStampMiddleware(busName string) Middleware {
	return MiddlewareFunc(func(ctx context.Context, env Envelope, next Next) (Envelope, error) {
		if !Has[BusNameStamp](env) {
			env = env.With(BusNameStamp{BusName: busName})
		}
		return next(ctx, env)
	})
}

// RoutableBus dispatches an envelope on the bus named by its BusNameStamp and
// on a fallback bus otherwise. A worker consuming messages of several buses
// is given a RoutableBus.
//
// Symfony: RoutableMessageBus.
type RoutableBus struct {
	fallback Bus
	buses    map[string]Bus
}

// NewRoutableBus returns a RoutableBus. fallback may be nil, in which case an
// envelope without a BusNameStamp is an error.
func NewRoutableBus(fallback Bus, buses map[string]Bus) *RoutableBus {
	return &RoutableBus{fallback: fallback, buses: maps.Clone(buses)}
}

// Dispatch implements Bus.
func (b *RoutableBus) Dispatch(ctx context.Context, message any, stamps ...Stamp) (Envelope, error) {
	env := NewEnvelope(message, stamps...)
	if stamp, ok := Last[BusNameStamp](env); ok {
		bus, found := b.buses[stamp.BusName]
		if !found || bus == nil {
			return env, fmt.Errorf("messenger: bus %q named by the BusNameStamp does not exist", stamp.BusName)
		}
		return bus.Dispatch(ctx, env)
	}
	if b.fallback == nil {
		return env, errors.New("messenger: envelope has no BusNameStamp and no fallback bus is configured")
	}
	return b.fallback.Dispatch(ctx, env)
}
