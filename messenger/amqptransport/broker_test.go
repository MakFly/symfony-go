package amqptransport_test

// The suite against a real RabbitMQ. It runs when TEST_AMQP_URL is set:
//
//	docker run -d --name rabbit -p 127.0.0.1:55672:5672 rabbitmq:4-management-alpine
//	TEST_AMQP_URL=amqp://guest:guest@127.0.0.1:55672/ go test -race ./...
//
// REQUIRE_AMQP=1 makes a missing TEST_AMQP_URL a failure, for CI. With
// TEST_AMQP_MANAGEMENT_URL (http://guest:guest@127.0.0.1:15672) the broker
// is also made to close a connection itself, from the management API.
//
// Every test uses exchanges and queues of its own, and deletes them.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messenger/amqptransport"
	"github.com/MakFly/symfony-go/messenger/symfonyserializer"
)

type OrderPaid struct {
	OrderID int    `json:"orderId"`
	Email   string `json:"email"`
}

const (
	orderPaidClass = `App\Message\OrderPaid`
	stampPrefix    = `X-Message-Stamp-Symfony\Component\Messenger\Stamp\`
)

func brokerURL(t *testing.T) *url.URL {
	t.Helper()
	raw := os.Getenv("TEST_AMQP_URL")
	if raw == "" {
		if os.Getenv("REQUIRE_AMQP") != "" {
			t.Fatal("REQUIRE_AMQP is set but TEST_AMQP_URL is not: the RabbitMQ suite cannot run")
		}
		t.Skip("TEST_AMQP_URL is not set: the RabbitMQ suite is skipped")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("TEST_AMQP_URL is not a URL")
	}
	return u
}

type fixture struct {
	t          *testing.T
	broker     *url.URL
	name       string // prefix of everything this test declares
	serializer *symfonyserializer.Serializer
	raw        *amqp.Connection

	mu      sync.Mutex
	queues  map[string]bool
	exchang map[string]bool
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	u := brokerURL(t)
	var b [4]byte
	_, _ = rand.Read(b[:])
	f := &fixture{t: t, broker: u, name: "sfgo_" + hex.EncodeToString(b[:]), serializer: symfonyserializer.NewSerializer(),
		queues: map[string]bool{}, exchang: map[string]bool{}}
	if err := symfonyserializer.Map[OrderPaid](f.serializer, orderPaidClass); err != nil {
		t.Fatal(err)
	}
	raw, err := amqp.Dial(u.String())
	if err != nil {
		t.Fatalf("cannot connect to TEST_AMQP_URL: %v", err)
	}
	f.raw = raw
	t.Cleanup(f.cleanup)
	return f
}

// dsn is a DSN of the test broker for the exchange (prefixed) and options.
func (f *fixture) dsn(host, exchange, options string) string {
	vhost := strings.Trim(f.broker.EscapedPath(), "/")
	if vhost == "" {
		vhost = "%2f"
	}
	user := ""
	if f.broker.User != nil {
		user = f.broker.User.String() + "@"
	}
	if host == "" {
		host = f.broker.Host
	}
	dsn := "amqp://" + user + host + "/" + vhost + "/" + f.name + "_" + exchange + "?delay[exchange_name]=" + f.name + "_delays"
	if options != "" {
		dsn += "&" + options
	}
	f.track(f.name+"_"+exchange, true)
	f.track(f.name+"_delays", true)
	return dsn
}

func (f *fixture) track(name string, exchange bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if exchange {
		f.exchang[name] = true
	} else {
		f.queues[name] = true
	}
}

func (f *fixture) transport(exchange, options string, opts ...amqptransport.Option) *amqptransport.Transport {
	return f.transportVia("", exchange, options, opts...)
}

func (f *fixture) transportVia(host, exchange, options string, opts ...amqptransport.Option) *amqptransport.Transport {
	f.t.Helper()
	tr, err := amqptransport.New(f.dsn(host, exchange, options), f.serializer, opts...)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, q := range tr.QueueNames() {
		f.track(q, false)
	}
	f.t.Cleanup(func() { _ = tr.Close() })
	return tr
}

// ch returns a channel of the test's own connection.
func (f *fixture) ch() *amqp.Channel {
	f.t.Helper()
	ch, err := f.raw.Channel()
	if err != nil {
		f.t.Fatal(err)
	}
	return ch
}

func (f *fixture) cleanup() {
	defer f.raw.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	for name := range f.queues {
		if ch, err := f.raw.Channel(); err == nil {
			_, _ = ch.QueueDelete(name, false, false, false)
			_ = ch.Close()
		}
	}
	for name := range f.exchang {
		if ch, err := f.raw.Channel(); err == nil {
			_ = ch.ExchangeDelete(name, false, false)
			_ = ch.Close()
		}
	}
}

// rawGet takes a message off a queue, as a third party would.
func (f *fixture) rawGet(queue string) amqp.Delivery {
	f.t.Helper()
	ch := f.ch()
	defer ch.Close()
	d, ok, err := ch.Get(queue, true)
	if err != nil || !ok {
		f.t.Fatalf("raw get from %s: ok=%v err=%v", queue, ok, err)
	}
	return d
}

func (f *fixture) rawCount(queue string) int {
	f.t.Helper()
	ch := f.ch()
	defer ch.Close()
	q, err := ch.QueueDeclarePassive(queue, true, false, false, false, nil)
	if err != nil {
		f.t.Fatalf("count %s: %v", queue, err)
	}
	return q.Messages
}

func get(t *testing.T, tr *amqptransport.Transport) messenger.Envelope {
	t.Helper()
	envelopes, err := tr.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(envelopes) != 1 {
		t.Fatalf("Get returned %d envelopes, want 1", len(envelopes))
	}
	return envelopes[0]
}

func empty(t *testing.T, tr *amqptransport.Transport) {
	t.Helper()
	if envelopes, err := tr.Get(context.Background()); err != nil || len(envelopes) != 0 {
		t.Fatalf("Get = %v, %v; want nothing", envelopes, err)
	}
}

// eventually polls Get until a message comes, and returns it with the time
// it came at.
func eventually(t *testing.T, tr *amqptransport.Transport, within time.Duration) (messenger.Envelope, time.Time) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		envelopes, err := tr.Get(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(envelopes) == 1 {
			return envelopes[0], time.Now()
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no message within %s", within)
	return messenger.Envelope{}, time.Time{}
}

// proxy forwards TCP connections to the broker and can cut them all, as a
// network failure or a broker restart does.
type proxy struct {
	ln    net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func newProxy(t *testing.T, target string) *proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{ln: ln}
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				client.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, client, server)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(server, client); server.Close() }()
			go func() { _, _ = io.Copy(client, server); client.Close() }()
		}
	}()
	t.Cleanup(func() { ln.Close(); p.cut() })
	return p
}

func (p *proxy) addr() string { return p.ln.Addr().String() }

func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

func TestBroker(t *testing.T) {
	brokerURL(t)
	ctx := context.Background()

	t.Run("a sent message has exactly the shape of Symfony's", func(t *testing.T) {
		f := newFixture(t)
		tr := f.transport("orders", "")
		before := time.Now().Truncate(time.Second)
		sent, err := tr.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 42, Email: "a@b.c"}, messenger.BusNameStamp{BusName: "messenger.bus.default"}))
		if err != nil {
			t.Fatal(err)
		}
		d := f.rawGet(f.name + "_orders")
		id, _ := messenger.Last[messenger.TransportMessageIDStamp](sent)
		if string(d.Body) != `{"orderId":42,"email":"a@b.c"}` || d.Exchange != f.name+"_orders" || d.RoutingKey != "" {
			t.Fatalf("delivery = %+v", d)
		}
		wantHeaders := amqp.Table{"type": orderPaidClass, stampPrefix + "BusNameStamp": `[{"busName":"messenger.bus.default"}]`}
		if fmt.Sprint(d.Headers) != fmt.Sprint(wantHeaders) {
			t.Fatalf("headers = %#v", d.Headers)
		}
		if d.ContentType != "application/json" || d.DeliveryMode != amqp.Persistent || d.Timestamp.Before(before) || d.Timestamp.After(time.Now()) ||
			d.MessageId == "" || d.MessageId != id.ID {
			t.Fatalf("properties = %+v", d)
		}
		if d.ContentEncoding != "" || d.Priority != 0 || d.CorrelationId != "" || d.ReplyTo != "" || d.Expiration != "" || d.Type != "" || d.UserId != "" || d.AppId != "" {
			t.Fatalf("Symfony sets no other property: %+v", d)
		}
		// What Symfony declares: a durable fanout exchange, a durable queue
		// named after it, bound with an empty key.
		ch := f.ch()
		if err := ch.ExchangeDeclarePassive(f.name+"_orders", "fanout", true, false, false, false, nil); err != nil {
			t.Fatal(err)
		}
		if err := ch.ExchangeDeclare(f.name+"_orders", "fanout", true, false, false, false, nil); err != nil {
			t.Fatalf("redeclared the way PHP declares it: %v", err)
		}
		if _, err := ch.QueueDeclare(f.name+"_orders", true, false, false, false, nil); err != nil {
			t.Fatalf("redeclared the way PHP declares it: %v", err)
		}
	})

	t.Run("a message published the way Symfony publishes it is received, and retried", func(t *testing.T) {
		f := newFixture(t)
		tr := f.transport("orders", "")
		if err := tr.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		// Connection::publishOnExchange, with the Symfony serializer.
		err := f.ch().PublishWithContext(ctx, f.name+"_orders", "", false, false, amqp.Publishing{
			Headers: amqp.Table{
				"type":                            orderPaidClass,
				stampPrefix + "BusNameStamp":      `[{"busName":"messenger.bus.default"}]`,
				`X-Message-Stamp-App\TenantStamp`: `[{"tenant":"acme"}]`,
			},
			ContentType: "application/json", DeliveryMode: 2, Timestamp: time.Now(),
			Body: []byte(`{"orderId":7,"email":"php@example.com"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		env, _ := eventually(t, tr, 5*time.Second)
		if env.Message() != (OrderPaid{OrderID: 7, Email: "php@example.com"}) {
			t.Fatalf("message = %#v", env.Message())
		}
		if bus, _ := messenger.Last[messenger.BusNameStamp](env); bus.BusName != "messenger.bus.default" || messenger.Has[messenger.TransportMessageIDStamp](env) {
			t.Fatalf("stamps = %#v (no message_id: no id)", env.Stamps())
		}
		// Retried at once, as a worker would: back to the queue only,
		// through the default exchange, with the stamp of the PHP side.
		if _, err := tr.Send(ctx, env.With(messenger.RedeliveryStamp{RetryCount: 1, RedeliveredAt: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)})); err != nil {
			t.Fatal(err)
		}
		if err := tr.Reject(ctx, env); err != nil {
			t.Fatal(err)
		}
		d := f.rawGet(f.name + "_orders")
		if d.Exchange != "" || d.RoutingKey != f.name+"_orders" || d.Headers[`X-Message-Stamp-App\TenantStamp`] != `[{"tenant":"acme"}]` ||
			d.Headers[stampPrefix+"RedeliveryStamp"] != `[{"retryCount":1,"redeliveredAt":"2026-12-04T10:00:00Z"}]` {
			t.Fatalf("retry = %+v", d)
		}
	})

	t.Run("receive, acknowledge, reject, count", func(t *testing.T) {
		f := newFixture(t)
		tr := f.transport("orders", "")
		for i := 1; i <= 3; i++ {
			if _, err := tr.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: i})); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := tr.MessageCount(ctx); err != nil || n != 3 {
			t.Fatalf("count = %d, %v", n, err)
		}
		first, second := get(t, tr), get(t, tr)
		if first.Message() != (OrderPaid{OrderID: 1}) || second.Message() != (OrderPaid{OrderID: 2}) {
			t.Fatalf("order: %v, %v", first.Message(), second.Message())
		}
		if n, _ := tr.MessageCount(ctx); n != 1 {
			t.Fatalf("count = %d: the received messages are not ready any more", n)
		}
		if err := tr.Ack(ctx, first); err != nil {
			t.Fatal(err)
		}
		if err := tr.Reject(ctx, second); err != nil {
			t.Fatal(err)
		}
		// Twice, or an envelope from elsewhere: reported, and the channel —
		// with the third message on it — survives.
		third := get(t, tr)
		if err := tr.Ack(ctx, first); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("second ack: %v", err)
		}
		if err := tr.Ack(ctx, messenger.NewEnvelope(OrderPaid{})); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("foreign ack: %v", err)
		}
		if err := tr.Ack(ctx, third); err != nil {
			t.Fatal(err)
		}
		empty(t, tr)
		if n := f.rawCount(f.name + "_orders"); n != 0 {
			t.Fatalf("%d messages left", n)
		}
	})

	t.Run("a delayed message is not received early", func(t *testing.T) {
		f := newFixture(t)
		tr := f.transport("orders", "")
		f.track("delay_"+f.name+"_orders__1000_delay", false)
		start := time.Now()
		if _, err := tr.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 1}, messenger.DelayStamp{Delay: time.Second})); err != nil {
			t.Fatal(err)
		}
		empty(t, tr)
		if n, _ := tr.MessageCount(ctx); n != 0 {
			t.Fatalf("count = %d", n)
		}
		env, at := eventually(t, tr, 5*time.Second)
		if waited := at.Sub(start); waited < time.Second || waited > 3*time.Second {
			t.Fatalf("received after %s", waited)
		}
		if delay, _ := messenger.Last[messenger.DelayStamp](env); delay.Delay != time.Second {
			t.Fatalf("stamps = %#v", env.Stamps())
		}
		// The delay queue Symfony would declare: same name, same arguments.
		ch := f.ch()
		_, err := ch.QueueDeclare("delay_"+f.name+"_orders__1000_delay", true, false, false, false, amqp.Table{
			"x-message-ttl": int64(1000), "x-expires": int64(11000), "x-dead-letter-exchange": f.name + "_orders", "x-dead-letter-routing-key": "",
		})
		if err != nil {
			t.Fatalf("the delay queue is not the one Symfony declares: %v", err)
		}
	})

	t.Run("a message delayed the way Symfony delays it comes back on time", func(t *testing.T) {
		f := newFixture(t)
		tr := f.transport("orders", "")
		if err := tr.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		// Connection::publishWithDelay, step by step.
		queue := "delay_" + f.name + "_orders__800_delay"
		f.track(queue, false)
		ch := f.ch()
		if _, err := ch.QueueDeclare(queue, true, false, false, false, amqp.Table{
			"x-message-ttl": int64(800), "x-expires": int64(10800), "x-dead-letter-exchange": f.name + "_orders", "x-dead-letter-routing-key": "",
		}); err != nil {
			t.Fatal(err)
		}
		if err := ch.QueueBind(queue, queue, f.name+"_delays", false, nil); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if err := ch.PublishWithContext(ctx, f.name+"_delays", queue, false, false, amqp.Publishing{
			Headers:     amqp.Table{"type": orderPaidClass, stampPrefix + "DelayStamp": `[{"delay":800}]`},
			ContentType: "application/json", DeliveryMode: 2, Timestamp: time.Now(), Body: []byte(`{"orderId":5,"email":""}`),
		}); err != nil {
			t.Fatal(err)
		}
		empty(t, tr)
		// The Go side delays with the same delay: it declares the same queue
		// again, which RabbitMQ accepts only with identical arguments.
		if _, err := tr.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 6}, messenger.DelayStamp{Delay: 800 * time.Millisecond})); err != nil {
			t.Fatalf("the Go side cannot use the delay queue of the PHP side: %v", err)
		}
		env, at := eventually(t, tr, 5*time.Second)
		if env.Message() != (OrderPaid{OrderID: 5}) || at.Sub(start) < 800*time.Millisecond {
			t.Fatalf("%v after %s", env.Message(), at.Sub(start))
		}
		if env, _ := eventually(t, tr, 5*time.Second); env.Message() != (OrderPaid{OrderID: 6}) {
			t.Fatalf("message = %v", env.Message())
		}
	})

	t.Run("concurrent workers each receive every message exactly once", func(t *testing.T) {
		f := newFixture(t)
		const messages, workers = 80, 8
		sender := f.transport("orders", "")
		var sends sync.WaitGroup
		for i := 1; i <= messages; i++ {
			sends.Add(1)
			go func() { // concurrent Sends on one transport
				defer sends.Done()
				if _, err := sender.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: i})); err != nil {
					t.Error(err)
				}
			}()
		}
		sends.Wait()

		shared := f.transport("orders", "")
		var mu sync.Mutex
		seen := map[int]int{}
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				tr := shared // half of the workers share a transport, half have their own
				if w%2 == 0 {
					tr = f.transport("orders", "")
				}
				for misses := 0; misses < 5; {
					envelopes, err := tr.Get(ctx)
					if err != nil {
						t.Error(err)
						return
					}
					if len(envelopes) == 0 {
						misses++
						time.Sleep(20 * time.Millisecond)
						continue
					}
					misses = 0
					for _, env := range envelopes {
						mu.Lock()
						seen[env.Message().(OrderPaid).OrderID]++
						mu.Unlock()
						if err := tr.Ack(ctx, env); err != nil {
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
		if n := f.rawCount(f.name + "_orders"); n != 0 {
			t.Fatalf("%d messages left", n)
		}
	})

	t.Run("a message unacknowledged by a worker whose connection died comes back", func(t *testing.T) {
		f := newFixture(t)
		p := newProxy(t, f.broker.Host)
		dying := f.transportVia(p.addr(), "orders", "")
		other := f.transport("orders", "")
		if _, err := dying.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 1})); err != nil {
			t.Fatal(err)
		}
		lost := get(t, dying)
		empty(t, other) // reserved
		p.cut()

		again, _ := eventually(t, other, 5*time.Second)
		if again.Message() != (OrderPaid{OrderID: 1}) {
			t.Fatalf("message = %v", again.Message())
		}
		if stale, ok := messenger.Last[messenger.StaleRedeliveryStamp](again); !ok || stale.Count < 1 {
			t.Fatalf("a redelivery is marked: %#v", again.Stamps())
		}
		if err := other.Ack(ctx, again); err != nil {
			t.Fatal(err)
		}
		// The first worker cannot acknowledge any more, and is told.
		if err := dying.Ack(ctx, lost); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("ack after the connection died: %v", err)
		}
		// …and it works again, on a new connection, at the next call.
		if _, err := dying.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 2})); err != nil {
			t.Fatalf("send after reconnection: %v", err)
		}
		if env := get(t, dying); env.Message() != (OrderPaid{OrderID: 2}) || messenger.Has[messenger.StaleRedeliveryStamp](env) {
			t.Fatalf("message = %v", env.Stamps())
		}
	})

	t.Run("an unreachable broker is absorbed for a while, then reported", func(t *testing.T) {
		f := newFixture(t)
		p := newProxy(t, f.broker.Host)
		tr := f.transportVia(p.addr(), "orders", "connect_timeout=1", amqptransport.ReconnectGrace(500*time.Millisecond))
		empty(t, tr)
		p.ln.Close() // the broker is gone
		p.cut()
		empty(t, tr) // within the grace
		time.Sleep(600 * time.Millisecond)
		if _, err := tr.Get(ctx); err == nil || !strings.Contains(err.Error(), "could not be reached") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a wrong password is an error at once, which does not show it", func(t *testing.T) {
		f := newFixture(t)
		u := *f.broker
		u.User = url.UserPassword("guest", "wrong-"+"s3cr3t")
		tr, err := amqptransport.New(strings.Replace(f.dsn("", "orders", ""), f.broker.User.String(), u.User.String(), 1), f.serializer)
		if err != nil {
			t.Fatal(err)
		}
		defer tr.Close()
		_, err = tr.Get(ctx)
		if err == nil || strings.Contains(err.Error(), "s3cr3t") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("channel errors are repaired at the next call", func(t *testing.T) {
		f := newFixture(t)
		tr := f.transport("orders", "auto_setup=false")
		if err := tr.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		// A queue deleted behind the transport's back: 404 closes the
		// channel; without auto_setup it is an error…
		if _, err := f.ch().QueueDelete(f.name+"_orders", false, false, false); err != nil {
			t.Fatal(err)
		}
		if _, err := tr.Get(ctx); err == nil || !strings.Contains(err.Error(), "404") {
			t.Fatalf("err = %v", err)
		}
		// …which the next call does not inherit.
		if err := tr.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := tr.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 1})); err != nil {
			t.Fatal(err)
		}
		get(t, tr)

		// With auto_setup, the queue is declared again in the same call.
		auto := f.transport("orders", "")
		empty(t, auto)
		if _, err := f.ch().QueueDelete(f.name+"_orders", false, false, false); err != nil {
			t.Fatal(err)
		}
		empty(t, auto)

		// A delay queue declared with other arguments: PRECONDITION_FAILED
		// closes the publishing channel; the next Send works.
		queue := "delay_" + f.name + "_orders__777_delay"
		f.track(queue, false)
		if _, err := f.ch().QueueDeclare(queue, true, false, false, false, amqp.Table{"x-message-ttl": int64(1)}); err != nil {
			t.Fatal(err)
		}
		_, err := auto.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 2}, messenger.DelayStamp{Delay: 777 * time.Millisecond}))
		if err == nil || !strings.Contains(err.Error(), "PRECONDITION_FAILED") {
			t.Fatalf("err = %v", err)
		}
		if _, err := auto.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 3})); err != nil {
			t.Fatal(err)
		}
		if env := get(t, auto); env.Message() != (OrderPaid{OrderID: 3}) {
			t.Fatalf("message = %v", env.Message())
		}
	})

	t.Run("the broker closing the connection is repaired at the next call", func(t *testing.T) {
		management := os.Getenv("TEST_AMQP_MANAGEMENT_URL")
		if management == "" {
			t.Skip("TEST_AMQP_MANAGEMENT_URL is not set")
		}
		f := newFixture(t)
		tr := f.transport("orders", "connection_name="+f.name)
		if _, err := tr.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 1})); err != nil {
			t.Fatal(err)
		}
		received := get(t, tr)
		closeFromManagement(t, management, f.name)
		if err := tr.Ack(ctx, received); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("ack after the broker closed the connection: %v", err)
		}
		again, _ := eventually(t, tr, 5*time.Second)
		if !messenger.Has[messenger.StaleRedeliveryStamp](again) {
			t.Fatalf("stamps = %#v", again.Stamps())
		}
		if err := tr.Ack(ctx, again); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("an unroutable message is an error, not a silent loss", func(t *testing.T) {
		f := newFixture(t)
		// An exchange with no queue bound, and a transport that does not
		// declare its queue.
		if err := f.ch().ExchangeDeclare(f.name+"_nowhere", "fanout", true, false, false, false, nil); err != nil {
			t.Fatal(err)
		}
		tr := f.transport("nowhere", "auto_setup=false")
		_, err := tr.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: 1}))
		if err == nil || !strings.Contains(err.Error(), "no queue received") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("an undecodable message is handed over, and parked with its content", func(t *testing.T) {
		f := newFixture(t)
		tr, failed := f.transport("orders", ""), f.transport("failed", "")
		if err := tr.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		if err := f.ch().PublishWithContext(ctx, f.name+"_orders", "", false, false, amqp.Publishing{
			Headers: amqp.Table{"type": `App\Message\NotForGo`, "tenant": "acme"}, ContentType: "application/json", DeliveryMode: 2, Body: []byte(`{"a":1}`),
		}); err != nil {
			t.Fatal(err)
		}
		env, _ := eventually(t, tr, 5*time.Second)
		undecodable, ok := env.Message().(messenger.UndecodableMessage)
		if !ok || !strings.Contains(undecodable.Err.Error(), "no Go type is mapped") {
			t.Fatalf("message = %#v", env.Message())
		}
		if err := failed.SendRaw(ctx, undecodable.Payload, undecodable.Err.Error()); err != nil {
			t.Fatal(err)
		}
		if err := tr.Reject(ctx, env); err != nil {
			t.Fatal(err)
		}
		empty(t, tr)
		d := f.rawGet(f.name + "_failed")
		if string(d.Body) != `{"a":1}` || d.ContentType != "application/json" || d.DeliveryMode != 2 || d.Headers["type"] != `App\Message\NotForGo` ||
			d.Headers["tenant"] != "acme" || !strings.Contains(fmt.Sprint(d.Headers["X-Symfony-Go-Decode-Error"]), "no Go type is mapped") {
			t.Fatalf("parked = %+v", d)
		}
	})

	t.Run("a message parked undecoded keeps its origin, in a header Symfony reads", func(t *testing.T) {
		f := newFixture(t)
		tr, failed := f.transport("orders", ""), f.transport("failed", "")
		if err := tr.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		if err := failed.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		if err := f.ch().PublishWithContext(ctx, f.name+"_orders", "", false, false, amqp.Publishing{
			Headers: amqp.Table{"type": `App\Message\Refund`}, ContentType: "application/json", DeliveryMode: 2, Body: []byte(`{"ref":"r-1"}`),
		}); err != nil {
			t.Fatal(err)
		}
		discard := slog.New(slog.DiscardHandler)
		parking := messenger.NewWorker(map[string]messenger.Receiver{"orders": tr}, messenger.NewBus(messenger.HandleMessageMiddleware(messenger.NewHandlerRegistry())),
			messenger.WithStopWhenEmpty(), messenger.WithLogger(discard), messenger.WithFailureTransport(failed))
		if err := parking.Run(ctx); err != nil {
			t.Fatal(err)
		}
		// Looked at without taking it: the stamp class and shape are
		// Symfony's own, which a PHP worker loads.
		ch := f.ch()
		d, ok, err := ch.Get(f.name+"_failed", false)
		if err != nil || !ok {
			t.Fatalf("peek: %v %v", ok, err)
		}
		if string(d.Body) != `{"ref":"r-1"}` || d.Headers[stampPrefix+"SentToFailureTransportStamp"] != `[{"originalReceiverName":"orders"}]` || d.Headers["type"] != `App\Message\Refund` {
			t.Fatalf("parked = %s %#v", d.Body, d.Headers)
		}
		if err := d.Nack(false, true); err != nil {
			t.Fatal(err)
		}
		ch.Close()

		// A build that knows the class replays it as received from "orders".
		type Refund struct {
			Ref string `json:"ref"`
		}
		newer := symfonyserializer.NewSerializer()
		if err := symfonyserializer.Map[Refund](newer, `App\Message\Refund`); err != nil {
			t.Fatal(err)
		}
		replayed, err := amqptransport.New(f.dsn("", "failed", ""), newer)
		if err != nil {
			t.Fatal(err)
		}
		defer replayed.Close()
		var ran []string
		handlers := messenger.NewHandlerRegistry()
		messenger.Handle(handlers, func(context.Context, Refund) error { ran = append(ran, "audit"); return nil }, messenger.HandlerName("audit"))
		messenger.Handle(handlers, func(context.Context, Refund) error { ran = append(ran, "refund"); return nil },
			messenger.HandlerName("refund"), messenger.FromTransport("orders"))
		retry := messenger.NewWorker(map[string]messenger.Receiver{"failed": replayed}, messenger.NewBus(messenger.HandleMessageMiddleware(handlers)),
			messenger.WithLimit(1), messenger.WithLogger(discard), messenger.WithFailureTransport(replayed))
		if err := retry.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if strings.Join(ran, ",") != "audit,refund" {
			t.Fatalf("handlers run = %v, want audit and refund", ran)
		}
		if n := f.rawCount(f.name + "_failed"); n != 0 {
			t.Fatalf("%d messages left in the failure queue", n)
		}
	})

	t.Run("an undecodable message of a failure queue consumed with itself does not spin", func(t *testing.T) {
		f := newFixture(t)
		failed, tr := f.transport("failed", ""), f.transport("orders", "")
		if err := failed.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		// As Symfony PHP parks a message of a class Go does not know.
		if err := f.ch().PublishWithContext(ctx, f.name+"_failed", "", false, false, amqp.Publishing{
			Headers:     amqp.Table{"type": `App\Message\Refund`, stampPrefix + "SentToFailureTransportStamp": `[{"originalReceiverName":"orders"}]`},
			ContentType: "application/json", DeliveryMode: 2, Body: []byte(`{"ref":"r-1"}`),
		}); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 3; i++ {
			if _, err := tr.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: i})); err != nil {
				t.Fatal(err)
			}
		}
		var mu sync.Mutex
		handled := 0
		handlers := messenger.NewHandlerRegistry()
		messenger.Handle(handlers, func(context.Context, OrderPaid) error { mu.Lock(); handled++; mu.Unlock(); return nil })
		var payloads [][]byte
		var w *messenger.Worker
		w = messenger.NewWorker(map[string]messenger.Receiver{"failed": failed, "orders": tr}, messenger.NewBus(messenger.HandleMessageMiddleware(handlers)),
			messenger.WithReceiverOrder("failed", "orders"), messenger.WithFailureTransport(failed),
			messenger.WithStopWhenEmpty(), messenger.WithLogger(slog.New(slog.DiscardHandler)),
			messenger.OnMessageReceived(func(_ context.Context, env messenger.Envelope) {
				if undecodable, ok := env.Message().(messenger.UndecodableMessage); ok {
					if payloads = append(payloads, undecodable.Payload); len(payloads) >= 50 {
						w.Stop()
					}
				}
			}))
		if err := w.Run(ctx); err != nil {
			t.Fatal(err)
		}
		// Three, as with doctrinetransport: the first parking adds the
		// decoding error, the reason of the second names the failure queue,
		// the third comes back identical. The message_id and timestamp of
		// each publication are properties, not part of the payload.
		if len(payloads) > 3 || handled != 3 {
			t.Fatalf("the undecodable message was received %d times (want at most 3), %d messages handled (want 3)", len(payloads), handled)
		}
		if n := len(payloads); n < 2 || string(payloads[n-1]) != string(payloads[n-2]) {
			t.Fatalf("payloads = %q", payloads)
		}
		if n := f.rawCount(f.name + "_failed"); n != 1 {
			t.Fatalf("%d messages in the failure queue, want the parked one, not lost", n)
		}
		d := f.rawGet(f.name + "_failed")
		if string(d.Body) != `{"ref":"r-1"}` || d.Headers[stampPrefix+"SentToFailureTransportStamp"] != `[{"originalReceiverName":"orders"}]` {
			t.Fatalf("parked = %s %#v", d.Body, d.Headers)
		}
	})

	t.Run("with the worker: retries through delay queues, then the failure queue", func(t *testing.T) {
		f := newFixture(t)
		tr, failed := f.transport("orders", ""), f.transport("failed", "")
		f.track("delay_"+f.name+"_orders_"+f.name+"_orders_300_retry", false)

		var mu sync.Mutex
		attempts := map[int]int{}
		handlers := messenger.NewHandlerRegistry()
		messenger.Handle(handlers, func(_ context.Context, m OrderPaid) error {
			mu.Lock()
			defer mu.Unlock()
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
			if _, err := tr.Send(ctx, messenger.NewEnvelope(OrderPaid{OrderID: id})); err != nil {
				t.Fatal(err)
			}
		}
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		worker := messenger.NewWorker(map[string]messenger.Receiver{"orders": tr}, bus,
			messenger.WithSleep(50*time.Millisecond),
			messenger.WithLogger(slog.New(slog.DiscardHandler)),
			messenger.WithRetryStrategy("orders", messenger.NewMultiplierRetryStrategy(2, 300*time.Millisecond, 1, 0, 0)),
			messenger.WithFailureTransport(failed),
		)
		go func() { done <- worker.Run(runCtx) }()
		deadline := time.Now().Add(10 * time.Second)
		for {
			mu.Lock()
			finished := attempts[1] == 2 && attempts[2] == 3 && attempts[3] == 1
			mu.Unlock()
			if n, _ := failed.MessageCount(ctx); finished && n == 1 {
				break
			}
			if time.Now().After(deadline) {
				mu.Lock()
				t.Fatalf("attempts = %v", attempts)
			}
			time.Sleep(50 * time.Millisecond)
		}
		stop()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if n := f.rawCount(f.name + "_orders"); n != 0 {
			t.Fatalf("%d messages left", n)
		}
		d := f.rawGet(f.name + "_failed")
		var body OrderPaid
		_ = json.Unmarshal(d.Body, &body)
		if body.OrderID != 2 || d.Headers[stampPrefix+"SentToFailureTransportStamp"] != `[{"originalReceiverName":"orders"}]` ||
			!strings.Contains(fmt.Sprint(d.Headers[stampPrefix+"ErrorDetailsStamp"]), "card declined") {
			t.Fatalf("parked = %s %#v", d.Body, d.Headers)
		}
		// The retries went through the retry queue of Symfony's naming.
		if _, ok := d.Headers["x-death"]; !ok {
			t.Fatalf("the parked message went through no delay queue: %#v", d.Headers)
		}
	})
}

// closeFromManagement makes the broker close the connections named name.
func closeFromManagement(t *testing.T, management, name string) {
	t.Helper()
	base, err := url.Parse(management)
	if err != nil {
		t.Fatal("TEST_AMQP_MANAGEMENT_URL is not a URL")
	}
	user := base.User
	base.User = nil
	call := func(method, path string) *http.Response {
		req, _ := http.NewRequest(method, strings.TrimSuffix(base.String(), "/")+path, nil)
		if user != nil {
			password, _ := user.Password()
			req.SetBasicAuth(user.Username(), password)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	// The management statistics lag a few seconds behind.
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		resp := call("GET", "/api/connections")
		var conns []struct {
			Name             string `json:"name"`
			UserProvidedName string `json:"user_provided_name"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&conns)
		resp.Body.Close()
		closed := 0
		for _, c := range conns {
			if c.UserProvidedName == name {
				r := call("DELETE", "/api/connections/"+url.PathEscape(c.Name))
				r.Body.Close()
				if r.StatusCode/100 != 2 {
					t.Fatalf("closing the connection: %s", r.Status)
				}
				closed++
			}
		}
		if closed > 0 {
			time.Sleep(200 * time.Millisecond) // the client notices
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("no connection named %s in the management API", name)
}
