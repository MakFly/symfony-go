// Package transporttest is the test suite of doctrinetransport, run against
// a real database by the modules that have a driver: database/pgtest
// (PostgreSQL), database/mysqltest (MySQL and MariaDB) and
// database/sqlitetest (SQLite).
package transporttest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/database"
	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messenger/doctrinetransport"
)

// OrderPaid is the message of the suite, as a PHP class would shape it.
type OrderPaid struct {
	OrderID int    `json:"orderId"`
	Email   string `json:"email"`
}

const orderPaidClass = `App\Message\OrderPaid`

// clock is a manual clock shared by the transports of a test.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(d)
	return ctx.Err()
}

type fixture struct {
	t          *testing.T
	db         *database.DB
	clock      *clock
	serializer *doctrinetransport.Serializer
}

func newFixture(t *testing.T, db *database.DB) *fixture {
	t.Helper()
	serializer := doctrinetransport.NewSerializer()
	if err := doctrinetransport.Map[OrderPaid](serializer, orderPaidClass); err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, db: db, serializer: serializer, clock: &clock{now: time.Date(2026, 12, 4, 10, 0, 0, 250_000_000, time.UTC)}}
}

func (f *fixture) transport(opts ...doctrinetransport.Option) *doctrinetransport.Transport {
	f.t.Helper()
	transport, err := doctrinetransport.New(f.db, f.serializer, append([]doctrinetransport.Option{doctrinetransport.WithClock(f.clock.Now)}, opts...)...)
	if err != nil {
		f.t.Fatal(err)
	}
	return transport
}

type row struct {
	ID          int64
	Body        string
	Headers     string
	QueueName   string
	CreatedAt   string
	AvailableAt string
	Delivered   bool
}

// rows reads the table as it is stored, dates as text.
func (f *fixture) rows() []*row {
	f.t.Helper()
	cast := "CAST(%s AS TEXT)"
	if f.db.Dialect() == database.MySQL {
		cast = "CAST(%s AS CHAR)"
	}
	query := fmt.Sprintf("SELECT id, body, headers, queue_name, "+cast+" AS created_at, "+cast+" AS available_at, delivered_at IS NOT NULL AS delivered FROM messenger_messages ORDER BY id", "created_at", "available_at")
	rows, err := database.Select[row](context.Background(), f.db, query)
	if err != nil {
		f.t.Fatal(err)
	}
	return rows
}

func (f *fixture) get(transport *doctrinetransport.Transport) messenger.Envelope {
	f.t.Helper()
	envelopes, err := transport.Get(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	if len(envelopes) != 1 {
		f.t.Fatalf("Get returned %d envelopes, want 1", len(envelopes))
	}
	return envelopes[0]
}

func (f *fixture) empty(transport *doctrinetransport.Transport) {
	f.t.Helper()
	envelopes, err := transport.Get(context.Background())
	if err != nil || len(envelopes) != 0 {
		f.t.Fatalf("Get = %v, %v; want nothing", envelopes, err)
	}
}

// insertAsSymfony writes a row the way Symfony's Connection::send() does.
func (f *fixture) insertAsSymfony(queue, body, headers string) {
	f.t.Helper()
	now := f.clock.Now().UTC().Format("2006-01-02 15:04:05")
	if _, err := f.db.Exec(context.Background(), "INSERT INTO messenger_messages (body, headers, queue_name, created_at, available_at) VALUES (?, ?, ?, ?, ?)", body, headers, queue, now, now); err != nil {
		f.t.Fatal(err)
	}
}

// keptAlive records the keep-alives a worker sends to a transport, with the
// time of the test clock at which each one started.
type keptAlive struct {
	*doctrinetransport.Transport
	clock *clock

	mu        sync.Mutex
	succeeded []time.Time
	failed    []error
}

func (k *keptAlive) Keepalive(ctx context.Context, env messenger.Envelope) error {
	started := k.clock.Now()
	err := k.Transport.Keepalive(ctx, env)
	k.mu.Lock()
	defer k.mu.Unlock()
	if ctx.Err() != nil {
		// Interrupted by the worker: the message is done.
		return err
	}
	if err != nil {
		k.failed = append(k.failed, err)
	} else {
		k.succeeded = append(k.succeeded, started)
	}
	return err
}

// waitFor waits, in real time, for a keep-alive started at or after at.
func (k *keptAlive) waitFor(t *testing.T, at time.Time) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		k.mu.Lock()
		n := len(k.succeeded)
		ok := n > 0 && !k.succeeded[n-1].Before(at)
		k.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Errorf("no keep-alive was sent for %v", at)
}

