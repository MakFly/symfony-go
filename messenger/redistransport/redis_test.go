package redistransport

// The suite against a real Redis server: TEST_REDIS_URL=redis://127.0.0.1:6379.
// It is skipped when the variable is not set, unless REQUIRE_REDIS is set,
// which makes it a failure (in CI, a suite that silently does not run proves
// nothing). Each test works on its own stream and deletes it.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messenger/symfonyserializer"
)

type OrderPaid struct {
	OrderID int    `json:"orderId"`
	Email   string `json:"email"`
}

const orderPaidClass = `App\Message\OrderPaid`

// manualClock is a clock the tests move by hand.
type manualClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *manualClock) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(d)
	return ctx.Err()
}

type fixture struct {
	t          *testing.T
	url        string
	admin      *client
	clock      *manualClock
	serializer *symfonyserializer.Serializer
	stream     string
}

func redisURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		if os.Getenv("REQUIRE_REDIS") != "" {
			t.Fatal("REQUIRE_REDIS is set but TEST_REDIS_URL is not: the Redis suite cannot run")
		}
		t.Skip("TEST_REDIS_URL is not set: the suite against a real Redis is skipped")
	}
	return url
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	url := redisURL(t)
	p, err := parseDSN(url)
	if err != nil {
		t.Fatalf("TEST_REDIS_URL: %v", err)
	}
	serializer := symfonyserializer.NewSerializer()
	if err := symfonyserializer.Map[OrderPaid](serializer, orderPaidClass); err != nil {
		t.Fatal(err)
	}
	var random [4]byte
	_, _ = rand.Read(random[:])
	f := &fixture{
		t: t, url: strings.TrimRight(strings.SplitN(url, "?", 2)[0], "/"), admin: newClient(p.conn), serializer: serializer,
		clock:  &manualClock{now: time.Date(2026, 12, 4, 10, 0, 0, 250_000_000, time.UTC)},
		stream: "sfgo-test-" + hex.EncodeToString(random[:]),
	}
	f.cleanup(f.stream)
	return f
}

// cleanup deletes a stream and its delayed messages at the end of the test.
func (f *fixture) cleanup(stream string) {
	f.t.Cleanup(func() {
		if _, err := f.admin.Do(context.Background(), "DEL", stream, stream+queueSuffix); err != nil {
			f.t.Errorf("cleanup: %v", err)
		}
		_ = f.admin.Close()
	})
}

func (f *fixture) do(args ...string) any {
	f.t.Helper()
	reply, err := f.admin.Do(context.Background(), args...)
	if err != nil {
		f.t.Fatalf("%s: %v", args[0], err)
	}
	return reply
}

func (f *fixture) transport(opts ...Option) *Transport {
	f.t.Helper()
	return f.transportOn(f.stream, opts...)
}

func (f *fixture) transportOn(stream string, opts ...Option) *Transport {
	f.t.Helper()
	transport, err := New(f.url, f.serializer, append([]Option{Stream(stream), WithClock(f.clock.Now)}, opts...)...)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = transport.Close() })
	return transport
}

func (f *fixture) send(transport *Transport, message any, stamps ...messenger.Stamp) messenger.Envelope {
	f.t.Helper()
	sent, err := transport.Send(context.Background(), messenger.NewEnvelope(message, stamps...))
	if err != nil {
		f.t.Fatal(err)
	}
	return sent
}

