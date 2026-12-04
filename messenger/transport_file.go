package messenger

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultVisibilityTimeout is how long a message claimed by a worker stays
// invisible before the file transport delivers it again. It is the default
// of redeliver_timeout in Symfony's Doctrine transport.
const DefaultVisibilityTimeout = time.Hour

// ErrClaimLost is returned by FileTransport.Ack and Reject when the claim on
// the message no longer exists: the visibility timeout expired and the
// message was, or will be, delivered again. It wraps ErrMessageNotFound.
var ErrClaimLost = fmt.Errorf("%w: the claim expired and the message is being redelivered", ErrMessageNotFound)

const (
	fileQueueDir      = "queue"
	fileProcessingDir = "processing"
	fileTempDir       = "tmp"
	fileSuffix        = ".json"
	// fileScanBatch bounds how many due messages one directory scan keeps
	// for the following calls to Get.
	fileScanBatch = 256
	// fileTempMaxAge is the age past which a temporary file is considered
	// abandoned by a crashed writer.
	fileTempMaxAge = time.Hour
)

// FileTransport is a durable transport backed by a spool directory, with no
// dependency. Several goroutines and several worker processes on the same
// host can send to and consume from the same directory.
//
// # Layout
//
//	<dir>/tmp/         messages being written
//	<dir>/queue/       messages waiting, one JSON file each
//	<dir>/processing/  messages claimed by a worker
//
// A message is written to tmp, fsynced, renamed into queue and the queue
// directory is fsynced, so a queue never contains a partial file and Send
// returns only once the message survives a crash. The file name starts with
// the time the message becomes available, then the time it was enqueued:
// listing the directory in name order yields the messages first-in first-out
// by availability, then by enqueue time (enqueue order within one process).
// A DelayStamp simply sets the availability time in the future.
//
// Get claims the first available message by renaming its file into
// processing. Rename is atomic, so exactly one of several competing workers
// obtains it. Ack and Reject delete the claimed file.
//
// # Redelivery
//
// A claim older than the visibility timeout (one hour by default) is moved
// back to the queue by the next Get of any worker, and the message is
// delivered again with a StaleRedeliveryStamp counting these redeliveries.
// This is how a message survives the crash of the worker handling it. It
// also means a handler slower than the visibility timeout sees its message
// delivered to a second worker, unless the claim is refreshed: the transport
// implements Keepaliver, which the worker calls while the handler runs (see
// WithKeepalive, whose interval must stay well below the visibility
// timeout). Without keep-alive, size the timeout above the slowest handler.
//
// # Guarantees and limits
//
//   - At-least-once: a message accepted by Send is delivered until it is
//     acknowledged or rejected. It may be delivered more than once (crash
//     before Ack, expired claim, or a deletion that an operating system crash
//     undid, since Ack does not fsync).
//   - The directory must be on a local file system with atomic rename and
//     working fsync (POSIX; not NFS). Durability is that of the disk: a device
//     that acknowledges fsync without persisting can lose messages.
//   - Workers must share the host's clock: availability and claim times are
//     compared across processes.
//   - A message file that exists but cannot be read (I/O error, permissions)
//     makes Get fail with an error naming the file. The file is never deleted:
//     it stays claimed and is tried again after each visibility timeout until
//     an operator repairs or removes it.
//   - Get lists the queue when its cache of due messages is empty, which costs
//     time proportional to the backlog. The transport suits modest backlogs,
//     not millions of waiting messages.
//   - Ordering is best effort once several workers consume or messages are
//     retried.
//   - Files are created with mode 0600 in directories of mode 0700; payloads
//     are not encrypted.
type FileTransport struct {
	dir        string
	serializer Serializer
	clock      Clock
	visibility time.Duration

	mu          sync.Mutex
	ready       bool
	lastEnqueue int64
	// due caches the names of available messages found by the last scan of
	// the queue directory, in order.
	due []string
}

// FileOption configures a FileTransport.
type FileOption func(*FileTransport)

