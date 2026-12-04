package messenger

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Sender sends an envelope to a transport. It returns the envelope as stored,
// usually with a TransportMessageIDStamp. When Send returns an error the
// message must be assumed not stored, although a transport may have stored it
// anyway (the error may come after the write): sending again can duplicate.
//
// Symfony: SenderInterface.
type Sender interface {
	Send(ctx context.Context, env Envelope) (Envelope, error)
}

// Receiver receives envelopes from a transport.
//
// Get is a non-blocking poll: it returns the envelopes ready now, none when
// the transport is empty, and never a message whose DelayStamp is not due.
// A returned envelope is reserved for the caller until it is passed to Ack
// or Reject. Receivers should return small batches (the built-in ones return
// one envelope): a worker asked to stop abandons the part of a batch it has
// not started, and those envelopes wait for the transport to redeliver them.
//
// A payload that cannot be decoded is not an error of Get: the receiver
// returns an envelope whose message is an UndecodableMessage, so that the
// worker can reject it instead of receiving it forever.
//
// Symfony: ReceiverInterface.
type Receiver interface {
	Get(ctx context.Context) ([]Envelope, error)
	// Ack acknowledges a handled envelope, removing it from the transport.
	Ack(ctx context.Context, env Envelope) error
	// Reject removes an envelope that will not be handled by this delivery.
	Reject(ctx context.Context, env Envelope) error
}

// Transport is both a Sender and a Receiver.
//
// Symfony: TransportInterface.
type Transport interface {
	Sender
	Receiver
}

// MessageCounter is implemented by receivers that can count the messages
// ready to be received.
//
// Symfony: MessageCountAwareInterface.
type MessageCounter interface {
	MessageCount(ctx context.Context) (int, error)
}

// Setupable is implemented by transports that need their storage created.
//
// Symfony: SetupableTransportInterface (messenger:setup-transports).
type Setupable interface {
	Setup(ctx context.Context) error
}

// Keepaliver is implemented by receivers whose reservation of a message
// expires: Keepalive tells the transport that the envelope, returned by Get
// and neither acknowledged nor rejected yet, is still being handled, so that
// it is not delivered to another worker meanwhile. It returns an error
// wrapping ErrMessageNotFound when the reservation is already lost (the
// message was acknowledged, or redelivered after its timeout).
//
// The worker calls it periodically while a message is being handled (see
// WithKeepalive): the transport's redelivery timeout must be longer than that
// interval for the keep-alive to have any effect.
//
// Symfony: KeepaliveReceiverInterface.
type Keepaliver interface {
	Keepalive(ctx context.Context, env Envelope) error
}

// RawSender is implemented by senders able to store a payload they cannot
// decode. The worker uses it to park an UndecodableMessage in the failure
// transport instead of dropping it; reason says why decoding failed.
//
// A sender that can also remember which transport the payload came from
// implements RawMessageSender, which the worker prefers.
//
// A payload stored this way must come back from Get, as the Payload of an
// UndecodableMessage, unchanged — or at least unchanged after one more round
// trip, not wrapped again each time: the worker recognizes a payload
// circulating between a failure transport and itself by its content.
type RawSender interface {
	SendRaw(ctx context.Context, payload []byte, reason string) error
}

// RawMessage is a payload that could not be decoded, on its way to the
// failure transport.
type RawMessage struct {
	// Payload is the raw payload, as the receiver returned it in its
	// UndecodableMessage.
	Payload []byte
	// Reason says why decoding failed.
	Reason string
	// OriginalReceiverName is the transport the message was received from
	// before it failed. It must come back as a SentToFailureTransportStamp
	// when the message is received from the failure transport, decodable or
	// not, so that a replay handles it as on that transport (FromTransport).
	OriginalReceiverName string
}

// RawMessageSender is a RawSender that keeps the origin of the payload. The
// worker uses SendRawMessage when the failure transport implements it, and
// SendRaw otherwise.
type RawMessageSender interface {
	SendRawMessage(ctx context.Context, raw RawMessage) error
}

// UndecodableMessage is the message of an envelope whose payload a receiver
// could not decode. Payload is the raw payload and Err the decoding error,
// normally a *MessageDecodingFailedError.
type UndecodableMessage struct {
	Payload []byte
	Err     error
}

