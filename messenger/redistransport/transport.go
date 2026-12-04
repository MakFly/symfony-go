package redistransport

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messenger/symfonyserializer"
)

const (
	// DefaultStream is the stream Symfony's Redis transport uses.
	DefaultStream = "messages"
	// DefaultGroup is the consumer group Symfony's Redis transport uses.
	DefaultGroup = "symfony"
	// DefaultRedeliverTimeout is how long a message delivered to a consumer
	// and neither acknowledged nor rejected stays with it before another
	// consumer may claim it. Symfony: redeliver_timeout (3600).
	DefaultRedeliverTimeout = time.Hour
	// DefaultClaimInterval is how often the pending messages of other
	// consumers are checked for expired claims. Symfony: claim_interval
	// (60000 ms).
	DefaultClaimInterval = time.Minute
	// DefaultOutageTolerance is how long Get keeps reporting "no message"
	// while Redis cannot be reached, before it returns the error.
	DefaultOutageTolerance = time.Minute

	// The values of Symfony's "serializer" option: the phpredis serializer,
	// which wraps the field values of the stream entries.
	serializerNone = 0
	serializerPHP  = 1 // \Redis::SERIALIZER_PHP, Symfony's default

	// The field of a stream entry holding the message. Symfony: add().
	messageField = "message"
	// The suffix of the sorted set of the delayed messages. Symfony:
	// $this->queue = $this->stream.'__queue'.
	queueSuffix = "__queue"

	decodeErrorHeader = "X-Symfony-Go-Decode-Error"
	// sentToFailureHeader carries Symfony's own SentToFailureTransportStamp,
	// the transport a parked message came from.
	sentToFailureHeader = `X-Message-Stamp-Symfony\Component\Messenger\Stamp\SentToFailureTransportStamp`

	// At most this many delayed messages are moved by one Get, so that a
	// backlog of due messages cannot make a poll long.
	maxMovesPerGet = 100
)

// The scripts. CLAIM_DELAYED_MESSAGE_SCRIPT is Symfony's own: it reserves a
// due delayed message by pushing its score to the claim expiry.
const (
	claimDelayedScript = `local message = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1], 'WITHSCORES', 'LIMIT', 0, 1)
if message[1] then
    redis.call('ZADD', KEYS[1], 'XX', ARGV[2], message[1])
end
return message`

	// Acknowledges (and deletes) an entry only if this consumer still owns
	// it: once another consumer claimed it, the late answer of the first
	// one must not remove it from under the second.
	ackScript = `local p = redis.call('XPENDING', KEYS[1], ARGV[1], ARGV[2], ARGV[2], 1)
if #p == 0 or p[1][2] ~= ARGV[3] then
    return 0
end
redis.call('XACK', KEYS[1], ARGV[1], ARGV[2])
if ARGV[4] == '1' then
    redis.call('XDEL', KEYS[1], ARGV[2])
end
return 1`

	// Resets the idle time of an entry this consumer owns.
	keepaliveScript = `local p = redis.call('XPENDING', KEYS[1], ARGV[1], ARGV[2], ARGV[2], 1)
if #p == 0 or p[1][2] ~= ARGV[3] then
    return 0
end
redis.call('XCLAIM', KEYS[1], ARGV[1], ARGV[3], 0, ARGV[2], 'JUSTID')
return 1`
)

// settings are the options of a transport, from the DSN and the Options.
type settings struct {
	stream, group, consumer string
	autoSetup               bool
	deleteAfterAck          bool
	deleteAfterReject       bool
	maxEntries              int64
	redeliver               time.Duration
	claimInterval           time.Duration
	phpredisSerializer      int
	outageTolerance         time.Duration
	now                     func() time.Time
}

func defaultSettings() settings {
	return settings{
		stream: DefaultStream, group: DefaultGroup,
		autoSetup: true, deleteAfterAck: true, deleteAfterReject: true,
		redeliver: DefaultRedeliverTimeout, claimInterval: DefaultClaimInterval,
		phpredisSerializer: serializerPHP, outageTolerance: DefaultOutageTolerance,
		now: time.Now,
	}
}

func (s settings) validate() error {
	for name, value := range map[string]string{"stream": s.stream, "group": s.group} {
		if value == "" {
			return fmt.Errorf("redistransport: %q should be configured, got an empty string", name)
		}
	}
	return nil
}

// Option configures a [Transport]. Options given to [New] override the DSN.
type Option func(*settings) error

// Stream sets the stream. Default [DefaultStream]. Symfony: stream, or the
// first part of the DSN path.
func Stream(name string) Option {
	return func(s *settings) error {
		if name == "" {
			return errors.New("redistransport: the stream name is empty")
		}
		s.stream = name
		return nil
	}
}

// Group sets the consumer group. Every worker of the stream, PHP or Go,
// must use the same. Default [DefaultGroup]. Symfony: group.
func Group(name string) Option {
	return func(s *settings) error {
		if name == "" {
			return errors.New("redistransport: the group name is empty")
		}
		s.group = name
		return nil
	}
}

// Consumer sets the consumer name. Each worker sharing a group must have its
// own: two workers with the same name read each other's messages in
// progress. Default: a name unique to the transport instance (Symfony's
// default is the fixed "consumer"). Symfony: consumer.
func Consumer(name string) Option {
	return func(s *settings) error {
		if name == "" {
			return errors.New("redistransport: the consumer name is empty")
		}
		s.consumer = name
		return nil
	}
}

