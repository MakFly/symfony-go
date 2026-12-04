package amqptransport

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messenger/symfonyserializer"
	"github.com/MakFly/symfony-go/messengerbundle"
)

const secret = "s3cr3t-PW"

func mustParse(t *testing.T, dsn string) *config {
	t.Helper()
	c, err := parseDSN(dsn)
	if err != nil {
		t.Fatalf("%s: %v", dsn, err)
	}
	return c
}

func TestDSNDefaultsAreSymfonys(t *testing.T) {
	c := mustParse(t, "amqp://")
	want := &config{
		host: "localhost", port: 5672, vhost: "/", login: "guest", password: "guest",
		exchange:  exchangeConfig{name: "messages", kind: "fanout"},
		queues:    []queueConfig{{name: "messages"}},
		delay:     delayConfig{exchange: "delays", pattern: "delay_%exchange_name%_%routing_key%_%delay%"},
		autoSetup: true, verify: true,
		heartbeat: DefaultHeartbeat, connectTimeout: DefaultConnectTimeout, confirmTimeout: DefaultConfirmTimeout,
	}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("got  %+v\nwant %+v", c, want)
	}

	c = mustParse(t, "amqps://rabbit")
	if !c.tls || c.port != 5671 || c.host != "rabbit" {
		t.Fatalf("amqps: %+v", c)
	}
	// The documented DSN of Symfony's recipe.
	c = mustParse(t, "amqp://guest:guest@localhost:5672/%2f/messages")
	if c.vhost != "/" || c.exchange.name != "messages" || c.queues[0].name != "messages" {
		t.Fatalf("recipe: %+v", c)
	}
	for dsn, vhost := range map[string]string{
		"amqp://h/":             "/",
		"amqp://h/prod":         "prod",
		"amqp://h/%2fprod/ex":   "/prod",
		"amqp://h/a%20b/ex":     "a b",
		"amqp://h/x/ex?vhost=y": "y",
	} {
		if c := mustParse(t, dsn); c.vhost != vhost {
			t.Errorf("%s: vhost %q, want %q", dsn, c.vhost, vhost)
		}
	}
	// No exchange in the path: the default; an empty name: the default
	// exchange, of type direct. The exchange of the path is not decoded.
	for _, dsn := range []string{"amqp://h/%2f", "amqp://h/%2f/"} {
		if c := mustParse(t, dsn); c.exchange.name != "messages" {
			t.Errorf("%s: exchange %q", dsn, c.exchange.name)
		}
	}
	if c := mustParse(t, "amqp://h/%2f/a%2Fb"); c.exchange.name != "a%2Fb" || c.queues[0].name != "a%2Fb" {
		t.Errorf("raw exchange %q", c.exchange.name)
	}
	if c := mustParse(t, "amqp://h/%2f?exchange[name]=&queues[q]"); c.exchange.name != "" || c.exchange.kind != "direct" || c.queues[0].name != "q" {
		t.Errorf("default exchange: %+v", c)
	}
}

