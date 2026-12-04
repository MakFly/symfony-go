package doctrinetransport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MakFly/symfony-go/database"
	"github.com/MakFly/symfony-go/messenger"
)

const (
	// DefaultTable is the table Symfony's Doctrine transport uses.
	DefaultTable = "messenger_messages"
	// DefaultQueue is the queue_name Symfony's Doctrine transport uses.
	DefaultQueue = "default"
	// DefaultRedeliverTimeout is how long a claimed message stays reserved
	// before being delivered again. Symfony: redeliver_timeout (3600).
	DefaultRedeliverTimeout = time.Hour

	// Symfony stores its dates in UTC with a precision of one second.
	timeLayout = "2006-01-02 15:04:05"

	decodeErrorHeader = "X-Symfony-Go-Decode-Error"
	// sentToFailureHeader carries Symfony's own SentToFailureTransportStamp,
	// which a PHP worker can load: the origin of a message parked raw.
	sentToFailureHeader = `X-Message-Stamp-Symfony\Component\Messenger\Stamp\SentToFailureTransportStamp`

	// claimAttempts bounds the attempts of a MySQL claim that lost a lock
	// race before the poll gives up as empty.
	claimAttempts = 3
)

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// Transport is a Messenger transport on the table of Symfony's Doctrine
// transport. See the package documentation.
type Transport struct {
	db         *database.DB
	serializer *Serializer
	table      string
	queue      string
	redeliver  time.Duration
	autoSetup  bool
	now        func() time.Time

	mu    sync.Mutex
	ready bool
}

// Option configures a [Transport].
type Option func(*Transport) error

// Table sets the table name. Default [DefaultTable]. Symfony: table_name.
func Table(name string) Option {
	return func(t *Transport) error {
		if !identifier.MatchString(name) {
			return fmt.Errorf("doctrinetransport: %q is not a valid table name", name)
		}
		t.table = name
		return nil
	}
}

// Queue sets the queue this transport sends to and receives from: one table
// holds several queues. Default [DefaultQueue]. Symfony: queue_name.
func Queue(name string) Option {
	return func(t *Transport) error {
		if name == "" || len(name) > 190 {
			return errors.New("doctrinetransport: the queue name must have between 1 and 190 characters")
		}
		t.queue = name
		return nil
	}
}

// RedeliverTimeout sets how long a message claimed by a worker that never
// acknowledged it stays reserved. It must be longer than the slowest
// handler, or the message is handled twice at the same time — unless the
// worker refreshes the claim with [Transport.Keepalive], in which case it
// must be longer than the keep-alive interval (messenger.WithKeepalive),
// twice as long at least. It must be the value the PHP workers of the same
// queue use. Default [DefaultRedeliverTimeout]. Symfony: redeliver_timeout.
func RedeliverTimeout(d time.Duration) Option {
	return func(t *Transport) error {
		if d < time.Second {
			return errors.New("doctrinetransport: the redeliver timeout must be at least one second")
		}
		t.redeliver = d
		return nil
	}
}

// AutoSetup tells whether the table is created on first use when it does
// not exist. Default true. Symfony: auto_setup.
func AutoSetup(enabled bool) Option {
	return func(t *Transport) error {
		t.autoSetup = enabled
		return nil
	}
}

// WithClock replaces the clock, for tests. Like Symfony, the transport
// compares dates with the clock of the application, not the database's: the
// machines sharing a queue must have their clocks synchronized.
func WithClock(now func() time.Time) Option {
	return func(t *Transport) error {
		t.now = now
		return nil
	}
}