// FileVisibilityTimeout sets how long a claimed message stays invisible
// before being redelivered. Values that are not positive are ignored.
//
// Symfony: the Doctrine transport's redeliver_timeout.
func FileVisibilityTimeout(d time.Duration) FileOption {
	return func(t *FileTransport) {
		if d > 0 {
			t.visibility = d
		}
	}
}

// FileClock sets the clock used for availability and claim times.
func FileClock(clock Clock) FileOption {
	return func(t *FileTransport) {
		if clock != nil {
			t.clock = clock
		}
	}
}

// NewFileTransport returns a transport spooling messages in dir, encoded
// with serializer. The directory is created on first use (or by Setup).
func NewFileTransport(dir string, serializer Serializer, opts ...FileOption) (*FileTransport, error) {
	if dir == "" {
		return nil, errors.New("messenger: the file transport needs a directory")
	}
	if serializer == nil {
		return nil, errors.New("messenger: the file transport needs a serializer")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("messenger: file transport directory %q: %w", dir, err)
	}
	t := &FileTransport{dir: abs, serializer: serializer, clock: SystemClock(), visibility: DefaultVisibilityTimeout}
	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	return t, nil
}

// Dir returns the absolute path of the spool directory.
func (t *FileTransport) Dir() string { return t.dir }

// fileClaimStamp identifies the claimed file of a received message. It is
// unexported so that only this transport can produce it, and it is never
// serialized. The name changes when Keepalive refreshes the claim: every copy
// of the envelope shares it.
type fileClaimStamp struct {
	dir   string
	claim *fileClaim
}

type fileClaim struct {
	mu   sync.Mutex
	name string
}

// fileRecord is the content of a message file. The times are informative:
// the file name is what orders and delays messages.
type fileRecord struct {
	ID          string    `json:"id"`
	EnqueuedAt  time.Time `json:"enqueued_at"`
	AvailableAt time.Time `json:"available_at"`
	// Reason is set for payloads stored with SendRaw.
	Reason string `json:"reason,omitempty"`
	// OriginalReceiverName is set for payloads stored with SendRawMessage:
	// the transport the message failed on.
	OriginalReceiverName string `json:"original_receiver_name,omitempty"`
	// Encoding is "json" when Body is the serializer's output embedded as
	// is, "base64" when the output was not JSON and Body is a base64 string.
	Encoding string          `json:"encoding"`
	Body     json.RawMessage `json:"body"`
}

func (r fileRecord) payload() ([]byte, error) {
	switch r.Encoding {
	case "json":
		if len(r.Body) == 0 {
			return nil, errors.New("empty body")
		}
		return r.Body, nil
	case "base64":
		var payload []byte
		if err := json.Unmarshal(r.Body, &payload); err != nil {
			return nil, fmt.Errorf("invalid base64 body: %w", err)
		}
		return payload, nil
	default:
		return nil, fmt.Errorf("unknown body encoding %q", r.Encoding)
	}
}

// queueFileName is the parsed name of a message file:
// <available-at>-<enqueued-at>-<id>-<stale redeliveries>.json, the times
// being zero-padded Unix nanoseconds so that names sort chronologically.
type queueFileName struct {
	availableAt  int64
	enqueuedAt   int64
	id           string
	redeliveries int
}

func (n queueFileName) String() string {
	return fmt.Sprintf("%019d-%019d-%s-%d%s", n.availableAt, n.enqueuedAt, n.id, n.redeliveries, fileSuffix)
}

func parseQueueFileName(name string) (queueFileName, bool) {
	base, ok := strings.CutSuffix(name, fileSuffix)
	if !ok {
		return queueFileName{}, false
	}
	parts := strings.Split(base, "-")
	if len(parts) != 4 || len(parts[0]) != 19 || len(parts[1]) != 19 || parts[2] == "" {
		return queueFileName{}, false
	}
	availableAt, err1 := strconv.ParseInt(parts[0], 10, 64)
	enqueuedAt, err2 := strconv.ParseInt(parts[1], 10, 64)
	redeliveries, err3 := strconv.Atoi(parts[3])
	if err1 != nil || err2 != nil || err3 != nil || availableAt < 0 || enqueuedAt < 0 || redeliveries < 0 {
		return queueFileName{}, false
	}
	return queueFileName{availableAt: availableAt, enqueuedAt: enqueuedAt, id: parts[2], redeliveries: redeliveries}, true
}

