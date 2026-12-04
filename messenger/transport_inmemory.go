package messenger

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"
)

// InMemoryTransport keeps messages in memory. It is meant for tests: nothing
// survives the process, and a received message that is neither acknowledged
// nor rejected is never redelivered. It is safe for concurrent use.
//
// Symfony: InMemoryTransport ("in-memory://").
type InMemoryTransport struct {
	clock      Clock
	serializer Serializer

	mu       sync.Mutex
	nextID   uint64
	pending  []*inMemoryItem
	inFlight map[string]*inMemoryItem
	sent     []Envelope
	acked    []Envelope
	rejected []Envelope
}

type inMemoryItem struct {
	id          string
	seq         uint64
	availableAt time.Time
	env         Envelope
}

// InMemoryOption configures an InMemoryTransport.
type InMemoryOption func(*InMemoryTransport)

// InMemoryClock sets the clock used to honour DelayStamp.
func InMemoryClock(clock Clock) InMemoryOption {
	return func(t *InMemoryTransport) {
		if clock != nil {
			t.clock = clock
		}
	}
}

// InMemorySerializer makes the transport encode and decode every envelope it
// is sent, so that a test catches unregistered message types and stamps that
// do not survive a real transport.
//
// Symfony: in-memory://?serialize=true.
func InMemorySerializer(serializer Serializer) InMemoryOption {
	return func(t *InMemoryTransport) { t.serializer = serializer }
}

// NewInMemoryTransport returns an empty in-memory transport.
func NewInMemoryTransport(opts ...InMemoryOption) *InMemoryTransport {
	t := &InMemoryTransport{clock: SystemClock(), inFlight: make(map[string]*inMemoryItem)}
	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	return t
}

// Send queues the envelope and returns it with its TransportMessageIDStamp.
// The message becomes available after its DelayStamp, if any. With
// InMemorySerializer, what is queued and recorded by Sent is the envelope as
// it comes back from the serializer, while the caller gets its own envelope
// back, as with a real transport.
func (t *InMemoryTransport) Send(ctx context.Context, env Envelope) (Envelope, error) {
	if err := ctx.Err(); err != nil {
		return env, err
	}
	env = stripTransportStamps(env)
	stored := env
	if t.serializer != nil {
		data, err := t.serializer.Encode(env)
		if err != nil {
			return env, err
		}
		decoded, err := t.serializer.Decode(data)
		if err != nil {
			return env, err
		}
		stored = stripTransportStamps(decoded)
	}
	delay, _ := Last[DelayStamp](stored)
	availableAt := t.clock.Now().Add(max(delay.Delay, 0))

	t.mu.Lock()
	defer t.mu.Unlock()
	t.nextID++
	id := TransportMessageIDStamp{ID: strconv.FormatUint(t.nextID, 10)}
	stored = stored.With(id)
	t.pending = append(t.pending, &inMemoryItem{id: id.ID, seq: t.nextID, availableAt: availableAt, env: stored})
	t.sent = append(t.sent, stored)
	return env.With(id), nil
}

// SendRaw queues a payload that could not be decoded, so that the transport
// can stand in for a failure transport in tests. It is received as an
// UndecodableMessage, unless the transport has a serializer that decodes it.
// It implements RawSender.
func (t *InMemoryTransport) SendRaw(ctx context.Context, payload []byte, reason string) error {
	return t.SendRawMessage(ctx, RawMessage{Payload: payload, Reason: reason})
}

// SendRawMessage is SendRaw keeping the origin of the payload: the envelope
// it queues carries a SentToFailureTransportStamp naming
// raw.OriginalReceiverName, unless the decoded payload already has one. It
// implements RawMessageSender.
func (t *InMemoryTransport) SendRawMessage(ctx context.Context, raw RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stored := NewEnvelope(UndecodableMessage{
		Payload: slices.Clone(raw.Payload),
		Err:     &MessageDecodingFailedError{Err: errors.New(raw.Reason)},
	})
	if t.serializer != nil {
		if decoded, err := t.serializer.Decode(raw.Payload); err == nil && decoded.Message() != nil {
			stored = stripTransportStamps(decoded)
		}
	}
	stored = withOrigin(stored, raw.OriginalReceiverName)
	availableAt := t.clock.Now()

	t.mu.Lock()
	defer t.mu.Unlock()
	t.nextID++
	id := TransportMessageIDStamp{ID: strconv.FormatUint(t.nextID, 10)}
	stored = stored.With(id)
	t.pending = append(t.pending, &inMemoryItem{id: id.ID, seq: t.nextID, availableAt: availableAt, env: stored})
	t.sent = append(t.sent, stored)
	return nil
}