// AutoSetup tells whether the stream and the group are created on first
// use. Default true. Symfony: auto_setup.
func AutoSetup(enabled bool) Option {
	return func(s *settings) error { s.autoSetup = enabled; return nil }
}

// DeleteAfterAck tells whether an acknowledged entry is deleted from the
// stream (XDEL) or only acknowledged (XACK). Default true. Symfony:
// delete_after_ack.
func DeleteAfterAck(enabled bool) Option {
	return func(s *settings) error { s.deleteAfterAck = enabled; return nil }
}

// DeleteAfterReject is DeleteAfterAck for rejected messages. Default true.
// Symfony: delete_after_reject.
func DeleteAfterReject(enabled bool) Option {
	return func(s *settings) error { s.deleteAfterReject = enabled; return nil }
}

// StreamMaxEntries caps the stream at about n entries (XADD MAXLEN ~ n);
// zero means no cap. Entries beyond the cap are dropped by Redis even when
// not consumed yet. Symfony: stream_max_entries.
func StreamMaxEntries(n int64) Option {
	return func(s *settings) error {
		if n < 0 {
			return errors.New("redistransport: the maximum number of entries must not be negative")
		}
		s.maxEntries = n
		return nil
	}
}

// RedeliverTimeout sets how long a message stays with the consumer it was
// delivered to before another consumer may claim it. It must be longer than
// the slowest handler (or Keepalive must be called), and the same for every
// worker of the group. Default [DefaultRedeliverTimeout]. Symfony:
// redeliver_timeout, in seconds.
func RedeliverTimeout(d time.Duration) Option {
	return func(s *settings) error {
		if d < time.Millisecond {
			return errors.New("redistransport: the redeliver timeout must be at least one millisecond")
		}
		s.redeliver = d
		return nil
	}
}

// ClaimInterval sets how often Get looks for messages whose claim expired.
// Default [DefaultClaimInterval]. Symfony: claim_interval, in milliseconds.
func ClaimInterval(d time.Duration) Option {
	return func(s *settings) error {
		if d < 0 {
			return errors.New("redistransport: the claim interval must not be negative")
		}
		s.claimInterval = d
		return nil
	}
}

// OutageTolerance sets how long Get answers "no message" while Redis cannot
// be reached or is loading, before it returns the error, which stops the
// worker. Zero returns the first error. Default [DefaultOutageTolerance].
// Not a Symfony option: PHP workers stop at the first error.
func OutageTolerance(d time.Duration) Option {
	return func(s *settings) error {
		if d < 0 {
			return errors.New("redistransport: the outage tolerance must not be negative")
		}
		s.outageTolerance = d
		return nil
	}
}

// WithClock replaces the clock, for tests. It dates the delayed messages and
// paces the claim checks; the redeliver timeout is measured by Redis.
func WithClock(now func() time.Time) Option {
	return func(s *settings) error {
		if now == nil {
			return errors.New("redistransport: the clock is nil")
		}
		s.now = now
		return nil
	}
}

// Transport is a Messenger transport on a Redis stream, wire-compatible with
// Symfony's Redis transport. See the package documentation.
type Transport struct {
	client     *client
	serializer *symfonyserializer.Serializer
	settings
	queue string

	// getMu serializes Get: the cursor and the claim pacing are per
	// consumer.
	getMu sync.Mutex
	// pendingCursor is where the next read of this consumer's own pending
	// entries starts; "" once they were all read.
	pendingCursor string
	generation    uint64
	nextClaim     time.Time
	failingSince  time.Time

	mu       sync.Mutex
	ready    bool
	inflight map[string]struct{}
}

// claim is the private stamp by which Ack, Reject and Keepalive find the
// entry of an envelope returned by Get.
type claim struct{ id string }

// New returns a transport on the Redis server of the DSN (see [Factory] for
// its format). It does not connect: the connection is opened by the first
// command, and opened again after it broke.
func New(dsn string, serializer *symfonyserializer.Serializer, opts ...Option) (*Transport, error) {
	if serializer == nil {
		return nil, errors.New("redistransport: the serializer is nil")
	}
	p, err := parseDSN(dsn)
	if err != nil {
		return nil, err
	}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(&p.settings); err != nil {
			return nil, err
		}
	}
	if err := p.settings.validate(); err != nil {
		return nil, err
	}
	if p.settings.consumer == "" {
		p.settings.consumer = uniqueConsumer()
	}
	return &Transport{
		client:        newClient(p.conn),
		serializer:    serializer,
		settings:      p.settings,
		queue:         p.settings.stream + queueSuffix,
		pendingCursor: "0",
		inflight:      map[string]struct{}{},
	}, nil
}

func uniqueConsumer() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "host"
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("symfony-go-%s-%d-%s", host, os.Getpid(), hex.EncodeToString(b[:]))
}

// StreamName returns the stream this transport sends to and receives from.
func (t *Transport) StreamName() string { return t.stream }

// ConsumerName returns the name of this transport in the consumer group.
func (t *Transport) ConsumerName() string { return t.consumer }

// Close closes the connection. The transport can still be used: the next
// command opens a new one. Symfony: close().
func (t *Transport) Close() error { return t.client.Close() }