// claimFileName returns the name of a message file once claimed at
// claimedAt: <queue name without suffix>~<claimed-at>.json.
func claimFileName(queueName string, claimedAt int64) string {
	return fmt.Sprintf("%s~%019d%s", strings.TrimSuffix(queueName, fileSuffix), claimedAt, fileSuffix)
}

func parseClaimFileName(name string) (queueFileName, int64, bool) {
	base, ok := strings.CutSuffix(name, fileSuffix)
	if !ok {
		return queueFileName{}, 0, false
	}
	queuePart, claimPart, ok := strings.Cut(base, "~")
	if !ok || len(claimPart) != 19 {
		return queueFileName{}, 0, false
	}
	claimedAt, err := strconv.ParseInt(claimPart, 10, 64)
	if err != nil || claimedAt < 0 {
		return queueFileName{}, 0, false
	}
	parsed, ok := parseQueueFileName(queuePart + fileSuffix)
	return parsed, claimedAt, ok
}

// Setup creates the spool directories and removes temporary files left by
// processes that died while writing. It is idempotent and is called
// automatically on first use.
func (t *FileTransport) Setup(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.setupLocked()
}

func (t *FileTransport) ensureReady() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ready {
		return nil
	}
	return t.setupLocked()
}

func (t *FileTransport) setupLocked() error {
	for _, sub := range []string{fileTempDir, fileQueueDir, fileProcessingDir} {
		if err := os.MkdirAll(filepath.Join(t.dir, sub), 0o700); err != nil {
			return fmt.Errorf("messenger: file transport setup: %w", err)
		}
	}
	t.purgeTempLocked()
	t.ready = true
	return nil
}

// purgeTempLocked removes temporary files older than fileTempMaxAge: no write
// takes that long, they belong to processes that crashed. Failures are
// ignored, the files are only garbage.
func (t *FileTransport) purgeTempLocked() {
	tmp := filepath.Join(t.dir, fileTempDir)
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return
	}
	limit := t.clock.Now().Add(-fileTempMaxAge)
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || info.IsDir() || !info.ModTime().Before(limit) {
			continue
		}
		_ = os.Remove(filepath.Join(tmp, entry.Name()))
	}
}

// notReady makes the next operation recreate the directories. It is called
// after a file system error, which may mean the spool was removed.
func (t *FileTransport) notReady() {
	t.mu.Lock()
	t.ready = false
	t.due = nil
	t.mu.Unlock()
}

// Send stores the envelope durably and returns it with its
// TransportMessageIDStamp. If Send fails after the message file was put in
// the queue (the directory fsync failed), the message may still be delivered.
func (t *FileTransport) Send(ctx context.Context, env Envelope) (Envelope, error) {
	if err := ctx.Err(); err != nil {
		return env, err
	}
	env = stripTransportStamps(env)
	payload, err := t.serializer.Encode(env)
	if err != nil {
		return env, err
	}
	delay, _ := Last[DelayStamp](env)
	id, err := t.write(payload, delay.Delay, RawMessage{})
	if err != nil {
		return env, err
	}
	return env.With(TransportMessageIDStamp{ID: id}), nil
}

// SendRaw stores a payload that could not be decoded, with the reason why.
// It implements RawSender, which lets a FileTransport used as failure
// transport keep corrupted or unknown messages for inspection: they come back
// from Get as UndecodableMessage until the consumer is able to decode them.
func (t *FileTransport) SendRaw(ctx context.Context, payload []byte, reason string) error {
	return t.SendRawMessage(ctx, RawMessage{Payload: payload, Reason: reason})
}

