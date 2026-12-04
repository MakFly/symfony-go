// Package symfonyserializer encodes Messenger envelopes the way Symfony's
// Serializer-based messenger serializer does
// (messenger.transport.symfony_serializer, JSON format): a body, which is
// the message as a JSON object, and headers carrying its PHP class and its
// stamps. The transports that exchange messages with a Symfony PHP
// application — doctrine://, redis://, amqp:// — all speak it.
//
// On the Symfony side the transport must be configured with
// "serializer: messenger.transport.symfony_serializer": the default
// serializer writes PHP's own serialization format, which only PHP reads.
package symfonyserializer

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MakFly/symfony-go/messenger"
)

const (
	headerType        = "type"
	headerContentType = "Content-Type"
	stampHeaderPrefix = "X-Message-Stamp-"
	symfonyStamps     = `Symfony\Component\Messenger\Stamp\`

	stampBusName     = stampHeaderPrefix + symfonyStamps + "BusNameStamp"
	stampDelay       = stampHeaderPrefix + symfonyStamps + "DelayStamp"
	stampRedelivery  = stampHeaderPrefix + symfonyStamps + "RedeliveryStamp"
	stampErrorDetail = stampHeaderPrefix + symfonyStamps + "ErrorDetailsStamp"
	stampSentToFail  = stampHeaderPrefix + symfonyStamps + "SentToFailureTransportStamp"
)

// ForeignStamps holds the stamps of a received message that this package
// does not understand — the stamps of the PHP application, typically — as
// the raw headers they travelled in. They are written back unchanged when
// the message is sent again (a retry, the failure transport), so that
// nothing the other side put on the message is lost on its way through Go.
type ForeignStamps struct {
	// Headers maps "X-Message-Stamp-<PHP class>" to its JSON value.
	Headers map[string]string
}

// Serializer encodes messages the way Symfony's Serializer-based messenger
// serializer does (messenger.transport.symfony_serializer, JSON format): the
// body is the message as a JSON object, and the headers carry its PHP class
// and its stamps.
//
// It is safe for concurrent use once the message types are mapped.
type Serializer struct {
	mu      sync.RWMutex
	byClass map[string]reflect.Type
	byType  map[reflect.Type]string
}

// NewSerializer returns a serializer knowing no message type yet: see [Map].
func NewSerializer() *Serializer {
	return &Serializer{byClass: map[string]reflect.Type{}, byType: map[reflect.Type]string{}}
}

// Map declares that the Go type M travels as the PHP class phpClass, written
// without leading backslash: `App\Message\OrderPaid`. The JSON form of M
// must be the one of the PHP class: tag the fields with the PHP property
// names (`json:"orderId"`).
func Map[M any](s *Serializer, phpClass string) error {
	t := reflect.TypeFor[M]()
	if t.Kind() == reflect.Interface {
		return fmt.Errorf("symfonyserializer: cannot map the interface %s: map the concrete message types", t)
	}
	if phpClass == "" || strings.HasPrefix(phpClass, `\`) || strings.ContainsAny(phpClass, " \t\r\n/") {
		return fmt.Errorf("symfonyserializer: %q is not a PHP class name; expected something like `App\\Message\\OrderPaid`", phpClass)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if bound, ok := s.byClass[phpClass]; ok && bound != t {
		return fmt.Errorf("symfonyserializer: the PHP class %s is already mapped to %s", phpClass, bound)
	}
	if bound, ok := s.byType[t]; ok && bound != phpClass {
		return fmt.Errorf("symfonyserializer: %s is already mapped to the PHP class %s", t, bound)
	}
	s.byClass[phpClass] = t
	s.byType[t] = phpClass
	return nil
}

// Classes returns the PHP classes this serializer knows, sorted.
func (s *Serializer) Classes() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	classes := make([]string, 0, len(s.byClass))
	for class := range s.byClass {
		classes = append(classes, class)
	}
	sort.Strings(classes)
	return classes
}

// The JSON shapes Symfony's ObjectNormalizer gives the stamps this package
// exchanges: one property per getter.
type (
	wireBusName struct {
		BusName string `json:"busName"`
	}
	wireDelay struct {
		Delay int64 `json:"delay"` // milliseconds
	}
	wireRedelivery struct {
		RetryCount    int    `json:"retryCount"`
		RedeliveredAt string `json:"redeliveredAt,omitempty"`
	}
	wireErrorDetails struct {
		ExceptionClass   string          `json:"exceptionClass"`
		ExceptionCode    json.RawMessage `json:"exceptionCode"`
		ExceptionMessage string          `json:"exceptionMessage"`
		FlattenException json.RawMessage `json:"flattenException"`
	}
	wireSentToFailure struct {
		OriginalReceiverName string `json:"originalReceiverName"`
	}
)

// Encode returns the body and the headers of an envelope.
//
// Only what the other side can read is written: the stamps Symfony has a
// class for (bus name, delay, redelivery, error details, sent to failure
// transport) and the [ForeignStamps] received earlier. Symfony refuses a
// message carrying a stamp header whose class it does not know.
func (s *Serializer) Encode(env messenger.Envelope) (body string, headers map[string]string, err error) {
	message := env.Message()
	if message == nil {
		return "", nil, errors.New("symfonyserializer: cannot encode an envelope without message")
	}
	t := reflect.TypeOf(message)
	s.mu.RLock()
	class, ok := s.byType[t]
	s.mu.RUnlock()
	if !ok {
		return "", nil, fmt.Errorf("%w: %s has no PHP class; declare it with symfonyserializer.Map", messenger.ErrUnregisteredMessage, t)
	}
	data, err := json.Marshal(message)
	if err != nil {
		return "", nil, fmt.Errorf("symfonyserializer: cannot encode the message %s: %w", t, err)
	}
	if len(data) == 0 || data[0] != '{' {
		return "", nil, fmt.Errorf("symfonyserializer: the message %s does not encode as a JSON object, which is what a PHP class is read from", t)
	}

	headers = map[string]string{headerType: class, headerContentType: "application/json"}
	grouped := map[string][]any{}
	for _, stamp := range env.Stamps() {
		switch stamp := stamp.(type) {
		case ForeignStamps:
			for name, value := range stamp.Headers {
				if strings.HasPrefix(name, stampHeaderPrefix) {
					headers[name] = value
				}
			}
		case messenger.BusNameStamp:
			grouped[stampBusName] = append(grouped[stampBusName], wireBusName{BusName: stamp.BusName})
		case messenger.DelayStamp:
			grouped[stampDelay] = append(grouped[stampDelay], wireDelay{Delay: max(stamp.Delay.Milliseconds(), 0)})
		case messenger.RedeliveryStamp:
			wire := wireRedelivery{RetryCount: stamp.RetryCount}
			if !stamp.RedeliveredAt.IsZero() {
				wire.RedeliveredAt = stamp.RedeliveredAt.UTC().Format(time.RFC3339)
			}
			grouped[stampRedelivery] = append(grouped[stampRedelivery], wire)
		case messenger.ErrorDetailsStamp:
			class := stamp.ErrorType
			if class == "" {
				class = "error"
			}
			grouped[stampErrorDetail] = append(grouped[stampErrorDetail], wireErrorDetails{
				ExceptionClass: class, ExceptionCode: json.RawMessage("0"), ExceptionMessage: stamp.Message, FlattenException: json.RawMessage("null"),
			})
		case messenger.SentToFailureTransportStamp:
			grouped[stampSentToFail] = append(grouped[stampSentToFail], wireSentToFailure{OriginalReceiverName: stamp.OriginalReceiverName})
		}
	}
	// A stamp class is one header holding the list of its stamps.
	for name, stamps := range grouped {
		value, err := json.Marshal(stamps)
		if err != nil {
			return "", nil, fmt.Errorf("symfonyserializer: cannot encode the stamps of %s: %w", t, err)
		}
		headers[name] = string(value)
	}
	return string(data), headers, nil
}

// Decode rebuilds an envelope from a body and its headers. Any failure is a
// [*messenger.MessageDecodingFailedError]: an unknown class, a body that is
// not the JSON of that class, a malformed stamp this package reads.
func (s *Serializer) Decode(body string, headers map[string]string) (messenger.Envelope, error) {
	class := headers[headerType]
	if class == "" {
		return messenger.Envelope{}, &messenger.MessageDecodingFailedError{Err: errors.New(`the message has no "type" header: was it written with the PHP serializer instead of messenger.transport.symfony_serializer?`)}
	}
	fail := func(err error) (messenger.Envelope, error) {
		return messenger.Envelope{}, &messenger.MessageDecodingFailedError{TypeName: class, Err: err}
	}
	s.mu.RLock()
	t, ok := s.byClass[class]
	s.mu.RUnlock()
	if !ok {
		return fail(errors.New("no Go type is mapped to this PHP class; declare it with symfonyserializer.Map"))
	}
	if contentType := headers[headerContentType]; contentType != "" && contentType != "application/json" {
		return fail(fmt.Errorf("the content type is %q, only application/json is supported", contentType))
	}
	if strings.TrimSpace(body) == "" {
		return fail(errors.New("the body is empty"))
	}
	target := reflect.New(t)
	if err := json.Unmarshal([]byte(body), target.Interface()); err != nil {
		return fail(fmt.Errorf("malformed body: %w", err))
	}
	if t.Kind() == reflect.Pointer && target.Elem().IsNil() {
		return fail(errors.New("the body is null"))
	}

	var stamps []messenger.Stamp
	foreign := map[string]string{}
	// Sorted, so that the order of the stamps does not depend on a map.
	names := make([]string, 0, len(headers))
	for name := range headers {
		if strings.HasPrefix(name, stampHeaderPrefix) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		value := headers[name]
		var err error
		switch name {
		case stampBusName:
			err = eachStamp(value, func(w wireBusName) { stamps = append(stamps, messenger.BusNameStamp{BusName: w.BusName}) })
		case stampDelay:
			err = eachStamp(value, func(w wireDelay) {
				stamps = append(stamps, messenger.DelayStamp{Delay: milliseconds(w.Delay)})
			})
		case stampRedelivery:
			err = eachStamp(value, func(w wireRedelivery) {
				// The date is informative: a format this package does not
				// know must not make the message unreadable.
				at, _ := time.Parse(time.RFC3339, w.RedeliveredAt)
				stamps = append(stamps, messenger.RedeliveryStamp{RetryCount: w.RetryCount, RedeliveredAt: at})
			})
		case stampErrorDetail:
			err = eachStamp(value, func(w wireErrorDetails) {
				stamps = append(stamps, messenger.ErrorDetailsStamp{Message: w.ExceptionMessage, ErrorType: w.ExceptionClass})
			})
		case stampSentToFail:
			err = eachStamp(value, func(w wireSentToFailure) {
				stamps = append(stamps, messenger.SentToFailureTransportStamp{OriginalReceiverName: w.OriginalReceiverName})
			})
		default:
			foreign[name] = value
		}
		if err != nil {
			return fail(fmt.Errorf("malformed stamp %s: %w", strings.TrimPrefix(name, stampHeaderPrefix), err))
		}
	}
	if len(foreign) > 0 {
		stamps = append(stamps, ForeignStamps{Headers: foreign})
	}
	return messenger.NewEnvelope(target.Elem().Interface(), stamps...), nil
}

// eachStamp decodes the JSON list held by a stamp header.
func eachStamp[W any](value string, add func(W)) error {
	var list []W
	if err := json.Unmarshal([]byte(value), &list); err != nil {
		return err
	}
	for _, item := range list {
		add(item)
	}
	return nil
}

// milliseconds converts without overflowing on an absurd value.
func milliseconds(n int64) time.Duration {
	const limit = int64(1<<63-1) / int64(time.Millisecond)
	switch {
	case n <= 0:
		return 0
	case n > limit:
		return time.Duration(1<<63 - 1)
	}
	return time.Duration(n) * time.Millisecond
}
