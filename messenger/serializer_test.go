package messenger

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestJSONSerializerDecodeFailures(t *testing.T) {
	serializer := NewJSONSerializer(newTestRegistry(t))

	tests := []struct {
		name     string
		payload  string
		wantType string
		wantText string
	}{
		{"empty payload", ``, "", "malformed envelope"},
		{"not JSON", `\x00\x01 garbage`, "", "malformed envelope"},
		{"truncated", `{"type":"order_placed","message":{"id":`, "", "malformed envelope"},
		{"wrong shape", `[1,2,3]`, "", "malformed envelope"},
		{"no type", `{"message":{"id":1}}`, "", `no "type"`},
		{"unknown type", `{"type":"removed_message","message":{}}`, "removed_message", "unknown message type"},
		{"no message", `{"type":"order_placed"}`, "order_placed", `no "message"`},
		{"body of the wrong shape", `{"type":"order_placed","message":{"id":"not a number"}}`, "order_placed", "malformed message body"},
		{"malformed known stamp", `{"type":"order_placed","message":{"id":1},"stamps":[{"type":"messenger.delay","value":{"delay_ns":"soon"}}]}`, "order_placed", `malformed stamp "messenger.delay"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := serializer.Decode([]byte(tt.payload))
			var decodingErr *MessageDecodingFailedError
			if !errors.As(err, &decodingErr) {
				t.Fatalf("err = %v, want *MessageDecodingFailedError", err)
			}
			if decodingErr.TypeName != tt.wantType {
				t.Errorf("TypeName = %q, want %q", decodingErr.TypeName, tt.wantType)
			}
			if !strings.Contains(err.Error(), tt.wantText) {
				t.Errorf("error %q does not contain %q", err, tt.wantText)
			}
		})
	}
}

func TestJSONSerializerEncodeFailures(t *testing.T) {
	registry := newTestRegistry(t)
	mustRegister(t, RegisterMessage[*orderPlaced](registry, "order_placed_ptr"))
	mustRegister(t, RegisterMessage[unencodable](registry))
	serializer := NewJSONSerializer(registry)

	t.Run("unregistered type", func(t *testing.T) {
		_, err := serializer.Encode(NewEnvelope(struct{ X int }{1}))
		if !errors.Is(err, ErrUnregisteredMessage) || !strings.Contains(err.Error(), "RegisterMessage") {
			t.Errorf("err = %v, want ErrUnregisteredMessage telling how to fix it", err)
		}
	})
	t.Run("empty envelope", func(t *testing.T) {
		if _, err := serializer.Encode(Envelope{}); err == nil {
			t.Error("want an error")
		}
	})
	t.Run("nil pointer message", func(t *testing.T) {
		if _, err := serializer.Encode(NewEnvelope((*orderPlaced)(nil))); err == nil {
			t.Error("want an error rather than a payload that cannot be decoded")
		}
	})
	t.Run("message that does not marshal", func(t *testing.T) {
		if _, err := serializer.Encode(NewEnvelope(unencodable{C: make(chan int)})); err == nil {
			t.Error("want an error")
		}
	})
	t.Run("nil registry", func(t *testing.T) {
		if _, err := NewJSONSerializer(nil).Encode(NewEnvelope(orderPlaced{})); !errors.Is(err, ErrUnregisteredMessage) {
			t.Errorf("err = %v, want ErrUnregisteredMessage", err)
		}
	})
}

type unencodable struct {
	C chan int
}

func TestJSONSerializerRoundTrip(t *testing.T) {
	registry := newTestRegistry(t)
	mustRegister(t, RegisterMessage[*sendEmail](registry, "send_email_ptr"))
	mustRegister(t, RegisterStamp[traceStamp](registry, "app.trace"))
	serializer := NewJSONSerializer(registry)
	at := time.Date(2026, 3, 4, 5, 6, 7, 8, time.UTC)

	in := NewEnvelope(orderPlaced{ID: 9},
		DelayStamp{Delay: 90 * time.Second},
		RedeliveryStamp{RetryCount: 2, RedeliveredAt: at},
		BusNameStamp{BusName: "command.bus"},
		ErrorDetailsStamp{Message: "nope", ErrorType: "*errors.errorString", Stack: "stack", OccurredAt: at},
		TransportMessageIDStamp{ID: "abc"},
		HandledStamp{HandlerName: "charge", Result: "secret result"},
		SentToFailureTransportStamp{OriginalReceiverName: "async"},
		traceStamp{TraceID: "t-1"},
		// Stamps describing one delivery must not travel.
		ReceivedStamp{TransportName: "async"},
		ConsumedByWorkerStamp{},
		SentStamp{SenderName: "async"},
		TransportNamesStamp{Names: []string{"x"}},
		StaleRedeliveryStamp{Count: 1},
	)
	data, err := serializer.Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "secret result") {
		t.Error("the handler result left the process")
	}
	out, err := serializer.Decode(data)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(out.Message(), orderPlaced{ID: 9}) {
		t.Errorf("message = %#v", out.Message())
	}
	want := []Stamp{
		DelayStamp{Delay: 90 * time.Second},
		RedeliveryStamp{RetryCount: 2, RedeliveredAt: at},
		BusNameStamp{BusName: "command.bus"},
		ErrorDetailsStamp{Message: "nope", ErrorType: "*errors.errorString", Stack: "stack", OccurredAt: at},
		TransportMessageIDStamp{ID: "abc"},
		HandledStamp{HandlerName: "charge"},
		SentToFailureTransportStamp{OriginalReceiverName: "async"},
		traceStamp{TraceID: "t-1"},
	}
	if !reflect.DeepEqual(out.Stamps(), want) {
		t.Errorf("stamps =\n %#v\nwant\n %#v", out.Stamps(), want)
	}

	t.Run("pointer message", func(t *testing.T) {
		data, err := serializer.Encode(NewEnvelope(&sendEmail{To: "a@b.c"}))
		if err != nil {
			t.Fatal(err)
		}
		out, err := serializer.Decode(data)
		if err != nil {
			t.Fatal(err)
		}
		if msg, ok := out.Message().(*sendEmail); !ok || msg.To != "a@b.c" {
			t.Errorf("message = %#v, want a *sendEmail", out.Message())
		}
		if _, err := serializer.Decode([]byte(`{"type":"send_email_ptr","message":null}`)); err == nil {
			t.Error("a null pointer message must not decode")
		}
	})

	t.Run("wire format", func(t *testing.T) {
		data, err := serializer.Encode(NewEnvelope(orderPlaced{ID: 1}, DelayStamp{Delay: time.Second}))
		if err != nil {
			t.Fatal(err)
		}
		const want = `{"type":"order_placed","stamps":[{"type":"messenger.delay","value":{"delay_ns":1000000000}}],"message":{"id":1}}`
		if string(data) != want {
			t.Errorf("payload = %s\nwant      %s", data, want)
		}
	})

	t.Run("unknown stamp is ignored", func(t *testing.T) {
		payload := `{"type":"order_placed","message":{"id":1},"stamps":[{"type":"from.the.future","value":{"x":1}},{"type":"messenger.bus_name","value":{"bus_name":"b"}}]}`
		out, err := serializer.Decode([]byte(payload))
		if err != nil {
			t.Fatalf("a newer producer's stamp must not make the message undecodable: %v", err)
		}
		if got := out.Stamps(); len(got) != 1 || got[0] != (BusNameStamp{BusName: "b"}) {
			t.Errorf("stamps = %#v", got)
		}
	})
}

func TestTypeRegistry(t *testing.T) {
	t.Run("default name is package qualified", func(t *testing.T) {
		const pkg = "github.com/MakFly/symfony-go/messenger"
		if got := TypeName[orderPlaced](); got != pkg+".orderPlaced" {
			t.Errorf("TypeName = %q", got)
		}
		if got := TypeName[*orderPlaced](); got != "*"+pkg+".orderPlaced" {
			t.Errorf("TypeName of pointer = %q", got)
		}
		registry := NewTypeRegistry()
		mustRegister(t, RegisterMessage[orderPlaced](registry))
		data, err := NewJSONSerializer(registry).Encode(NewEnvelope(orderPlaced{}))
		if err != nil {
			t.Fatal(err)
		}
		var wire struct{ Type string }
		if err := json.Unmarshal(data, &wire); err != nil || wire.Type != pkg+".orderPlaced" {
			t.Errorf("encoded type = %q (%v)", wire.Type, err)
		}
	})

	t.Run("conflicts are errors and register nothing", func(t *testing.T) {
		registry := NewTypeRegistry()
		mustRegister(t, RegisterMessage[orderPlaced](registry, "order"))
		mustRegister(t, RegisterMessage[orderPlaced](registry, "order")) // idempotent

		err := RegisterMessage[sendEmail](registry, "email", "order")
		if err == nil || !strings.Contains(err.Error(), `"order"`) {
			t.Fatalf("err = %v, want a conflict on the name", err)
		}
		if _, encErr := NewJSONSerializer(registry).Encode(NewEnvelope(sendEmail{})); !errors.Is(encErr, ErrUnregisteredMessage) {
			t.Errorf("a failed registration left the type registered: %v", encErr)
		}
		if err := RegisterMessage[domainEvent](registry); err == nil {
			t.Error("registering an interface type must fail")
		}
		if err := RegisterMessage[orderPlaced](registry, ""); err == nil {
			t.Error("an empty name must fail")
		}
		if err := RegisterMessage[orderPlaced](nil); err == nil {
			t.Error("a nil registry must fail")
		}
		if err := RegisterStamp[traceStamp](nil); err == nil {
			t.Error("a nil registry must fail")
		}
		if err := RegisterStamp[traceStamp](registry, stampNameDelay); err == nil {
			t.Error("a built-in stamp name must not be reusable for another type")
		}
	})

	t.Run("aliases decode a renamed type", func(t *testing.T) {
		registry := NewTypeRegistry()
		mustRegister(t, RegisterMessage[orderPlaced](registry, "order.v2", "order.v1"))
		serializer := NewJSONSerializer(registry)

		data, err := serializer.Encode(NewEnvelope(orderPlaced{ID: 1}))
		if err != nil || !strings.Contains(string(data), `"order.v2"`) {
			t.Fatalf("encoded = %s (%v), want the first name", data, err)
		}
		out, err := serializer.Decode([]byte(`{"type":"order.v1","message":{"id":5}}`))
		if err != nil || out.Message() != (orderPlaced{ID: 5}) {
			t.Errorf("decoding the old name: %#v, %v", out.Message(), err)
		}
	})
}