// SendRawMessage is SendRaw keeping the origin of the payload: the message
// comes back from Get with a SentToFailureTransportStamp naming
// raw.OriginalReceiverName, unless its decoded envelope already has one. It
// implements RawMessageSender.
func (t *FileTransport) SendRawMessage(ctx context.Context, raw RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := t.write(raw.Payload, 0, raw)
	return err
}

// write stores payload; raw carries the reason and origin of a raw payload.
func (t *FileTransport) write(payload []byte, delay time.Duration, raw RawMessage) (string, error) {
	if err := t.ensureReady(); err != nil {
		return "", err
	}
	now := t.clock.Now()
	nowNano := max(now.UnixNano(), 0)
	availableAt := saturatingAdd(nowNano, int64(max(delay, 0)))

	// A strictly increasing enqueue time keeps the messages of one process
	// in order even when the clock does not advance between two sends.
	t.mu.Lock()
	enqueuedAt := nowNano
	if enqueuedAt <= t.lastEnqueue {
		enqueuedAt = saturatingAdd(t.lastEnqueue, 1)
	}
	t.lastEnqueue = enqueuedAt
	t.mu.Unlock()

	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("messenger: file transport: generating a message id: %w", err)
	}
	id := hex.EncodeToString(random[:])

	record := fileRecord{
		ID:          id,
		EnqueuedAt:  time.Unix(0, enqueuedAt).UTC(),
		AvailableAt: time.Unix(0, availableAt).UTC(),
		Reason:      raw.Reason,

		OriginalReceiverName: raw.OriginalReceiverName,
	}
	if json.Valid(payload) {
		record.Encoding, record.Body = "json", payload
	} else {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return "", fmt.Errorf("messenger: file transport: encoding the payload: %w", err)
		}
		record.Encoding, record.Body = "base64", encoded
	}
	data, err := json.Marshal(record)
	if err != nil {
		return "", fmt.Errorf("messenger: file transport: encoding the message file: %w", err)
	}

	name := queueFileName{availableAt: availableAt, enqueuedAt: enqueuedAt, id: id}.String()
	if err := t.publish(name, data); err != nil {
		t.notReady()
		return "", fmt.Errorf("messenger: file transport: storing message: %w", err)
	}
	return id, nil
}

// publish writes data to a temporary file, makes it durable, then makes it
// visible in the queue with an atomic rename.
func (t *FileTransport) publish(name string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Join(t.dir, fileTempDir), "msg-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	queueDir := filepath.Join(t.dir, fileQueueDir)
	if err := os.Rename(tmpPath, filepath.Join(queueDir, name)); err != nil {
		os.Remove(tmpPath)
		return err
	}
	// Without this the rename itself could be lost in a crash.
	return syncDir(queueDir)
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		// Directories cannot be fsynced on Windows.
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		d.Close()
		return err
	}
	return d.Close()
}

func saturatingAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// Get claims and returns at most one available message. A message whose file
// or payload cannot be decoded is returned as an UndecodableMessage. When
// reading a claimed file fails, the error is returned and the message stays
// claimed until the visibility timeout redelivers it.
func (t *FileTransport) Get(ctx context.Context) ([]Envelope, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := t.ensureReady(); err != nil {
		return nil, err
	}
	now := max(t.clock.Now().UnixNano(), 0)
	if err := t.requeueStaleClaims(now); err != nil {
		t.notReady()
		return nil, fmt.Errorf("messenger: file transport: looking for stale claims: %w", err)
	}

	scanned := false
	for {
		name, ok, err := t.nextDue(now, &scanned)
		if err != nil {
			t.notReady()
			return nil, fmt.Errorf("messenger: file transport: listing the queue: %w", err)
		}
		if !ok {
			return nil, nil
		}
		parsed, _ := parseQueueFileName(name)
		claim := claimFileName(name, now)
		claimPath := filepath.Join(t.dir, fileProcessingDir, claim)
		err = os.Rename(filepath.Join(t.dir, fileQueueDir, name), claimPath)
		if errors.Is(err, fs.ErrNotExist) {
			// Another worker claimed it first.
			if _, statErr := os.Stat(filepath.Join(t.dir, fileProcessingDir)); statErr != nil {
				t.notReady()
				return nil, fmt.Errorf("messenger: file transport: claiming a message: %w", statErr)
			}
			continue
		}
		if err != nil {
			t.notReady()
			return nil, fmt.Errorf("messenger: file transport: claiming a message: %w", err)
		}
		data, err := os.ReadFile(claimPath)
		if err != nil {
			return nil, fmt.Errorf("messenger: file transport: reading the claimed message file %s: %w (it stays claimed and is retried after the visibility timeout)", claimPath, err)
		}
		env := t.decode(data).With(
			TransportMessageIDStamp{ID: parsed.id},
			fileClaimStamp{dir: t.dir, claim: &fileClaim{name: claim}},
		)
		if parsed.redeliveries > 0 {
			env = env.With(StaleRedeliveryStamp{Count: parsed.redeliveries})
		}
		return []Envelope{env}, nil
	}
}