func TestDSNOptions(t *testing.T) {
	c := mustParse(t, "amqp://app:p%40ss%2Fw@rabbit:5673/%2fprod/orders?"+
		"exchange[type]=direct&exchange[default_publish_routing_key]=normal&exchange[arguments][alternate-exchange]=unrouted"+
		"&queues[orders_high][binding_keys][]=high&queues[orders_high][binding_keys][]=urgent"+
		"&queues[orders_high][arguments][x-max-priority]=10&queues[orders_high][arguments][x-queue-type]=classic"+
		"&queues[orders_normal][binding_keys][0]=normal&queues[orders_normal][binding_arguments][x-match]=all"+
		"&delay[exchange_name]=my_delays&delay[queue_name_pattern]=wait_%25delay%25&delay[arguments][x-queue-type]=classic&delay[daily_delay_queues]=1"+
		"&auto_setup=false&heartbeat=30&confirm_timeout=2.5&connect_timeout=3&connection_name=go-worker&frame_max=131072&channel_max=16")
	if c.login != "app" || c.password != "p@ss/w" || c.host != "rabbit" || c.port != 5673 || c.vhost != "/prod" {
		t.Fatalf("connection: %+v", c)
	}
	if !reflect.DeepEqual(c.exchange, exchangeConfig{name: "orders", kind: "direct", defaultRoutingKey: "normal", arguments: amqp.Table{"alternate-exchange": "unrouted"}}) {
		t.Fatalf("exchange: %+v", c.exchange)
	}
	wantQueues := []queueConfig{
		// In the order of the DSN; integers where Symfony converts them.
		{name: "orders_high", bindingKeys: []string{"high", "urgent"}, arguments: amqp.Table{"x-max-priority": int64(10), "x-queue-type": "classic"}},
		{name: "orders_normal", bindingKeys: []string{"normal"}, bindingArguments: amqp.Table{"x-match": "all"}},
	}
	if !reflect.DeepEqual(c.queues, wantQueues) {
		t.Fatalf("queues: %+v", c.queues)
	}
	if !reflect.DeepEqual(c.delay, delayConfig{exchange: "my_delays", pattern: "wait_%delay%", arguments: amqp.Table{"x-queue-type": "classic"}, daily: true}) {
		t.Fatalf("delay: %+v", c.delay)
	}
	if c.autoSetup || c.heartbeat != 30*time.Second || c.confirmTimeout != 2500*time.Millisecond || c.connectTimeout != 3*time.Second ||
		c.connectionName != "go-worker" || c.frameMax != 131072 || c.channelMax != 16 {
		t.Fatalf("options: %+v", c)
	}
	// The queue named after the path is not added when queues are given.
	if names := c.queueNames(); len(names) != 2 {
		t.Fatalf("queues: %v", names)
	}
	// Credentials as options; those of the URL win.
	if c := mustParse(t, "amqp://h?login=a&password=b"); c.login != "a" || c.password != "b" {
		t.Fatalf("options credentials: %s %s", c.login, c.password)
	}
	if c := mustParse(t, "amqp://u:p@h?user=a&password=b"); c.login != "u" || c.password != "p" {
		t.Fatalf("URL credentials: %s %s", c.login, c.password)
	}
	// PHP booleans; empty timeouts are ignored, as in Symfony.
	for raw, want := range map[string]bool{"true": true, "on": true, "1": true, "yes": true, "false": false, "0": false, "off": false, "": false} {
		if c := mustParse(t, "amqp://h?auto_setup="+raw); c.autoSetup != want {
			t.Errorf("auto_setup=%s: %v", raw, c.autoSetup)
		}
	}
	if c := mustParse(t, "amqp://h?heartbeat=&confirm_timeout="); c.heartbeat != DefaultHeartbeat || c.confirmTimeout != DefaultConfirmTimeout {
		t.Errorf("empty values: %+v", c)
	}
}

func TestDSNErrorsNeverShowTheCredentials(t *testing.T) {
	for dsn, want := range map[string]string{
		"redis://u:" + secret + "@h":                                         "amqp:// or amqps://",
		"u:" + secret + "@h":                                                 "must look like",
		"amqp://u:" + secret + "@h:99999/%2f/x":                              "not a TCP port",
		"amqp://u:" + secret + "@h:port/":                                    "not a valid URL",
		"amqp://u:" + secret + "@h/%zz/x":                                    "not a valid URL",
		"amqp://u:" + secret + "@h?queue_name=x":                             `unknown option "queue_name"`,
		"amqp://u:" + secret + "@h?persistent=true":                          `"persistent" is not supported`,
		"amqp://u:" + secret + "@h?read_timeout=3":                           `"read_timeout" is not supported`,
		"amqp://u:" + secret + "@h?exchange[flags]=2":                        `exchange option "flags" is not supported`,
		"amqp://u:" + secret + "@h?exchange[bindings][a][x]=1":               `exchange option "bindings" is not supported`,
		"amqp://u:" + secret + "@h?exchange[nme]=x":                          `unknown exchange option "nme"`,
		"amqp://u:" + secret + "@h?exchange=x":                               "must be an array",
		"amqp://u:" + secret + "@h?queues[q][flags]=2":                       `queue option "flags" is not supported`,
		"amqp://u:" + secret + "@h?queues[q][bindings_keys][]=a":             `unknown queue option "bindings_keys"`,
		"amqp://u:" + secret + "@h?queues[q][binding_keys]=a":                "must be an array",
		"amqp://u:" + secret + "@h?queues[q][arguments][x-message-ttl]=soon": "must be an integer",
		"amqp://u:" + secret + "@h?delay[exchange]=x":                        `unknown delay option "exchange"`,
		"amqp://u:" + secret + "@h?auto_setup=maybe":                         "must be a boolean",
		"amqp://u:" + secret + "@h?heartbeat=-1":                             "heartbeat must be an integer",
		"amqp://u:" + secret + "@h?confirm_timeout=0":                        "positive number of seconds",
		"amqp://u:" + secret + "@h?queues[q]x=1":                             "malformed option name",
		"amqp://u:" + secret + "@h?queues[q=1":                               "malformed option name",
		"amqp://u:" + secret + "@h?cacert=/ca.pem":                           "need an amqps:// DSN",
		"amqps://u:" + secret + "@h?cert=/c.pem":                             "cert and key go together",
	} {
		_, err := parseDSN(dsn)
		if err == nil {
			t.Errorf("%s: expected an error", dsn)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %q, want it to say %q", dsn, err, want)
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error shows the password: %v", dsn, err)
		}
	}
	c := mustParse(t, "amqp://u:"+secret+"@h/%2f/x")
	if s := c.String(); strings.Contains(s, secret) || !strings.Contains(s, "h:5672") {
		t.Errorf("String() = %q", s)
	}
}

