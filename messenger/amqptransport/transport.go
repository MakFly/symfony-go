package amqptransport

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messenger/symfonyserializer"
)

const (
	// DefaultReconnectGrace is how long Get keeps reporting an empty queue
	// while RabbitMQ cannot be reached, before it returns an error.
	DefaultReconnectGrace = 30 * time.Second

	// decodeErrorHeader carries, on a message parked by SendRaw, why it
	// could not be decoded. It is the header doctrinetransport writes.
	decodeErrorHeader = "X-Symfony-Go-Decode-Error"
	contentTypeHeader = "Content-Type"
	stampHeaderPrefix = "X-Message-Stamp-"
	// sentToFailureHeader carries Symfony's own SentToFailureTransportStamp,
	// which a PHP worker loads: the origin of a message parked raw.
	sentToFailureHeader = stampHeaderPrefix + `Symfony\Component\Messenger\Stamp\SentToFailureTransportStamp`
)

// ErrClosed is returned by the methods of a transport after Close.
var ErrClosed = errors.New("amqptransport: the transport is closed")

// Transport is a Messenger transport on RabbitMQ, wire-compatible with
// Symfony's AMQP transport. See the package documentation.
type Transport struct {
	cfg        *config
	serializer *symfonyserializer.Serializer
	grace      time.Duration
	now        func() time.Time

	mu        sync.Mutex // guards what follows
	sess      *session
	closed    bool
	downSince time.Time
	connected bool // a connection was opened at least once
}

// Option configures a [Transport].
type Option func(*Transport) error

// ReconnectGrace sets how long Get absorbs an unreachable broker — a
// restart, a network blip — by reporting no message, before it returns an
// error, which stops the worker. Zero makes the first failure an error.
// Default [DefaultReconnectGrace].
func ReconnectGrace(d time.Duration) Option {
	return func(t *Transport) error {
		if d < 0 {
			return errors.New("amqptransport: the reconnect grace cannot be negative")
		}
		t.grace = d
		return nil
	}
}

// New returns a transport for a Symfony AMQP DSN:
//
//	amqp://user:password@host:5672/%2f/messages?exchange[type]=direct&queues[orders][binding_keys][]=order
//
// It does not connect: the connection is opened by the first call that needs
// it, and opened again after it was lost.
func New(dsn string, serializer *symfonyserializer.Serializer, opts ...Option) (*Transport, error) {
	if serializer == nil {
		return nil, errors.New("amqptransport: the serializer is nil")
	}
	cfg, err := parseDSN(dsn)
	if err != nil {
		return nil, err
	}
	// Fail now, not at the first connection, on unreadable certificates.
	if _, _, err := cfg.amqpConfig(); err != nil {
		return nil, err
	}
	t := &Transport{cfg: cfg, serializer: serializer, grace: DefaultReconnectGrace, now: time.Now}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(t); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// QueueNames returns the queues the transport receives from, in the order
// Get polls them.
func (t *Transport) QueueNames() []string { return t.cfg.queueNames() }

// Close closes the connection to the broker. The messages received and not
// acknowledged yet are delivered again by the broker. The transport cannot
// be used afterwards.
func (t *Transport) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	if t.sess == nil {
		return nil
	}
	err := t.sess.conn.Close()
	t.sess = nil
	if errors.Is(err, amqp.ErrClosed) {
		return nil
	}
	return err
}

// session is one connection and the channels opened on it.
type session struct {
	conn *amqp.Connection
	pub  *pubChannel
	get  *getChannel
}

// pubChannel publishes, in confirm mode, and declares the topology.
type pubChannel struct {
	ch      *amqp.Channel
	returns *returnTracker

	mu            sync.Mutex // serializes the declarations: two RPCs of one channel must not interleave
	declared      bool
	delayDeclared bool
}

// getChannel receives. The deliveries of a channel can only be acknowledged
// on that channel.
type getChannel struct {
	ch *amqp.Channel
	mu sync.Mutex // serializes the basic.get RPCs
}

// dialError is a failure to open the connection.
type dialError struct{ err error }

func (e *dialError) Error() string { return e.err.Error() }
func (e *dialError) Unwrap() error { return e.err }

