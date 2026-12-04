package doctrinetransport

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/messenger"
)

type orderPaid struct {
	OrderID int      `json:"orderId"`
	Email   string   `json:"email"`
	Tags    []string `json:"tags"`
}

type unmapped struct{ A int }

func newSerializer(t *testing.T) *Serializer {
	t.Helper()
	s := NewSerializer()
	if err := Map[orderPaid](s, `App\Message\OrderPaid`); err != nil {
		t.Fatal(err)
	}
	return s
}

// What Symfony 7.4 writes for `$bus->dispatch(new OrderPaid(42, 'a@b.c', ['vip']))`
// routed to a transport using messenger.transport.symfony_serializer: the
// shape is the one built by Serializer::encode().
const (
	symfonyBody    = `{"orderId":42,"email":"a@b.c","tags":["vip"]}`
	symfonyHeaders = `{"type":"App\\Message\\OrderPaid","X-Message-Stamp-Symfony\\Component\\Messenger\\Stamp\\BusNameStamp":"[{\"busName\":\"messenger.bus.default\"}]","Content-Type":"application/json"}`
)

func headersOf(t *testing.T, raw string) map[string]string {
	t.Helper()
	var headers map[string]string
	if err := json.Unmarshal([]byte(raw), &headers); err != nil {
		t.Fatal(err)
	}
	return headers
}

func TestDecodeAMessageWrittenBySymfony(t *testing.T) {
	env, err := newSerializer(t).Decode(symfonyBody, headersOf(t, symfonyHeaders))
	if err != nil {
		t.Fatal(err)
	}
	want := orderPaid{OrderID: 42, Email: "a@b.c", Tags: []string{"vip"}}
	if !reflect.DeepEqual(env.Message(), want) {
		t.Fatalf("message = %#v", env.Message())
	}
	bus, ok := messenger.Last[messenger.BusNameStamp](env)
	if !ok || bus.BusName != "messenger.bus.default" || len(env.Stamps()) != 1 {
		t.Fatalf("stamps = %#v", env.Stamps())
	}
}