func TestPHPQueryParsing(t *testing.T) {
	root, err := parsePHPQuery("b=1&a[x][]=1&a[x][]=2&a[y]=3&b=4&a[x][5]=6&a[x][]=7&auto.setup=0&c+d=e+f")
	if err != nil {
		t.Fatal(err)
	}
	// Overwriting keeps the first position, as PHP arrays do.
	if !reflect.DeepEqual(root.keys, []string{"b", "a", "auto_setup", "c_d"}) || root.children["b"].value != "4" || root.children["c_d"].value != "e f" {
		t.Fatalf("keys = %v", root.keys)
	}
	x := root.children["a"].children["x"]
	if !reflect.DeepEqual(x.keys, []string{"0", "1", "5", "6"}) || x.children["6"].value != "7" {
		t.Fatalf("x = %v", x.keys)
	}
}

// fixture returns a transport that is never connected.
func fixture(t *testing.T, dsn string) *Transport {
	t.Helper()
	s := symfonyserializer.NewSerializer()
	if err := symfonyserializer.Map[orderPaid](s, `App\Message\OrderPaid`); err != nil {
		t.Fatal(err)
	}
	tr, err := New(dsn, s)
	if err != nil {
		t.Fatal(err)
	}
	tr.now = func() time.Time { return time.Date(2026, 12, 4, 23, 30, 0, 700_000_000, time.UTC) }
	return tr
}

type orderPaid struct {
	OrderID int    `json:"orderId"`
	Email   string `json:"email"`
}

func TestDelayQueuesAreSymfonys(t *testing.T) {
	tr := fixture(t, "amqp://h/%2f/orders")
	if got := tr.delayQueueName(5000, "", false); got != "delay_orders__5000_delay" {
		t.Errorf("delay queue %q", got)
	}
	if got := tr.delayQueueName(1000, "orders", true); got != "delay_orders_orders_1000_retry" {
		t.Errorf("retry queue %q", got)
	}
	want := amqp.Table{"x-message-ttl": int64(5000), "x-expires": int64(15000), "x-dead-letter-exchange": "orders", "x-dead-letter-routing-key": ""}
	if got := tr.delayQueueArguments(5000, "", false); !reflect.DeepEqual(got, want) {
		t.Errorf("delay arguments %#v", got)
	}
	want = amqp.Table{"x-message-ttl": int64(1000), "x-expires": int64(11000), "x-dead-letter-exchange": "", "x-dead-letter-routing-key": "orders"}
	if got := tr.delayQueueArguments(1000, "orders", true); !reflect.DeepEqual(got, want) {
		t.Errorf("retry arguments %#v", got)
	}

	// Symfony's str_replace replaces one placeholder after the other.
	tr = fixture(t, "amqp://h/%2f/x?exchange[name]=ex%25routing_key%25&delay[queue_name_pattern]=d.%25exchange_name%25.%25delay%25&delay[daily_delay_queues]=true&delay[arguments][x-queue-type]=quorum&exchange[default_publish_routing_key]=rk")
	if got := tr.delayQueueName(250, "rk", false); got != "d.exrk.250_delay_2026-12-04" {
		t.Errorf("daily queue %q", got)
	}
	want = amqp.Table{"x-message-ttl": int64(250), "x-expires": int64(250 + 10000 + 86400000), "x-dead-letter-exchange": "ex%routing_key%", "x-dead-letter-routing-key": "rk", "x-queue-type": "quorum"}
	if got := tr.delayQueueArguments(250, "rk", false); !reflect.DeepEqual(got, want) {
		t.Errorf("daily arguments %#v", got)
	}
}