// Setup creates the stream and the consumer group when they do not exist
// (XGROUP CREATE … 0 MKSTREAM). Like Symfony, it refuses a stream that has
// several groups while entries are deleted after ack or reject: one group
// would delete what the others have not read. Symfony:
// messenger:setup-transports.
func (t *Transport) Setup(ctx context.Context) error {
	_, err := t.client.Do(ctx, "XGROUP", "CREATE", t.stream, t.group, "0", "MKSTREAM")
	var replyErr serverError
	if err != nil && !(errors.As(err, &replyErr) && replyErr.code() == "BUSYGROUP") {
		return fmt.Errorf("redistransport: cannot create the group %q of the stream %q: %w", t.group, t.stream, err)
	}
	if t.deleteAfterAck || t.deleteAfterReject {
		groups, err := t.groups(ctx)
		if err != nil {
			return err
		}
		if len(groups) > 1 {
			return fmt.Errorf("redistransport: more than one group exists for stream %q, delete_after_ack and delete_after_reject cannot be enabled as it risks deleting messages before all groups could consume them", t.stream)
		}
	}
	t.mu.Lock()
	t.ready = true
	t.mu.Unlock()
	return nil
}

func (t *Transport) ensure(ctx context.Context) error {
	if !t.autoSetup {
		return nil
	}
	t.mu.Lock()
	ready := t.ready
	t.mu.Unlock()
	if ready {
		return nil
	}
	return t.Setup(ctx)
}

// groups returns XINFO GROUPS of the stream as maps; nil when the stream
// does not exist.
func (t *Transport) groups(ctx context.Context) ([]map[string]any, error) {
	reply, err := t.client.Do(ctx, "XINFO", "GROUPS", t.stream)
	if err != nil {
		var replyErr serverError
		if errors.As(err, &replyErr) && strings.Contains(string(replyErr), "no such key") {
			return nil, nil
		}
		return nil, fmt.Errorf("redistransport: cannot read the groups of the stream %q: %w", t.stream, err)
	}
	list, ok := asArray(reply)
	if !ok {
		return nil, unexpected("XINFO GROUPS", reply)
	}
	groups := make([]map[string]any, 0, len(list))
	for _, item := range list {
		fields, ok := asArray(item)
		if !ok {
			return nil, unexpected("XINFO GROUPS", item)
		}
		group := map[string]any{}
		for i := 0; i+1 < len(fields); i += 2 {
			if name, ok := asString(fields[i]); ok {
				group[name] = fields[i+1]
			}
		}
		groups = append(groups, group)
	}
	return groups, nil
}

// envelopeJSON is what Symfony stores: the "message" field of a stream
// entry, and, with "uniqid", the member of the delayed messages' sorted set.
type envelopeJSON struct {
	Body    string            `json:"body"`
	Headers map[string]string `json:"headers"`
	UniqID  string            `json:"uniqid,omitempty"`
}

// Send implements messenger.Sender. A message without delay is added to the
// stream; a delayed one to the sorted set "<stream>__queue", scored with
// its due date in milliseconds, from which Get (of any worker, PHP or Go)
// moves it to the stream when it is due.
func (t *Transport) Send(ctx context.Context, env messenger.Envelope) (messenger.Envelope, error) {
	body, headers, err := t.serializer.Encode(env)
	if err != nil {
		return env, err
	}
	var delay time.Duration
	if stamp, ok := messenger.Last[messenger.DelayStamp](env); ok {
		delay = stamp.Delay
	}
	id, err := t.add(ctx, body, headers, delay)
	if err != nil {
		return env, err
	}
	sent := messenger.WithoutAll[claim](messenger.WithoutAll[messenger.StaleRedeliveryStamp](messenger.WithoutAll[messenger.TransportMessageIDStamp](env)))
	return sent.With(messenger.TransportMessageIDStamp{ID: id}), nil
}

func (t *Transport) add(ctx context.Context, body string, headers map[string]string, delay time.Duration) (string, error) {
	if err := t.ensure(ctx); err != nil {
		return "", err
	}
	if headers == nil {
		headers = map[string]string{}
	}
	if delay > 0 {
		var random [9]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", fmt.Errorf("redistransport: %w", err)
		}
		id := base64.StdEncoding.EncodeToString(random[:])
		member, err := json.Marshal(envelopeJSON{Body: body, Headers: headers, UniqID: id})
		if err != nil {
			return "", fmt.Errorf("redistransport: cannot encode the message: %w", err)
		}
		score := dueAt(t.now(), delay)
		reply, err := t.client.Do(ctx, "ZADD", t.queue, "NX", strconv.FormatInt(score, 10), string(member))
		if err != nil {
			return "", fmt.Errorf("redistransport: cannot add the delayed message to %q: %w", t.queue, err)
		}
		if n, _ := asInt(reply); n != 1 {
			return "", fmt.Errorf("redistransport: the delayed message was not added to %q", t.queue)
		}
		return id, nil
	}
	message, err := json.Marshal(envelopeJSON{Body: body, Headers: headers})
	if err != nil {
		return "", fmt.Errorf("redistransport: cannot encode the message: %w", err)
	}
	return t.xadd(ctx, string(message))
}