func TestEncodeWritesWhatSymfonyReads(t *testing.T) {
	at := time.Date(2026, 12, 4, 10, 30, 0, 0, time.FixedZone("CET", 3600))
	env := messenger.NewEnvelope(orderPaid{OrderID: 42, Email: "a@b.c", Tags: []string{"vip"}},
		messenger.BusNameStamp{BusName: "messenger.bus.default"},
		messenger.DelayStamp{Delay: 1500 * time.Millisecond},
		messenger.RedeliveryStamp{RetryCount: 2, RedeliveredAt: at},
		messenger.ErrorDetailsStamp{Message: "card declined", ErrorType: "*payment.DeclinedError", Stack: "not sent"},
		messenger.SentToFailureTransportStamp{OriginalReceiverName: "go"},
		// Stamps that only make sense on this side are not sent: Symfony
		// refuses a stamp header whose class it does not know.
		messenger.TransportMessageIDStamp{ID: "7"}, messenger.ReceivedStamp{TransportName: "go"}, messenger.SentStamp{SenderName: "go"},
		messenger.HandledStamp{HandlerName: "h"}, messenger.ConsumedByWorkerStamp{},
	)
	body, headers, err := newSerializer(t).Encode(env)
	if err != nil {
		t.Fatal(err)
	}
	if body != symfonyBody {
		t.Fatalf("body = %s", body)
	}
	const prefix = `X-Message-Stamp-Symfony\Component\Messenger\Stamp\`
	want := map[string]string{
		"type":                                 `App\Message\OrderPaid`,
		"Content-Type":                         "application/json",
		prefix + "BusNameStamp":                `[{"busName":"messenger.bus.default"}]`,
		prefix + "DelayStamp":                  `[{"delay":1500}]`,
		prefix + "RedeliveryStamp":             `[{"retryCount":2,"redeliveredAt":"2026-12-04T09:30:00Z"}]`,
		prefix + "ErrorDetailsStamp":           `[{"exceptionClass":"*payment.DeclinedError","exceptionCode":0,"exceptionMessage":"card declined","flattenException":null}]`,
		prefix + "SentToFailureTransportStamp": `[{"originalReceiverName":"go"}]`,
	}
	if !reflect.DeepEqual(headers, want) {
		for name, value := range headers {
			if want[name] != value {
				t.Errorf("header %s = %s, want %s", name, value, want[name])
			}
		}
		t.Fatalf("%d headers, want %d", len(headers), len(want))
	}
}

func TestRoundTripKeepsStampsAndForeignOnes(t *testing.T) {
	s := newSerializer(t)
	headers := headersOf(t, symfonyHeaders)
	// A stamp of the PHP application, and two redeliveries.
	headers[`X-Message-Stamp-App\Messenger\TenantStamp`] = `[{"tenant":"acme"}]`
	headers[`X-Message-Stamp-Symfony\Component\Messenger\Stamp\RedeliveryStamp`] = `[{"retryCount":1,"redeliveredAt":"2026-12-04T10:00:00+01:00"},{"retryCount":2,"redeliveredAt":"not a date"}]`
	headers[`X-Message-Stamp-Symfony\Component\Messenger\Stamp\DelayStamp`] = `[{"delay":2000}]`
	headers[`X-Message-Stamp-Symfony\Component\Messenger\Stamp\ErrorDetailsStamp`] = `[{"exceptionClass":"RuntimeException","exceptionCode":"E42","exceptionMessage":"boom","flattenException":{"message":"boom"}}]`
	headers["X-Custom"] = "ignored: not a stamp"

	env, err := s.Decode(symfonyBody, headers)
	if err != nil {
		t.Fatal(err)
	}
	if messenger.RetryCount(env) != 2 || len(messenger.All[messenger.RedeliveryStamp](env)) != 2 {
		t.Fatalf("redeliveries = %#v", messenger.All[messenger.RedeliveryStamp](env))
	}
	first := messenger.All[messenger.RedeliveryStamp](env)[0]
	if !first.RedeliveredAt.Equal(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("redeliveredAt = %v", first.RedeliveredAt)
	}
	if delay, _ := messenger.Last[messenger.DelayStamp](env); delay.Delay != 2*time.Second {
		t.Fatalf("delay = %v", delay)
	}
	if details, _ := messenger.Last[messenger.ErrorDetailsStamp](env); details.Message != "boom" || details.ErrorType != "RuntimeException" {
		t.Fatalf("error details = %#v", details)
	}
	foreign, ok := messenger.Last[ForeignStamps](env)
	if !ok || len(foreign.Headers) != 1 || foreign.Headers[`X-Message-Stamp-App\Messenger\TenantStamp`] != `[{"tenant":"acme"}]` {
		t.Fatalf("foreign = %#v", foreign)
	}

	// Sent again (a retry): the PHP stamp is still there, untouched.
	_, again, err := s.Encode(env)
	if err != nil {
		t.Fatal(err)
	}
	if again[`X-Message-Stamp-App\Messenger\TenantStamp`] != `[{"tenant":"acme"}]` || again["X-Custom"] != "" {
		t.Fatalf("headers = %v", again)
	}
	if !strings.HasPrefix(again[`X-Message-Stamp-Symfony\Component\Messenger\Stamp\RedeliveryStamp`], `[{"retryCount":1,"redeliveredAt":"2026-12-04T09:00:00Z"},{"retryCount":2}`) {
		t.Fatalf("redelivery = %s", again[`X-Message-Stamp-Symfony\Component\Messenger\Stamp\RedeliveryStamp`])
	}
}

func TestDecodeFailuresAreDecodingErrors(t *testing.T) {
	s := newSerializer(t)
	ok := headersOf(t, symfonyHeaders)
	with := func(name, value string) map[string]string {
		headers := map[string]string{}
		for k, v := range ok {
			headers[k] = v
		}
		headers[name] = value
		return headers
	}
	for name, tc := range map[string]struct {
		body    string
		headers map[string]string
		want    string
	}{
		"written by the PHP serializer": {`O:36:\"Symfony\\Component\\Messenger\\Envelope\":2:{}`, map[string]string{}, "messenger.transport.symfony_serializer"},
		"unknown class":                 {symfonyBody, with("type", `App\Message\Other`), "no Go type is mapped"},
		"not JSON":                      {"<xml/>", ok, "malformed body"},
		"wrong field type":              {`{"orderId":"forty-two"}`, ok, "malformed body"},
		"empty body":                    {"  ", ok, "empty"},
		"XML content type":              {symfonyBody, with("Content-Type", "application/xml"), "application/json"},
		"malformed stamp":               {symfonyBody, with(`X-Message-Stamp-Symfony\Component\Messenger\Stamp\RedeliveryStamp`, `{"retryCount":1}`), "RedeliveryStamp: json"},
	} {
		_, err := s.Decode(tc.body, tc.headers)
		var decoding *messenger.MessageDecodingFailedError
		if !errors.As(err, &decoding) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestEncodeAndMapRefuseWhatCannotTravel(t *testing.T) {
	s := newSerializer(t)
	if _, _, err := s.Encode(messenger.NewEnvelope(unmapped{A: 1})); !errors.Is(err, messenger.ErrUnregisteredMessage) {
		t.Fatalf("err = %v", err)
	}
	if err := Map[[]int](s, `App\Message\List`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Encode(messenger.NewEnvelope([]int{1})); err == nil || !strings.Contains(err.Error(), "JSON object") {
		t.Fatalf("a message that is not a JSON object must be refused: %v", err)
	}
	for name, err := range map[string]error{
		"leading backslash": Map[unmapped](s, `\App\Message\X`),
		"empty":             Map[unmapped](s, ""),
		"a path":            Map[unmapped](s, "App/Message/X"),
		"class taken":       Map[unmapped](s, `App\Message\OrderPaid`),
		"type taken":        Map[orderPaid](s, `App\Message\Else`),
		"interface":         Map[error](s, `App\Message\Err`),
	} {
		if err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	// Mapping the same pair twice is harmless.
	if err := Map[orderPaid](s, `App\Message\OrderPaid`); err != nil {
		t.Fatal(err)
	}
	if got := s.Classes(); !reflect.DeepEqual(got, []string{`App\Message\List`, `App\Message\OrderPaid`}) {
		t.Fatalf("classes = %v", got)
	}
}

func TestAvailableAtNeverDeliversEarly(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 400_000_000, time.FixedZone("CET", 3600))
	for delay, want := range map[time.Duration]string{
		0:                        "2026-12-04 09:00:00",
		-time.Hour:               "2026-12-04 09:00:00",
		time.Millisecond:         "2026-12-04 09:00:01", // 09:00:00.401 rounds up
		600 * time.Millisecond:   "2026-12-04 09:00:01", // 09:00:01.000 exactly
		601 * time.Millisecond:   "2026-12-04 09:00:02",
		time.Minute:              "2026-12-04 09:01:01",
		time.Duration(1<<63 - 1): "2126-11-10 09:00:01", // capped, not overflowed
	} {
		created, available := availableAt(now, delay)
		if created.Format(timeLayout) != "2026-12-04 09:00:00" || available.Format(timeLayout) != want {
			t.Errorf("delay %v: created %s, available %s, want %s", delay, created.Format(timeLayout), available.Format(timeLayout), want)
		}
	}
}