// New returns a transport on db.
func New(db *database.DB, serializer *Serializer, opts ...Option) (*Transport, error) {
	if db == nil {
		return nil, errors.New("doctrinetransport: the database is nil")
	}
	if serializer == nil {
		return nil, errors.New("doctrinetransport: the serializer is nil")
	}
	switch db.Dialect() {
	case database.Postgres, database.SQLite, database.MySQL:
	default:
		return nil, fmt.Errorf("doctrinetransport: the %s dialect is not supported", db.Dialect())
	}
	t := &Transport{db: db, serializer: serializer, table: DefaultTable, queue: DefaultQueue, redeliver: DefaultRedeliverTimeout, autoSetup: true, now: time.Now}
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

// QueueName returns the queue this transport sends to and receives from.
func (t *Transport) QueueName() string { return t.queue }

// claim is the private stamp by which Ack, Reject and Keepalive find the row
// of an envelope returned by Get. Every copy of the envelope shares state.
type claim struct {
	id    int64
	state *claimState
}

// claimState is the delivered_at this worker last wrote to its row: when the
// row holds another one, the claim was lost to another worker.
type claimState struct {
	mu          sync.Mutex
	deliveredAt string
}

func (t *Transport) quoted() string {
	if t.db.Dialect() == database.MySQL {
		return "`" + t.table + "`"
	}
	return `"` + t.table + `"`
}

// Setup creates the table and its index when they do not exist, with the
// columns Symfony's Doctrine transport creates.
// Symfony: messenger:setup-transports.
func (t *Transport) Setup(ctx context.Context) error {
	columns := func(id, text, stamp string) string {
		return "id " + id + ", body " + text + " NOT NULL, headers " + text + " NOT NULL, queue_name VARCHAR(190) NOT NULL, " +
			"created_at " + stamp + " NOT NULL, available_at " + stamp + " NOT NULL, delivered_at " + stamp + " DEFAULT NULL"
	}
	index := "(queue_name, available_at, delivered_at, id)"
	var statements []string
	switch t.db.Dialect() {
	case database.MySQL:
		// MySQL has no CREATE INDEX IF NOT EXISTS: the index is part of
		// the table.
		statements = []string{"CREATE TABLE IF NOT EXISTS " + t.quoted() + " (" + columns("BIGINT AUTO_INCREMENT NOT NULL", "LONGTEXT", "DATETIME") +
			", INDEX `" + t.table + "_queue_idx` " + index + ", PRIMARY KEY (id)) DEFAULT CHARACTER SET utf8mb4"}
	case database.SQLite:
		statements = []string{
			"CREATE TABLE IF NOT EXISTS " + t.quoted() + " (" + columns("INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL", "TEXT", "DATETIME") + ")",
			`CREATE INDEX IF NOT EXISTS "` + t.table + `_queue_idx" ON ` + t.quoted() + " " + index,
		}
	default:
		statements = []string{
			"CREATE TABLE IF NOT EXISTS " + t.quoted() + " (" + columns("BIGINT GENERATED BY DEFAULT AS IDENTITY NOT NULL", "TEXT", "TIMESTAMP(0) WITHOUT TIME ZONE") + ", PRIMARY KEY (id))",
			`CREATE INDEX IF NOT EXISTS "` + t.table + `_queue_idx" ON ` + t.quoted() + " " + index,
		}
	}
	if t.db.Dialect() == database.MySQL && t.db.InTransaction(ctx) {
		// A schema change commits the transaction in progress on MySQL,
		// and what the caller meant to be atomic would be half saved.
		return fmt.Errorf("doctrinetransport: the table %s cannot be created inside a transaction on MySQL: call Setup at start-up, outside of any transaction", t.table)
	}
	for _, statement := range statements {
		if _, err := t.db.Exec(ctx, statement); err != nil {
			return fmt.Errorf("doctrinetransport: cannot create the table %s: %w", t.table, err)
		}
	}
	if !t.db.InTransaction(ctx) {
		// Inside a transaction the table only exists if it commits.
		t.mu.Lock()
		t.ready = true
		t.mu.Unlock()
	}
	return nil
}

// ensure creates the table on first use. A failure is retried at the next
// call: the database may simply not be up yet.
//
// Called inside a transaction, it creates the table in that transaction —
// a second connection could wait forever on what this one holds — and does
// not remember having done so, since a rollback would undo it. On MySQL,
// where a schema change would commit the caller's transaction, it only
// checks that the table is there. A process that only ever sends inside
// transactions should call Setup once at boot.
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
	if t.db.Dialect() == database.MySQL && t.db.InTransaction(ctx) {
		// No schema change here (see Setup). A failed statement does not
		// doom a MySQL transaction, so the table can simply be looked for.
		rows, err := t.db.Query(ctx, "SELECT 1 FROM "+t.quoted()+" WHERE 1 = 0")
		if err != nil {
			return fmt.Errorf("doctrinetransport: the table %s does not exist and cannot be created inside a transaction on MySQL: call Setup at start-up, outside of any transaction", t.table)
		}
		return rows.Close()
	}
	if err := t.Setup(ctx); err != nil {
		if t.db.InTransaction(ctx) {
			return err
		}
		// Two processes creating the table at once: PostgreSQL makes one
		// of them fail. The table is there on the second try.
		return t.Setup(ctx)
	}
	return nil
}

