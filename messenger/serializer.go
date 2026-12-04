package messenger

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
)

// Serializer encodes envelopes for durable transports and decodes them back.
// Decode must return a *MessageDecodingFailedError for a payload it cannot
// turn into an envelope.
//
// Symfony: SerializerInterface.
type Serializer interface {
	Encode(env Envelope) ([]byte, error)
	Decode(data []byte) (Envelope, error)
}

// ErrUnregisteredMessage is returned (wrapped) by JSONSerializer.Encode for a
// message whose type is not in the TypeRegistry.
var ErrUnregisteredMessage = errors.New("messenger: message type is not registered")

// MessageDecodingFailedError is returned by Serializer.Decode for a malformed
// payload or an unknown message type. Such a message can never be handled by
// this build of the application: the worker rejects it instead of retrying.
//
// Symfony: MessageDecodingFailedException.
type MessageDecodingFailedError struct {
	// TypeName is the message type name found in the payload, when the
	// payload could be read that far.
	TypeName string
	// Err is the cause.
	Err error
}

// Error implements error.
func (e *MessageDecodingFailedError) Error() string {
	if e.TypeName != "" {
		return fmt.Sprintf("messenger: cannot decode message of type %q: %v", e.TypeName, e.Err)
	}
	return fmt.Sprintf("messenger: cannot decode message: %v", e.Err)
}

// Unwrap returns the cause.
func (e *MessageDecodingFailedError) Unwrap() error { return e.Err }

// TypeRegistry maps wire names to Go types for messages and stamps. Go cannot
// instantiate a type from its name, so every message that goes through a
// durable transport must be registered, in the producer and in the consumer.
// It is safe for concurrent use.
type TypeRegistry struct {
	mu       sync.RWMutex
	messages typeTable
	stamps   typeTable
}

type typeTable struct {
	byName map[string]reflect.Type
	byType map[reflect.Type]string
}

func newTypeTable() typeTable {
	return typeTable{byName: make(map[string]reflect.Type), byType: make(map[reflect.Type]string)}
}

// add binds names to t. The first name ever bound to a type is the one used
// to encode it; the others are aliases accepted when decoding.
func (tt *typeTable) add(kind string, t reflect.Type, names []string) error {
	if t.Kind() == reflect.Interface {
		return fmt.Errorf("messenger: cannot register %s type %s: an interface type cannot be decoded, register the concrete types", kind, t)
	}
	if len(names) == 0 {
		names = []string{defaultTypeName(t)}
	}
	for _, name := range names {
		if name == "" {
			return fmt.Errorf("messenger: cannot register %s type %s under an empty name", kind, t)
		}
		if bound, ok := tt.byName[name]; ok && bound != t {
			return fmt.Errorf("messenger: %s name %q is already registered for %s, cannot register it for %s", kind, name, bound, t)
		}
	}
	for _, name := range names {
		tt.byName[name] = t
		if _, ok := tt.byType[t]; !ok {
			tt.byType[t] = name
		}
	}
	return nil
}

// Wire names of the built-in stamps that survive a transport.
const (
	stampNameDelay                  = "messenger.delay"
	stampNameRedelivery             = "messenger.redelivery"
	stampNameBusName                = "messenger.bus_name"
	stampNameErrorDetails           = "messenger.error_details"
	stampNameTransportMessageID     = "messenger.transport_message_id"
	stampNameHandled                = "messenger.handled"
	stampNameSentToFailureTransport = "messenger.sent_to_failure_transport"
)

