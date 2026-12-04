package messenger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/messenger/messengertest"
)

func newFileTransport(t *testing.T, dir string, clock *messengertest.FakeClock, opts ...FileOption) *FileTransport {
	t.Helper()
	transport, err := NewFileTransport(dir, NewJSONSerializer(newTestRegistry(t)), append([]FileOption{FileClock(clock)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return transport
}

func fileSend(t *testing.T, transport *FileTransport, id int, stamps ...Stamp) Envelope {
	t.Helper()
	env, err := transport.Send(context.Background(), NewEnvelope(orderPlaced{ID: id}, stamps...))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	return env
}

func fileGet(t *testing.T, transport *FileTransport) (Envelope, bool) {
	t.Helper()
	envelopes, err := transport.Get(context.Background())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	switch len(envelopes) {
	case 0:
		return Envelope{}, false
	case 1:
		return envelopes[0], true
	}
	t.Fatalf("Get returned %d envelopes, want at most one", len(envelopes))
	return Envelope{}, false
}

func fileWantOrder(t *testing.T, transport *FileTransport, want int) Envelope {
	t.Helper()
	env, ok := fileGet(t, transport)
	if !ok {
		t.Fatalf("no message, want order %d", want)
	}
	msg, isOrder := env.Message().(orderPlaced)
	if !isOrder || msg.ID != want {
		t.Fatalf("got %#v, want order %d", env.Message(), want)
	}
	return env
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names
}

func TestNewFileTransportValidation(t *testing.T) {
	serializer := NewJSONSerializer(NewTypeRegistry())
	if _, err := NewFileTransport("", serializer); err == nil {
		t.Error("an empty directory must be refused")
	}
	if _, err := NewFileTransport(t.TempDir(), nil); err == nil {
		t.Error("a nil serializer must be refused")
	}
}

func TestFileTransportCorruptedAndForeignFiles(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	dir := t.TempDir()
	transport := newFileTransport(t, dir, clock)
	if err := transport.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	queue := filepath.Join(dir, fileQueueDir)
	name := func(seq int64, id string) string {
		return queueFileName{availableAt: seq, enqueuedAt: seq, id: id}.String()
	}
	unknownType := `{"id":"c","encoding":"json","body":{"type":"removed_message","message":{}}}`
	files := map[string]string{
		// Not message files: they must be left alone.
		"README.txt":             "do not touch",
		"not-a-message.json":     "{}",
		name(1, "a"):             "\x00\x01 this is not JSON",
		name(2, "b"):             `{"id":"b","encoding":"morse","body":"..."}`,
		name(3, "c"):             unknownType,
		name(4, "d"):             `{"id":"d","encoding":"base64","body":"!!! not base64"}`,
		name(5, "e"):             "",
		name(6, "f") + ".backup": "{}",
	}
	for file, content := range files {
		if err := os.WriteFile(filepath.Join(queue, file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fileSend(t, transport, 42)

	wantErr := []struct {
		id, text, payload string
	}{
		{"a", "corrupted message file", files[name(1, "a")]},
		{"b", `unknown body encoding "morse"`, files[name(2, "b")]},
		{"c", "unknown message type", `{"type":"removed_message","message":{}}`},
		{"d", "invalid base64 body", files[name(4, "d")]},
		{"e", "corrupted message file", ""},
	}
	for _, want := range wantErr {
		env, ok := fileGet(t, transport)
		if !ok {
			t.Fatalf("no message, want the corrupted file %s", want.id)
		}
		undecodable, isUndecodable := env.Message().(UndecodableMessage)
		if !isUndecodable {
			t.Fatalf("file %s: message is %T, want UndecodableMessage", want.id, env.Message())
		}
		var decodingErr *MessageDecodingFailedError
		if !errors.As(undecodable.Err, &decodingErr) || !strings.Contains(undecodable.Err.Error(), want.text) {
			t.Errorf("file %s: err = %v, want a decoding error containing %q", want.id, undecodable.Err, want.text)
		}
		if string(undecodable.Payload) != want.payload {
			t.Errorf("file %s: payload = %q, want %q", want.id, undecodable.Payload, want.payload)
		}
		if id, _ := Last[TransportMessageIDStamp](env); id.ID != want.id {
			t.Errorf("file %s: id stamp = %q", want.id, id.ID)
		}
		// It can be rejected, so it does not come back forever.
		if err := transport.Reject(ctx, env); err != nil {
			t.Errorf("file %s: Reject: %v", want.id, err)
		}
	}

	// The valid message behind the corrupted ones is still delivered.
	env := fileWantOrder(t, transport, 42)
	if err := transport.Ack(ctx, env); err != nil {
		t.Fatal(err)
	}
	if _, ok := fileGet(t, transport); ok {
		t.Fatal("a foreign file was delivered as a message")
	}

	left := listDir(t, queue)
	sort.Strings(left)
	want := []string{name(6, "f") + ".backup", "README.txt", "not-a-message.json"}
	sort.Strings(want)
	if strings.Join(left, "|") != strings.Join(want, "|") {
		t.Errorf("queue contains %v, want only the foreign files %v", left, want)
	}
	if got := listDir(t, filepath.Join(dir, fileProcessingDir)); len(got) != 0 {
		t.Errorf("processing contains %v, want nothing", got)
	}
}

func TestFileTransportCrashBeforeAckRedeliversAfterVisibilityTimeout(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	dir := t.TempDir()
	crashed := newFileTransport(t, dir, clock, FileVisibilityTimeout(10*time.Minute))
	fileSend(t, crashed, 1)
	fileSend(t, crashed, 2)

	// A worker claims the message, handles it, and dies before the ack.
	lost := fileWantOrder(t, crashed, 1)
	if Has[StaleRedeliveryStamp](lost) {
		t.Error("a first delivery carries a StaleRedeliveryStamp")
	}

	// Another process takes over, a minute later.
	clock.Advance(time.Minute)
	survivor := newFileTransport(t, dir, clock, FileVisibilityTimeout(10*time.Minute))
	second := fileWantOrder(t, survivor, 2)
	if _, ok := fileGet(t, survivor); ok {
		t.Fatal("a claimed message was delivered to another worker before the visibility timeout")
	}
	clock.Advance(9*time.Minute - time.Nanosecond)
	if _, ok := fileGet(t, survivor); ok {
		t.Fatal("a claimed message was redelivered just before the visibility timeout")
	}

	clock.Advance(time.Nanosecond)
	redelivered := fileWantOrder(t, survivor, 1)
	if stale, ok := Last[StaleRedeliveryStamp](redelivered); !ok || stale.Count != 1 {
		t.Errorf("StaleRedeliveryStamp = %+v, %v; want a count of 1", stale, ok)
	}
	lostID, _ := Last[TransportMessageIDStamp](lost)
	newID, _ := Last[TransportMessageIDStamp](redelivered)
	if lostID.ID == "" || lostID.ID != newID.ID {
		t.Errorf("the message id changed on redelivery: %q then %q", lostID.ID, newID.ID)
	}

	// The first worker was only slow: its late ack must not delete the
	// claim of the second one, and must say the message is redelivered.
	if err := crashed.Ack(ctx, lost); !errors.Is(err, ErrClaimLost) || !errors.Is(err, ErrMessageNotFound) {
		t.Errorf("late Ack err = %v, want ErrClaimLost", err)
	}
	if got := listDir(t, filepath.Join(dir, fileProcessingDir)); len(got) != 2 {
		t.Fatalf("processing contains %v, want the two live claims", got)
	}

	// A second expiry counts up.
	clock.Advance(10 * time.Minute)
	again := fileWantOrder(t, survivor, 1)
	if stale, _ := Last[StaleRedeliveryStamp](again); stale.Count != 2 {
		t.Errorf("StaleRedeliveryStamp count = %d, want 2", stale.Count)
	}
	// The other claim expired as well; it comes next, in its original order.
	secondAgain := fileWantOrder(t, survivor, 2)

	if err := survivor.Ack(ctx, again); err != nil {
		t.Fatal(err)
	}
	if err := survivor.Reject(ctx, secondAgain); err != nil {
		t.Fatal(err)
	}
	if err := survivor.Ack(ctx, second); !errors.Is(err, ErrClaimLost) {
		t.Errorf("ack of an expired claim err = %v, want ErrClaimLost", err)
	}
	for _, sub := range []string{fileQueueDir, fileProcessingDir, fileTempDir} {
		if got := listDir(t, filepath.Join(dir, sub)); len(got) != 0 {
			t.Errorf("%s contains %v, want nothing", sub, got)
		}
	}
}

func TestFileTransportAckOfForeignEnvelope(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	one := newFileTransport(t, t.TempDir(), clock)
	other := newFileTransport(t, t.TempDir(), clock)
	fileSend(t, one, 1)
	env := fileWantOrder(t, one, 1)

	if err := other.Ack(ctx, env); !errors.Is(err, ErrMessageNotFound) {
		t.Errorf("ack on another spool err = %v, want ErrMessageNotFound", err)
	}
	if err := one.Reject(ctx, NewEnvelope(orderPlaced{}, TransportMessageIDStamp{ID: "x"})); !errors.Is(err, ErrMessageNotFound) {
		t.Errorf("reject of an envelope not received err = %v, want ErrMessageNotFound", err)
	}
	if err := one.Ack(ctx, env); err != nil {
		t.Errorf("the legitimate ack failed: %v", err)
	}
}

func TestFileTransportSendFailures(t *testing.T) {
	ctx := context.Background()
	clock := newClock()

	t.Run("unregistered message writes nothing", func(t *testing.T) {
		dir := t.TempDir()
		transport := newFileTransport(t, dir, clock)
		if _, err := transport.Send(ctx, NewEnvelope(struct{ X int }{1})); !errors.Is(err, ErrUnregisteredMessage) {
			t.Fatalf("err = %v, want ErrUnregisteredMessage", err)
		}
		if got := listDir(t, dir); len(got) != 0 {
			t.Errorf("spool contains %v, want nothing", got)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		transport := newFileTransport(t, t.TempDir(), clock)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := transport.Send(cancelled, NewEnvelope(orderPlaced{})); !errors.Is(err, context.Canceled) {
			t.Errorf("Send err = %v", err)
		}
		if _, err := transport.Get(cancelled); !errors.Is(err, context.Canceled) {
			t.Errorf("Get err = %v", err)
		}
		if err := transport.SendRaw(cancelled, []byte("x"), "r"); !errors.Is(err, context.Canceled) {
			t.Errorf("SendRaw err = %v", err)
		}
		if _, err := transport.MessageCount(cancelled); !errors.Is(err, context.Canceled) {
			t.Errorf("MessageCount err = %v", err)
		}
		if err := transport.Setup(cancelled); !errors.Is(err, context.Canceled) {
			t.Errorf("Setup err = %v", err)
		}
	})

	t.Run("spool path is a file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "spool")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		transport := newFileTransport(t, path, clock)
		if _, err := transport.Send(ctx, NewEnvelope(orderPlaced{})); err == nil {
			t.Error("Send must fail when the spool cannot be created")
		}
		if _, err := transport.Get(ctx); err == nil {
			t.Error("Get must fail when the spool cannot be created")
		}
	})

	t.Run("spool removed while running is recreated", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "spool")
		transport := newFileTransport(t, dir, clock)
		fileSend(t, transport, 1)
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if _, err := transport.Send(ctx, NewEnvelope(orderPlaced{ID: 2})); err == nil {
			t.Fatal("Send into a removed spool must report the failure")
		}
		fileSend(t, transport, 3)
		fileWantOrder(t, transport, 3)
	})
}

func TestFileTransportStoresOneDurableFilePerMessage(t *testing.T) {
	clock := newClock()
	dir := t.TempDir()
	transport := newFileTransport(t, dir, clock)

	sent := fileSend(t, transport, 7, DelayStamp{Delay: time.Minute}, TransportMessageIDStamp{ID: "foreign"})
	ids := All[TransportMessageIDStamp](sent)
	if len(ids) != 1 || ids[0].ID == "foreign" || ids[0].ID == "" {
		t.Fatalf("id stamps = %v, want exactly the id given by the transport", ids)
	}

	if got := listDir(t, filepath.Join(dir, fileTempDir)); len(got) != 0 {
		t.Errorf("tmp contains %v after Send, want nothing", got)
	}
	files := listDir(t, filepath.Join(dir, fileQueueDir))
	if len(files) != 1 {
		t.Fatalf("queue contains %v, want one file", files)
	}
	parsed, ok := parseQueueFileName(files[0])
	if !ok || parsed.id != ids[0].ID || parsed.redeliveries != 0 {
		t.Fatalf("file name %q does not parse to the message id", files[0])
	}
	if want := clock.Now().Add(time.Minute).UnixNano(); parsed.availableAt != want {
		t.Errorf("available-at in the name = %d, want %d", parsed.availableAt, want)
	}

	path := filepath.Join(dir, fileQueueDir, files[0])
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("file mode = %v, want no access for group and others", perm)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		ID       string
		Encoding string
		Body     struct {
			Type    string
			Message orderPlaced
		}
	}
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("the message file is not JSON: %v\n%s", err, data)
	}
	if record.ID != ids[0].ID || record.Encoding != "json" || record.Body.Type != "order_placed" || record.Body.Message.ID != 7 {
		t.Errorf("record = %+v\n%s", record, data)
	}
}

func TestFileTransportOrderAndDelay(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	transport := newFileTransport(t, t.TempDir(), clock)

	fileSend(t, transport, 1, DelayStamp{Delay: 10 * time.Second})
	// The clock does not move between these sends: enqueue order decides.
	for id := 2; id <= 5; id++ {
		fileSend(t, transport, id)
	}
	fileSend(t, transport, 6, DelayStamp{Delay: 5 * time.Second})
	fileSend(t, transport, 7, DelayStamp{Delay: -time.Hour}) // a negative delay is no delay

	if count, err := transport.MessageCount(ctx); err != nil || count != 5 {
		t.Errorf("MessageCount = %d, %v; want the 5 messages that are due", count, err)
	}
	for _, want := range []int{2, 3, 4, 5, 7} {
		env := fileWantOrder(t, transport, want)
		if err := transport.Ack(ctx, env); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := fileGet(t, transport); ok {
		t.Fatal("a delayed message was delivered before it was due")
	}

	clock.Advance(5 * time.Second)
	// A message sent now is behind the delayed one that just became due.
	fileSend(t, transport, 8)
	fileWantOrder(t, transport, 6)
	fileWantOrder(t, transport, 8)
	if _, ok := fileGet(t, transport); ok {
		t.Fatal("a delayed message was delivered before it was due")
	}
	clock.Advance(5 * time.Second)
	env := fileWantOrder(t, transport, 1)
	if delay, _ := Last[DelayStamp](env); delay.Delay != 10*time.Second {
		t.Errorf("DelayStamp = %v, want it to survive the transport", delay.Delay)
	}
	if count, _ := transport.MessageCount(ctx); count != 0 {
		t.Errorf("MessageCount = %d, want 0: claimed messages are not counted", count)
	}
}

func TestFileTransportSurvivesRestart(t *testing.T) {
	clock := newClock()
	dir := t.TempDir()
	before := newFileTransport(t, dir, clock)
	fileSend(t, before, 1, BusNameStamp{BusName: "command.bus"}, RedeliveryStamp{RetryCount: 2})
	fileSend(t, before, 2)

	after := newFileTransport(t, dir, clock)
	env := fileWantOrder(t, after, 1)
	if bus, _ := Last[BusNameStamp](env); bus.BusName != "command.bus" {
		t.Errorf("BusNameStamp = %+v, want it to survive", bus)
	}
	if RetryCount(env) != 2 {
		t.Errorf("RetryCount = %d, want 2", RetryCount(env))
	}
	fileWantOrder(t, after, 2)
}

func TestFileTransportConcurrentConsumersClaimEachMessageOnce(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	dir := t.TempDir()
	const messages, producers, consumers = 120, 4, 6

	// Every producer and consumer has its own transport, as separate
	// processes sharing the spool would.
	var wg sync.WaitGroup
	for p := range producers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			producer := newFileTransport(t, dir, clock)
			for i := p; i < messages; i += producers {
				if _, err := producer.Send(ctx, NewEnvelope(orderPlaced{ID: i})); err != nil {
					t.Errorf("Send: %v", err)
				}
			}
		}()
	}
	wg.Wait()

	var mu sync.Mutex
	seen := make(map[int]int)
	for range consumers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			consumer := newFileTransport(t, dir, clock)
			for {
				envelopes, err := consumer.Get(ctx)
				if err != nil {
					t.Errorf("Get: %v", err)
					return
				}
				if len(envelopes) == 0 {
					return
				}
				for _, env := range envelopes {
					mu.Lock()
					seen[env.Message().(orderPlaced).ID]++
					mu.Unlock()
					if err := consumer.Ack(ctx, env); err != nil {
						t.Errorf("Ack: %v", err)
					}
				}
			}
		}()
	}
	wg.Wait()

	if len(seen) != messages {
		t.Errorf("%d distinct messages delivered, want %d", len(seen), messages)
	}
	for id, count := range seen {
		if count != 1 {
			t.Errorf("message %d delivered %d times, want once", id, count)
		}
	}
	for _, sub := range []string{fileQueueDir, fileProcessingDir, fileTempDir} {
		if got := listDir(t, filepath.Join(dir, sub)); len(got) != 0 {
			t.Errorf("%s contains %d files, want none", sub, len(got))
		}
	}
}