func (f *fixture) get(transport *Transport) messenger.Envelope {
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

func (f *fixture) empty(transport *Transport) {
	f.t.Helper()
	envelopes, err := transport.Get(context.Background())
	if err != nil || len(envelopes) != 0 {
		f.t.Fatalf("Get = %v, %v; want nothing", envelopes, err)
	}
}

// entries returns XRANGE stream - + as it is stored.
func (f *fixture) entries(stream string) []entry {
	f.t.Helper()
	list, err := parseEntries(f.do("XRANGE", stream, "-", "+"))
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

func (f *fixture) count(args ...string) int64 {
	f.t.Helper()
	n, ok := asInt(f.do(args...))
	if !ok {
		f.t.Fatalf("%s: not an integer", args[0])
	}
	return n
}

var phpSerializedString = regexp.MustCompile(`^s:(\d+):"(.*)";$`)

// stored reads the "message" of an entry, checking it is exactly what
// Symfony stores: one field, holding the PHP serialization of a JSON object
// with exactly "body" (a string) and "headers" (an object of strings).
func (f *fixture) stored(e entry) (body string, headers map[string]string) {
	f.t.Helper()
	if len(e.fields) != 1 {
		f.t.Fatalf("entry %s has fields %v, want only %q", e.id, e.fields, messageField)
	}
	m := phpSerializedString.FindStringSubmatch(e.fields[messageField])
	if m == nil {
		f.t.Fatalf("message = %q, not a PHP-serialized string", e.fields[messageField])
	}
	if n, _ := strconv.Atoi(m[1]); n != len(m[2]) {
		f.t.Fatalf("serialized length %s, string of %d bytes", m[1], len(m[2]))
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(m[2]), &object); err != nil || len(object) != 2 {
		f.t.Fatalf("message = %s: want a JSON object with body and headers (%v)", m[2], err)
	}
	if err := json.Unmarshal(object["body"], &body); err != nil {
		f.t.Fatalf("body = %s: %v", object["body"], err)
	}
	if err := json.Unmarshal(object["headers"], &headers); err != nil {
		f.t.Fatalf("headers = %s: %v", object["headers"], err)
	}
	return body, headers
}

func TestRedis(t *testing.T) {
	ctx := context.Background()

	t.Run("a sent message is stored the way Symfony stores it", func(t *testing.T) {
		f := newFixture(t)
		transport := f.transport()
		sent := f.send(transport, OrderPaid{OrderID: 42, Email: "a@b.c/é"}, messenger.BusNameStamp{BusName: "messenger.bus.default"},
			messenger.TransportMessageIDStamp{ID: "old"}, messenger.StaleRedeliveryStamp{Count: 2}, claim{id: "1-1"})

		entries := f.entries(f.stream)
		if len(entries) != 1 {
			t.Fatalf("entries = %+v", entries)
		}
		if ids := messenger.All[messenger.TransportMessageIDStamp](sent); len(ids) != 1 || ids[0].ID != entries[0].id {
			t.Fatalf("id stamps = %v, entry %s", ids, entries[0].id)
		}
		if messenger.Has[messenger.StaleRedeliveryStamp](sent) || messenger.Has[claim](sent) {
			t.Fatalf("stamps of the previous delivery kept: %v", sent.Stamps())
		}
		body, headers := f.stored(entries[0])
		if body != `{"orderId":42,"email":"a@b.c/é"}` {
			t.Fatalf("body = %s", body)
		}
		if headers["type"] != orderPaidClass || headers["Content-Type"] != "application/json" ||
			headers[`X-Message-Stamp-Symfony\Component\Messenger\Stamp\BusNameStamp`] != `[{"busName":"messenger.bus.default"}]` || len(headers) != 3 {
			t.Fatalf("headers = %v", headers)
		}
		// Sending created the group Symfony reads from, at the start.
		groups, err := transport.groups(ctx)
		if err != nil || len(groups) != 1 || groups[0]["name"] != DefaultGroup {
			t.Fatalf("groups = %v, %v", groups, err)
		}

		// serializer=0: the JSON is stored as it is.
		plain := f.transportOn(f.stream, func(s *settings) error { s.phpredisSerializer = serializerNone; return nil })
		f.send(plain, OrderPaid{OrderID: 1})
		if raw := f.entries(f.stream)[1].fields[messageField]; !strings.HasPrefix(raw, `{"body":"{\"orderId\":1`) {
			t.Fatalf("message = %s", raw)
		}
		// Both are read.
		if f.get(transport).Message() != (OrderPaid{OrderID: 42, Email: "a@b.c/é"}) || f.get(transport).Message() != (OrderPaid{OrderID: 1}) {
			t.Fatal("messages not read back")
		}
	})

	t.Run("messages written by Symfony are received", func(t *testing.T) {
		f := newFixture(t)
		transport := f.transport()
		if err := transport.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		// Byte for byte what Symfony 7.4 with phpredis stored (captured
		// from the interop application), stamp of the PHP application added.
		message := `{"body":"{\"orderId\":7,\"email\":\"customer7@example.com\",\"amountCents\":1990}","headers":{"type":"App\\Message\\OrderPaid","X-Message-Stamp-Symfony\\Component\\Messenger\\Stamp\\BusNameStamp":"[{\"busName\":\"messenger.bus.default\"}]","X-Message-Stamp-App\\Messenger\\TenantStamp":"[{\"tenant\":\"acme\"}]","Content-Type":"application\/json"}}`
		f.do("XADD", f.stream, "*", "message", fmt.Sprintf(`s:%d:"%s";`, len(message), message))
		// And a delayed one, due now, as Symfony puts it in the sorted set.
		delayed := `{"body":"{\"orderId\":8,\"email\":\"customer8@example.com\",\"amountCents\":1990}","headers":{"type":"App\\Message\\OrderPaid","X-Message-Stamp-Symfony\\Component\\Messenger\\Stamp\\DelayStamp":"[{\"delay\":60000}]","Content-Type":"application\/json"},"uniqid":"VqlW39arMEmr"}`
		f.do("ZADD", f.stream+queueSuffix, "NX", strconv.FormatInt(f.clock.Now().UnixMilli(), 10), delayed)

		got := map[int]messenger.Envelope{}
		for range 2 {
			env := f.get(transport)
			got[env.Message().(OrderPaid).OrderID] = env
		}
		if got[7].Message() != (OrderPaid{OrderID: 7, Email: "customer7@example.com"}) || got[8].Message() != (OrderPaid{OrderID: 8, Email: "customer8@example.com"}) {
			t.Fatalf("messages = %v", got)
		}
		if bus, _ := messenger.Last[messenger.BusNameStamp](got[7]); bus.BusName != "messenger.bus.default" {
			t.Fatalf("stamps = %#v", got[7].Stamps())
		}
		if delay, _ := messenger.Last[messenger.DelayStamp](got[8]); delay.Delay != time.Minute {
			t.Fatalf("stamps = %#v", got[8].Stamps())
		}
		if n := f.count("ZCARD", f.stream+queueSuffix); n != 0 {
			t.Fatalf("%d delayed messages left", n)
		}
		// Sent again, as a retry does: the stamp of the PHP application
		// travels with it.
		f.send(transport, got[7].Message(), got[7].Stamps()...)
		for _, env := range got {
			if err := transport.Ack(ctx, env); err != nil {
				t.Fatal(err)
			}
		}
		entries := f.entries(f.stream)
		if len(entries) != 1 {
			t.Fatalf("entries = %+v", entries)
		}
		if _, headers := f.stored(entries[0]); headers[`X-Message-Stamp-App\Messenger\TenantStamp`] != `[{"tenant":"acme"}]` {
			t.Fatalf("headers = %v", headers)
		}
	})

	t.Run("receive, acknowledge, reject", func(t *testing.T) {
		f := newFixture(t)
		transport := f.transport()
		for i := 1; i <= 3; i++ {
			f.send(transport, OrderPaid{OrderID: i})
		}
		if n, err := transport.MessageCount(ctx); err != nil || n != 3 {
			t.Fatalf("count = %d, %v", n, err)
		}
		first, second := f.get(transport), f.get(transport)
		if first.Message() != (OrderPaid{OrderID: 1}) || second.Message() != (OrderPaid{OrderID: 2}) {
			t.Fatalf("order: %v, %v", first.Message(), second.Message())
		}
		if n, _ := transport.MessageCount(ctx); n != 1 {
			t.Fatalf("count = %d", n)
		}
		if err := transport.Ack(ctx, first); err != nil {
			t.Fatal(err)
		}
		if err := transport.Reject(ctx, second); err != nil {
			t.Fatal(err)
		}
		// Deleted from the stream, and no longer pending.
		if n := f.count("XLEN", f.stream); n != 1 {
			t.Fatalf("XLEN = %d", n)
		}
		if err := transport.Ack(ctx, first); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("second ack: %v", err)
		}
		if err := transport.Reject(ctx, messenger.NewEnvelope(OrderPaid{})); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("foreign envelope: %v", err)
		}
		third := f.get(transport)
		f.empty(transport)
		if err := transport.Ack(ctx, third); err != nil {
			t.Fatal(err)
		}
		if n := f.count("XLEN", f.stream); n != 0 {
			t.Fatalf("XLEN = %d", n)
		}

		// delete_after_ack=false: acknowledged, kept in the stream.
		keep := f.transport(DeleteAfterAck(false), DeleteAfterReject(false))
		f.send(keep, OrderPaid{OrderID: 4})
		if err := keep.Ack(ctx, f.get(keep)); err != nil {
			t.Fatal(err)
		}
		if f.count("XLEN", f.stream) != 1 || len(f.do("XPENDING", f.stream, DefaultGroup, "-", "+", "10").([]any)) != 0 {
			t.Fatal("the acknowledged entry must stay in the stream, not pending")
		}
		f.empty(keep)
	})

	t.Run("a delayed message is not received early", func(t *testing.T) {
		f := newFixture(t)
		transport := f.transport()
		// 10:00:00.250 + 1.5 s: due at 10:00:01.750.
		sent := f.send(transport, OrderPaid{OrderID: 1}, messenger.DelayStamp{Delay: 1500 * time.Millisecond})
		members := f.do("ZRANGE", f.stream+queueSuffix, "0", "-1", "WITHSCORES").([]any)
		if len(members) != 2 || members[1] != strconv.FormatInt(f.clock.Now().UnixMilli()+1500, 10) {
			t.Fatalf("sorted set = %v", members)
		}
		var member map[string]json.RawMessage
		if err := json.Unmarshal([]byte(members[0].(string)), &member); err != nil || len(member) != 3 || member["body"] == nil || member["headers"] == nil {
			t.Fatalf("member = %s", members[0])
		}
		if id, _ := messenger.Last[messenger.TransportMessageIDStamp](sent); `"`+id.ID+`"` != string(member["uniqid"]) || len(id.ID) != 12 {
			t.Fatalf("id = %v, uniqid = %s", id, member["uniqid"])
		}
		if f.count("XLEN", f.stream) != 0 {
			t.Fatal("a delayed message must not be in the stream yet")
		}
		f.empty(transport)
		f.clock.Advance(1499 * time.Millisecond)
		f.empty(transport)
		if n, _ := transport.MessageCount(ctx); n != 0 {
			t.Fatalf("count = %d", n)
		}
		f.clock.Advance(time.Millisecond)
		if n, _ := transport.MessageCount(ctx); n != 1 {
			t.Fatalf("count = %d", n)
		}
		env := f.get(transport)
		if env.Message() != (OrderPaid{OrderID: 1}) || f.count("ZCARD", f.stream+queueSuffix) != 0 {
			t.Fatalf("message = %v", env.Message())
		}
		// Received after its delay, the stamp is still there; receiving
		// again does not delay it again.
		if !messenger.Has[messenger.DelayStamp](env) {
			t.Fatal("the delay stamp travels with the message")
		}
		if err := transport.Reject(ctx, env); err != nil {
			t.Fatal(err)
		}

		// A negative delay is no delay; an absurd one saturates.
		f.send(transport, OrderPaid{OrderID: 2}, messenger.DelayStamp{Delay: -time.Hour})
		f.send(transport, OrderPaid{OrderID: 3}, messenger.DelayStamp{Delay: math.MaxInt64})
		if f.count("XLEN", f.stream) != 1 {
			t.Fatal("a negative delay is no delay")
		}
		score := f.do("ZRANGE", f.stream+queueSuffix, "0", "-1", "WITHSCORES").([]any)[1].(string)
		if want := strconv.FormatInt(f.clock.Now().UnixMilli()+math.MaxInt64/int64(time.Millisecond)+1, 10); score != want {
			t.Fatalf("score = %s, want %s", score, want)
		}
		if env := f.get(transport); env.Message() != (OrderPaid{OrderID: 2}) {
			t.Fatalf("message = %v", env.Message())
		}
		f.clock.Advance(100 * 365 * 24 * time.Hour)
		f.empty(transport)
	})

	t.Run("workers sharing a group never receive the same message", func(t *testing.T) {
		f := newFixture(t)
		const messages, workers = 60, 8
		sender := f.transport()
		for i := 1; i <= messages; i++ {
			f.send(sender, OrderPaid{OrderID: i})
		}
		var mu sync.Mutex
		seen := map[int]int{}
		perWorker := map[string]int{}
		var wg sync.WaitGroup
		for range workers {
			transport := f.transport() // a process each, its own consumer name
			wg.Add(1)
			go func() {
				defer wg.Done()
				for misses := 0; misses < 3; {
					envelopes, err := transport.Get(ctx)
					if err != nil {
						t.Error(err)
						return
					}
					if len(envelopes) == 0 {
						misses++
						continue
					}
					misses = 0
					for _, env := range envelopes {
						mu.Lock()
						seen[env.Message().(OrderPaid).OrderID]++
						perWorker[transport.ConsumerName()]++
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
		if len(perWorker) < 2 {
			t.Errorf("the messages were not shared: %v", perWorker)
		}
		if n := f.count("XLEN", f.stream); n != 0 {
			t.Fatalf("%d entries left", n)
		}
	})

	t.Run("an unacknowledged message is redelivered after the redeliver timeout", func(t *testing.T) {
		f := newFixture(t)
		const timeout = 300 * time.Millisecond
		first := f.transport(RedeliverTimeout(timeout), Consumer("first"))
		second := f.transport(RedeliverTimeout(timeout), Consumer("second"), ClaimInterval(time.Minute))
		f.send(first, OrderPaid{OrderID: 1})

		crashed := f.get(first) // …and the first worker hangs here
		start := time.Now()
		f.empty(second) // looks for expired claims: none; next look in a minute
		time.Sleep(timeout + 50*time.Millisecond - time.Since(start))
		f.empty(second) // the claim expired, but the claim interval is not over
		f.clock.Advance(time.Minute)
		again := f.get(second)
		if again.Message() != (OrderPaid{OrderID: 1}) {
			t.Fatalf("message = %v", again.Message())
		}
		if stale, ok := messenger.Last[messenger.StaleRedeliveryStamp](again); !ok || stale.Count != 1 {
			t.Fatalf("stale stamp = %v, %v", stale, ok)
		}
		// The first worker wakes up: its claim is gone, and it is told,
		// without removing the message from under the second.
		if err := first.Keepalive(ctx, crashed); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("late keepalive: %v", err)
		}
		if err := first.Ack(ctx, crashed); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("late ack: %v", err)
		}
		if f.count("XLEN", f.stream) != 1 {
			t.Fatal("the late ack removed the message")
		}
		if err := second.Ack(ctx, again); err != nil {
			t.Fatal(err)
		}
		if f.count("XLEN", f.stream) != 0 {
			t.Fatal("the message is still there")
		}
	})

	t.Run("keepalive keeps a slow message with its worker", func(t *testing.T) {
		f := newFixture(t)
		const timeout = 300 * time.Millisecond
		slow := f.transport(RedeliverTimeout(timeout), ClaimInterval(0))
		other := f.transport(RedeliverTimeout(timeout), ClaimInterval(0))
		f.send(slow, OrderPaid{OrderID: 1})
		env := f.get(slow)
		for range 3 {
			time.Sleep(timeout / 2)
			if err := slow.Keepalive(ctx, env); err != nil {
				t.Fatal(err)
			}
			f.empty(other)
		}
		if err := slow.Ack(ctx, env); err != nil {
			t.Fatal(err)
		}
		if err := slow.Keepalive(ctx, env); !errors.Is(err, messenger.ErrMessageNotFound) {
			t.Fatalf("keepalive after ack: %v", err)
		}
	})

	t.Run("a worker restarted under the same consumer name gets its pending messages back", func(t *testing.T) {
		f := newFixture(t)
		before := f.transport(Consumer("worker-1"))
		f.send(before, OrderPaid{OrderID: 1})
		f.send(before, OrderPaid{OrderID: 2})
		f.get(before) // the process dies with the message
		handling := f.get(before)
		// A second Get of the same instance does not hand out what it is
		// handling.
		f.empty(before)

		after := f.transport(Consumer("worker-1"))
		recovered := f.get(after)
		if recovered.Message() != (OrderPaid{OrderID: 1}) {
			t.Fatalf("message = %v", recovered.Message())
		}
		if stale, _ := messenger.Last[messenger.StaleRedeliveryStamp](recovered); stale.Count != 1 {
			t.Fatalf("stale stamp = %v", stale)
		}
		if err := after.Ack(ctx, recovered); err != nil {
			t.Fatal(err)
		}
		if err := before.Ack(ctx, handling); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a message that cannot be decoded is handed over with its content", func(t *testing.T) {
		f := newFixture(t)
		transport := f.transport()
		failedStream := f.stream + "-failed"
		f.cleanup(failedStream)
		failed := f.transportOn(failedStream)
		if err := transport.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		unknown := `{"body":"{\"a\":1}","headers":{"type":"App\\Message\\Unknown","Content-Type":"application\/json"}}`
		f.do("XADD", f.stream, "*", "message", fmt.Sprintf(`s:%d:"%s";`, len(unknown), unknown))
		f.do("XADD", f.stream, "*", "message", "not json at all")
		f.do("XADD", f.stream, "*", "other", "field")
		f.do("XADD", f.stream, "*", "message", `{"body":"{}","headers":[]}`)

		for i, want := range []string{"no Go type is mapped", "should contain a JSON object", `no "message" field`, `no "type" header`} {
			env := f.get(transport)
			undecodable, ok := env.Message().(messenger.UndecodableMessage)
			var decoding *messenger.MessageDecodingFailedError
			if !ok || !errors.As(undecodable.Err, &decoding) || !strings.Contains(undecodable.Err.Error(), want) {
				t.Fatalf("message %d = %#v", i, env.Message())
			}
			if err := failed.SendRaw(ctx, undecodable.Payload, undecodable.Err.Error()); err != nil {
				t.Fatal(err)
			}
			if err := transport.Reject(ctx, env); err != nil {
				t.Fatal(err)
			}
		}
		f.empty(transport)
		if f.count("XLEN", f.stream) != 0 {
			t.Fatal("the rejected messages are still in the stream")
		}

		parked := f.entries(failedStream)
		if len(parked) != 4 {
			t.Fatalf("parked = %+v", parked)
		}
		body, headers := f.stored(parked[0])
		if body != `{"a":1}` || headers["type"] != `App\Message\Unknown` || headers["Content-Type"] != "application/json" ||
			!strings.Contains(headers[decodeErrorHeader], "no Go type is mapped") || len(headers) != 3 {
			t.Fatalf("parked = %s %v", body, headers)
		}
		if body, _ := f.stored(parked[1]); body != "not json at all" {
			t.Fatalf("parked = %s", body)
		}
	})

	t.Run("a connection closed by the server is reopened", func(t *testing.T) {
		f := newFixture(t)
		transport := f.transport()
		f.send(transport, OrderPaid{OrderID: 1})
		generation := transport.client.currentGeneration()

		// Every client but the admin one.
		f.do("CLIENT", "KILL", "TYPE", "normal", "SKIPME", "yes")
		f.send(transport, OrderPaid{OrderID: 2})
		if transport.client.currentGeneration() != generation+1 {
			t.Fatal("the transport did not reconnect")
		}
		f.do("CLIENT", "KILL", "TYPE", "normal", "SKIPME", "yes")
		if env := f.get(transport); env.Message() != (OrderPaid{OrderID: 1}) {
			t.Fatalf("message = %v", env.Message())
		}
		f.do("CLIENT", "KILL", "TYPE", "normal", "SKIPME", "yes")
		if n, err := transport.MessageCount(ctx); err != nil || n != 1 {
			t.Fatalf("count = %d, %v", n, err)
		}
	})

	t.Run("a reply lost with the connection is delivered again", func(t *testing.T) {
		f := newFixture(t)
		transport := f.transport()
		f.empty(transport) // has read its (empty) pending list
		f.send(transport, OrderPaid{OrderID: 1})
		// What a connection dying while XREADGROUP's reply is on its way
		// leaves: the entry pending for this consumer, never returned.
		f.do("XREADGROUP", "GROUP", DefaultGroup, transport.ConsumerName(), "COUNT", "1", "STREAMS", f.stream, ">")
		f.empty(transport)
		f.do("CLIENT", "KILL", "TYPE", "normal", "SKIPME", "yes")
		f.send(transport, OrderPaid{OrderID: 2}) // reconnects
		if env := f.get(transport); env.Message() != (OrderPaid{OrderID: 1}) {
			t.Fatalf("message = %v", env.Message())
		}
	})

	t.Run("message count", func(t *testing.T) {
		f := newFixture(t)
		transport := f.transport()
		if n, err := transport.MessageCount(ctx); err != nil || n != 0 {
			t.Fatalf("count of a stream that does not exist = %d, %v", n, err)
		}
		for i := 1; i <= 5; i++ {
			f.send(transport, OrderPaid{OrderID: i})
		}
		f.send(transport, OrderPaid{OrderID: 6}, messenger.DelayStamp{Delay: time.Second})
		for range 2 {
			if err := transport.Ack(ctx, f.get(transport)); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := transport.MessageCount(ctx); err != nil || n != 3 {
			t.Fatalf("count = %d, %v", n, err)
		}
		f.clock.Advance(time.Second)
		if n, err := transport.MessageCount(ctx); err != nil || n != 4 {
			t.Fatalf("count with a due delayed message = %d, %v", n, err)
		}
		// Entries deleted beyond the last delivered one: Redis has no lag
		// to give, they are counted.
		last := f.entries(f.stream)[2].id
		f.do("XDEL", f.stream, last)
		if n, err := transport.MessageCount(ctx); err != nil || n != 3 {
			t.Fatalf("count after XDEL = %d, %v", n, err)
		}
	})

	t.Run("setup", func(t *testing.T) {
		f := newFixture(t)
		transport := f.transport()
		for range 2 {
			if err := transport.Setup(ctx); err != nil {
				t.Fatal(err)
			}
		}
		// Without auto_setup and without group: the error is reported.
		bare := f.transportOn(f.stream+"-bare", AutoSetup(false))
		f.cleanup(f.stream + "-bare")
		if _, err := bare.Get(ctx); err == nil || !strings.Contains(err.Error(), "NOGROUP") {
			t.Fatalf("err = %v", err)
		}
		// The stream deleted under a running worker is created again.
		f.do("DEL", f.stream)
		f.empty(transport)
		f.send(transport, OrderPaid{OrderID: 1})
		f.get(transport)
		// A second group and deleting after ack: refused, as Symfony does.
		f.do("XGROUP", "CREATE", f.stream, "other", "0")
		if err := f.transport().Setup(ctx); err == nil || !strings.Contains(err.Error(), "more than one group") {
			t.Fatalf("err = %v", err)
		}
		if err := f.transport(DeleteAfterAck(false), DeleteAfterReject(false)).Setup(ctx); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("with the worker: retries, then the failure transport", func(t *testing.T) {
		f := newFixture(t)
		transport := f.transport()
		failedStream := f.stream + "-failed"
		f.cleanup(failedStream)
		failed := f.transportOn(failedStream)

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
			f.send(transport, OrderPaid{OrderID: id})
		}
		worker := messenger.NewWorker(map[string]messenger.Receiver{"go": transport}, bus,
			messenger.WithStopWhenEmpty(),
			messenger.WithClock(f.clock),
			messenger.WithLogger(slog.New(slog.DiscardHandler)),
			messenger.WithRetryStrategy("go", messenger.NewMultiplierRetryStrategy(2, time.Second, 2, 0, 0)),
			messenger.WithFailureTransport(failed),
		)
		for range 4 {
			if err := worker.Run(ctx); err != nil {
				t.Fatal(err)
			}
			if f.count("ZCARD", f.stream+queueSuffix) > 0 {
				// The retry waits in the sorted set, not in the stream.
				if n := f.count("XLEN", f.stream); n != 0 {
					t.Fatalf("XLEN = %d while the retry is delayed", n)
				}
			}
			f.clock.Advance(10 * time.Second)
		}
		if attempts[1] != 2 || attempts[2] != 3 || attempts[3] != 1 {
			t.Fatalf("attempts = %v", attempts)
		}
		if f.count("XLEN", f.stream) != 0 || f.count("ZCARD", f.stream+queueSuffix) != 0 {
			t.Fatal("messages left in the transport")
		}
		parked := f.entries(failedStream)
		if len(parked) != 1 {
			t.Fatalf("parked = %+v", parked)
		}
		body, headers := f.stored(parked[0])
		const prefix = `X-Message-Stamp-Symfony\Component\Messenger\Stamp\`
		if body != `{"orderId":2,"email":""}` || headers["type"] != orderPaidClass ||
			headers[prefix+"SentToFailureTransportStamp"] != `[{"originalReceiverName":"go"}]` ||
			!strings.Contains(headers[prefix+"ErrorDetailsStamp"], "card declined") {
			t.Fatalf("parked = %s %v", body, headers)
		}
	})

	t.Run("a message parked undecoded keeps its origin, and a replay handles it as from there", func(t *testing.T) {
		f := newFixture(t)
		transport := f.transport()
		failedStream := f.stream + "-failed"
		f.cleanup(failedStream)
		failed := f.transportOn(failedStream)
		if err := transport.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		refund := `{"body":"{\"ref\":\"r-1\"}","headers":{"type":"App\\Message\\Refund","Content-Type":"application\/json"}}`
		f.do("XADD", f.stream, "*", "message", fmt.Sprintf(`s:%d:"%s";`, len(refund), refund))
		discard := slog.New(slog.DiscardHandler)
		parking := messenger.NewWorker(map[string]messenger.Receiver{"go": transport}, messenger.NewBus(messenger.HandleMessageMiddleware(messenger.NewHandlerRegistry())),
			messenger.WithStopWhenEmpty(), messenger.WithClock(f.clock), messenger.WithLogger(discard), messenger.WithFailureTransport(failed))
		if err := parking.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if f.count("XLEN", f.stream) != 0 {
			t.Fatal("the message is still in its stream")
		}
		parked := f.entries(failedStream)
		if len(parked) != 1 {
			t.Fatalf("parked = %+v", parked)
		}
		// The stamp class and shape are Symfony's own: a PHP worker loads it.
		body, headers := f.stored(parked[0])
		if body != `{"ref":"r-1"}` || headers["type"] != `App\Message\Refund` || headers[sentToFailureHeader] != `[{"originalReceiverName":"go"}]` {
			t.Fatalf("parked = %s %v", body, headers)
		}

		// Received undecodable from the failure stream, it still says where
		// it came from, and parking it again keeps that first origin.
		env := f.get(failed)
		if _, ok := env.Message().(messenger.UndecodableMessage); !ok {
			t.Fatalf("message = %#v", env.Message())
		}
		if origin, _ := messenger.Last[messenger.SentToFailureTransportStamp](env); origin.OriginalReceiverName != "go" {
			t.Fatalf("stamps = %#v", env.Stamps())
		}
		if err := failed.SendRawMessage(ctx, messenger.RawMessage{Payload: env.Message().(messenger.UndecodableMessage).Payload, Reason: "again", OriginalReceiverName: "failed"}); err != nil {
			t.Fatal(err)
		}
		if err := failed.Reject(ctx, env); err != nil {
			t.Fatal(err)
		}
		parked = f.entries(failedStream)
		if _, headers := f.stored(parked[0]); len(parked) != 1 || headers[sentToFailureHeader] != `[{"originalReceiverName":"go"}]` || headers[decodeErrorHeader] != "again" {
			t.Fatalf("parked again = %v", headers)
		}

		// A build that knows the class replays it as received from "go".
		type Refund struct {
			Ref string `json:"ref"`
		}
		newer := symfonyserializer.NewSerializer()
		if err := symfonyserializer.Map[Refund](newer, `App\Message\Refund`); err != nil {
			t.Fatal(err)
		}
		replayed, err := New(f.url, newer, Stream(failedStream), WithClock(f.clock.Now))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = replayed.Close() })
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
		if n := f.count("XLEN", failedStream); n != 0 {
			t.Fatalf("%d entries left in the failure stream", n)
		}
	})

	t.Run("an undecodable message of a failure stream consumed with itself does not spin", func(t *testing.T) {
		f := newFixture(t)
		failedStream := f.stream + "-failed"
		f.cleanup(failedStream)
		failed, transport := f.transportOn(failedStream), f.transport()
		if err := failed.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		// As Symfony parked it: with its origin.
		refund := `{"body":"{\"ref\":\"r-1\"}","headers":{"type":"App\\Message\\Refund","X-Message-Stamp-Symfony\\Component\\Messenger\\Stamp\\SentToFailureTransportStamp":"[{\"originalReceiverName\":\"go\"}]"}}`
		f.do("XADD", failedStream, "*", "message", fmt.Sprintf(`s:%d:"%s";`, len(refund), refund))
		for i := 1; i <= 3; i++ {
			f.send(transport, OrderPaid{OrderID: i})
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
		// Parking it the first time adds the decoding error to the headers
		// Symfony wrote; the second parking stores the same payload again,
		// which the worker recognizes.
		if cycles > 3 || handled != 3 {
			t.Fatalf("the undecodable message was received %d times (want at most 3), %d messages handled (want 3)", cycles, handled)
		}
		parked := f.entries(failedStream)
		if len(parked) != 1 {
			t.Fatalf("failure stream = %+v, want the message waiting there", parked)
		}
		body, headers := f.stored(parked[0])
		if body != `{"ref":"r-1"}` || headers[sentToFailureHeader] != `[{"originalReceiverName":"go"}]` || headers["type"] != `App\Message\Refund` {
			t.Fatalf("parked = %s %v", body, headers)
		}
		if pending := f.do("XPENDING", failedStream, DefaultGroup).([]any); pending[0] != int64(0) {
			t.Fatalf("XPENDING = %v, want nothing claimed", pending)
		}
	})

	t.Run("a slow handler keeps its message with keep-alive, and loses it without", func(t *testing.T) {
		// Redis measures the idle time with its own clock: this one runs in
		// real time, with a redeliver timeout of 400 ms.
		const timeout = 400 * time.Millisecond
		for _, keepalive := range []bool{true, false} {
			t.Run(fmt.Sprintf("keep-alive %v", keepalive), func(t *testing.T) {
				f := newFixture(t)
				worker := &keptAlive{Transport: f.transport(RedeliverTimeout(timeout), Consumer("worker"))}
				other := f.transport(RedeliverTimeout(timeout), Consumer("other"), ClaimInterval(0)) // another worker, Go or PHP
				f.send(worker.Transport, OrderPaid{OrderID: 1})

				redelivered := 0
				handlers := messenger.NewHandlerRegistry()
				messenger.Handle(handlers, func(context.Context, OrderPaid) error {
					// Over twice the redeliver timeout of work.
					for range 6 {
						time.Sleep(timeout * 3 / 8)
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
					interval = timeout / 8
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
				succeeded, failed := worker.results()
				if keepalive {
					if redelivered != 0 || succeeded == 0 || len(failed) != 0 {
						t.Fatalf("redelivered %d times, %d keep-alives, keep-alive errors %v; want no redelivery and no error", redelivered, succeeded, failed)
					}
					if n := f.count("XLEN", f.stream); n != 0 {
						t.Fatalf("XLEN = %d, want the message acknowledged", n)
					}
				} else {
					if redelivered != 1 || succeeded != 0 {
						t.Fatalf("redelivered %d times, %d keep-alives; want one redelivery: without keep-alive the claim expires", redelivered, succeeded)
					}
					// The late ack of the worker did not remove it from the
					// worker that took it over.
					if n := f.count("XLEN", f.stream); n != 1 {
						t.Fatalf("XLEN = %d", n)
					}
				}
			})
		}
	})
}

// keptAlive counts the keep-alives a worker sends to a transport.
type keptAlive struct {
	*Transport

	mu        sync.Mutex
	succeeded int
	failed    []error
}

func (k *keptAlive) Keepalive(ctx context.Context, env messenger.Envelope) error {
	err := k.Transport.Keepalive(ctx, env)
	k.mu.Lock()
	defer k.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		// Interrupted by the worker: the message is done.
	case err != nil:
		k.failed = append(k.failed, err)
	default:
		k.succeeded++
	}
	return err
}

func (k *keptAlive) results() (int, []error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.succeeded, append([]error(nil), k.failed...)
}