// channels returns open channels, connecting or reopening what was closed
// since the last call: a broker restart, a network failure, a channel closed
// by a protocol error are all repaired here, at the next call.
func (t *Transport) channels(needPub, needGet bool) (*amqp.Connection, *pubChannel, *getChannel, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, nil, nil, ErrClosed
	}
	if t.sess != nil && t.sess.conn.IsClosed() {
		t.sess = nil
	}
	if t.sess == nil {
		url, cfg, err := t.cfg.amqpConfig()
		if err != nil {
			return nil, nil, nil, err
		}
		conn, err := amqp.DialConfig(url, cfg)
		if err != nil {
			return nil, nil, nil, &dialError{fmt.Errorf("amqptransport: cannot connect to %s: %w", t.cfg, err)}
		}
		t.sess = &session{conn: conn}
		t.connected = true
	}
	s := t.sess
	if needPub && (s.pub == nil || s.pub.ch.IsClosed()) {
		ch, err := s.conn.Channel()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("amqptransport: cannot open a channel: %w", err)
		}
		if err := ch.Confirm(false); err != nil {
			_ = ch.Close()
			return nil, nil, nil, fmt.Errorf("amqptransport: cannot enable publisher confirms: %w", err)
		}
		s.pub = &pubChannel{ch: ch, returns: newReturnTracker(ch)}
	}
	if needGet && (s.get == nil || s.get.ch.IsClosed()) {
		ch, err := s.conn.Channel()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("amqptransport: cannot open a channel: %w", err)
		}
		s.get = &getChannel{ch: ch}
	}
	return s.conn, s.pub, s.get, nil
}

// connectionLost reports whether err means that the connection or the
// channel went away (and a new one may well work), as opposed to an error
// the broker would give again: an access refused, a missing queue, a
// declaration that contradicts the existing one.
func connectionLost(err error) bool {
	var amqpErr *amqp.Error
	if errors.As(err, &amqpErr) {
		switch amqpErr.Code {
		case amqp.ChannelError, amqp.ConnectionForced, amqp.FrameError, amqp.UnexpectedFrame, amqp.InternalError:
			// ChannelError is amqp.ErrClosed: used after it was closed.
			return true
		}
		return false
	}
	var netErr net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) || errors.As(err, &netErr)
}

// declare declares, once per channel, what Symfony's
// Connection::setupExchangeAndQueues declares: the exchange, the queues and
// their bindings. Symfony does it on first use when auto_setup is on.
func (t *Transport) declare(p *pubChannel) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.declared {
		return nil
	}
	ex := t.cfg.exchange
	if ex.name != "" {
		if err := p.ch.ExchangeDeclare(ex.name, ex.kind, true, false, false, false, ex.arguments); err != nil {
			return fmt.Errorf("amqptransport: cannot declare the exchange %q: %w", ex.name, err)
		}
	}
	for _, q := range t.cfg.queues {
		if _, err := p.ch.QueueDeclare(q.name, true, false, false, false, q.arguments); err != nil {
			return fmt.Errorf("amqptransport: cannot declare the queue %q: %w", q.name, err)
		}
		if ex.name == "" {
			continue
		}
		keys := q.bindingKeys
		if keys == nil {
			keys = []string{""}
		}
		for _, key := range keys {
			if err := p.ch.QueueBind(q.name, key, ex.name, false, q.bindingArguments); err != nil {
				return fmt.Errorf("amqptransport: cannot bind the queue %q to the exchange %q: %w", q.name, ex.name, err)
			}
		}
	}
	p.declared = true
	return nil
}

// declareDelayExchange is Symfony's setupDelayExchange.
func (t *Transport) declareDelayExchange(p *pubChannel) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.delayDeclared {
		return nil
	}
	if err := p.ch.ExchangeDeclare(t.cfg.delay.exchange, amqp.ExchangeDirect, true, false, false, false, nil); err != nil {
		return fmt.Errorf("amqptransport: cannot declare the delay exchange %q: %w", t.cfg.delay.exchange, err)
	}
	p.delayDeclared = true
	return nil
}