// The built-in types implement the interfaces they are documented to.
var (
	_ Bus            = (*MessageBus)(nil)
	_ Bus            = (*RoutableBus)(nil)
	_ Serializer     = (*JSONSerializer)(nil)
	_ Transport      = (*SyncTransport)(nil)
	_ Transport      = (*InMemoryTransport)(nil)
	_ Transport      = (*FileTransport)(nil)
	_ MessageCounter = (*InMemoryTransport)(nil)
	_ MessageCounter = (*FileTransport)(nil)
	_ RawSender      = (*InMemoryTransport)(nil)
	_ RawSender      = (*FileTransport)(nil)
	_ Setupable      = (*FileTransport)(nil)
	_ Keepaliver     = (*FileTransport)(nil)

	_ RawMessageSender = (*InMemoryTransport)(nil)
	_ RawMessageSender = (*FileTransport)(nil)
)

// ErrMessageNotFound is returned by Ack and Reject for an envelope the
// transport does not hold: it was not received from it, or it was already
// acknowledged, rejected or redelivered.
var ErrMessageNotFound = errors.New("messenger: message not found in transport")

// TransportOptions carries the collaborators a TransportFactory may need.
type TransportOptions struct {
	// Name is the name the transport is configured under. The sync transport
	// uses it in the ReceivedStamp it adds.
	Name string
	// Serializer encodes messages for durable transports. It is required by
	// file:// and optional for in-memory://?serialize=true.
	Serializer Serializer
	// Bus is the bus the sync:// transport handles messages on.
	Bus Bus
	// Clock overrides the system clock, for tests.
	Clock Clock
}

// TransportFactory creates transports from a DSN.
//
// Symfony: TransportFactoryInterface.
type TransportFactory interface {
	// Supports reports whether the factory handles the DSN.
	Supports(dsn string) bool
	// Create builds the transport.
	Create(dsn string, opts TransportOptions) (Transport, error)
}

// NewTransportFromDSN creates a transport from a DSN, the way Symfony does
// from MESSENGER_TRANSPORT_DSN. The given factories are tried first, then the
// built-in ones:
//
//	sync://                       handle immediately on opts.Bus
//	in-memory://                  keep messages in memory, for tests
//	in-memory://?serialize=true   same, through opts.Serializer
//	file://<dir>                  durable spool directory (see FileTransport);
//	                              file:///var/spool/app is absolute,
//	                              file://var/spool is relative. Option:
//	                              ?visibility_timeout=1h (or a number of seconds)
//
// An unsupported DSN is an error that names the scheme only, because a DSN
// may contain credentials.
func NewTransportFromDSN(dsn string, opts TransportOptions, factories ...TransportFactory) (Transport, error) {
	all := make([]TransportFactory, 0, len(factories)+3)
	for _, f := range factories {
		if f != nil {
			all = append(all, f)
		}
	}
	all = append(all, SyncTransportFactory{}, InMemoryTransportFactory{}, FileTransportFactory{})
	for _, f := range all {
		if f.Supports(dsn) {
			return f.Create(dsn, opts)
		}
	}
	scheme, _, found := strings.Cut(dsn, "://")
	if !found {
		return nil, errors.New(`messenger: invalid transport DSN: expected "<scheme>://...", e.g. "file:///var/spool/app" or "in-memory://"`)
	}
	return nil, fmt.Errorf("messenger: no transport supports the %q DSN scheme; built-in schemes are sync://, in-memory:// and file://", scheme)
}

// SyncTransportFactory creates SyncTransport from "sync://" DSNs.
type SyncTransportFactory struct{}

// Supports implements TransportFactory.
func (SyncTransportFactory) Supports(dsn string) bool { return strings.HasPrefix(dsn, "sync://") }

// Create implements TransportFactory. It requires opts.Bus.
func (SyncTransportFactory) Create(dsn string, opts TransportOptions) (Transport, error) {
	if _, err := parseDSNOptions(dsn, "sync://"); err != nil {
		return nil, err
	}
	if opts.Bus == nil {
		return nil, errors.New("messenger: the sync:// transport needs TransportOptions.Bus")
	}
	t := NewSyncTransport(opts.Bus)
	if opts.Name != "" {
		t.name = opts.Name
	}
	return t, nil
}

// InMemoryTransportFactory creates InMemoryTransport from "in-memory://"
// DSNs.
type InMemoryTransportFactory struct{}