// availableAt computes when a message sent now with the given delay may be
// received. Dates are stored with second precision: rounding down would
// deliver a delayed message early, so a delay rounds up.
func availableAt(now time.Time, delay time.Duration) (created, available time.Time) {
	created = now.UTC().Truncate(time.Second)
	if delay <= 0 {
		return created, created
	}
	// Far enough to mean "never" without leaving what a timestamp holds.
	const maxDelay = 100 * 365 * 24 * time.Hour
	delay = min(delay, maxDelay)
	at := now.UTC().Add(delay)
	if truncated := at.Truncate(time.Second); !truncated.Equal(at) {
		at = truncated.Add(time.Second)
	}
	return created, at
}

// Send implements messenger.Sender: it stores the envelope as a new row.
// Inside db.Transaction, the row is part of that transaction.
func (t *Transport) Send(ctx context.Context, env messenger.Envelope) (messenger.Envelope, error) {
	body, headers, err := t.serializer.Encode(env)
	if err != nil {
		return env, err
	}
	var delay time.Duration
	if stamp, ok := messenger.Last[messenger.DelayStamp](env); ok {
		delay = stamp.Delay
	}
	id, err := t.insert(ctx, body, headers, delay)
	if err != nil {
		return env, err
	}
	sent := messenger.WithoutAll[claim](messenger.WithoutAll[messenger.StaleRedeliveryStamp](messenger.WithoutAll[messenger.TransportMessageIDStamp](env)))
	return sent.With(messenger.TransportMessageIDStamp{ID: strconv.FormatInt(id, 10)}), nil
}

func (t *Transport) insert(ctx context.Context, body string, headers map[string]string, delay time.Duration) (int64, error) {
	if err := t.ensure(ctx); err != nil {
		return 0, err
	}
	encoded, err := json.Marshal(headers)
	if err != nil {
		return 0, fmt.Errorf("doctrinetransport: cannot encode the headers: %w", err)
	}
	created, available := availableAt(t.now(), delay)

	var id int64
	const columns = " (body, headers, queue_name, created_at, available_at) VALUES (?, ?, ?, ?, ?)"
	args := []any{body, string(encoded), t.queue, created.Format(timeLayout), available.Format(timeLayout)}
	err = t.db.Transaction(ctx, func(ctx context.Context) error {
		if t.db.Dialect() == database.MySQL {
			result, err := t.db.Exec(ctx, "INSERT INTO "+t.quoted()+columns, args...)
			if err != nil {
				return err
			}
			id, err = result.LastInsertId()
			return err
		}
		rows, err := t.db.Query(ctx, "INSERT INTO "+t.quoted()+columns+" RETURNING id", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return errors.New("the insert returned no id")
		}
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if t.db.Dialect() == database.Postgres {
			// Wakes the PHP workers waiting on LISTEN, as Symfony's own
			// sender does. Delivered when the transaction commits.
			if _, err := t.db.Exec(ctx, "SELECT pg_notify(?, ?)", t.table, t.queue); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("doctrinetransport: cannot store the message in %s: %w", t.table, err)
	}
	return id, nil
}

// SendRaw implements messenger.RawSender, which the worker uses to park a
// message it could not decode in the failure transport. A payload produced
// by a Get of this package is stored with its original body and headers, so
// that an application knowing its class — the PHP one — can still read and
// retry it.
func (t *Transport) SendRaw(ctx context.Context, payload []byte, reason string) error {
	return t.SendRawMessage(ctx, messenger.RawMessage{Payload: payload, Reason: reason})
}

// SendRawMessage implements messenger.RawMessageSender: SendRaw, keeping the
// transport the message came from in Symfony's own SentToFailureTransportStamp
// header (unless the headers already have one), which a PHP worker reads and
// which comes back as a messenger.SentToFailureTransportStamp.
func (t *Transport) SendRawMessage(ctx context.Context, raw messenger.RawMessage) error {
	message := rawMessage{Body: string(raw.Payload), Headers: map[string]string{}}
	var parsed rawMessage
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
			return fmt.Errorf("doctrinetransport: cannot encode the origin of the message: %w", err)
		}
		headers[sentToFailureHeader] = string(origin)
	}
	_, err := t.insert(ctx, message.Body, headers, 0)
	return err
}