// Get returns at most one envelope: the available message with the earliest
// availability time, the oldest one first among equals.
func (t *InMemoryTransport) Get(ctx context.Context) ([]Envelope, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := t.clock.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	best := -1
	for i, item := range t.pending {
		if item.availableAt.After(now) {
			continue
		}
		if best < 0 || item.availableAt.Before(t.pending[best].availableAt) {
			best = i
		}
	}
	if best < 0 {
		return nil, nil
	}
	item := t.pending[best]
	t.pending = slices.Delete(t.pending, best, best+1)
	t.inFlight[item.id] = item
	return []Envelope{item.env}, nil
}

// Ack acknowledges an envelope returned by Get or Send.
func (t *InMemoryTransport) Ack(_ context.Context, env Envelope) error {
	item, err := t.remove(env)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.acked = append(t.acked, item.env)
	t.mu.Unlock()
	return nil
}

// Reject rejects an envelope returned by Get or Send.
func (t *InMemoryTransport) Reject(_ context.Context, env Envelope) error {
	item, err := t.remove(env)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.rejected = append(t.rejected, item.env)
	t.mu.Unlock()
	return nil
}

func (t *InMemoryTransport) remove(env Envelope) (*inMemoryItem, error) {
	stamp, ok := Last[TransportMessageIDStamp](env)
	if !ok {
		return nil, fmt.Errorf("%w: the envelope has no TransportMessageIDStamp", ErrMessageNotFound)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if item, ok := t.inFlight[stamp.ID]; ok {
		delete(t.inFlight, stamp.ID)
		return item, nil
	}
	for i, item := range t.pending {
		if item.id == stamp.ID {
			t.pending = slices.Delete(t.pending, i, i+1)
			return item, nil
		}
	}
	return nil, fmt.Errorf("%w: id %q", ErrMessageNotFound, stamp.ID)
}

// MessageCount returns the number of messages available now: neither delayed
// nor already received.
func (t *InMemoryTransport) MessageCount(context.Context) (int, error) {
	now := t.clock.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, item := range t.pending {
		if !item.availableAt.After(now) {
			n++
		}
	}
	return n, nil
}

// Sent returns every envelope sent to the transport since the last Reset,
// whatever happened to it afterwards.
func (t *InMemoryTransport) Sent() []Envelope {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.sent)
}

// Pending returns the envelopes waiting to be received, delayed ones
// included.
func (t *InMemoryTransport) Pending() []Envelope {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Envelope, len(t.pending))
	for i, item := range t.pending {
		out[i] = item.env
	}
	return out
}

// Acknowledged returns the acknowledged envelopes since the last Reset.
func (t *InMemoryTransport) Acknowledged() []Envelope {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.acked)
}

// Rejected returns the rejected envelopes since the last Reset.
func (t *InMemoryTransport) Rejected() []Envelope {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.rejected)
}

// Reset forgets every message and every recorded envelope.
//
// Symfony: InMemoryTransport::reset.
func (t *InMemoryTransport) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pending = nil
	t.inFlight = make(map[string]*inMemoryItem)
	t.sent, t.acked, t.rejected = nil, nil, nil
}

// stripTransportStamps removes the stamps that describe one delivery by one
// transport and make no sense on a message being sent again.
func stripTransportStamps(env Envelope) Envelope {
	keep := true
	for _, stamp := range env.stamps {
		if isTransportStamp(stamp) {
			keep = false
			break
		}
	}
	if keep {
		return env
	}
	out := make([]Stamp, 0, len(env.stamps))
	for _, stamp := range env.stamps {
		if !isTransportStamp(stamp) {
			out = append(out, stamp)
		}
	}
	return Envelope{message: env.message, stamps: out}
}

// withOrigin adds a SentToFailureTransportStamp naming origin to an envelope
// that has none, so that a message parked raw is replayed as received from
// the transport it failed on.
func withOrigin(env Envelope, origin string) Envelope {
	if origin == "" || Has[SentToFailureTransportStamp](env) {
		return env
	}
	return env.With(SentToFailureTransportStamp{OriginalReceiverName: origin})
}

func isTransportStamp(stamp Stamp) bool {
	switch stamp.(type) {
	case TransportMessageIDStamp, StaleRedeliveryStamp, fileClaimStamp:
		return true
	}
	return false
}