func TestFileTransportSendRawKeepsUndecodablePayloads(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	dir := t.TempDir()
	transport := newFileTransport(t, dir, clock)

	payloads := [][]byte{
		[]byte(`{"type":"not_registered_yet","message":{"id":1}}`),
		{0x00, 0xff, 0x10, 'b', 'i', 'n'},
		nil,
	}
	for _, payload := range payloads {
		if err := transport.SendRaw(ctx, payload, "decoding failed: reasons"); err != nil {
			t.Fatal(err)
		}
	}
	files := listDir(t, filepath.Join(dir, fileQueueDir))
	if len(files) != len(payloads) {
		t.Fatalf("queue contains %v", files)
	}
	data, err := os.ReadFile(filepath.Join(dir, fileQueueDir, files[0]))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"reason":"decoding failed: reasons"`) {
		t.Errorf("the reason is not stored in the file: %s", data)
	}

	for i, want := range payloads {
		env, ok := fileGet(t, transport)
		if !ok {
			t.Fatalf("payload %d was not delivered", i)
		}
		undecodable, isUndecodable := env.Message().(UndecodableMessage)
		if !isUndecodable {
			t.Fatalf("payload %d: message is %T, want UndecodableMessage", i, env.Message())
		}
		if !bytes.Equal(undecodable.Payload, want) {
			t.Errorf("payload %d = %q, want %q", i, undecodable.Payload, want)
		}
	}
}

// prefixSerializer produces payloads that are not JSON.
type prefixSerializer struct{ inner Serializer }

func (s prefixSerializer) Encode(env Envelope) ([]byte, error) {
	data, err := s.inner.Encode(env)
	return append([]byte{0x01, 0xfe}, data...), err
}

func (s prefixSerializer) Decode(data []byte) (Envelope, error) {
	rest, ok := bytes.CutPrefix(data, []byte{0x01, 0xfe})
	if !ok {
		return Envelope{}, errors.New("missing prefix")
	}
	return s.inner.Decode(rest)
}

func TestFileTransportWithBinarySerializer(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	dir := t.TempDir()
	transport, err := NewFileTransport(dir, prefixSerializer{inner: NewJSONSerializer(newTestRegistry(t))}, FileClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transport.Send(ctx, NewEnvelope(orderPlaced{ID: 5})); err != nil {
		t.Fatal(err)
	}
	fileWantOrder(t, transport, 5)

	// A serializer error that is not a MessageDecodingFailedError is still
	// an undecodable message, not a failure of Get.
	if err := transport.SendRaw(ctx, []byte("no prefix"), ""); err != nil {
		t.Fatal(err)
	}
	env, ok := fileGet(t, transport)
	if !ok {
		t.Fatal("no message")
	}
	undecodable, isUndecodable := env.Message().(UndecodableMessage)
	var decodingErr *MessageDecodingFailedError
	if !isUndecodable || !errors.As(undecodable.Err, &decodingErr) {
		t.Errorf("message = %#v, want an UndecodableMessage with a decoding error", env.Message())
	}
}

func TestFileTransportSetupPurgesAbandonedTempFiles(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	dir := t.TempDir()
	transport := newFileTransport(t, dir, clock)
	if err := transport.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, fileTempDir, "msg-old.tmp")
	recent := filepath.Join(dir, fileTempDir, "msg-recent.tmp")
	for path, age := range map[string]time.Duration{old: 2 * fileTempMaxAge, recent: time.Minute} {
		if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		mtime := clock.Now().Add(-age)
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	if err := transport.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the abandoned temporary file is still there (err = %v)", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("a recent temporary file, maybe being written, was removed: %v", err)
	}
}

func TestFileNameParsing(t *testing.T) {
	valid := queueFileName{availableAt: 12, enqueuedAt: 34, id: "abc", redeliveries: 2}
	if got, ok := parseQueueFileName(valid.String()); !ok || got != valid {
		t.Errorf("round trip = %+v, %v", got, ok)
	}
	claim := claimFileName(valid.String(), 56)
	if got, claimedAt, ok := parseClaimFileName(claim); !ok || got != valid || claimedAt != 56 {
		t.Errorf("claim round trip = %+v, %d, %v", got, claimedAt, ok)
	}

	invalid := []string{
		"",
		"README.txt",
		"a-b-c-d.json",
		"0000000000000000012-0000000000000000034-abc.json",
		"0000000000000000012-0000000000000000034-abc-x.json",
		"0000000000000000012-0000000000000000034-abc--1.json",
		"12-34-abc-0.json",
		"0000000000000000012-0000000000000000034--0.json",
		"0000000000000000012-0000000000000000034-abc-0.json.tmp",
		"-000000000000000012-0000000000000000034-abc-0.json",
		claim,
	}
	for _, name := range invalid {
		if _, ok := parseQueueFileName(name); ok {
			t.Errorf("parseQueueFileName(%q) succeeded", name)
		}
	}
	for _, name := range []string{"", valid.String(), "x~y.json", "0000000000000000012-0000000000000000034-abc-0~56.json"} {
		if _, _, ok := parseClaimFileName(name); ok {
			t.Errorf("parseClaimFileName(%q) succeeded", name)
		}
	}
}