// sentToFailure is the JSON shape of Symfony's SentToFailureTransportStamp.
type sentToFailure struct {
	OriginalReceiverName string `json:"originalReceiverName"`
}

// rawMessage is the payload of an UndecodableMessage of this transport.
type rawMessage struct {
	Body    string            `json:"body"`
	Headers map[string]string `json:"headers"`
}

func (t *Transport) due(now time.Time) (redeliverLimit, at string) {
	now = now.UTC()
	return now.Add(-t.redeliver).Format(timeLayout), now.Format(timeLayout)
}

// Get implements messenger.Receiver: it claims the oldest message that is
// due and returns it, or nothing. Claiming is one statement — no other
// worker, Go or PHP, can claim the same row.
func (t *Transport) Get(ctx context.Context) ([]messenger.Envelope, error) {
	if t.db.InTransaction(ctx) {
		// A claim rolled back with the transaction would hand the message
		// to two workers.
		return nil, errors.New("doctrinetransport: messages cannot be received inside a database transaction")
	}
	if err := t.ensure(ctx); err != nil {
		return nil, err
	}
	id, body, headers, claimedAt, found, err := t.claimNext(ctx)
	if err != nil {
		return nil, fmt.Errorf("doctrinetransport: cannot receive from %s: %w", t.table, err)
	}
	if !found {
		return nil, nil
	}

	stamps := []messenger.Stamp{messenger.TransportMessageIDStamp{ID: strconv.FormatInt(id, 10)}, claim{id: id, state: &claimState{deliveredAt: claimedAt}}}
	env, err := t.decode(body, headers)
	if err != nil {
		lenient := lenientHeaders(headers)
		payload, _ := json.Marshal(rawMessage{Body: body, Headers: lenient})
		undecodable := messenger.NewEnvelope(messenger.UndecodableMessage{Payload: payload, Err: err}, stamps...)
		// Even undecodable, the message keeps its origin, so that the
		// worker parks it again under the same one.
		if origin := originOf(lenient); origin != "" {
			undecodable = undecodable.With(messenger.SentToFailureTransportStamp{OriginalReceiverName: origin})
		}
		return []messenger.Envelope{undecodable}, nil
	}
	return []messenger.Envelope{env.With(stamps...)}, nil
}

// originOf reads the last SentToFailureTransportStamp of raw headers.
func originOf(headers map[string]string) string {
	var stamps []sentToFailure
	if json.Unmarshal([]byte(headers[sentToFailureHeader]), &stamps) != nil || len(stamps) == 0 {
		return ""
	}
	return stamps[len(stamps)-1].OriginalReceiverName
}