// xadd appends an entry the way Symfony does: one field, "message".
func (t *Transport) xadd(ctx context.Context, message string) (string, error) {
	args := []string{"XADD", t.stream}
	if t.maxEntries > 0 {
		args = append(args, "MAXLEN", "~", strconv.FormatInt(t.maxEntries, 10))
	}
	args = append(args, "*", messageField, t.wrap(message))
	reply, err := t.client.Do(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("redistransport: cannot add the message to the stream %q: %w", t.stream, err)
	}
	id, ok := asString(reply)
	if !ok || id == "" {
		return "", unexpected("XADD", reply)
	}
	return id, nil
}

// dueAt is the score of a delayed message: its due date in milliseconds
// since the epoch, as Symfony computes it. A delay is rounded up to the
// millisecond — never early — and saturates instead of overflowing.
func dueAt(now time.Time, delay time.Duration) int64 {
	ms := delay.Milliseconds()
	if delay%time.Millisecond != 0 {
		ms++
	}
	nowMs := now.UnixMilli()
	if ms > math.MaxInt64-nowMs {
		return math.MaxInt64
	}
	return nowMs + ms
}

// wrap applies the phpredis serializer to a field value: with Symfony's
// default (\Redis::SERIALIZER_PHP) the stream stores the PHP serialization
// of the string, s:<bytes>:"<string>";.
func (t *Transport) wrap(value string) string {
	if t.phpredisSerializer != serializerPHP {
		return value
	}
	return "s:" + strconv.Itoa(len(value)) + `:"` + value + `";`
}

// unwrap undoes wrap. Like phpredis, it returns a value that is not a
// serialized string as it is: entries written without the serializer are
// read too.
func unwrap(value string) string {
	rest, ok := strings.CutPrefix(value, "s:")
	if !ok {
		return value
	}
	digits, rest, ok := strings.Cut(rest, ":")
	n, err := strconv.Atoi(digits)
	if !ok || err != nil || n < 0 || len(rest) != n+3 || rest[0] != '"' || rest[n+1:] != `";` {
		return value
	}
	return rest[1 : n+1]
}

// SendRaw implements messenger.RawSender, which the worker uses to park a
// message it could not decode in the failure transport. A payload produced
// by a Get of this package is stored with its original body and headers, so
// that an application knowing its class — the PHP one — can still read and
// retry it.
//
// What Get then returns for that entry is the same payload with the reason
// header added: one more round trip with the same reason gives back the
// same bytes, which is how the worker recognizes a payload circulating
// between a failure transport and itself.
func (t *Transport) SendRaw(ctx context.Context, payload []byte, reason string) error {
	return t.SendRawMessage(ctx, messenger.RawMessage{Payload: payload, Reason: reason})
}