// nextDue pops the next available message name, scanning the queue directory
// at most once per call to Get when the cache is empty.
func (t *FileTransport) nextDue(now int64, scanned *bool) (string, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.due) == 0 {
		if *scanned {
			return "", false, nil
		}
		*scanned = true
		entries, err := os.ReadDir(filepath.Join(t.dir, fileQueueDir))
		if err != nil {
			return "", false, err
		}
		// ReadDir sorts by name, which is availability order.
		for _, entry := range entries {
			parsed, ok := parseQueueFileName(entry.Name())
			if !ok {
				continue
			}
			if parsed.availableAt > now || len(t.due) >= fileScanBatch {
				break
			}
			t.due = append(t.due, entry.Name())
		}
		if len(t.due) == 0 {
			return "", false, nil
		}
	}
	name := t.due[0]
	t.due = t.due[1:]
	return name, true, nil
}

// requeueStaleClaims moves the claims older than the visibility timeout back
// to the queue, counting the redelivery in the file name.
func (t *FileTransport) requeueStaleClaims(now int64) error {
	processingDir := filepath.Join(t.dir, fileProcessingDir)
	entries, err := os.ReadDir(processingDir)
	if err != nil {
		return err
	}
	requeued := false
	for _, entry := range entries {
		parsed, claimedAt, ok := parseClaimFileName(entry.Name())
		if !ok || saturatingAdd(claimedAt, int64(t.visibility)) > now {
			continue
		}
		if parsed.redeliveries < math.MaxInt {
			parsed.redeliveries++
		}
		err := os.Rename(filepath.Join(processingDir, entry.Name()), filepath.Join(t.dir, fileQueueDir, parsed.String()))
		if errors.Is(err, fs.ErrNotExist) {
			// Acknowledged or requeued by someone else in the meantime.
			continue
		}
		if err != nil {
			return err
		}
		requeued = true
	}
	if requeued {
		// The requeued messages are older than what the cache holds.
		t.mu.Lock()
		t.due = nil
		t.mu.Unlock()
	}
	return nil
}

func (t *FileTransport) decode(data []byte) Envelope {
	var record fileRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return NewEnvelope(UndecodableMessage{
			Payload: data,
			Err:     &MessageDecodingFailedError{Err: fmt.Errorf("corrupted message file: %w", err)},
		})
	}
	payload, err := record.payload()
	if err != nil {
		return NewEnvelope(UndecodableMessage{
			Payload: data,
			Err:     &MessageDecodingFailedError{Err: fmt.Errorf("corrupted message file: %w", err)},
		})
	}
	env, err := t.serializer.Decode(payload)
	if err != nil {
		var decodingErr *MessageDecodingFailedError
		if !errors.As(err, &decodingErr) {
			err = &MessageDecodingFailedError{Err: err}
		}
		env = NewEnvelope(UndecodableMessage{Payload: payload, Err: err})
	} else if env.Message() == nil {
		env = NewEnvelope(UndecodableMessage{
			Payload: payload,
			Err:     &MessageDecodingFailedError{Err: errors.New("the serializer decoded an envelope without message")},
		})
	}
	// Even an undecodable message keeps its origin, so that the worker can
	// park it again under the same one.
	return withOrigin(stripTransportStamps(env), record.OriginalReceiverName)
}