// claimNext reserves the oldest message that is due. The conditions and the
// order are those of Symfony's get(); the id breaks ties so that messages of
// the same second keep their order. claimedAt is the delivered_at written.
func (t *Transport) claimNext(ctx context.Context) (id int64, body, headers, claimedAt string, found bool, err error) {
	now := t.now()
	redeliverLimit, at := t.due(now)
	claimedAt = now.UTC().Format(timeLayout)
	candidate := "SELECT m.id FROM " + t.quoted() + " m WHERE m.queue_name = ? AND (m.delivered_at IS NULL OR m.delivered_at < ?) AND m.available_at <= ? " +
		"ORDER BY m.available_at ASC, m.id ASC LIMIT 1"

	if t.db.Dialect() == database.MySQL {
		// No UPDATE … RETURNING: select and lock the row, then mark it, in
		// one transaction — what Symfony itself does. InnoDB may answer a
		// lock conflict with a deadlock error instead of waiting: that is
		// a lost race, not a failure, and the next poll will do.
		gaveUp, err := retryLockConflicts(func() error {
			return t.db.Transaction(ctx, func(ctx context.Context) error {
				found = false
				rows, err := t.db.Query(ctx, strings.Replace(candidate, "SELECT m.id", "SELECT m.id, m.body, m.headers", 1)+" FOR UPDATE SKIP LOCKED", t.queue, redeliverLimit, at)
				if err != nil {
					return err
				}
				defer rows.Close()
				if !rows.Next() {
					return rows.Err()
				}
				if err := rows.Scan(&id, &body, &headers); err != nil {
					return err
				}
				if err := rows.Close(); err != nil {
					return err
				}
				if _, err := t.db.Exec(ctx, "UPDATE "+t.quoted()+" SET delivered_at = ? WHERE id = ?", claimedAt, id); err != nil {
					return err
				}
				found = true
				return nil
			})
		})
		if err != nil || gaveUp || !found {
			return 0, "", "", "", false, err
		}
		return id, body, headers, claimedAt, true, nil
	}

	lock := ""
	if t.db.Dialect() == database.Postgres {
		lock = " FOR UPDATE SKIP LOCKED"
	}
	// One statement: no other worker, Go or PHP, can claim the same row.
	rows, err := t.db.Query(ctx, "UPDATE "+t.quoted()+" SET delivered_at = ? WHERE id = ("+candidate+lock+") RETURNING id, body, headers",
		claimedAt, t.queue, redeliverLimit, at)
	if err != nil {
		return 0, "", "", "", false, err
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&id, &body, &headers); err != nil {
			return 0, "", "", "", false, err
		}
		found = true
	}
	return id, body, headers, claimedAt, found, rows.Err()
}

// retryLockConflicts runs attempt again while it fails with a lock conflict,
// claimAttempts times at most; gaveUp tells that every attempt lost its race,
// which the caller treats as an empty poll. Any other error is returned at
// once.
func retryLockConflicts(attempt func() error) (gaveUp bool, err error) {
	for n := 1; ; n++ {
		err := attempt()
		if err == nil || !lockConflict(err) {
			return false, err
		}
		if n >= claimAttempts {
			return true, nil
		}
	}
}

// mysqlLockError matches the text of go-sql-driver/mysql's MySQLError for
// 1213 (ER_LOCK_DEADLOCK) and 1205 (ER_LOCK_WAIT_TIMEOUT): "Error 1213
// (40001): Deadlock found…", or "Error 1213: …" without SQL state. The
// boundary keeps it from matching longer error numbers such as 12130.
var mysqlLockError = regexp.MustCompile(`\bError (1205|1213)\b`)

// lockConflict reports whether err is MySQL telling that the transaction
// lost a lock race (1213, deadlock) or waited too long for one (1205). The
// driver is not imported here: the error is recognized by its text.
func lockConflict(err error) bool {
	return mysqlLockError.MatchString(err.Error())
}

func (t *Transport) decode(body, headers string) (messenger.Envelope, error) {
	var decoded map[string]string
	if err := json.Unmarshal([]byte(headers), &decoded); err != nil {
		// PHP encodes an empty array of headers as "[]": that is what the
		// PHP serializer leaves, and Decode says so.
		var none []json.RawMessage
		if json.Unmarshal([]byte(headers), &none) != nil || len(none) != 0 {
			return messenger.Envelope{}, &messenger.MessageDecodingFailedError{Err: fmt.Errorf("the headers are not a JSON object of strings: %w", err)}
		}
	}
	return t.serializer.Decode(body, decoded)
}