// Supports implements TransportFactory.
func (InMemoryTransportFactory) Supports(dsn string) bool {
	return strings.HasPrefix(dsn, "in-memory://")
}

// Create implements TransportFactory.
func (InMemoryTransportFactory) Create(dsn string, opts TransportOptions) (Transport, error) {
	parsed, err := parseDSNOptions(dsn, "in-memory://", "serialize")
	if err != nil {
		return nil, err
	}
	var options []InMemoryOption
	if opts.Clock != nil {
		options = append(options, InMemoryClock(opts.Clock))
	}
	if raw, ok := parsed.options["serialize"]; ok {
		serialize, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("messenger: in-memory:// option serialize=%q is not a boolean", raw)
		}
		if serialize {
			if opts.Serializer == nil {
				return nil, errors.New("messenger: in-memory://?serialize=true needs TransportOptions.Serializer")
			}
			options = append(options, InMemorySerializer(opts.Serializer))
		}
	}
	return NewInMemoryTransport(options...), nil
}

// FileTransportFactory creates FileTransport from "file://<dir>" DSNs.
type FileTransportFactory struct{}

// Supports implements TransportFactory.
func (FileTransportFactory) Supports(dsn string) bool { return strings.HasPrefix(dsn, "file://") }

// Create implements TransportFactory. It requires opts.Serializer.
func (FileTransportFactory) Create(dsn string, opts TransportOptions) (Transport, error) {
	parsed, err := parseDSNOptions(dsn, "file://", "visibility_timeout")
	if err != nil {
		return nil, err
	}
	if parsed.path == "" {
		return nil, errors.New(`messenger: the file:// transport needs a directory, e.g. "file:///var/spool/app/async"`)
	}
	if opts.Serializer == nil {
		return nil, errors.New("messenger: the file:// transport needs TransportOptions.Serializer")
	}
	var options []FileOption
	if opts.Clock != nil {
		options = append(options, FileClock(opts.Clock))
	}
	if raw, ok := parsed.options["visibility_timeout"]; ok {
		timeout, err := parseDSNDuration(raw)
		if err != nil || timeout <= 0 {
			return nil, fmt.Errorf(`messenger: file:// option visibility_timeout=%q must be a positive duration such as "30m" or a number of seconds`, raw)
		}
		options = append(options, FileVisibilityTimeout(timeout))
	}
	return NewFileTransport(parsed.path, opts.Serializer, options...)
}

type parsedDSN struct {
	path    string
	options map[string]string
}

// parseDSNOptions splits "<prefix><path>?<query>" and rejects query options
// that are not in allowed, so that a typo is not silently ignored.
func parseDSNOptions(dsn, prefix string, allowed ...string) (parsedDSN, error) {
	rest := strings.TrimPrefix(dsn, prefix)
	rawPath, rawQuery, _ := strings.Cut(rest, "?")
	path, err := url.PathUnescape(rawPath)
	if err != nil {
		return parsedDSN{}, fmt.Errorf("messenger: invalid %s DSN path: %w", prefix, err)
	}
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return parsedDSN{}, fmt.Errorf("messenger: invalid %s DSN options: %w", prefix, err)
	}
	parsed := parsedDSN{path: path, options: make(map[string]string, len(query))}
	for key, values := range query {
		known := false
		for _, name := range allowed {
			if key == name {
				known = true
			}
		}
		if !known {
			supported := "none"
			if len(allowed) > 0 {
				sorted := append([]string(nil), allowed...)
				sort.Strings(sorted)
				supported = strings.Join(sorted, ", ")
			}
			return parsedDSN{}, fmt.Errorf("messenger: unknown %s DSN option %q (supported: %s)", prefix, key, supported)
		}
		parsed.options[key] = values[len(values)-1]
	}
	return parsed, nil
}

// parseDSNDuration accepts a Go duration ("90s", "1h") or, like Symfony's
// redeliver_timeout, a plain number of seconds.
func parseDSNDuration(raw string) (time.Duration, error) {
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		const maxSeconds = int64(1<<63-1) / int64(time.Second)
		if seconds > maxSeconds || seconds < -maxSeconds {
			return 0, fmt.Errorf("duration %q is too large", raw)
		}
		return time.Duration(seconds) * time.Second, nil
	}
	return time.ParseDuration(raw)
}