func TestDelayMilliseconds(t *testing.T) {
	for d, want := range map[time.Duration]int64{
		0:                        0,
		-time.Hour:               0,
		time.Nanosecond:          1, // rounded up: never early
		1500 * time.Microsecond:  2,
		time.Second:              1000,
		time.Duration(1<<63 - 1): maxDelayMs, // saturated, not overflowed
	} {
		if got := delayMilliseconds(d); got != want {
			t.Errorf("%v: %d, want %d", d, got, want)
		}
	}
	if maxDelayMs+delayQueueGraceMs+dailyDelayQueueMs > 1<<32-1 {
		t.Fatal("the longest delay makes an x-expires RabbitMQ refuses")
	}
}

func TestOutgoingMessageIsShapedLikeSymfonys(t *testing.T) {
	tr := fixture(t, "amqp://h/%2f/orders?exchange[default_publish_routing_key]=rk")
	env := messenger.NewEnvelope(orderPaid{OrderID: 1}, messenger.BusNameStamp{BusName: "messenger.bus.default"})
	body, headers, err := tr.serializer.Encode(env)
	if err != nil {
		t.Fatal(err)
	}
	m := tr.outgoing(env, body, headers, 0)
	p := m.publishing
	if string(p.Body) != `{"orderId":1,"email":""}` || p.ContentType != "application/json" || p.DeliveryMode != amqp.Persistent ||
		!p.Timestamp.Equal(time.Date(2026, 12, 4, 23, 30, 0, 0, time.UTC)) || len(p.MessageId) != 36 || p.Expiration != "" {
		t.Fatalf("publishing = %+v", p)
	}
	wantHeaders := amqp.Table{"type": `App\Message\OrderPaid`, `X-Message-Stamp-Symfony\Component\Messenger\Stamp\BusNameStamp`: `[{"busName":"messenger.bus.default"}]`}
	if !reflect.DeepEqual(p.Headers, wantHeaders) || m.routingKey != "rk" || m.retry || m.delayMs != 0 {
		t.Fatalf("headers = %#v, routing = %+v", p.Headers, m)
	}
	if m2 := tr.outgoing(env, body, headers, 0); m2.publishing.MessageId == p.MessageId {
		t.Fatal("each message has its own id")
	}
}

// received builds the envelope Get returns for a delivery, without broker.
func received(tr *Transport, queue string, d amqp.Delivery) messenger.Envelope {
	return tr.envelope(nil, queue, d)
}

func TestRetriesAndFailuresCarryTheReceivedProperties(t *testing.T) {
	tr := fixture(t, "amqp://h/%2f/orders")
	delivery := amqp.Delivery{
		Headers: amqp.Table{
			"type": `App\Message\OrderPaid`, "tenant": "acme", "CC": []any{"other"}, "x-death": []any{amqp.Table{"count": int64(1)}},
			`X-Message-Stamp-App\Stamp\TenantStamp`: `[{"tenant":"acme"}]`,
		},
		ContentType: "application/json", MessageId: "m-1", Timestamp: time.Unix(1_700_000_000, 0), AppId: "php", CorrelationId: "c-1",
		Expiration: "60000", Priority: 3, RoutingKey: "original-key", DeliveryTag: 7, Body: []byte(`{"orderId":9,"email":"a@b.c"}`),
	}
	env := received(tr, "orders", delivery)
	if env.Message() != (orderPaid{OrderID: 9, Email: "a@b.c"}) {
		t.Fatalf("message = %#v", env.Message())
	}
	if id, _ := messenger.Last[messenger.TransportMessageIDStamp](env); id.ID != "m-1" || messenger.Has[messenger.StaleRedeliveryStamp](env) {
		t.Fatalf("stamps = %#v", env.Stamps())
	}

	// A retry, as the worker sends it: back to the queue it came from.
	retry := env.With(messenger.RedeliveryStamp{RetryCount: 1}, messenger.DelayStamp{Delay: time.Second})
	body, headers, _ := tr.serializer.Encode(retry)
	m := tr.outgoing(retry, body, headers, time.Second)
	p := m.publishing
	if !m.retry || m.routingKey != "orders" || m.delayMs != 1000 {
		t.Fatalf("retry = %+v", m)
	}
	if p.MessageId != "m-1" || !p.Timestamp.Equal(delivery.Timestamp) || p.AppId != "php" || p.CorrelationId != "c-1" || p.Priority != 3 ||
		p.Expiration != "" /* removed by the delay */ || p.DeliveryMode != amqp.Persistent {
		t.Fatalf("properties = %+v", p)
	}
	if _, ok := p.Headers["CC"]; ok || p.Headers["tenant"] != "acme" || p.Headers[`X-Message-Stamp-App\Stamp\TenantStamp`] != `[{"tenant":"acme"}]` ||
		p.Headers[`X-Message-Stamp-Symfony\Component\Messenger\Stamp\RedeliveryStamp`] == nil {
		t.Fatalf("headers = %#v", p.Headers)
	}
	if _, ok := p.Headers["x-death"]; !ok {
		t.Fatal("Symfony carries the other headers over, x-death included")
	}

	// Without delay a retry keeps the expiration; to the failure transport
	// — another transport — it is not a retry and has the default routing.
	if m := tr.outgoing(retry, body, headers, 0); m.publishing.Expiration != "60000" || !m.retry {
		t.Fatalf("immediate retry = %+v", m)
	}
	failed := fixture(t, "amqp://h/%2f/failed")
	parked := env.With(messenger.SentToFailureTransportStamp{OriginalReceiverName: "orders"})
	body, headers, _ = tr.serializer.Encode(parked)
	if m := failed.outgoing(parked, body, headers, 0); m.retry || m.routingKey != "" || m.publishing.Expiration != "" || m.publishing.MessageId != "m-1" {
		t.Fatalf("parked = %+v", m)
	}
	// Received again by the same transport (failed:retry failing again): the
	// original routing key.
	if m := tr.outgoing(parked, body, headers, 0); m.retry || m.routingKey != "original-key" {
		t.Fatalf("same transport, not a retry = %+v", m)
	}
}

