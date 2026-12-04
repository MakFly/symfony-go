package redistransport

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messenger/symfonyserializer"
)

func TestParseDSN(t *testing.T) {
	type want struct {
		network, address, user, pass string
		db                           int
		tls                          bool
		stream, group, consumer      string
	}
	for dsn, w := range map[string]want{
		"redis://localhost":                       {"tcp", "localhost:6379", "", "", 0, false, "messages", "symfony", ""},
		"redis://localhost:6380/orders":           {"tcp", "localhost:6380", "", "", 0, false, "orders", "symfony", ""},
		"redis://localhost/orders/":               {"tcp", "localhost:6379", "", "", 0, false, "orders", "symfony", ""},
		"redis://h/s/g/c":                         {"tcp", "h:6379", "", "", 0, false, "s", "g", "c"},
		"redis://h/s/g/c?stream=x&consumer=y":     {"tcp", "h:6379", "", "", 0, false, "s", "g", "c"},
		"redis://h?stream=x&group=g&consumer=c":   {"tcp", "h:6379", "", "", 0, false, "x", "g", "c"},
		"redis://h/my%20stream":                   {"tcp", "h:6379", "", "", 0, false, "my%20stream", "symfony", ""},
		"redis://secret@h":                        {"tcp", "h:6379", "", "secret", 0, false, "messages", "symfony", ""},
		"redis://:secret@h":                       {"tcp", "h:6379", "", "secret", 0, false, "messages", "symfony", ""},
		"redis://default:secret@h":                {"tcp", "h:6379", "", "secret", 0, false, "messages", "symfony", ""},
		"redis://app:s%3Ac%40r%2Fet@h:1/x":        {"tcp", "h:1", "app", "s:c@r/et", 0, false, "x", "symfony", ""},
		"redis://app:@h":                          {"tcp", "h:6379", "app", "", 0, false, "messages", "symfony", ""},
		"redis://app:secret@h?auth=other":         {"tcp", "h:6379", "", "other", 0, false, "messages", "symfony", ""},
		"rediss://h?dbindex=2":                    {"tcp", "h:6379", "", "", 2, true, "messages", "symfony", ""},
		"valkeys://h:6380":                        {"tcp", "h:6380", "", "", 0, true, "messages", "symfony", ""},
		"redis://[::1]:6380/s":                    {"tcp", "[::1]:6380", "", "", 0, false, "s", "symfony", ""},
		"redis://[::1]/s":                         {"tcp", "[::1]:6379", "", "", 0, false, "s", "symfony", ""},
		"redis:///var/run/redis.sock":             {"unix", "/var/run/redis.sock", "", "", 0, false, "messages", "symfony", ""},
		"redis:///var/run/redis.sock?stream=o":    {"unix", "/var/run/redis.sock", "", "", 0, false, "o", "symfony", ""},
		"redis://h?lazy=1&cluster=0&serializer=0": {"tcp", "h:6379", "", "", 0, false, "messages", "symfony", ""},
	} {
		p, err := parseDSN(dsn)
		if err != nil {
			t.Errorf("%s: %v", dsn, err)
			continue
		}
		got := want{p.conn.network, p.conn.address, p.conn.username, p.conn.password, p.conn.db, p.conn.tls != nil, p.settings.stream, p.settings.group, p.settings.consumer}
		if got != w {
			t.Errorf("%s:\n got %+v\nwant %+v", dsn, got, w)
		}
	}

	p, err := parseDSN("rediss://h:6380?auto_setup=false&delete_after_ack=0&delete_after_reject=off&stream_max_entries=1000&redeliver_timeout=600&claim_interval=1500&serializer=0&timeout=2.5&read_timeout=0.25&retry_interval=0&ssl[peer_name]=redis.internal")
	if err != nil {
		t.Fatal(err)
	}
	s := p.settings
	if s.autoSetup || s.deleteAfterAck || s.deleteAfterReject || s.maxEntries != 1000 || s.redeliver != 10*time.Minute ||
		s.claimInterval != 1500*time.Millisecond || s.phpredisSerializer != serializerNone {
		t.Fatalf("settings = %+v", s)
	}
	if p.conn.dialTimeout != 2500*time.Millisecond || p.conn.ioTimeout != 250*time.Millisecond || p.conn.tls.ServerName != "redis.internal" {
		t.Fatalf("conn = %v %v %v", p.conn.dialTimeout, p.conn.ioTimeout, p.conn.tls.ServerName)
	}
	d := defaultSettings()
	if !d.autoSetup || !d.deleteAfterAck || !d.deleteAfterReject || d.redeliver != time.Hour || d.claimInterval != time.Minute || d.phpredisSerializer != serializerPHP {
		t.Fatalf("defaults = %+v", d)
	}
}