// SendRawMessage implements messenger.RawMessageSender: SendRaw, keeping the
// transport the message came from in Symfony's own SentToFailureTransportStamp
// header (unless the headers already have one), which a PHP worker loads and
// which comes back from Get as a messenger.SentToFailureTransportStamp.
func (t *Transport) SendRawMessage(ctx context.Context, raw messenger.RawMessage) error {
	message := envelopeJSON{Body: string(raw.Payload), Headers: map[string]string{}}
	var parsed envelopeJSON
	if err := json.Unmarshal(raw.Payload, &parsed); err == nil && parsed.Headers != nil {
		message = parsed
	}
	headers := make(map[string]string, len(message.Headers)+2)
	for name, value := range message.Headers {
		headers[name] = value
	}
	headers[decodeErrorHeader] = raw.Reason
	if raw.OriginalReceiverName != "" && headers[sentToFailureHeader] == "" {
		origin, err := json.Marshal([]sentToFailure{{OriginalReceiverName: raw.OriginalReceiverName}})
		if err != nil {
			return fmt.Errorf("redistransport: cannot encode the origin of the message: %w", err)
		}
		headers[sentToFailureHeader] = string(origin)
	}
	_, err := t.add(ctx, message.Body, headers, 0)
	return err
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

// Get implements messenger.Receiver. Like Symfony's, it moves the delayed
// messages that are due to the stream, then returns, in this order: an
// entry of this consumer's own pending list not being handled (left by an
// earlier process with the same consumer name, or by a broken connection),
// an entry another consumer left unacknowledged for longer than the
// redeliver timeout, or a new entry. It never blocks.
//
// A Redis that cannot be reached, or is loading its data, is an empty poll
// for up to the outage tolerance: then the error is returned and stops the
// worker.
func (t *Transport) Get(ctx context.Context) ([]messenger.Envelope, error) {
	t.getMu.Lock()
	defer t.getMu.Unlock()
	envelopes, err := t.get(ctx)
	if err == nil {
		t.failingSince = time.Time{}
		return envelopes, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if transient(err) {
		now := t.now()
		if t.failingSince.IsZero() {
			t.failingSince = now
		}
		if now.Sub(t.failingSince) < t.outageTolerance {
			return nil, nil
		}
		return nil, fmt.Errorf("redistransport: Redis has been failing for %s: %w", now.Sub(t.failingSince).Round(time.Second), err)
	}
	return nil, err
}

// transient tells the errors a later poll may not meet: the connection, or a
// server that is starting or busy.
func transient(err error) bool {
	var conn *connError
	if errors.As(err, &conn) {
		return true
	}
	var replyErr serverError
	if errors.As(err, &replyErr) {
		switch replyErr.code() {
		case "LOADING", "BUSY", "TRYAGAIN", "MASTERDOWN":
			return true
		}
	}
	return false
}

func (t *Transport) get(ctx context.Context) ([]messenger.Envelope, error) {
	if err := t.ensure(ctx); err != nil {
		return nil, err
	}
	// Symfony goes on when moving the delayed messages fails, and reports
	// it only when there is nothing else to receive.
	delayedErr := t.moveDelayed(ctx)

	envelopes, err := t.receive(ctx)
	var replyErr serverError
	if err != nil && errors.As(err, &replyErr) && replyErr.code() == "NOGROUP" && t.autoSetup {
		// The stream or the group was deleted under the worker: create it
		// again, once.
		t.mu.Lock()
		t.ready = false
		t.mu.Unlock()
		if err := t.ensure(ctx); err != nil {
			return nil, err
		}
		envelopes, err = t.receive(ctx)
	}
	if err != nil {
		return nil, err
	}
	if len(envelopes) == 0 && delayedErr != nil {
		return nil, delayedErr
	}
	return envelopes, nil
}

func (t *Transport) receive(ctx context.Context) ([]messenger.Envelope, error) {
	// A new connection since the previous poll: a reply may have been lost
	// with the old one, leaving an entry in this consumer's pending list
	// that nobody handles. Read that list again from the start.
	if generation := t.client.currentGeneration(); generation != t.generation {
		if t.generation != 0 {
			t.pendingCursor = "0"
		}
		t.generation = generation
	}
	if env, found, err := t.ownPending(ctx); err != nil || found {
		return wrapOne(env, found, err)
	}
	if now := t.now(); !now.Before(t.nextClaim) {
		env, found, err := t.claimStale(ctx)
		if err != nil || found {
			return wrapOne(env, found, err)
		}
		t.nextClaim = now.Add(t.claimInterval)
	}
	reply, err := t.xreadgroup(ctx, ">")
	if err != nil {
		return nil, err
	}
	for _, entry := range reply {
		if entry.deleted {
			continue
		}
		return []messenger.Envelope{t.envelope(entry, 0)}, nil
	}
	return nil, nil
}

func wrapOne(env messenger.Envelope, found bool, err error) ([]messenger.Envelope, error) {
	if err != nil || !found {
		return nil, err
	}
	return []messenger.Envelope{env}, nil
}

// ownPending reads the pending list of this consumer, skipping the entries
// being handled. Symfony: getPendingMessage().
func (t *Transport) ownPending(ctx context.Context) (messenger.Envelope, bool, error) {
	for t.pendingCursor != "" {
		entries, err := t.xreadgroup(ctx, t.pendingCursor)
		if err != nil {
			return messenger.Envelope{}, false, err
		}
		if len(entries) == 0 {
			t.pendingCursor = ""
			break
		}
		entry := entries[0]
		t.pendingCursor = entry.id
		if t.isInflight(entry.id) {
			continue
		}
		if entry.deleted {
			// Deleted from the stream while pending: nothing to deliver.
			// Symfony rejects it as well.
			if _, err := t.client.Do(ctx, "XACK", t.stream, t.group, entry.id); err != nil {
				return messenger.Envelope{}, false, err
			}
			continue
		}
		deliveries, err := t.deliveryCount(ctx, entry.id)
		if err != nil {
			return messenger.Envelope{}, false, err
		}
		return t.envelope(entry, deliveries-1), true, nil
	}
	return messenger.Envelope{}, false, nil
}

// claimStale takes over an entry another consumer has left unacknowledged
// for longer than the redeliver timeout. XCLAIM with the timeout as
// min-idle-time makes it atomic: of two workers claiming the same entry, one
// gets it. Symfony: claimOldPendingMessages(); it only looks at the oldest
// pending entry, this looks at the oldest expired ones.
func (t *Transport) claimStale(ctx context.Context) (messenger.Envelope, bool, error) {
	idle := strconv.FormatInt(max(t.redeliver.Milliseconds(), 1), 10)
	reply, err := t.client.Do(ctx, "XPENDING", t.stream, t.group, "IDLE", idle, "-", "+", "16")
	if err != nil {
		return messenger.Envelope{}, false, err
	}
	pending, ok := asArray(reply)
	if !ok {
		return messenger.Envelope{}, false, unexpected("XPENDING", reply)
	}
	for _, item := range pending {
		fields, ok := asArray(item)
		if !ok || len(fields) < 4 {
			return messenger.Envelope{}, false, unexpected("XPENDING", item)
		}
		id, _ := asString(fields[0])
		owner, _ := asString(fields[1])
		deliveries, _ := asInt(fields[3])
		if owner == t.consumer {
			// This consumer's own: being handled (see Keepalive), or read
			// back by ownPending.
			continue
		}
		claimed, err := t.client.Do(ctx, "XCLAIM", t.stream, t.group, t.consumer, idle, id)
		if err != nil {
			return messenger.Envelope{}, false, err
		}
		entries, err := parseEntries(claimed)
		if err != nil {
			return messenger.Envelope{}, false, err
		}
		if len(entries) == 0 {
			// Claimed by another worker first, or deleted meanwhile.
			continue
		}
		if entries[0].deleted {
			if _, err := t.client.Do(ctx, "XACK", t.stream, t.group, id); err != nil {
				return messenger.Envelope{}, false, err
			}
			continue
		}
		return t.envelope(entries[0], int(deliveries)), true, nil
	}
	return messenger.Envelope{}, false, nil
}

func (t *Transport) deliveryCount(ctx context.Context, id string) (int, error) {
	reply, err := t.client.Do(ctx, "XPENDING", t.stream, t.group, id, id, "1")
	if err != nil {
		return 0, err
	}
	if list, ok := asArray(reply); ok && len(list) == 1 {
		if fields, ok := asArray(list[0]); ok && len(fields) >= 4 {
			n, _ := asInt(fields[3])
			return int(n), nil
		}
	}
	return 1, nil
}

type entry struct {
	id      string
	fields  map[string]string
	deleted bool
}

// xreadgroup reads one entry for this consumer: ">" for a new one, an id
// for its own pending ones after that id. Never blocking.
func (t *Transport) xreadgroup(ctx context.Context, from string) ([]entry, error) {
	reply, err := t.client.Do(ctx, "XREADGROUP", "GROUP", t.group, t.consumer, "COUNT", "1", "STREAMS", t.stream, from)
	if err != nil {
		return nil, err
	}
	if reply == nil {
		return nil, nil
	}
	streams, ok := asArray(reply)
	if !ok || len(streams) == 0 {
		return nil, unexpected("XREADGROUP", reply)
	}
	stream, ok := asArray(streams[0])
	if !ok || len(stream) != 2 {
		return nil, unexpected("XREADGROUP", streams[0])
	}
	return parseEntries(stream[1])
}

// parseEntries reads a list of [id, [field, value, …]]; a nil field list is
// an entry deleted from the stream while pending.
func parseEntries(reply any) ([]entry, error) {
	list, ok := asArray(reply)
	if !ok {
		if reply == nil {
			return nil, nil
		}
		return nil, unexpected("stream read", reply)
	}
	entries := make([]entry, 0, len(list))
	for _, item := range list {
		pair, ok := asArray(item)
		if !ok || len(pair) != 2 {
			return nil, unexpected("stream read", item)
		}
		id, ok := asString(pair[0])
		if !ok {
			return nil, unexpected("stream read", pair[0])
		}
		if pair[1] == nil {
			entries = append(entries, entry{id: id, deleted: true})
			continue
		}
		values, ok := asArray(pair[1])
		if !ok {
			return nil, unexpected("stream read", pair[1])
		}
		fields := make(map[string]string, len(values)/2)
		for i := 0; i+1 < len(values); i += 2 {
			name, _ := asString(values[i])
			value, _ := asString(values[i+1])
			fields[name] = value
		}
		entries = append(entries, entry{id: id, fields: fields})
	}
	return entries, nil
}

func (t *Transport) isInflight(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.inflight[id]
	return ok
}

// envelope decodes an entry the way Symfony's RedisReceiver does; what it
// cannot decode becomes an UndecodableMessage keeping body and headers.
func (t *Transport) envelope(e entry, staleRedeliveries int) messenger.Envelope {
	t.mu.Lock()
	t.inflight[e.id] = struct{}{}
	t.mu.Unlock()

	stamps := []messenger.Stamp{messenger.TransportMessageIDStamp{ID: e.id}, claim{id: e.id}}
	if staleRedeliveries > 0 {
		stamps = append(stamps, messenger.StaleRedeliveryStamp{Count: staleRedeliveries})
	}
	raw, hasField := e.fields[messageField]
	message := unwrap(raw)
	undecodable := func(body string, headers map[string]string, err error) messenger.Envelope {
		payload, _ := json.Marshal(envelopeJSON{Body: body, Headers: headers})
		var decoding *messenger.MessageDecodingFailedError
		if !errors.As(err, &decoding) {
			err = &messenger.MessageDecodingFailedError{Err: err}
		}
		env := messenger.NewEnvelope(messenger.UndecodableMessage{Payload: payload, Err: err}, stamps...)
		// Even undecodable, the message keeps its origin, so that the
		// worker parks it again under the same one.
		if origin := originOf(headers); origin != "" {
			env = env.With(messenger.SentToFailureTransportStamp{OriginalReceiverName: origin})
		}
		return env
	}
	if !hasField {
		return undecodable("", map[string]string{}, fmt.Errorf("the stream entry has no %q field", messageField))
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(message), &object); err != nil || object == nil {
		return undecodable(message, map[string]string{}, errors.New(`could not decode the Redis stream entry: its "message" field should contain a JSON object`))
	}
	rawBody, hasBody := object["body"]
	rawHeaders, hasHeaders := object["headers"]
	if !hasBody || !hasHeaders {
		return undecodable(message, map[string]string{}, errors.New(`the Redis stream entry has no "body" and "headers": was it written by a Messenger transport?`))
	}
	var body string
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return undecodable(string(rawBody), lenientHeaders(rawHeaders), errors.New("the body is not a string"))
	}
	headers, err := decodeHeaders(rawHeaders)
	if err != nil {
		return undecodable(body, lenientHeaders(rawHeaders), err)
	}
	env, err := t.serializer.Decode(body, headers)
	if err != nil {
		return undecodable(body, headers, err)
	}
	return env.With(stamps...)
}

// decodeHeaders reads the headers: a JSON object of strings, or "[]", which
// is how PHP encodes an empty array.
func decodeHeaders(raw json.RawMessage) (map[string]string, error) {
	var headers map[string]string
	if err := json.Unmarshal(raw, &headers); err != nil {
		var none []json.RawMessage
		if json.Unmarshal(raw, &none) != nil || len(none) != 0 {
			return nil, &messenger.MessageDecodingFailedError{Err: fmt.Errorf("the headers are not a JSON object of strings: %w", err)}
		}
	}
	if headers == nil {
		headers = map[string]string{}
	}
	return headers, nil
}

// lenientHeaders keeps what can be kept of headers that did not decode.
func lenientHeaders(raw json.RawMessage) map[string]string {
	out := map[string]string{}
	var loose map[string]any
	if json.Unmarshal(raw, &loose) != nil {
		return out
	}
	for name, value := range loose {
		if s, ok := value.(string); ok {
			out[name] = s
		}
	}
	return out
}

// moveDelayed moves the delayed messages that are due to the stream, the
// way Symfony's handleDelayedMessages() does, with its script: the member
// is first reserved by pushing its score to a claim expiry, added to the
// stream, then removed. A worker dying in between leaves it reserved until
// the expiry, after which it is moved again: delivered twice rather than
// lost.
func (t *Transport) moveDelayed(ctx context.Context) error {
	now := t.now()
	nowMs := now.UnixMilli()
	// Symfony: seconds + max(redeliver_timeout, 1 s) in whole seconds, same
	// milliseconds.
	expiry := nowMs + max(t.redeliver, time.Second).Truncate(time.Second).Milliseconds()
	reply, err := t.client.Do(ctx, "ZCOUNT", t.queue, "0", strconv.FormatInt(nowMs, 10))
	if err != nil {
		return fmt.Errorf("redistransport: cannot count the delayed messages of %q: %w", t.queue, err)
	}
	due, _ := asInt(reply)
	for range min(due, maxMovesPerGet) {
		reply, err := t.client.Do(ctx, "EVAL", claimDelayedScript, "1", t.queue, strconv.FormatInt(nowMs, 10), strconv.FormatInt(expiry, 10))
		if err != nil {
			return fmt.Errorf("redistransport: cannot reserve a delayed message of %q: %w", t.queue, err)
		}
		pair, _ := asArray(reply)
		if len(pair) < 2 {
			return nil
		}
		member, _ := asString(pair[0])
		score, _ := asString(pair[1])
		if _, err := t.xadd(ctx, delayedToStream(member)); err != nil {
			// Put the reservation back as Symfony does (it is already at
			// that score: the message waits for the expiry).
			_, _ = t.client.Do(ctx, "ZADD", t.queue, "XX", score, member)
			return err
		}
		if _, err := t.client.Do(ctx, "ZREM", t.queue, member); err != nil {
			return fmt.Errorf("redistransport: the delayed message was moved but not removed from %q, it will be delivered again: %w", t.queue, err)
		}
	}
	return nil
}

// delayedToStream turns a member of the sorted set into the "message" of a
// stream entry: {"body":…,"headers":…} without the uniqid. Like Symfony, a
// member that is not such an object becomes the body itself.
func delayedToStream(member string) string {
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(member), &object) == nil && object != nil {
		if body, ok := object["body"]; ok {
			headers, ok := object["headers"]
			if !ok || string(headers) == "null" {
				headers = json.RawMessage("[]")
			}
			out, err := json.Marshal(struct {
				Body    json.RawMessage `json:"body"`
				Headers json.RawMessage `json:"headers"`
			}{body, headers})
			if err == nil {
				return string(out)
			}
		}
	}
	out, _ := json.Marshal(struct {
		Body    string   `json:"body"`
		Headers []string `json:"headers"`
	}{member, []string{}})
	return string(out)
}