// Setup declares the exchange, the queues, their bindings and the delay
// exchange, as messenger:setup-transports does in Symfony. It is idempotent,
// and fails when they exist with other arguments.
func (t *Transport) Setup(ctx context.Context) error {
	return t.retryOnce(ctx, func() error {
		_, p, _, err := t.channels(true, false)
		if err != nil {
			return err
		}
		p.mu.Lock()
		p.declared = false // Setup always declares, even on a used channel.
		p.mu.Unlock()
		if err := t.declare(p); err != nil {
			return err
		}
		return t.declareDelayExchange(p)
	})
}

// retryOnce runs fn again, on a new connection, when it failed because the
// previous one was lost.
func (t *Transport) retryOnce(ctx context.Context, fn func() error) error {
	err := fn()
	if err == nil || ctx.Err() != nil || !connectionLost(err) {
		return err
	}
	var dial *dialError
	if errors.As(err, &dial) {
		return err
	}
	return fn()
}

// claim is the private stamp by which Ack and Reject find the delivery of an
// envelope returned by Get, and by which Send recognizes a retry.
type claim struct{ d *delivery }

// delivery is one message received by Get.
type delivery struct {
	owner   *Transport
	ch      *amqp.Channel
	tag     uint64
	queue   string
	settled atomic.Bool
	msg     amqp.Delivery // the properties a retry carries over, body excluded
}

