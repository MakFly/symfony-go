package messenger

import (
	"context"
	"errors"
)

// ErrSyncTransportReceive is returned by the receiving half of SyncTransport:
// a message sent to it is handled immediately, there is never anything to
// consume.
var ErrSyncTransportReceive = errors.New("messenger: the sync transport handles messages immediately, it cannot be consumed")

// SyncTransport handles a message as soon as it is sent, by dispatching it
// again on the bus with a ReceivedStamp so that the send middleware lets it
// through to the handlers. It gives a message the routing of an asynchronous
// one while keeping it synchronous, typically in development or in tests.
//
// Symfony: SyncTransport ("sync://").
type SyncTransport struct {
	bus  Bus
	name string
}

// NewSyncTransport returns a sync transport handling messages on bus. bus is
// usually the bus the transport is a sender of; BusFunc helps declaring it
// before the bus exists.
func NewSyncTransport(bus Bus) *SyncTransport {
	return &SyncTransport{bus: bus, name: "sync"}
}

// Send handles the envelope on the bus and returns the handled envelope, with
// its HandledStamps. A handler error is returned to the dispatcher.
func (t *SyncTransport) Send(ctx context.Context, env Envelope) (Envelope, error) {
	if t.bus == nil {
		return env, errors.New("messenger: the sync transport has no bus")
	}
	return t.bus.Dispatch(ctx, env.With(ReceivedStamp{TransportName: t.name}))
}

// Get always fails with ErrSyncTransportReceive.
func (t *SyncTransport) Get(context.Context) ([]Envelope, error) {
	return nil, ErrSyncTransportReceive
}

// Ack always fails with ErrSyncTransportReceive.
func (t *SyncTransport) Ack(context.Context, Envelope) error { return ErrSyncTransportReceive }

// Reject always fails with ErrSyncTransportReceive.
func (t *SyncTransport) Reject(context.Context, Envelope) error { return ErrSyncTransportReceive }