// Ack implements messenger.Receiver: the entry is acknowledged and, with
// delete_after_ack (the default), deleted from the stream. Unlike Symfony,
// an entry another consumer claimed meanwhile is left alone and Ack
// returns messenger.ErrMessageNotFound.
func (t *Transport) Ack(ctx context.Context, env messenger.Envelope) error {
	return t.finish(ctx, env, t.deleteAfterAck, "acknowledge")
}

// Reject implements messenger.Receiver: like Ack, with delete_after_reject.
// What must survive was sent again (retry, failure transport) before.
func (t *Transport) Reject(ctx context.Context, env messenger.Envelope) error {
	return t.finish(ctx, env, t.deleteAfterReject, "reject")
}

func (t *Transport) finish(ctx context.Context, env messenger.Envelope, del bool, verb string) error {
	claimed, ok := messenger.Last[claim](env)
	if !ok {
		return fmt.Errorf("%w: the envelope was not received from this transport", messenger.ErrMessageNotFound)
	}
	// Whatever the outcome, this delivery is over: if the entry is still
	// pending, it is delivered again.
	t.mu.Lock()
	delete(t.inflight, claimed.id)
	t.mu.Unlock()

	flag := "0"
	if del {
		flag = "1"
	}
	reply, err := t.client.Do(ctx, "EVAL", ackScript, "1", t.stream, t.group, claimed.id, t.consumer, flag)
	if err != nil {
		return fmt.Errorf("redistransport: cannot %s the message %s of %q: %w", verb, claimed.id, t.stream, err)
	}
	if n, _ := asInt(reply); n != 1 {
		return fmt.Errorf("%w: the message %s of %q is no longer claimed by this consumer: its claim expired and another worker took it, or it was already acknowledged", messenger.ErrMessageNotFound, claimed.id, t.stream)
	}
	return nil
}