// Get implements messenger.Receiver: it takes the first message of the
// queues, in their order, with basic.get — as Symfony's receiver does — and
// returns it, or nothing. A message stays reserved for this transport until
// Ack or Reject, or until the connection is lost: the broker then delivers
// it again.
//
// A lost connection is reopened, and the message looked for again, in the
// same call. While the broker cannot be reached at all, Get reports no
// message for ReconnectGrace, then returns an error — except before the
// transport ever connected: a worker started against a broker it cannot
// reach fails at once, instead of stopping "because the queue is empty"
// with WithStopWhenEmpty (messenger:consume --stop-when-empty).
func (t *Transport) Get(ctx context.Context) ([]messenger.Envelope, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var envelopes []messenger.Envelope
	attempt := func() (err error) {
		envelopes, err = t.get()
		return err
	}
	err := t.retryOnce(ctx, attempt)
	if err != nil && t.cfg.autoSetup && isAMQPCode(err, amqp.NotFound) && ctx.Err() == nil {
		// The queue was deleted behind our back: declared again, as at
		// first use.
		t.redeclare()
		err = attempt()
	}
	if err == nil {
		t.mu.Lock()
		t.downSince = time.Time{}
		t.mu.Unlock()
		return envelopes, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// An unreachable broker is absorbed for a while; a refused login, a
	// missing queue, a declaration contradicting the broker's are not.
	if !connectionLost(err) {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.connected {
		return nil, err
	}
	now := t.now()
	if t.downSince.IsZero() {
		t.downSince = now
	}
	if down := now.Sub(t.downSince); down < t.grace {
		return nil, nil
	}
	return nil, fmt.Errorf("amqptransport: RabbitMQ could not be reached for %s: %w", t.grace, err)
}

func (t *Transport) redeclare() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sess != nil && t.sess.pub != nil {
		t.sess.pub.mu.Lock()
		t.sess.pub.declared = false
		t.sess.pub.mu.Unlock()
	}
}

func isAMQPCode(err error, code int) bool {
	var amqpErr *amqp.Error
	return errors.As(err, &amqpErr) && amqpErr.Code == code
}

func (t *Transport) get() ([]messenger.Envelope, error) {
	_, p, g, err := t.channels(t.cfg.autoSetup, true)
	if err != nil {
		return nil, err
	}
	if t.cfg.autoSetup {
		if err := t.declare(p); err != nil {
			return nil, err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, q := range t.cfg.queues {
		d, ok, err := g.ch.Get(q.name, false)
		if err != nil {
			return nil, fmt.Errorf("amqptransport: cannot receive from the queue %q: %w", q.name, err)
		}
		if ok {
			return []messenger.Envelope{t.envelope(g.ch, q.name, d)}, nil
		}
	}
	return nil, nil
}

// rawMessage is the payload of an UndecodableMessage of this transport: the
// shape doctrinetransport uses, so that either can park what the other
// received. A body that is not UTF-8 travels in BodyBase64.
type rawMessage struct {
	Body       string            `json:"body"`
	BodyBase64 string            `json:"body_base64,omitempty"`
	Headers    map[string]string `json:"headers"`
}

func (t *Transport) envelope(ch *amqp.Channel, queue string, d amqp.Delivery) messenger.Envelope {
	kept := d
	kept.Body = nil
	kept.Acknowledger = nil
	stamps := []messenger.Stamp{claim{d: &delivery{owner: t, ch: ch, tag: d.DeliveryTag, queue: queue, msg: kept}}}
	if d.MessageId != "" {
		stamps = append(stamps, messenger.TransportMessageIDStamp{ID: d.MessageId})
	}
	if d.Redelivered {
		// basic.get never requeues and Reject does not either: a message
		// delivered again was received by a worker that lost its
		// connection, probably by dying. Quorum queues count the attempts.
		count := 1
		if n, ok := integerHeader(d.Headers, "x-delivery-count"); ok && n > 0 {
			count = int(min(n, 1<<31-1))
		}
		stamps = append(stamps, messenger.StaleRedeliveryStamp{Count: count})
	}

	headers := stringHeaders(d.Headers)
	env, err := t.serializer.Decode(string(d.Body), headers)
	if err != nil {
		raw := rawMessage{Body: string(d.Body), Headers: headers}
		if !utf8.Valid(d.Body) {
			raw.Body, raw.BodyBase64 = "", base64.StdEncoding.EncodeToString(d.Body)
		}
		if d.ContentType != "" {
			raw.Headers[contentTypeHeader] = d.ContentType
		}
		payload, _ := json.Marshal(raw)
		// Even undecodable, the message keeps its origin, so that the
		// worker parks it again under the same one.
		if origin := originOf(headers); origin != "" {
			stamps = append(stamps, messenger.SentToFailureTransportStamp{OriginalReceiverName: origin})
		}
		return messenger.NewEnvelope(messenger.UndecodableMessage{Payload: payload, Err: err}, stamps...)
	}
	return env.With(stamps...)
}

// stringHeaders keeps the headers a serializer can read: Symfony's are all
// strings. The broker's own (x-death…) are tables and arrays.
func stringHeaders(table amqp.Table) map[string]string {
	headers := make(map[string]string, len(table))
	for name, value := range table {
		switch v := value.(type) {
		case string:
			headers[name] = v
		case []byte:
			headers[name] = string(v)
		}
	}
	return headers
}

func integerHeader(table amqp.Table, name string) (int64, bool) {
	switch v := table[name].(type) {
	case int64:
		return v, true
	case int32:
		return int64(v), true
	case int16:
		return int64(v), true
	case int8:
		return int64(v), true
	case int:
		return int64(v), true
	case uint8:
		return int64(v), true
	case uint16:
		return int64(v), true
	case uint32:
		return int64(v), true
	}
	return 0, false
}

// Ack implements messenger.Receiver: basic.ack.
func (t *Transport) Ack(ctx context.Context, env messenger.Envelope) error {
	return t.settle(env, true)
}

// Reject implements messenger.Receiver: basic.nack without requeue, as
// Symfony does. A queue with a dead-letter exchange sends the message there.
func (t *Transport) Reject(ctx context.Context, env messenger.Envelope) error {
	return t.settle(env, false)
}

func (t *Transport) settle(env messenger.Envelope, ack bool) error {
	c, ok := messenger.Last[claim](env)
	if !ok || c.d == nil || c.d.owner != t {
		return fmt.Errorf("%w: the envelope was not received from this transport", messenger.ErrMessageNotFound)
	}
	d := c.d
	// Settling a delivery twice is a protocol error that closes the channel
	// — and loses every other delivery of the channel: never sent.
	if !d.settled.CompareAndSwap(false, true) {
		return fmt.Errorf("%w: the message was already acknowledged or rejected", messenger.ErrMessageNotFound)
	}
	var err error
	if d.ch.IsClosed() {
		err = amqp.ErrClosed
	} else if ack {
		err = d.ch.Ack(d.tag, false)
	} else {
		err = d.ch.Nack(d.tag, false, false)
	}
	if err == nil {
		return nil
	}
	if connectionLost(err) {
		return fmt.Errorf("%w: the channel it was received on was closed since, and the broker will deliver it again (queue %q): %v",
			messenger.ErrMessageNotFound, d.queue, err)
	}
	return fmt.Errorf("amqptransport: cannot settle the message of the queue %q: %w", d.queue, err)
}

// MessageCount implements messenger.MessageCounter: the number of messages
// ready in the queues, as the broker reports it. Delayed messages and
// messages received and not acknowledged yet are not counted.
func (t *Transport) MessageCount(ctx context.Context) (int, error) {
	var total int
	err := t.retryOnce(ctx, func() error {
		total = 0
		conn, p, _, err := t.channels(true, false)
		if err != nil {
			return err
		}
		if t.cfg.autoSetup {
			if err := t.declare(p); err != nil {
				return err
			}
		}
		// A passive declaration of a missing queue closes its channel: a
		// throw-away one, not the one publishing.
		ch, err := conn.Channel()
		if err != nil {
			return err
		}
		defer ch.Close()
		for _, q := range t.cfg.queues {
			state, err := ch.QueueDeclarePassive(q.name, true, false, false, false, nil)
			if err != nil {
				return fmt.Errorf("amqptransport: cannot count the messages of the queue %q: %w", q.name, err)
			}
			total += state.Messages
		}
		return nil
	})
	return total, err
}

// outgoing is a message ready to be published.
type outgoing struct {
	publishing amqp.Publishing
	routingKey string
	delayMs    int64
	retry      bool
}

// Send implements messenger.Sender. It returns once the broker confirmed
// that the message is stored in a queue: a message the broker could not
// route anywhere, or did not confirm in time, is an error.
//
// A DelayStamp sends the message through a delay queue, as Symfony does. A
// message received from one of the queues of this transport and carrying a
// RedeliveryStamp is a retry: like Symfony, it goes back to the queue it
// came from only, through the default exchange.
func (t *Transport) Send(ctx context.Context, env messenger.Envelope) (messenger.Envelope, error) {
	body, headers, err := t.serializer.Encode(env)
	if err != nil {
		return env, err
	}
	var delay time.Duration
	if stamp, ok := messenger.Last[messenger.DelayStamp](env); ok {
		delay = stamp.Delay
	}
	m := t.outgoing(env, body, headers, delay)
	if err := t.publish(ctx, m); err != nil {
		return env, err
	}
	sent := messenger.WithoutAll[claim](messenger.WithoutAll[messenger.StaleRedeliveryStamp](messenger.WithoutAll[messenger.TransportMessageIDStamp](env)))
	return sent.With(messenger.TransportMessageIDStamp{ID: m.publishing.MessageId}), nil
}

// outgoing maps an encoded envelope onto an AMQP message the way Symfony's
// AmqpSender and Connection::publishOnExchange do.
func (t *Transport) outgoing(env messenger.Envelope, body string, headers map[string]string, delay time.Duration) outgoing {
	m := outgoing{routingKey: t.cfg.exchange.defaultRoutingKey, delayMs: delayMilliseconds(delay)}
	p := amqp.Publishing{Headers: amqp.Table{}, Body: []byte(body)}

	// Sent again after being received (a retry, the failure transport): the
	// properties of the received message are carried over, as Symfony's
	// AmqpStamp::createFromAmqpEnvelope does.
	if c, ok := messenger.Last[claim](env); ok && c.d != nil {
		received := c.d.msg
		same := slices.Contains(t.cfg.queueNames(), c.d.queue)
		m.retry = same && messenger.Has[messenger.RedeliveryStamp](env) && !messenger.Has[messenger.SentToFailureTransportStamp](env)
		for name, value := range received.Headers {
			// The broker routes on CC and BCC again; the stamps are encoded
			// again by the serializer.
			if name == "CC" || name == "BCC" || strings.HasPrefix(name, stampHeaderPrefix) {
				continue
			}
			p.Headers[name] = value
		}
		p.ContentEncoding = received.ContentEncoding
		p.Priority = received.Priority
		p.Timestamp = received.Timestamp
		p.AppId = received.AppId
		p.MessageId = received.MessageId
		p.Type = received.Type
		p.ReplyTo = received.ReplyTo
		p.CorrelationId = received.CorrelationId
		if same {
			p.Expiration = received.Expiration
			if !m.retry {
				m.routingKey = received.RoutingKey
			}
		}
		if m.retry {
			m.routingKey = c.d.queue
		}
	}
	for name, value := range headers {
		if name == contentTypeHeader {
			// Symfony moves it to the content_type property.
			p.ContentType = value
			continue
		}
		p.Headers[name] = value
	}
	// Persistent always: a retry of a transient message is made durable.
	p.DeliveryMode = amqp.Persistent
	if p.Timestamp.IsZero() {
		p.Timestamp = t.now().Truncate(time.Second)
	}
	if p.MessageId == "" {
		p.MessageId = newMessageID()
	}
	if m.delayMs > 0 {
		// An expiration shorter than the delay would drop the message in
		// the delay queue.
		p.Expiration = ""
	}
	m.publishing = p
	return m
}

// delayMilliseconds converts a delay to the milliseconds of Symfony's
// DelayStamp, rounding up — a message must not come early — and capping it
// to what RabbitMQ accepts as a TTL (about 48 days).
func delayMilliseconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	ms := int64(d / time.Millisecond)
	if d%time.Millisecond != 0 {
		ms++
	}
	return min(ms, maxDelayMs)
}

// delayQueueName is Symfony's Connection::getRoutingKeyForDelay, which names
// both the delay queue and its binding. PHP's str_replace replaces the
// placeholders one after the other, in this order.
func (t *Transport) delayQueueName(delayMs int64, routingKey string, retry bool) string {
	name := strings.ReplaceAll(t.cfg.delay.pattern, "%delay%", strconv.FormatInt(delayMs, 10))
	name = strings.ReplaceAll(name, "%exchange_name%", t.cfg.exchange.name)
	name = strings.ReplaceAll(name, "%routing_key%", routingKey)
	if retry {
		name += "_retry"
	} else {
		name += "_delay"
	}
	if t.cfg.delay.daily {
		// PHP uses its default time zone; this transport uses UTC.
		name += "_" + t.now().UTC().Format("2006-01-02")
	}
	return name
}

// delayQueueArguments is Symfony's Connection::createDelayQueue: the message
// waits for its TTL, then is dead-lettered to the exchange of the transport
// — or, for a retry, through the default exchange to the queue it came from
// only — with its routing key. The queue deletes itself 10 seconds after its
// last message expired.
func (t *Transport) delayQueueArguments(delayMs int64, routingKey string, retry bool) amqp.Table {
	expires := delayMs + delayQueueGraceMs
	if t.cfg.delay.daily {
		expires += dailyDelayQueueMs
	}
	deadLetterExchange := t.cfg.exchange.name
	if retry {
		deadLetterExchange = ""
	}
	args := amqp.Table{
		"x-message-ttl":             delayMs,
		"x-expires":                 expires,
		"x-dead-letter-exchange":    deadLetterExchange,
		"x-dead-letter-routing-key": routingKey,
	}
	for name, value := range t.cfg.delay.arguments {
		args[name] = value
	}
	return args
}

// notSentError is a failure that happened before the message left: sending
// it again on a new connection cannot duplicate it.
type notSentError struct{ err error }

func (e *notSentError) Error() string { return e.err.Error() }
func (e *notSentError) Unwrap() error { return e.err }

func (t *Transport) publish(ctx context.Context, m outgoing) error {
	err := t.publishOnce(ctx, m)
	var notSent *notSentError
	if err == nil || ctx.Err() != nil || !errors.As(err, &notSent) || !connectionLost(err) {
		return err
	}
	var dial *dialError
	if errors.As(err, &dial) {
		return err
	}
	// The channel was found closed before the message left: once more, on
	// a new one.
	return t.publishOnce(ctx, m)
}

func (t *Transport) publishOnce(ctx context.Context, m outgoing) error {
	_, p, _, err := t.channels(true, false)
	if err != nil {
		return &notSentError{err}
	}
	if t.cfg.autoSetup {
		// The exchange of the transport also receives the messages leaving
		// a delay queue: declared for delayed messages too.
		if err := t.declare(p); err != nil {
			return &notSentError{err}
		}
	}
	exchange, key := t.cfg.exchange.name, m.routingKey
	if m.retry {
		exchange = ""
	}
	if m.delayMs > 0 {
		if t.cfg.autoSetup {
			if err := t.declareDelayExchange(p); err != nil {
				return &notSentError{err}
			}
		}
		// The delay queue is always declared, as in Symfony: its name
		// depends on the delay. Declaring it again renews its lease.
		queue := t.delayQueueName(m.delayMs, m.routingKey, m.retry)
		if err := t.declareDelayQueue(p, queue, t.delayQueueArguments(m.delayMs, m.routingKey, m.retry)); err != nil {
			return &notSentError{err}
		}
		exchange, key = t.cfg.delay.exchange, queue
	}

	confirm, err := p.ch.PublishWithDeferredConfirmWithContext(ctx, exchange, key, true, false, m.publishing)
	if err != nil {
		return &notSentError{fmt.Errorf("amqptransport: cannot publish to the exchange %q: %w", exchange, err)}
	}
	wait, cancel := context.WithTimeout(ctx, t.cfg.confirmTimeout)
	defer cancel()
	acked, err := confirm.WaitContext(wait)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("amqptransport: gave up waiting for the broker to confirm the message %s, which may have been stored anyway: %w", m.publishing.MessageId, ctx.Err())
		}
		return fmt.Errorf("amqptransport: the broker did not confirm the message %s within %s; it may have been stored anyway", m.publishing.MessageId, t.cfg.confirmTimeout)
	}
	returned, wasReturned := p.returns.take(m.publishing.MessageId)
	if !acked {
		return fmt.Errorf("amqptransport: the message %s was not confirmed: the broker refused it or the channel was closed (exchange %q)", m.publishing.MessageId, exchange)
	}
	if wasReturned {
		return fmt.Errorf("amqptransport: no queue received the message %s: the exchange %q routes nothing with the routing key %q (%d %s); are the queues declared and bound?",
			m.publishing.MessageId, exchange, key, returned.ReplyCode, returned.ReplyText)
	}
	return nil
}