// NewTypeRegistry returns a registry that knows the built-in stamps which
// survive a transport: DelayStamp, RedeliveryStamp, BusNameStamp,
// ErrorDetailsStamp, TransportMessageIDStamp, HandledStamp (handler name
// only) and SentToFailureTransportStamp.
func NewTypeRegistry() *TypeRegistry {
	r := &TypeRegistry{messages: newTypeTable(), stamps: newTypeTable()}
	builtins := []struct {
		t    reflect.Type
		name string
	}{
		{reflect.TypeFor[DelayStamp](), stampNameDelay},
		{reflect.TypeFor[RedeliveryStamp](), stampNameRedelivery},
		{reflect.TypeFor[BusNameStamp](), stampNameBusName},
		{reflect.TypeFor[ErrorDetailsStamp](), stampNameErrorDetails},
		{reflect.TypeFor[TransportMessageIDStamp](), stampNameTransportMessageID},
		{reflect.TypeFor[HandledStamp](), stampNameHandled},
		{reflect.TypeFor[SentToFailureTransportStamp](), stampNameSentToFailureTransport},
	}
	for _, b := range builtins {
		// The names are distinct constants, registration cannot fail.
		_ = r.stamps.add("stamp", b.t, []string{b.name})
	}
	return r
}

// RegisterMessage makes messages of type M encodable and decodable. Without
// name, M is registered under its package-path-qualified type name (see
// TypeName), which breaks stored messages when the type is renamed or moved:
// prefer an explicit, stable name. With several names, the first one encodes
// M and the others are aliases accepted when decoding, which is how a type is
// renamed without losing in-flight messages.
//
// It returns an error, and registers nothing, when a name is already bound to
// another type or when M is an interface type. Registering the same type
// under the same name again is a no-op.
func RegisterMessage[M any](r *TypeRegistry, name ...string) error {
	if r == nil {
		return errors.New("messenger: RegisterMessage called with a nil *TypeRegistry")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.messages.add("message", reflect.TypeFor[M](), name)
}

// RegisterStamp makes stamps of type S survive a durable transport. Stamps
// that are not registered are dropped when the envelope is encoded. The rules
// for names are those of RegisterMessage.
func RegisterStamp[S Stamp](r *TypeRegistry, name ...string) error {
	if r == nil {
		return errors.New("messenger: RegisterStamp called with a nil *TypeRegistry")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stamps.add("stamp", reflect.TypeFor[S](), name)
}

// TypeName returns the default wire name of M: its package path and type
// name, e.g. "github.com/acme/shop/order.Placed", with a leading "*" for a
// pointer type.
func TypeName[M any]() string { return defaultTypeName(reflect.TypeFor[M]()) }

func defaultTypeName(t reflect.Type) string {
	if t.Kind() == reflect.Pointer {
		return "*" + defaultTypeName(t.Elem())
	}
	if t.Name() != "" && t.PkgPath() != "" {
		return t.PkgPath() + "." + t.Name()
	}
	return t.String()
}

// JSONSerializer encodes envelopes as JSON documents of the form
//
//	{"type":"app.order_placed","stamps":[{"type":"messenger.delay","value":{...}}],"message":{...}}
//
// The message and the stamps are encoded with encoding/json, so the usual
// struct tags apply. It is safe for concurrent use.
//
// Symfony: Transport\Serialization\Serializer.
type JSONSerializer struct {
	registry *TypeRegistry
}

// NewJSONSerializer returns a serializer resolving type names with registry.
// A nil registry is replaced by an empty one, which can encode no message.
func NewJSONSerializer(registry *TypeRegistry) *JSONSerializer {
	if registry == nil {
		registry = NewTypeRegistry()
	}
	return &JSONSerializer{registry: registry}
}

type wireEnvelope struct {
	Type    string          `json:"type"`
	Stamps  []wireStamp     `json:"stamps,omitempty"`
	Message json.RawMessage `json:"message"`
}

type wireStamp struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

// Encode implements Serializer. Stamps whose type is not registered are
// dropped, and so is the HandledStamp of a handler without a stable name (see
// HandlerName). It fails when the message type is not registered or when the
// message or a registered stamp cannot be marshalled.
func (s *JSONSerializer) Encode(env Envelope) ([]byte, error) {
	message := env.Message()
	if message == nil {
		return nil, errors.New("messenger: cannot encode an envelope without message")
	}
	msgType := reflect.TypeOf(message)
	if v := reflect.ValueOf(message); v.Kind() == reflect.Pointer && v.IsNil() {
		return nil, fmt.Errorf("messenger: cannot encode a nil %s message", msgType)
	}

	s.registry.mu.RLock()
	name, ok := s.registry.messages.byType[msgType]
	stampNames := make([]string, len(env.stamps))
	for i, stamp := range env.stamps {
		if handled, isHandled := stamp.(HandledStamp); isHandled && handled.volatile {
			// The handler name means nothing outside this process.
			continue
		}
		stampNames[i] = s.registry.stamps.byType[reflect.TypeOf(stamp)]
	}
	s.registry.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s; register it with messenger.RegisterMessage[%s](registry) in the producer and in the consumer", ErrUnregisteredMessage, msgType, msgType)
	}

	body, err := json.Marshal(message)
	if err != nil {
		return nil, fmt.Errorf("messenger: cannot encode message %s: %w", msgType, err)
	}
	wire := wireEnvelope{Type: name, Message: body}
	for i, stamp := range env.stamps {
		if stampNames[i] == "" {
			continue
		}
		value, err := json.Marshal(stamp)
		if err != nil {
			return nil, fmt.Errorf("messenger: cannot encode stamp %T of message %s: %w", stamp, msgType, err)
		}
		wire.Stamps = append(wire.Stamps, wireStamp{Type: stampNames[i], Value: value})
	}
	data, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("messenger: cannot encode envelope of message %s: %w", msgType, err)
	}
	return data, nil
}