func TestParseDSNRefusesWhatItDoesNotSupport(t *testing.T) {
	const secret = "Sup3rS3cret"
	for _, dsn := range []string{
		"amqp://h",
		"redis:h",
		"redis://user:" + secret + "@",
		"redis://user:" + secret + "@h:0",
		"redis://user:" + secret + "@h:port",
		"redis://user:" + secret + "@h1:6379,redis://h2:6379",
		"redis://user:" + secret + "@h?unknown=1",
		"redis://user:" + secret + "@h?sentinel=mymaster",
		"redis://user:" + secret + "@h?redis_sentinel=mymaster",
		"redis://user:" + secret + "@h?persistent_id=x",
		"redis://user:" + secret + "@h?cluster=1",
		"redis://user:" + secret + "@h?host[h1:6379]=",
		"redis://user:" + secret + "@h?port=1",
		"redis://user:" + secret + "@h?retry_interval=100",
		"redis://user:" + secret + "@h?serializer=2",
		"redis://user:" + secret + "@h?auto_setup=maybe",
		"redis://user:" + secret + "@h?stream_max_entries=-1",
		"redis://user:" + secret + "@h?stream_max_entries=many",
		"redis://user:" + secret + "@h?redeliver_timeout=0",
		"redis://user:" + secret + "@h?redeliver_timeout=1h",
		"redis://user:" + secret + "@h?claim_interval=-1",
		"redis://user:" + secret + "@h?dbindex=-1",
		"redis://user:" + secret + "@h?timeout=-1",
		"redis://user:" + secret + "@h?read_timeout=soon",
		"redis://user:" + secret + "@h?stream=",
		"redis://user:" + secret + "@h?consumer=",
		"redis://user:" + secret + "@h//g",
		"redis://user:" + secret + "@h/s/g/c/extra",
		"redis://user:" + secret + "@h?ssl[verify_peer]=0",
		"rediss://user:" + secret + "@h?ssl[local_cert]=/x",
		"rediss://user:" + secret + "@h?ssl[cafile]=/does/not/exist",
		"rediss://user:" + secret + "@h?ssl=1",
		"redis://user:" + secret + "@h?a=%zz",
		"redis://user:" + secret + "@h#frag",
		"redis://us%zzer:" + secret + "@h",
	} {
		_, err := parseDSN(dsn)
		if err == nil {
			t.Errorf("%s: expected an error", dsn)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error leaks the password: %v", dsn, err)
		}
	}
}