func (t *Transport) declareDelayQueue(p *pubChannel, queue string, args amqp.Table) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, err := p.ch.QueueDeclare(queue, true, false, false, false, args); err != nil {
		return fmt.Errorf("amqptransport: cannot declare the delay queue %q: %w", queue, err)
	}
	if err := p.ch.QueueBind(queue, queue, t.cfg.delay.exchange, false, nil); err != nil {
		return fmt.Errorf("amqptransport: cannot bind the delay queue %q to the exchange %q: %w", queue, t.cfg.delay.exchange, err)
	}
	return nil
}

// SendRaw implements messenger.RawSender, which the worker uses to park a
// message it could not decode in the failure transport. A payload produced
// by a Get of this package (or of doctrinetransport) is published with its
// original body and headers, so that an application knowing its class — the
// PHP one — can still read and retry it.
func (t *Transport) SendRaw(ctx context.Context, payload []byte, reason string) error {
	return t.SendRawMessage(ctx, messenger.RawMessage{Payload: payload, Reason: reason})
}

// SendRawMessage implements messenger.RawMessageSender: SendRaw, keeping the
// transport the message came from in Symfony's own SentToFailureTransportStamp
// header (unless the headers already have one), which a PHP worker loads and
// which Get turns back into a messenger.SentToFailureTransportStamp.
//
// The new message_id and timestamp are properties, not part of the payload
// Get builds: a message parked again comes back with the same payload, which
// is how the worker recognizes one circulating in a failure queue consumed
// with itself.
func (t *Transport) SendRawMessage(ctx context.Context, message messenger.RawMessage) error {
	raw := rawMessage{Body: string(message.Payload), Headers: map[string]string{}}
	var parsed rawMessage
	if err := json.Unmarshal(message.Payload, &parsed); err == nil && parsed.Headers != nil {
		raw = parsed
		if raw.BodyBase64 != "" {
			body, err := base64.StdEncoding.DecodeString(raw.BodyBase64)
			if err != nil {
				return fmt.Errorf("amqptransport: the payload has a malformed body_base64: %w", err)
			}
			raw.Body = string(body)
		}
	}
	p := amqp.Publishing{Headers: amqp.Table{}, Body: []byte(raw.Body), DeliveryMode: amqp.Persistent, Timestamp: t.now().Truncate(time.Second), MessageId: newMessageID()}
	for name, value := range raw.Headers {
		if name == contentTypeHeader {
			p.ContentType = value
			continue
		}
		p.Headers[name] = value
	}
	p.Headers[decodeErrorHeader] = message.Reason
	if _, ok := p.Headers[sentToFailureHeader]; !ok && message.OriginalReceiverName != "" {
		origin, err := json.Marshal([]sentToFailure{{OriginalReceiverName: message.OriginalReceiverName}})
		if err != nil {
			return fmt.Errorf("amqptransport: cannot encode the origin of the message: %w", err)
		}
		p.Headers[sentToFailureHeader] = string(origin)
	}
	return t.publish(ctx, outgoing{publishing: p, routingKey: t.cfg.exchange.defaultRoutingKey})
}