// Decode implements Serializer. Every failure is a
// *MessageDecodingFailedError. A stamp of an unknown type is ignored, so that
// a consumer older than the producer still handles the message; a stamp of a
// known type that does not decode is an error.
func (s *JSONSerializer) Decode(data []byte) (Envelope, error) {
	var wire wireEnvelope
	if err := json.Unmarshal(data, &wire); err != nil {
		return Envelope{}, &MessageDecodingFailedError{Err: fmt.Errorf("malformed envelope: %w", err)}
	}
	if wire.Type == "" {
		return Envelope{}, &MessageDecodingFailedError{Err: errors.New(`malformed envelope: no "type"`)}
	}

	s.registry.mu.RLock()
	msgType, ok := s.registry.messages.byName[wire.Type]
	stampTypes := make([]reflect.Type, len(wire.Stamps))
	for i, stamp := range wire.Stamps {
		stampTypes[i] = s.registry.stamps.byName[stamp.Type]
	}
	s.registry.mu.RUnlock()
	if !ok {
		return Envelope{}, &MessageDecodingFailedError{
			TypeName: wire.Type,
			Err:      errors.New("unknown message type; register it with messenger.RegisterMessage in this consumer"),
		}
	}
	if len(wire.Message) == 0 {
		return Envelope{}, &MessageDecodingFailedError{TypeName: wire.Type, Err: errors.New(`malformed envelope: no "message"`)}
	}

	message, err := decodeValue(msgType, wire.Message)
	if err != nil {
		return Envelope{}, &MessageDecodingFailedError{TypeName: wire.Type, Err: fmt.Errorf("malformed message body: %w", err)}
	}
	stamps := make([]Stamp, 0, len(wire.Stamps))
	for i, stamp := range wire.Stamps {
		if stampTypes[i] == nil {
			continue
		}
		value, err := decodeValue(stampTypes[i], stamp.Value)
		if err != nil {
			return Envelope{}, &MessageDecodingFailedError{TypeName: wire.Type, Err: fmt.Errorf("malformed stamp %q: %w", stamp.Type, err)}
		}
		stamps = append(stamps, value)
	}
	return Envelope{message: message, stamps: stamps}, nil
}

// decodeValue unmarshals raw into a new value of type t. For a pointer type
// the result is a non-nil pointer.
func decodeValue(t reflect.Type, raw json.RawMessage) (any, error) {
	target := reflect.New(t)
	if err := json.Unmarshal(raw, target.Interface()); err != nil {
		return nil, err
	}
	value := target.Elem()
	if t.Kind() == reflect.Pointer && value.IsNil() {
		return nil, errors.New("null value")
	}
	return value.Interface(), nil
}