func TestReceivedMessages(t *testing.T) {
	tr := fixture(t, "amqp://h/%2f/orders")

	// Redelivered after a lost connection.
	env := received(tr, "orders", amqp.Delivery{Redelivered: true, Headers: amqp.Table{"type": `App\Message\OrderPaid`}, Body: []byte(`{"orderId":1}`)})
	if stale, ok := messenger.Last[messenger.StaleRedeliveryStamp](env); !ok || stale.Count != 1 {
		t.Fatalf("stale = %v", env.Stamps())
	}
	env = received(tr, "orders", amqp.Delivery{Redelivered: true, Headers: amqp.Table{"type": `App\Message\OrderPaid`, "x-delivery-count": int64(4)}, Body: []byte(`{"orderId":1}`)})
	if stale, _ := messenger.Last[messenger.StaleRedeliveryStamp](env); stale.Count != 4 {
		t.Fatalf("quorum count = %v", stale)
	}

	// Undecodable: handed over with what is needed to park it as it came.
	env = received(tr, "orders", amqp.Delivery{ContentType: "application/json", Headers: amqp.Table{"type": `App\Message\Unknown`, "n": int64(1)}, Body: []byte(`{"a":1}`)})
	undecodable, ok := env.Message().(messenger.UndecodableMessage)
	var decoding *messenger.MessageDecodingFailedError
	if !ok || !errors.As(undecodable.Err, &decoding) || string(undecodable.Payload) != `{"body":"{\"a\":1}","headers":{"Content-Type":"application/json","type":"App\\Message\\Unknown"}}` {
		t.Fatalf("undecodable = %#v / %s", env.Message(), undecodable.Payload)
	}
	env = received(tr, "orders", amqp.Delivery{Body: []byte{0xff, 0xfe}})
	if undecodable := env.Message().(messenger.UndecodableMessage); string(undecodable.Payload) != `{"body":"","body_base64":"//4=","headers":{}}` {
		t.Fatalf("binary payload = %s", undecodable.Payload)
	}
}

func TestSettlingWithoutBroker(t *testing.T) {
	tr := fixture(t, "amqp://h/%2f/orders")
	ctx := context.Background()
	if err := tr.Ack(ctx, messenger.NewEnvelope(orderPaid{})); !errors.Is(err, messenger.ErrMessageNotFound) {
		t.Fatalf("foreign envelope: %v", err)
	}
	other := fixture(t, "amqp://h/%2f/orders")
	env := received(other, "orders", amqp.Delivery{Headers: amqp.Table{"type": `App\Message\OrderPaid`}, Body: []byte(`{}`)})
	if err := tr.Reject(ctx, env); !errors.Is(err, messenger.ErrMessageNotFound) {
		t.Fatalf("envelope of another transport: %v", err)
	}
}