// sentToFailure is the JSON shape of Symfony's SentToFailureTransportStamp.
type sentToFailure struct {
	OriginalReceiverName string `json:"originalReceiverName"`
}

// originOf reads the last SentToFailureTransportStamp of raw headers.
func originOf(headers map[string]string) string {
	var stamps []sentToFailure
	if json.Unmarshal([]byte(headers[sentToFailureHeader]), &stamps) != nil || len(stamps) == 0 {
		return ""
	}
	return stamps[len(stamps)-1].OriginalReceiverName
}

// newMessageID returns a random UUID (version 4). Symfony sets no
// message_id; when there is one, its receiver uses it as the
// TransportMessageIdStamp, as this transport does.
func newMessageID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("amqptransport: no randomness: " + err.Error())
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	s := hex.EncodeToString(b[:])
	return s[0:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

// returnTracker collects the messages the broker returned as unroutable on
// a channel. The broker sends basic.return before the basic.ack of the same
// message, and the client hands the return over before it processes the
// ack: once the ack is seen, a barrier through the collecting goroutine is
// enough to know whether the message was returned.
type returnTracker struct {
	in      chan amqp.Return
	barrier chan chan struct{}
	done    chan struct{}

	mu       sync.Mutex
	returned map[string]amqp.Return
}

func newReturnTracker(ch *amqp.Channel) *returnTracker {
	r := &returnTracker{in: make(chan amqp.Return), barrier: make(chan chan struct{}), done: make(chan struct{}), returned: map[string]amqp.Return{}}
	ch.NotifyReturn(r.in)
	go r.run()
	return r
}

func (r *returnTracker) run() {
	defer close(r.done)
	for {
		select {
		case ret, ok := <-r.in:
			if !ok {
				return // the channel is closed
			}
			r.mu.Lock()
			// Bounded: a message whose sender stopped waiting is not taken.
			if len(r.returned) >= 10_000 {
				clear(r.returned)
			}
			r.returned[ret.MessageId] = ret
			r.mu.Unlock()
		case reached := <-r.barrier:
			close(reached)
		}
	}
}

// take reports whether the message was returned, after every return
// received so far was collected.
func (r *returnTracker) take(messageID string) (amqp.Return, bool) {
	reached := make(chan struct{})
	select {
	case r.barrier <- reached:
		<-reached
	case <-r.done:
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ret, ok := r.returned[messageID]
	delete(r.returned, messageID)
	return ret, ok
}

var (
	_ messenger.Transport      = (*Transport)(nil)
	_ messenger.MessageCounter = (*Transport)(nil)
	_ messenger.RawSender      = (*Transport)(nil)
	_ messenger.Setupable      = (*Transport)(nil)

	_ messenger.RawMessageSender = (*Transport)(nil)
)