// lenientHeaders keeps what can be kept of headers that did not decode.
func lenientHeaders(headers string) map[string]string {
	out := map[string]string{}
	var loose map[string]any
	if json.Unmarshal([]byte(headers), &loose) != nil {
		return out
	}
	for name, value := range loose {
		if s, ok := value.(string); ok {
			out[name] = s
		}
	}
	return out
}

// Ack implements messenger.Receiver: the message was handled, its row is
// deleted.
func (t *Transport) Ack(ctx context.Context, env messenger.Envelope) error { return t.delete(ctx, env) }

// Reject implements messenger.Receiver: the message will not be handled by
// this delivery, its row is deleted. Symfony does the same; what must
// survive was sent again (retry, failure transport) before the reject.
func (t *Transport) Reject(ctx context.Context, env messenger.Envelope) error {
	return t.delete(ctx, env)
}

func (t *Transport) delete(ctx context.Context, env messenger.Envelope) error {
	claimed, ok := messenger.Last[claim](env)
	if !ok {
		return fmt.Errorf("%w: the envelope was not received from this transport", messenger.ErrMessageNotFound)
	}
	result, err := t.db.Exec(ctx, "DELETE FROM "+t.quoted()+" WHERE id = ?", claimed.id)
	if err != nil {
		return fmt.Errorf("doctrinetransport: cannot delete the message %d of %s: %w", claimed.id, t.table, err)
	}
	if n, err := result.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("%w: the message %d is gone, another worker handled it after the redeliver timeout", messenger.ErrMessageNotFound, claimed.id)
	}
	return nil
}

// Keepalive implements messenger.Keepaliver, which the worker calls while a
// message is being handled: the row's delivered_at is set to now, so that the
// message is not delivered again before another redeliver timeout. Symfony:
// Connection::keepalive.
//
// Unlike Symfony, the row is only refreshed while it still holds the
// delivered_at this worker wrote: when the claim expired and another worker,
// Go or PHP, claimed the row since, or when the row is gone, Keepalive
// returns an error wrapping messenger.ErrMessageNotFound. An expired claim
// that no one took over yet is refreshed.
func (t *Transport) Keepalive(ctx context.Context, env messenger.Envelope) error {
	claimed, ok := messenger.Last[claim](env)
	if !ok || claimed.state == nil {
		return fmt.Errorf("%w: the envelope was not received from this transport", messenger.ErrMessageNotFound)
	}
	state := claimed.state
	state.mu.Lock()
	defer state.mu.Unlock()
	now := t.now().UTC().Format(timeLayout)
	result, err := t.db.Exec(ctx, "UPDATE "+t.quoted()+" SET delivered_at = ? WHERE id = ? AND delivered_at = ?", now, claimed.id, state.deliveredAt)
	if err != nil {
		return fmt.Errorf("doctrinetransport: cannot keep the message %d of %s alive: %w", claimed.id, t.table, err)
	}
	if n, err := result.RowsAffected(); err == nil && n == 0 {
		lost := now != state.deliveredAt
		if !lost {
			// A server reporting the rows changed rather than matched says
			// 0 for a refresh within the same second: look.
			held, err := t.holds(ctx, claimed.id, now)
			if err != nil {
				return err
			}
			lost = !held
		}
		if lost {
			return fmt.Errorf("%w: the message %d is no longer reserved for this worker: its redeliver timeout expired and another worker took it, or it is gone", messenger.ErrMessageNotFound, claimed.id)
		}
	}
	state.deliveredAt = now
	return nil
}

// holds reports whether the row id has the given delivered_at.
func (t *Transport) holds(ctx context.Context, id int64, deliveredAt string) (bool, error) {
	rows, err := t.db.Query(ctx, "SELECT COUNT(*) FROM "+t.quoted()+" WHERE id = ? AND delivered_at = ?", id, deliveredAt)
	if err != nil {
		return false, fmt.Errorf("doctrinetransport: cannot check the message %d of %s: %w", id, t.table, err)
	}
	defer rows.Close()
	var count int
	if rows.Next() {
		if err := rows.Scan(&count); err != nil {
			return false, err
		}
	}
	return count > 0, rows.Err()
}