func TestUnreachableBrokerNeverShowsTheCredentials(t *testing.T) {
	ctx := context.Background()
	s := symfonyserializer.NewSerializer()
	// Port 1 of the loopback: nothing listens there.
	tr, err := New("amqp://u:"+secret+"@127.0.0.1:1/%2f/orders?connect_timeout=1", s, ReconnectGrace(0))
	if err != nil {
		t.Fatal(err) // creating the transport does not connect
	}
	defer tr.Close()
	_, getErr := tr.Get(ctx)
	_, sendErr := tr.Send(ctx, messenger.NewEnvelope(orderPaid{}))
	countErr := func() error { _, err := tr.MessageCount(ctx); return err }()
	for _, err := range []error{getErr, sendErr, countErr, tr.Setup(ctx)} {
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Errorf("err = %v", err)
		}
	}
	if !strings.Contains(getErr.Error(), "127.0.0.1:1") {
		t.Errorf("the error should name the broker: %v", getErr)
	}

	tr, _ = New("amqp://127.0.0.1:1/%2f/orders", s)
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Get(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("after Close: %v", err)
	}
}

func TestFactory(t *testing.T) {
	s := symfonyserializer.NewSerializer()
	for _, dsn := range []string{"amqp://guest:guest@nowhere.invalid:5672/%2f/orders", "amqps://nowhere.invalid/%2f/orders"} {
		transport, err := Factory(dsn, messengerbundle.FactoryContext{Name: "orders", Symfony: s})
		if err != nil || transport == nil {
			t.Fatalf("%s: %v (the factory must not connect)", dsn, err)
		}
	}
	if _, err := Factory("amqp://h", messengerbundle.FactoryContext{}); err == nil {
		t.Fatal("a missing serializer must be refused")
	}
	if _, err := New("amqp://h", nil); err == nil {
		t.Fatal("a nil serializer must be refused")
	}
	if _, err := New("amqps://h?cacert=/does/not/exist.pem", s); err == nil {
		t.Fatal("an unreadable CA certificate must be reported at creation")
	}
}

// A worker started against a dead broker must not stop "because the queue
// is empty" (messenger:consume --stop-when-empty): the grace only covers a
// broker lost in the middle of a run (see the broker suite).
func TestFirstGetAgainstADeadBrokerFails(t *testing.T) {
	tr, err := New("amqp://127.0.0.1:1/%2f/orders?connect_timeout=1", symfonyserializer.NewSerializer(), ReconnectGrace(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	for range 2 {
		envelopes, err := tr.Get(context.Background())
		if err == nil || !strings.Contains(err.Error(), "cannot connect") || len(envelopes) != 0 {
			t.Fatalf("Get = %v, %v; want the connection error", envelopes, err)
		}
	} // What messenger:consume --stop-when-empty runs: an error, not "empty".
	worker := messenger.NewWorker(map[string]messenger.Receiver{"orders": tr}, messenger.NewBus(),
		messenger.WithStopWhenEmpty(), messenger.WithLogger(slog.New(slog.DiscardHandler)))
	if err := worker.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot connect") {
		t.Fatalf("Run = %v, want the connection error", err)
	}
}

func TestUndecodableMessageKeepsItsOrigin(t *testing.T) {
	tr := fixture(t, "amqp://h/%2f/failed")
	env := received(tr, "failed", amqp.Delivery{Headers: amqp.Table{
		"type": `App\Message\Refund`,
		`X-Message-Stamp-Symfony\Component\Messenger\Stamp\SentToFailureTransportStamp`: `[{"originalReceiverName":"first"},{"originalReceiverName":"orders"}]`,
	}, Body: []byte(`{}`)})
	if _, ok := env.Message().(messenger.UndecodableMessage); !ok {
		t.Fatalf("message = %#v", env.Message())
	}
	if origin, ok := messenger.Last[messenger.SentToFailureTransportStamp](env); !ok || origin.OriginalReceiverName != "orders" {
		t.Fatalf("stamps = %#v", env.Stamps())
	}
	env = received(tr, "failed", amqp.Delivery{Headers: amqp.Table{"type": `App\Message\Refund`}, Body: []byte(`{}`)})
	if messenger.Has[messenger.SentToFailureTransportStamp](env) {
		t.Fatal("no header, no origin")
	}
}