// Keepalive implements messenger.Keepaliver: it resets the idle time of an
// entry being handled, so that no other worker claims it after the
// redeliver timeout. Call it more often than the redeliver timeout. Symfony:
// keepalive() (XCLAIM … 0 … JUSTID); unlike Symfony, an entry another
// consumer claimed meanwhile is not taken back: ErrMessageNotFound.
func (t *Transport) Keepalive(ctx context.Context, env messenger.Envelope) error {
	claimed, ok := messenger.Last[claim](env)
	if !ok {
		return fmt.Errorf("%w: the envelope was not received from this transport", messenger.ErrMessageNotFound)
	}
	reply, err := t.client.Do(ctx, "EVAL", keepaliveScript, "1", t.stream, t.group, claimed.id, t.consumer)
	if err != nil {
		return fmt.Errorf("redistransport: cannot keep the message %s of %q alive: %w", claimed.id, t.stream, err)
	}
	if n, _ := asInt(reply); n != 1 {
		return fmt.Errorf("%w: the message %s of %q is no longer claimed by this consumer", messenger.ErrMessageNotFound, claimed.id, t.stream)
	}
	return nil
}

// MessageCount implements messenger.MessageCounter: the entries of the
// stream not delivered to the group yet (its lag), plus the delayed
// messages that are due. Symfony counts the lag only.
func (t *Transport) MessageCount(ctx context.Context) (int, error) {
	count, err := t.undelivered(ctx)
	if err != nil {
		return 0, err
	}
	reply, err := t.client.Do(ctx, "ZCOUNT", t.queue, "0", strconv.FormatInt(t.now().UnixMilli(), 10))
	if err != nil {
		return 0, fmt.Errorf("redistransport: cannot count the delayed messages of %q: %w", t.queue, err)
	}
	due, _ := asInt(reply)
	return count + int(due), nil
}