// MessageCount implements messenger.MessageCounter: the number of messages
// that could be received now.
func (t *Transport) MessageCount(ctx context.Context) (int, error) {
	if err := t.ensure(ctx); err != nil {
		return 0, err
	}
	redeliverLimit, at := t.due(t.now())
	rows, err := t.db.Query(ctx, "SELECT COUNT(*) FROM "+t.quoted()+" m WHERE m.queue_name = ? AND (m.delivered_at IS NULL OR m.delivered_at < ?) AND m.available_at <= ?",
		t.queue, redeliverLimit, at)
	if err != nil {
		return 0, fmt.Errorf("doctrinetransport: cannot count the messages of %s: %w", t.table, err)
	}
	defer rows.Close()
	var count int
	if rows.Next() {
		if err := rows.Scan(&count); err != nil {
			return 0, err
		}
	}
	return count, rows.Err()
}

// Factory creates transports from "doctrine://" DSNs, as Symfony reads them:
//
//	doctrine://default
//	doctrine://default?queue_name=go&table_name=messenger_messages&redeliver_timeout=3600&auto_setup=true
//
// "default" is the name of the Doctrine connection in Symfony; here there is
// one database, DB, and no other name is accepted.
type Factory struct {
	DB         *database.DB
	Serializer *Serializer
}

// Supports implements messenger.TransportFactory.
func (Factory) Supports(dsn string) bool { return strings.HasPrefix(dsn, "doctrine://") }

// Create implements messenger.TransportFactory.
func (f Factory) Create(dsn string, opts messenger.TransportOptions) (messenger.Transport, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return nil, errors.New("doctrinetransport: the DSN is malformed; expected doctrine://default?queue_name=…")
	}
	if u.Host != "default" || strings.Trim(u.Path, "/") != "" || u.User != nil {
		return nil, fmt.Errorf("doctrinetransport: only doctrine://default is supported (the database of the application), got the connection %q", u.Host)
	}
	// Not u.Query(), which silently drops what it cannot parse: an option
	// that is ignored is a transport on the wrong table or queue.
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, errors.New("doctrinetransport: the options of the DSN are malformed")
	}
	var options []Option
	for name, values := range query {
		value := values[len(values)-1]
		switch name {
		case "table_name":
			options = append(options, Table(value))
		case "queue_name":
			options = append(options, Queue(value))
		case "redeliver_timeout":
			seconds, err := strconv.ParseInt(value, 10, 64)
			if err != nil || seconds < 1 || seconds > math.MaxInt64/int64(time.Second) {
				return nil, fmt.Errorf("doctrinetransport: redeliver_timeout=%q is not a number of seconds", value)
			}
			options = append(options, RedeliverTimeout(time.Duration(seconds)*time.Second))
		case "auto_setup":
			enabled, err := strconv.ParseBool(value)
			if err != nil {
				return nil, fmt.Errorf("doctrinetransport: auto_setup=%q is not a boolean", value)
			}
			options = append(options, AutoSetup(enabled))
		default:
			return nil, fmt.Errorf("doctrinetransport: unknown option %q in the DSN; known options are table_name, queue_name, redeliver_timeout and auto_setup", name)
		}
	}
	if opts.Clock != nil {
		options = append(options, WithClock(opts.Clock.Now))
	}
	return New(f.DB, f.Serializer, options...)
}

var (
	_ messenger.Transport      = (*Transport)(nil)
	_ messenger.MessageCounter = (*Transport)(nil)
	_ messenger.RawSender      = (*Transport)(nil)
	_ messenger.Setupable      = (*Transport)(nil)

	_ messenger.Keepaliver       = (*Transport)(nil)
	_ messenger.RawMessageSender = (*Transport)(nil)
)