func TestNewAndFactory(t *testing.T) {
	serializer := symfonyserializer.NewSerializer()
	factory := Factory{Serializer: serializer}
	for dsn, supported := range map[string]bool{
		"redis://h": true, "rediss://h": true, "valkey://h": true, "valkeys://h": true,
		"redis:h": false, "doctrine://default": false, "redisx://h": false,
	} {
		if factory.Supports(dsn) != supported {
			t.Errorf("Supports(%s) = %v", dsn, !supported)
		}
	}
	// Nothing listens there: creating does not connect.
	created, err := factory.Create("redis://127.0.0.1:1/orders?redeliver_timeout=60", messenger.TransportOptions{Name: "orders"})
	if err != nil {
		t.Fatal(err)
	}
	transport := created.(*Transport)
	if transport.StreamName() != "orders" || transport.queue != "orders__queue" || transport.redeliver != time.Minute {
		t.Fatalf("transport = %+v", transport.settings)
	}
	// Each instance has its own consumer name, unless one is given.
	other, _ := New("redis://127.0.0.1:1/orders", serializer)
	named, _ := New("redis://127.0.0.1:1/orders/g/worker-1", serializer)
	if transport.ConsumerName() == other.ConsumerName() || !strings.HasPrefix(other.ConsumerName(), "symfony-go-") || named.ConsumerName() != "worker-1" {
		t.Fatalf("consumers = %s, %s, %s", transport.ConsumerName(), other.ConsumerName(), named.ConsumerName())
	}
	// Options override the DSN.
	overridden, err := New("redis://h/a?redeliver_timeout=60", serializer, Stream("b"), RedeliverTimeout(time.Second), nil)
	if err != nil || overridden.StreamName() != "b" || overridden.redeliver != time.Second {
		t.Fatalf("overridden = %v, %v", overridden, err)
	}
	if _, err := New("redis://h", nil); err == nil {
		t.Error("a nil serializer must be refused")
	}
	for _, opt := range []Option{Stream(""), Group(""), Consumer(""), StreamMaxEntries(-1), RedeliverTimeout(0), ClaimInterval(-1), OutageTolerance(-1), WithClock(nil)} {
		if _, err := New("redis://h", serializer, opt); err == nil {
			t.Error("an invalid option must be refused")
		}
	}
}

func TestPHPSerializedStrings(t *testing.T) {
	transport := &Transport{settings: defaultSettings()}
	for _, value := range []string{"", `{"body":"x"}`, `a";b`, "é\x00\n"} {
		wrapped := transport.wrap(value)
		if unwrap(wrapped) != value {
			t.Errorf("unwrap(%q) = %q", wrapped, unwrap(wrapped))
		}
	}
	if transport.wrap(`{"a":1}`) != `s:7:"{"a":1}";` || transport.wrap("é") != `s:2:"é";` {
		t.Fatalf("wrap = %s", transport.wrap(`{"a":1}`))
	}
	// What is not exactly a serialized string is kept as it is, as
	// phpredis does.
	for _, value := range []string{`{"body":"x"}`, `s:3:"ab";`, `s:2:"abc";`, `s:x:"ab";`, `s:2:"ab"`, `s:-1:"";`, `i:5;`} {
		if unwrap(value) != value {
			t.Errorf("unwrap(%q) = %q", value, unwrap(value))
		}
	}
	transport.phpredisSerializer = serializerNone
	if transport.wrap("x") != "x" {
		t.Fatal("serializer=0 stores the value as it is")
	}
}

func TestDueAt(t *testing.T) {
	now := time.UnixMilli(1_796_385_126_641).Add(400 * time.Microsecond)
	for delay, want := range map[time.Duration]int64{
		time.Nanosecond:         1_796_385_126_642, // rounded up, never early
		time.Millisecond:        1_796_385_126_642,
		1500 * time.Millisecond: 1_796_385_128_141,
		math.MaxInt64:           1_796_385_126_641 + math.MaxInt64/int64(time.Millisecond) + 1,
	} {
		if got := dueAt(now, delay); got != want {
			t.Errorf("dueAt(%v) = %d, want %d", delay, got, want)
		}
	}
	if got := dueAt(time.UnixMilli(math.MaxInt64-10), time.Hour); got != math.MaxInt64 {
		t.Errorf("dueAt saturates: %d", got)
	}
}

func TestDelayedToStream(t *testing.T) {
	for member, want := range map[string]string{
		`{"body":"{\"a\":1}","headers":{"type":"T"},"uniqid":"abc"}`: `{"body":"{\"a\":1}","headers":{"type":"T"}}`,
		`{"body":"b","headers":[],"uniqid":"abc"}`:                   `{"body":"b","headers":[]}`,
		`{"body":"b"}`:   `{"body":"b","headers":[]}`,
		`not json`:       `{"body":"not json","headers":[]}`,
		`{"other":true}`: `{"body":"{\"other\":true}","headers":[]}`,
	} {
		if got := delayedToStream(member); got != want {
			t.Errorf("delayedToStream(%s) = %s, want %s", member, got, want)
		}
	}
}