// Run runs the suite. open returns a new, empty database for each test.
func Run(t *testing.T, open func(t *testing.T) *database.DB) {
	ctx := context.Background()

	t.Run("a sent message is stored the way Symfony stores it", func(t *testing.T) {
		f := newFixture(t, open(t))
		transport := f.transport(doctrinetransport.Queue("go"))

		sent, err := transport.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 42, Email: "a@b.c"}, messenger.BusNameStamp{BusName: "messenger.bus.default"}))
		if err != nil {
			t.Fatal(err)
		}
		id, ok := messenger.Last[messenger.TransportMessageIDStamp](sent)
		rows := f.rows()
		if !ok || len(rows) != 1 || id.ID != fmt.Sprint(rows[0].ID) {
			t.Fatalf("id stamp = %v, rows = %+v", id, rows)
		}
		got := rows[0]
		if got.Body != `{"orderId":42,"email":"a@b.c"}` || got.QueueName != "go" || got.Delivered {
			t.Fatalf("row = %+v", got)
		}
		// UTC, to the second: what DBAL writes for DATETIME_IMMUTABLE.
		if got.CreatedAt != "2026-12-04 10:00:00" || got.AvailableAt != "2026-12-04 10:00:00" {
			t.Fatalf("dates = %s, %s", got.CreatedAt, got.AvailableAt)
		}
		var headers map[string]string
		if err := json.Unmarshal([]byte(got.Headers), &headers); err != nil {
			t.Fatalf("headers must be a JSON object of strings: %v", err)
		}
		if headers["type"] != orderPaidClass || headers["Content-Type"] != "application/json" ||
			headers[`X-Message-Stamp-Symfony\Component\Messenger\Stamp\BusNameStamp`] != `[{"busName":"messenger.bus.default"}]` || len(headers) != 3 {
			t.Fatalf("headers = %v", headers)
		}
	})

	t.Run("receive, acknowledge", func(t *testing.T) {
		f := newFixture(t, open(t))
		transport := f.transport()
		for i := 1; i <= 3; i++ {
			if _, err := transport.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: i})); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := transport.MessageCount(ctx); err != nil || n != 3 {
			t.Fatalf("count = %d, %v", n, err)
		}

		// Oldest first; a claimed message is not handed out again.
		first := f.get(transport)
		second := f.get(transport)
		if first.Message() != (OrderPaid{OrderID: 1}) || second.Message() != (OrderPaid{OrderID: 2}) {
			t.Fatalf("order: %v, %v", first.Message(), second.Message())
		}
		if n, _ := transport.MessageCount(ctx); n != 1 {
			t.Fatalf("count = %d", n)
		}
		if id, ok := messenger.Last[messenger.TransportMessageIDStamp](first); !ok || id.ID == "" {
			t.Fatal("a received envelope carries its id")
		}

		if err := transport.Ack(ctx, first); err != nil {
			t.Fatal(err)
		}
		if err := transport.Reject(ctx, second); err != nil {
			t.Fatal(err)
		}
		if rows := f.rows(); len(rows) != 1 {
			t.Fatalf("rows = %+v", rows)
		}
		// Acknowledging twice, or an envelope from elsewhere, is reported.
		if err := transport.Ack(ctx, first); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("err = %v", err)
		}
		if err := transport.Ack(ctx, messenger.NewEnvelope(OrderPaid{})); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("err = %v", err)
		}
		third := f.get(transport)
		f.empty(transport)
		if err := transport.Ack(ctx, third); err != nil || len(f.rows()) != 0 {
			t.Fatalf("ack = %v, rows = %+v", err, f.rows())
		}
	})

	t.Run("a message written by Symfony is received", func(t *testing.T) {
		f := newFixture(t, open(t))
		transport := f.transport(doctrinetransport.Queue("go"))
		if err := transport.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		f.insertAsSymfony("go", `{"orderId":7,"email":"php@example.com"}`,
			`{"type":"App\\Message\\OrderPaid","X-Message-Stamp-Symfony\\Component\\Messenger\\Stamp\\BusNameStamp":"[{\"busName\":\"messenger.bus.default\"}]","X-Message-Stamp-App\\Messenger\\TenantStamp":"[{\"tenant\":\"acme\"}]","Content-Type":"application/json"}`)

		env := f.get(transport)
		if env.Message() != (OrderPaid{OrderID: 7, Email: "php@example.com"}) {
			t.Fatalf("message = %#v", env.Message())
		}
		if bus, _ := messenger.Last[messenger.BusNameStamp](env); bus.BusName != "messenger.bus.default" {
			t.Fatalf("stamps = %#v", env.Stamps())
		}
		// Sent again, as a retry does: the stamp of the PHP application
		// travels with it, and the transport's own stamps do not.
		if _, err := transport.Send(ctx, env.With(messenger.RedeliveryStamp{RetryCount: 1, RedeliveredAt: f.clock.Now()})); err != nil {
			t.Fatal(err)
		}
		if err := transport.Reject(ctx, env); err != nil {
			t.Fatal(err)
		}
		rows := f.rows()
		if len(rows) != 1 {
			t.Fatalf("rows = %+v", rows)
		}
		var headers map[string]string
		_ = json.Unmarshal([]byte(rows[0].Headers), &headers)
		if headers[`X-Message-Stamp-App\Messenger\TenantStamp`] != `[{"tenant":"acme"}]` ||
			headers[`X-Message-Stamp-Symfony\Component\Messenger\Stamp\RedeliveryStamp`] != `[{"retryCount":1,"redeliveredAt":"2026-12-04T10:00:00Z"}]` || len(headers) != 5 {
			t.Fatalf("headers = %v", headers)
		}
	})

	t.Run("queues share the table without seeing each other", func(t *testing.T) {
		f := newFixture(t, open(t))
		php, golang := f.transport(doctrinetransport.Queue("php")), f.transport(doctrinetransport.Queue("go"))
		if _, err := php.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 1})); err != nil {
			t.Fatal(err)
		}
		f.empty(golang)
		if n, _ := golang.MessageCount(ctx); n != 0 {
			t.Fatalf("count = %d", n)
		}
		if env := f.get(php); env.Message() != (OrderPaid{OrderID: 1}) {
			t.Fatalf("message = %v", env.Message())
		}
	})

	t.Run("a delayed message is not received early", func(t *testing.T) {
		f := newFixture(t, open(t))
		transport := f.transport()
		// Sent at 10:00:00.250 with 1.5 s of delay: due at 10:00:01.750,
		// stored as 10:00:02.
		if _, err := transport.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 1}, messenger.DelayStamp{Delay: 1500 * time.Millisecond})); err != nil {
			t.Fatal(err)
		}
		if rows := f.rows(); rows[0].AvailableAt != "2026-12-04 10:00:02" || rows[0].CreatedAt != "2026-12-04 10:00:00" {
			t.Fatalf("dates = %+v", rows[0])
		}
		f.empty(transport)
		f.clock.Advance(1500 * time.Millisecond) // 10:00:01.750
		f.empty(transport)
		if n, _ := transport.MessageCount(ctx); n != 0 {
			t.Fatalf("count = %d", n)
		}
		f.clock.Advance(250 * time.Millisecond) // 10:00:02.000
		f.get(transport)
	})

	t.Run("an unacknowledged message is delivered again after the timeout", func(t *testing.T) {
		f := newFixture(t, open(t))
		transport := f.transport(doctrinetransport.RedeliverTimeout(time.Minute))
		if _, err := transport.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 1})); err != nil {
			t.Fatal(err)
		}
		crashed := f.get(transport) // …and the worker dies here
		f.clock.Advance(time.Minute)
		f.empty(transport) // exactly at the limit: still reserved
		f.clock.Advance(time.Second)
		again := f.get(transport)
		if again.Message() != (OrderPaid{OrderID: 1}) {
			t.Fatalf("message = %v", again.Message())
		}
		if err := transport.Ack(ctx, again); err != nil {
			t.Fatal(err)
		}
		// The first worker wakes up late: its message is gone, and it is told.
		if err := transport.Ack(ctx, crashed); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a message that cannot be decoded is handed over, not lost in a loop", func(t *testing.T) {
		f := newFixture(t, open(t))
		transport, failed := f.transport(doctrinetransport.Queue("go")), f.transport(doctrinetransport.Queue("failed"))
		if err := transport.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		unknown := `{"type":"App\\Message\\Unknown","Content-Type":"application/json"}`
		f.insertAsSymfony("go", `{"a":1}`, unknown)
		f.insertAsSymfony("go", `O:36:\"Symfony\\Component\\Messenger\\Envelope\":2:{}`, `[]`)

		for i, want := range []string{"no Go type is mapped", "messenger.transport.symfony_serializer"} {
			env := f.get(transport)
			undecodable, ok := env.Message().(messenger.UndecodableMessage)
			var decoding *messenger.MessageDecodingFailedError
			if !ok || !errors.As(undecodable.Err, &decoding) || !strings.Contains(undecodable.Err.Error(), want) {
				t.Fatalf("message %d = %#v", i, env.Message())
			}
			// What the worker does with it: park it, then reject it.
			if err := failed.SendRaw(ctx, undecodable.Payload, undecodable.Err.Error()); err != nil {
				t.Fatal(err)
			}
			if err := transport.Reject(ctx, env); err != nil {
				t.Fatal(err)
			}
		}
		f.empty(transport)

		// Parked with its original body and headers: the application that
		// knows the class can still read it.
		rows := f.rows()
		if len(rows) != 2 || rows[0].QueueName != "failed" || rows[0].Body != `{"a":1}` {
			t.Fatalf("rows = %+v", rows)
		}
		var headers map[string]string
		_ = json.Unmarshal([]byte(rows[0].Headers), &headers)
		if headers["type"] != `App\Message\Unknown` || !strings.Contains(headers["X-Symfony-Go-Decode-Error"], "no Go type is mapped") {
			t.Fatalf("headers = %v", headers)
		}
		// A payload from somewhere else is kept as it is.
		if err := failed.SendRaw(ctx, []byte("not json at all"), "reason"); err != nil {
			t.Fatal(err)
		}
		if rows := f.rows(); rows[2].Body != "not json at all" {
			t.Fatalf("row = %+v", rows[2])
		}
	})

	t.Run("a message sent in a transaction follows the transaction", func(t *testing.T) {
		f := newFixture(t, open(t))
		transport := f.transport()
		boom := errors.New("boom")

		if f.db.Dialect() == database.MySQL {
			// Creating the table would commit the transaction in progress:
			// the very first use inside one is refused, and what the
			// caller did before it is rolled back, not half saved.
			if _, err := f.db.Exec(ctx, "CREATE TABLE witness (id INT PRIMARY KEY)"); err != nil {
				t.Fatal(err)
			}
			err := f.db.Transaction(ctx, func(ctx context.Context) error {
				if _, err := f.db.Exec(ctx, "INSERT INTO witness (id) VALUES (1)"); err != nil {
					return err
				}
				_, err := transport.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 1}))
				return err
			})
			if err == nil || !strings.Contains(err.Error(), "call Setup at start-up") {
				t.Fatalf("err = %v", err)
			}
			if rows, _ := database.Select[struct{ ID int }](ctx, f.db, "SELECT id FROM witness"); len(rows) != 0 {
				t.Fatal("the transaction of the caller was committed behind its back")
			}
			if err := f.db.Transaction(ctx, func(ctx context.Context) error { return transport.Setup(ctx) }); err == nil {
				t.Fatal("Setup inside a transaction must be refused on MySQL")
			}
			if err := transport.Setup(ctx); err != nil {
				t.Fatal(err)
			}
		}

		// The very first use, inside a transaction that rolls back: the
		// table it created is rolled back too (where a table is created at
		// all), and that must not break what follows.
		err := f.db.Transaction(ctx, func(ctx context.Context) error {
			if _, err := transport.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 1})); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
		f.empty(transport)

		err = f.db.Transaction(ctx, func(ctx context.Context) error {
			if _, err := transport.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 2})); err != nil {
				return err
			}
			// Not visible to a worker before the commit… and receiving
			// inside a transaction is refused.
			if _, err := transport.Get(ctx); err == nil || !strings.Contains(err.Error(), "inside a database transaction") {
				t.Errorf("Get in a transaction: %v", err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if env := f.get(transport); env.Message() != (OrderPaid{OrderID: 2}) {
			t.Fatalf("message = %v", env.Message())
		}
	})

	t.Run("concurrent workers never receive the same message", func(t *testing.T) {
		f := newFixture(t, open(t))
		const messages, workers = 60, 8
		sender := f.transport()
		for i := 1; i <= messages; i++ {
			if _, err := sender.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: i})); err != nil {
				t.Fatal(err)
			}
		}

		var mu sync.Mutex
		seen := map[int]int{}
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				transport := f.transport() // each worker its own, as each process has
				misses := 0
				for misses < 3 {
					envelopes, err := transport.Get(ctx)
					if err != nil {
						t.Error(err)
						return
					}
					if len(envelopes) == 0 {
						// An empty poll can be a lost race, not an empty queue.
						misses++
						continue
					}
					misses = 0
					for _, env := range envelopes {
						mu.Lock()
						seen[env.Message().(OrderPaid).OrderID]++
						mu.Unlock()
						if err := transport.Ack(ctx, env); err != nil {
							t.Error(err)
						}
					}
				}
			}()
		}
		wg.Wait()
		for i := 1; i <= messages; i++ {
			if seen[i] != 1 {
				t.Errorf("message %d received %d times", i, seen[i])
			}
		}
		if rows := f.rows(); len(rows) != 0 {
			t.Fatalf("%d rows left", len(rows))
		}
	})

	t.Run("with the worker: retries, then the failure queue", func(t *testing.T) {
		f := newFixture(t, open(t))
		transport, failed := f.transport(doctrinetransport.Queue("go")), f.transport(doctrinetransport.Queue("failed"))

		attempts := map[int]int{}
		handlers := messenger.NewHandlerRegistry()
		messenger.Handle(handlers, func(_ context.Context, m OrderPaid) error {
			attempts[m.OrderID]++
			switch {
			case m.OrderID == 1 && attempts[1] == 1:
				return errors.New("provider unavailable")
			case m.OrderID == 2:
				return errors.New("card declined")
			}
			return nil
		})
		bus := messenger.NewBus(messenger.HandleMessageMiddleware(handlers))
		for _, id := range []int{1, 2, 3} {
			if _, err := transport.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: id})); err != nil {
				t.Fatal(err)
			}
		}

		worker := messenger.NewWorker(map[string]messenger.Receiver{"go": transport}, bus,
			messenger.WithStopWhenEmpty(),
			messenger.WithClock(f.clock),
			messenger.WithLogger(slog.New(slog.DiscardHandler)),
			messenger.WithRetryStrategy("go", messenger.NewMultiplierRetryStrategy(2, time.Second, 2, 0, 0)),
			messenger.WithFailureTransport(failed),
		)
		// Each run handles what is due; the retries are stored with a delay.
		for range 4 {
			if err := worker.Run(ctx); err != nil {
				t.Fatal(err)
			}
			f.clock.Advance(10 * time.Second)
		}

		// 1 succeeded at its second attempt, 3 at once, 2 was tried three
		// times (two retries) and then parked, its retry count reset: a
		// message replayed from the failure queue starts over.
		if attempts[1] != 2 || attempts[2] != 3 || attempts[3] != 1 {
			t.Fatalf("attempts = %v", attempts)
		}
		rows := f.rows()
		if len(rows) != 1 || rows[0].QueueName != "failed" || rows[0].Body != `{"orderId":2,"email":""}` {
			t.Fatalf("rows = %+v", rows)
		}
		var headers map[string]string
		_ = json.Unmarshal([]byte(rows[0].Headers), &headers)
		const prefix = `X-Message-Stamp-Symfony\Component\Messenger\Stamp\`
		if headers[prefix+"SentToFailureTransportStamp"] != `[{"originalReceiverName":"go"}]` ||
			!strings.Contains(headers[prefix+"ErrorDetailsStamp"], "card declined") || headers["type"] != orderPaidClass {
			t.Fatalf("headers = %v", headers)
		}
	})

	t.Run("a slow handler keeps its message with keep-alive, and loses it without", func(t *testing.T) {
		for _, keepalive := range []bool{true, false} {
			t.Run(fmt.Sprintf("keep-alive %v", keepalive), func(t *testing.T) {
				f := newFixture(t, open(t))
				worker := &keptAlive{Transport: f.transport(doctrinetransport.RedeliverTimeout(time.Minute)), clock: f.clock}
				other := f.transport(doctrinetransport.RedeliverTimeout(time.Minute)) // another worker, Go or PHP
				if _, err := worker.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 1})); err != nil {
					t.Fatal(err)
				}

				redelivered := 0
				handlers := messenger.NewHandlerRegistry()
				messenger.Handle(handlers, func(context.Context, OrderPaid) error {
					// Two minutes of work against a redeliver timeout of one.
					for range 4 {
						f.clock.Advance(30 * time.Second)
						if keepalive {
							worker.waitFor(t, f.clock.Now())
						}
						envelopes, err := other.Get(ctx)
						if err != nil {
							return err
						}
						redelivered += len(envelopes)
					}
					return nil
				})
				interval := time.Duration(0)
				if keepalive {
					interval = 2 * time.Millisecond
				}
				var failures []error
				w := messenger.NewWorker(map[string]messenger.Receiver{"go": worker}, messenger.NewBus(messenger.HandleMessageMiddleware(handlers)),
					messenger.WithStopWhenEmpty(), messenger.WithClock(f.clock), messenger.WithLogger(slog.New(slog.DiscardHandler)),
					messenger.WithKeepalive(interval),
					messenger.OnMessageFailed(func(_ context.Context, _ messenger.Envelope, err error, _ bool) { failures = append(failures, err) }))
				if err := w.Run(ctx); err != nil {
					t.Fatal(err)
				}
				if len(failures) != 0 {
					t.Fatalf("failures = %v", failures)
				}
				if keepalive {
					if redelivered != 0 || len(worker.failed) != 0 {
						t.Fatalf("redelivered %d times, keep-alive errors %v; want neither", redelivered, worker.failed)
					}
					if rows := f.rows(); len(rows) != 0 {
						t.Fatalf("rows = %+v, want the message acknowledged", rows)
					}
				} else if redelivered != 1 {
					t.Fatalf("redelivered %d times, want once: without keep-alive the claim expires", redelivered)
				}
			})
		}
	})

	t.Run("keep-alive refreshes a claim, and reports one that was lost", func(t *testing.T) {
		f := newFixture(t, open(t))
		first, second := f.transport(doctrinetransport.RedeliverTimeout(time.Minute)), f.transport(doctrinetransport.RedeliverTimeout(time.Minute))
		for i := 1; i <= 2; i++ {
			if _, err := first.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: i})); err != nil {
				t.Fatal(err)
			}
		}
		kept, lost := f.get(first), f.get(first)
		// Twice within the same second, then every 50 s.
		for _, step := range []time.Duration{0, 0, 50 * time.Second, 50 * time.Second} {
			f.clock.Advance(step)
			if err := first.Keepalive(ctx, kept); err != nil {
				t.Fatalf("Keepalive: %v", err)
			}
		}
		// 100 s later the claim of the second message expired: another
		// worker takes it over, and its first holder is told.
		if again := f.get(second); again.Message() != (OrderPaid{OrderID: 2}) {
			t.Fatalf("redelivered = %v", again.Message())
		}
		if err := first.Keepalive(ctx, lost); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("Keepalive on a lost claim = %v, want ErrMessageNotFound", err)
		}
		f.empty(second)
		if err := first.Ack(ctx, kept); err != nil {
			t.Fatal(err)
		}
		if err := first.Keepalive(ctx, kept); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("Keepalive after Ack = %v, want ErrMessageNotFound", err)
		}
		if err := first.Keepalive(ctx, messenger.NewEnvelope(OrderPaid{})); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("Keepalive on a foreign envelope = %v, want ErrMessageNotFound", err)
		}
	})

	t.Run("a message parked undecoded keeps its origin, in a header Symfony reads", func(t *testing.T) {
		f := newFixture(t, open(t))
		transport, failed := f.transport(doctrinetransport.Queue("go")), f.transport(doctrinetransport.Queue("failed"))
		if err := transport.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		f.insertAsSymfony("go", `{"ref":"r-1"}`, `{"type":"App\\Message\\Refund","Content-Type":"application/json"}`)
		discard := slog.New(slog.DiscardHandler)
		parking := messenger.NewWorker(map[string]messenger.Receiver{"go": transport}, messenger.NewBus(messenger.HandleMessageMiddleware(messenger.NewHandlerRegistry())),
			messenger.WithStopWhenEmpty(), messenger.WithClock(f.clock), messenger.WithLogger(discard), messenger.WithFailureTransport(failed))
		if err := parking.Run(ctx); err != nil {
			t.Fatal(err)
		}
		rows := f.rows()
		if len(rows) != 1 || rows[0].QueueName != "failed" || rows[0].Body != `{"ref":"r-1"}` {
			t.Fatalf("rows = %+v", rows)
		}
		var headers map[string]string
		_ = json.Unmarshal([]byte(rows[0].Headers), &headers)
		// The stamp class and shape are Symfony's own: a PHP worker loads it.
		if headers[`X-Message-Stamp-Symfony\Component\Messenger\Stamp\SentToFailureTransportStamp`] != `[{"originalReceiverName":"go"}]` || headers["type"] != `App\Message\Refund` {
			t.Fatalf("headers = %v", headers)
		}

		// A build that knows the class replays it as received from "go".
		type Refund struct {
			Ref string `json:"ref"`
		}
		newer := doctrinetransport.NewSerializer()
		if err := doctrinetransport.Map[Refund](newer, `App\Message\Refund`); err != nil {
			t.Fatal(err)
		}
		replayed, err := doctrinetransport.New(f.db, newer, doctrinetransport.WithClock(f.clock.Now), doctrinetransport.Queue("failed"))
		if err != nil {
			t.Fatal(err)
		}
		var ran []string
		handlers := messenger.NewHandlerRegistry()
		messenger.Handle(handlers, func(context.Context, Refund) error { ran = append(ran, "audit"); return nil }, messenger.HandlerName("audit"))
		messenger.Handle(handlers, func(context.Context, Refund) error { ran = append(ran, "refund"); return nil },
			messenger.HandlerName("refund"), messenger.FromTransport("go"))
		retry := messenger.NewWorker(map[string]messenger.Receiver{"failed": replayed}, messenger.NewBus(messenger.HandleMessageMiddleware(handlers)),
			messenger.WithLimit(1), messenger.WithClock(f.clock), messenger.WithLogger(discard), messenger.WithFailureTransport(replayed))
		if err := retry.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if strings.Join(ran, ",") != "audit,refund" {
			t.Fatalf("handlers run = %v, want audit and refund", ran)
		}
		if rows := f.rows(); len(rows) != 0 {
			t.Fatalf("rows = %+v", rows)
		}
	})

	t.Run("an undecodable message of a failure queue consumed with itself does not spin", func(t *testing.T) {
		f := newFixture(t, open(t))
		failed, transport := f.transport(doctrinetransport.Queue("failed")), f.transport(doctrinetransport.Queue("go"))
		if err := failed.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		f.insertAsSymfony("failed", `{"ref":"r-1"}`, `{"type":"App\\Message\\Refund","X-Message-Stamp-Symfony\\Component\\Messenger\\Stamp\\SentToFailureTransportStamp":"[{\"originalReceiverName\":\"go\"}]"}`)
		for i := 1; i <= 3; i++ {
			if _, err := transport.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: i})); err != nil {
				t.Fatal(err)
			}
		}
		handled := 0
		handlers := messenger.NewHandlerRegistry()
		messenger.Handle(handlers, func(context.Context, OrderPaid) error { handled++; return nil })
		cycles := 0
		var w *messenger.Worker
		w = messenger.NewWorker(map[string]messenger.Receiver{"failed": failed, "go": transport}, messenger.NewBus(messenger.HandleMessageMiddleware(handlers)),
			messenger.WithReceiverOrder("failed", "go"), messenger.WithFailureTransport(failed),
			messenger.WithStopWhenEmpty(), messenger.WithClock(f.clock), messenger.WithLogger(slog.New(slog.DiscardHandler)),
			messenger.OnMessageReceived(func(_ context.Context, env messenger.Envelope) {
				if _, ok := env.Message().(messenger.UndecodableMessage); ok {
					if cycles++; cycles >= 50 {
						w.Stop()
					}
				}
			}))
		if err := w.Run(ctx); err != nil {
			t.Fatal(err)
		}
		// Three: parking it the first time adds the decoding error to the
		// headers of the row Symfony wrote, so the second one is the first
		// to come back identical.
		if cycles > 3 || handled != 3 {
			t.Fatalf("the undecodable message was received %d times (want at most 3), %d messages handled (want 3)", cycles, handled)
		}
		rows := f.rows()
		if len(rows) != 1 || rows[0].QueueName != "failed" || rows[0].Body != `{"ref":"r-1"}` || rows[0].Delivered {
			t.Fatalf("rows = %+v, want the message waiting in the failure queue", rows)
		}
		var headers map[string]string
		_ = json.Unmarshal([]byte(rows[0].Headers), &headers)
		if headers[`X-Message-Stamp-Symfony\Component\Messenger\Stamp\SentToFailureTransportStamp`] != `[{"originalReceiverName":"go"}]` {
			t.Fatalf("headers = %v, want the first origin kept", headers)
		}
	})

	t.Run("options and DSN", func(t *testing.T) {
		f := newFixture(t, open(t))
		factory := doctrinetransport.Factory{DB: f.db, Serializer: f.serializer}
		if !factory.Supports("doctrine://default") || factory.Supports("file:///tmp") {
			t.Fatal("Supports")
		}
		created, err := factory.Create("doctrine://default?queue_name=go&table_name=messenger_messages&redeliver_timeout=120&auto_setup=true", messenger.TransportOptions{Clock: f.clock})
		if err != nil {
			t.Fatal(err)
		}
		if created.(*doctrinetransport.Transport).QueueName() != "go" {
			t.Fatalf("queue = %s", created.(*doctrinetransport.Transport).QueueName())
		}
		for _, dsn := range []string{
			"doctrine://other",
			"doctrine://user:pass@default",
			"doctrine://default?queue_name=",
			"doctrine://default?table_name=messages;DROP TABLE users",
			`doctrine://default?table_name=a"b`,
			"doctrine://default?redeliver_timeout=soon",
			"doctrine://default?redeliver_timeout=0",
			"doctrine://default?auto_setup=maybe",
			"doctrine://default?use_notify=false",
		} {
			if _, err := factory.Create(dsn, messenger.TransportOptions{}); err == nil {
				t.Errorf("%s: expected an error", dsn)
			}
		}
		if _, err := doctrinetransport.New(nil, f.serializer); err == nil {
			t.Error("a nil database must be refused")
		}
		if _, err := doctrinetransport.New(f.db, nil); err == nil {
			t.Error("a nil serializer must be refused")
		}

		// Without auto_setup and without table: an error that names it.
		bare := f.transport(doctrinetransport.AutoSetup(false), doctrinetransport.Table("missing_table"))
		if _, err := bare.Send(ctx, messenger.NewEnvelope(OrderPaid{})); err == nil || !strings.Contains(err.Error(), "missing_table") {
			t.Fatalf("err = %v", err)
		}
		if _, err := bare.Get(ctx); err == nil || !strings.Contains(err.Error(), "missing_table") {
			t.Fatalf("err = %v", err)
		}
		// Setup is idempotent, and another table name works.
		other := f.transport(doctrinetransport.Table("outbox"))
		for range 2 {
			if err := other.Setup(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := other.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 9})); err != nil {
			t.Fatal(err)
		}
		if envelopes, err := other.Get(ctx); err != nil || len(envelopes) != 1 {
			t.Fatalf("Get = %v, %v", envelopes, err)
		}
	})
}