func (t *Transport) undelivered(ctx context.Context) (int, error) {
	groups, err := t.groups(ctx)
	if err != nil {
		return 0, err
	}
	var lastDelivered string
	found := false
	for _, group := range groups {
		if name, _ := asString(group["name"]); name != t.group {
			continue
		}
		found = true
		if lag, ok := asInt(group["lag"]); ok {
			return int(lag), nil
		}
		lastDelivered, _ = asString(group["last-delivered-id"])
	}
	if !found {
		if groups == nil {
			return 0, nil
		}
		// The group does not exist yet: it will be created at 0 and read
		// the whole stream.
		reply, err := t.client.Do(ctx, "XLEN", t.stream)
		if err != nil {
			return 0, fmt.Errorf("redistransport: cannot count the messages of %q: %w", t.stream, err)
		}
		n, _ := asInt(reply)
		return int(n), nil
	}
	// No lag (entries deleted after the last delivered one): count them.
	total, from := 0, "("+lastDelivered
	for {
		reply, err := t.client.Do(ctx, "XRANGE", t.stream, from, "+", "COUNT", "100")
		if err != nil {
			return 0, fmt.Errorf("redistransport: cannot count the messages of %q: %w", t.stream, err)
		}
		entries, err := parseEntries(reply)
		if err != nil {
			return 0, err
		}
		total += len(entries)
		if len(entries) < 100 {
			return total, nil
		}
		from = "(" + entries[len(entries)-1].id
	}
}

// Factory creates transports from "redis://" and "rediss://" DSNs (and
// "valkey://", "valkeys://"), as Symfony reads them:
//
//	redis://localhost:6379/messages
//	redis://:password@localhost:6379/stream/group/consumer?redeliver_timeout=600
//	rediss://user:password@redis.example.com:6380/orders?dbindex=2&ssl[cafile]=/etc/ca.pem
//	redis:///var/run/redis.sock?stream=orders
//
// The transport connects at its first command, not when it is created.
type Factory struct {
	Serializer *symfonyserializer.Serializer
}

// Supports implements messenger.TransportFactory.
func (Factory) Supports(dsn string) bool {
	for _, scheme := range schemes {
		if strings.HasPrefix(dsn, scheme+"://") {
			return true
		}
	}
	return false
}

// Create implements messenger.TransportFactory.
func (f Factory) Create(dsn string, opts messenger.TransportOptions) (messenger.Transport, error) {
	var options []Option
	if opts.Clock != nil {
		options = append(options, WithClock(opts.Clock.Now))
	}
	return New(dsn, f.Serializer, options...)
}

var (
	_ messenger.Transport        = (*Transport)(nil)
	_ messenger.MessageCounter   = (*Transport)(nil)
	_ messenger.RawSender        = (*Transport)(nil)
	_ messenger.RawMessageSender = (*Transport)(nil)
	_ messenger.Setupable        = (*Transport)(nil)
	_ messenger.Keepaliver       = (*Transport)(nil)
)