// Ack deletes a message received from this transport. It returns ErrClaimLost
// when the claim expired: the message was handled, but will be delivered
// again.
func (t *FileTransport) Ack(_ context.Context, env Envelope) error {
	return t.release(env)
}

// Reject deletes a message received from this transport, like Ack. The
// worker rejects a message only after having stored its retry or failure
// copy.
func (t *FileTransport) Reject(_ context.Context, env Envelope) error {
	return t.release(env)
}

func (t *FileTransport) release(env Envelope) error {
	claim, err := t.claimOf(env)
	if err != nil {
		return err
	}
	claim.mu.Lock()
	defer claim.mu.Unlock()
	err = os.Remove(filepath.Join(t.dir, fileProcessingDir, claim.name))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrClaimLost
	}
	if err != nil {
		return fmt.Errorf("messenger: file transport: deleting message: %w", err)
	}
	return nil
}

func (t *FileTransport) claimOf(env Envelope) (*fileClaim, error) {
	stamp, ok := Last[fileClaimStamp](env)
	if !ok || stamp.dir != t.dir || stamp.claim == nil {
		return nil, fmt.Errorf("%w: the envelope was not received from this file transport", ErrMessageNotFound)
	}
	return stamp.claim, nil
}

// Keepalive refreshes the claim of a message being handled, so that it is
// not redelivered when its handling lasts longer than the visibility
// timeout: the claimed file is renamed with the current time as its claim
// time. The rename is atomic: if another worker requeues the expired claim at
// the same moment, exactly one of them succeeds. Keepalive returns
// ErrClaimLost (which wraps ErrMessageNotFound) when the claim no longer
// exists. It implements Keepaliver.
//
// An expired claim that no worker has requeued yet is still refreshed: the
// message was not delivered to anyone else.
func (t *FileTransport) Keepalive(ctx context.Context, env Envelope) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	claim, err := t.claimOf(env)
	if err != nil {
		return err
	}
	claim.mu.Lock()
	defer claim.mu.Unlock()
	parsed, claimedAt, ok := parseClaimFileName(claim.name)
	if !ok {
		return fmt.Errorf("%w: malformed claim %q", ErrMessageNotFound, claim.name)
	}
	now := max(t.clock.Now().UnixNano(), 0)
	if now <= claimedAt {
		// Nothing to push back; only check that the claim is still ours.
		if _, err := os.Stat(filepath.Join(t.dir, fileProcessingDir, claim.name)); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return ErrClaimLost
			}
			return fmt.Errorf("messenger: file transport: refreshing a claim: %w", err)
		}
		return nil
	}
	renamed := claimFileName(parsed.String(), now)
	processingDir := filepath.Join(t.dir, fileProcessingDir)
	err = os.Rename(filepath.Join(processingDir, claim.name), filepath.Join(processingDir, renamed))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrClaimLost
	}
	if err != nil {
		return fmt.Errorf("messenger: file transport: refreshing a claim: %w", err)
	}
	claim.name = renamed
	return nil
}

// MessageCount returns the number of messages available now. Delayed and
// claimed messages are not counted.
func (t *FileTransport) MessageCount(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := t.ensureReady(); err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(filepath.Join(t.dir, fileQueueDir))
	if err != nil {
		t.notReady()
		return 0, fmt.Errorf("messenger: file transport: listing the queue: %w", err)
	}
	now := max(t.clock.Now().UnixNano(), 0)
	count := 0
	for _, entry := range entries {
		parsed, ok := parseQueueFileName(entry.Name())
		if !ok {
			continue
		}
		if parsed.availableAt > now {
			break
		}
		count++
	}
	return count, nil
}
