package httpfoundation

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/gob"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// SessionHandler stores the serialized session data.
// Symfony: \SessionHandlerInterface.
type SessionHandler interface {
	// Read returns the data stored for id, or nil when there is none or it
	// has expired.
	Read(ctx context.Context, id string) ([]byte, error)
	// Write stores data for id; it expires after lifetime without a write.
	Write(ctx context.Context, id string, data []byte, lifetime time.Duration) error
	// Destroy deletes the data stored for id. Destroying an unknown id is
	// not an error.
	Destroy(ctx context.Context, id string) error
}

var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{32,128}$`)

// ValidSessionID reports whether id has the shape of an identifier generated
// by this package. Handlers use it to refuse anything else — in particular a
// crafted id must never be turned into a file path.
func ValidSessionID(id string) bool { return sessionIDPattern.MatchString(id) }

func newSessionID() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("cannot generate a session id: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

var registerSessionTypes sync.Once

// RegisterSessionType makes a custom type storable in the session. Sessions
// are serialized with encoding/gob: strings, numbers, booleans, their
// slices, time.Time, map[string]any, map[string]string and []any work out of
// the box; any other concrete type must be registered once at start-up.
func RegisterSessionType(value any) { gob.Register(value) }

type sessionData struct {
	Attributes map[string]any
	Flashes    map[string][]string
}

// Session is the server-side session of one request.
// Symfony: SessionInterface.
//
// It is lazy: nothing is read from the handler, and no cookie is sent, until
// the session is first read or written. It is safe for concurrent use within
// the request. Two concurrent requests of the same visitor each work on
// their own copy and the last one saved wins.
type Session struct {
	mu       sync.Mutex
	ctx      context.Context
	handler  SessionHandler
	name     string
	lifetime time.Duration

	id       string
	started  bool
	existed  bool // data was found in the handler for the cookie id
	dirty    bool
	data     sessionData
	obsolete []string // ids to destroy on save, after Migrate/Invalidate
	startErr error
}

// NewSession creates the session for a request. id is the value of the
// session cookie, or "" when the visitor has none. lifetime is how long an
// idle session is kept.
func NewSession(ctx context.Context, handler SessionHandler, name, id string, lifetime time.Duration) *Session {
	return &Session{ctx: ctx, handler: handler, name: name, id: id, lifetime: lifetime}
}

// start loads the session. The caller holds the mutex.
func (s *Session) start() {
	if s.started {
		return
	}
	s.started = true
	s.data = sessionData{Attributes: map[string]any{}, Flashes: map[string][]string{}}
	registerSessionTypes.Do(func() {
		gob.Register(time.Time{})
		gob.Register(map[string]any{})
		gob.Register(map[string]string{})
		gob.Register([]any{})
	})

	if ValidSessionID(s.id) {
		raw, err := s.handler.Read(s.ctx, s.id)
		if err != nil {
			s.startErr = fmt.Errorf("cannot read the session: %w", err)
		} else if raw != nil {
			var data sessionData
			if err := gob.NewDecoder(bytes.NewReader(raw)).Decode(&data); err != nil {
				// A corrupted or incompatible payload must not lock the
				// visitor out: start over with an empty session.
				s.startErr = fmt.Errorf("cannot decode the session, starting an empty one: %w", err)
			} else {
				if data.Attributes != nil {
					s.data.Attributes = data.Attributes
				}
				if data.Flashes != nil {
					s.data.Flashes = data.Flashes
				}
				s.existed = true
				return
			}
		}
	}
	// Unknown, expired or malformed id: never adopt an identifier chosen by
	// the client (session fixation), generate a fresh one.
	id, err := newSessionID()
	if err != nil {
		s.startErr = err
		return
	}
	s.id = id
}

// ID returns the session identifier, starting the session if needed.
func (s *Session) ID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	return s.id
}

// Name returns the name of the session cookie.
func (s *Session) Name() string { return s.name }

// IsStarted reports whether the session was read or written during this
// request.
func (s *Session) IsStarted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

// Get returns the attribute stored under key, or nil.
func (s *Session) Get(key string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	return s.data.Attributes[key]
}

// GetString returns the attribute stored under key when it is a string.
func (s *Session) GetString(key string) string {
	v, _ := s.Get(key).(string)
	return v
}

// Has reports whether an attribute is stored under key.
func (s *Session) Has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	_, ok := s.data.Attributes[key]
	return ok
}

// Set stores an attribute. See [RegisterSessionType] for the storable types.
func (s *Session) Set(key string, value any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	s.data.Attributes[key] = value
	s.dirty = true
}

// Remove deletes an attribute and returns its previous value.
func (s *Session) Remove(key string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	v, ok := s.data.Attributes[key]
	if ok {
		delete(s.data.Attributes, key)
		s.dirty = true
	}
	return v
}

// All returns a copy of the attributes.
func (s *Session) All() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	out := make(map[string]any, len(s.data.Attributes))
	for k, v := range s.data.Attributes {
		out[k] = v
	}
	return out
}

// Clear deletes every attribute. Flash messages are kept.
func (s *Session) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	if len(s.data.Attributes) > 0 {
		s.data.Attributes = map[string]any{}
		s.dirty = true
	}
}

// Migrate gives the session a new identifier, keeping its content. Call it
// whenever the privilege level changes (login) to defeat session fixation.
// With destroy, the data stored under the old identifier is deleted.
// Symfony: Session::migrate().
func (s *Session) Migrate(destroy bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	id, err := newSessionID()
	if err != nil {
		return err
	}
	if s.existed && destroy {
		s.obsolete = append(s.obsolete, s.id)
	}
	s.id = id
	s.existed = false
	s.dirty = true
	return nil
}

// Invalidate empties the session and gives it a new identifier; the old data
// is destroyed. Call it on logout. Symfony: Session::invalidate().
func (s *Session) Invalidate() error {
	s.mu.Lock()
	s.start()
	s.data = sessionData{Attributes: map[string]any{}, Flashes: map[string][]string{}}
	s.mu.Unlock()
	return s.Migrate(true)
}

// AddFlash stores a flash message: a message kept until it is next read,
// typically on the page shown after a redirect.
// Symfony: $session->getFlashBag()->add().
func (s *Session) AddFlash(kind, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	s.data.Flashes[kind] = append(s.data.Flashes[kind], message)
	s.dirty = true
}

// Flashes returns and removes the flash messages of one kind.
// Symfony: FlashBag::get().
func (s *Session) Flashes(kind string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	messages := s.data.Flashes[kind]
	if len(messages) > 0 {
		delete(s.data.Flashes, kind)
		s.dirty = true
	}
	return messages
}

// AllFlashes returns and removes every flash message, by kind.
// Symfony: FlashBag::all().
func (s *Session) AllFlashes() map[string][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	messages := s.data.Flashes
	if len(messages) > 0 {
		s.data.Flashes = map[string][]string{}
		s.dirty = true
	}
	return messages
}

// PeekFlashes returns the flash messages of one kind without removing them.
func (s *Session) PeekFlashes(kind string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	return append([]string(nil), s.data.Flashes[kind]...)
}

// IsEmpty reports whether the session holds neither attributes nor flashes.
func (s *Session) IsEmpty() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.started || (len(s.data.Attributes) == 0 && len(s.data.Flashes) == 0)
}

// Save persists the session. It reports whether the session cookie must be
// sent to the client, and any error met while loading or storing the data.
//
// A session that was never started, or that was started but is new and
// empty, is not stored: reading a session does not create one.
func (s *Session) Save() (sendCookie bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started {
		return false, nil
	}
	err = s.startErr
	for _, id := range s.obsolete {
		if derr := s.handler.Destroy(s.ctx, id); derr != nil {
			err = errors.Join(err, fmt.Errorf("cannot destroy the previous session: %w", derr))
		}
	}
	s.obsolete = nil

	empty := len(s.data.Attributes) == 0 && len(s.data.Flashes) == 0
	if empty && !s.existed {
		// Nothing to keep. If the id was just rotated (logout), the cookie
		// still has to be replaced so the old one is forgotten.
		return s.dirty, err
	}
	var buf bytes.Buffer
	if eerr := gob.NewEncoder(&buf).Encode(s.data); eerr != nil {
		return false, errors.Join(err, fmt.Errorf("cannot encode the session (register custom types with RegisterSessionType): %w", eerr))
	}
	if werr := s.handler.Write(s.ctx, s.id, buf.Bytes(), s.lifetime); werr != nil {
		return false, errors.Join(err, fmt.Errorf("cannot write the session: %w", werr))
	}
	s.existed = true
	s.dirty = false
	return true, err
}

// --- Handlers -----------------------------------------------------------

// MemorySessionHandler keeps sessions in the memory of the process. They are
// lost on restart and not shared between instances: use it for tests and
// single-process development. Symfony: MockArraySessionStorage.
type MemorySessionHandler struct {
	mu      sync.Mutex
	entries map[string]memorySession
	now     func() time.Time
}

type memorySession struct {
	data    []byte
	expires time.Time
}

// NewMemorySessionHandler returns an empty in-memory handler.
func NewMemorySessionHandler() *MemorySessionHandler {
	return &MemorySessionHandler{entries: map[string]memorySession{}, now: time.Now}
}

// Read implements SessionHandler.
func (h *MemorySessionHandler) Read(_ context.Context, id string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	entry, ok := h.entries[id]
	if !ok {
		return nil, nil
	}
	if !entry.expires.IsZero() && h.now().After(entry.expires) {
		delete(h.entries, id)
		return nil, nil
	}
	return entry.data, nil
}

// Write implements SessionHandler.
func (h *MemorySessionHandler) Write(_ context.Context, id string, data []byte, lifetime time.Duration) error {
	if !ValidSessionID(id) {
		return fmt.Errorf("invalid session id")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	// Opportunistic purge so abandoned sessions do not accumulate forever.
	if len(h.entries)%64 == 0 {
		for key, entry := range h.entries {
			if !entry.expires.IsZero() && now.After(entry.expires) {
				delete(h.entries, key)
			}
		}
	}
	entry := memorySession{data: append([]byte(nil), data...)}
	if lifetime > 0 {
		entry.expires = now.Add(lifetime)
	}
	h.entries[id] = entry
	return nil
}

// Destroy implements SessionHandler.
func (h *MemorySessionHandler) Destroy(_ context.Context, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.entries, id)
	return nil
}

// Len returns the number of stored sessions, for tests.
func (h *MemorySessionHandler) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.entries)
}

// FileSessionHandler stores each session in a file of a directory, like
// PHP's native handler. It survives restarts and is shared by the processes
// of one host. Symfony: NativeFileSessionHandler.
type FileSessionHandler struct {
	dir string
	now func() time.Time
}

// NewFileSessionHandler returns a handler storing sessions under dir, which
// is created on first write with permissions restricted to the owner.
func NewFileSessionHandler(dir string) *FileSessionHandler {
	return &FileSessionHandler{dir: dir, now: time.Now}
}

func (h *FileSessionHandler) path(id string) (string, error) {
	if !ValidSessionID(id) {
		return "", errors.New("invalid session id")
	}
	return filepath.Join(h.dir, "sess_"+id), nil
}

// Read implements SessionHandler. The first 8 bytes of a file hold its
// expiry time.
func (h *FileSessionHandler) Read(_ context.Context, id string) ([]byte, error) {
	path, err := h.path(id)
	if err != nil {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	expires, data, ok := splitExpiry(raw)
	if !ok {
		return nil, nil
	}
	if !expires.IsZero() && h.now().After(expires) {
		_ = os.Remove(path)
		return nil, nil
	}
	return data, nil
}

// Write implements SessionHandler. The file is written atomically so a
// concurrent reader never sees a partial session.
func (h *FileSessionHandler) Write(_ context.Context, id string, data []byte, lifetime time.Duration) error {
	path, err := h.path(id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return err
	}
	var expires time.Time
	if lifetime > 0 {
		expires = h.now().Add(lifetime)
	}
	tmp, err := os.CreateTemp(h.dir, "tmp_*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(joinExpiry(expires, data))
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
		return werr
	}
	return nil
}

// Destroy implements SessionHandler.
func (h *FileSessionHandler) Destroy(_ context.Context, id string) error {
	path, err := h.path(id)
	if err != nil {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// GC deletes the expired session files and returns how many were removed.
// Run it periodically (the framework does on start-up).
func (h *FileSessionHandler) GC() (int, error) {
	entries, err := os.ReadDir(h.dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	removed := 0
	now := h.now()
	for _, entry := range entries {
		if entry.IsDir() || len(entry.Name()) < 5 || entry.Name()[:5] != "sess_" {
			continue
		}
		path := filepath.Join(h.dir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		expires, _, ok := splitExpiry(raw)
		if !ok || (!expires.IsZero() && now.After(expires)) {
			if os.Remove(path) == nil {
				removed++
			}
		}
	}
	return removed, nil
}

func joinExpiry(expires time.Time, data []byte) []byte {
	var unix int64
	if !expires.IsZero() {
		unix = expires.Unix()
	}
	out := make([]byte, 8, 8+len(data))
	for i := 0; i < 8; i++ {
		out[i] = byte(unix >> (56 - 8*i))
	}
	return append(out, data...)
}

func splitExpiry(raw []byte) (time.Time, []byte, bool) {
	if len(raw) < 8 {
		return time.Time{}, nil, false
	}
	var unix int64
	for i := 0; i < 8; i++ {
		unix = unix<<8 | int64(raw[i])
	}
	if unix == 0 {
		return time.Time{}, raw[8:], true
	}
	return time.Unix(unix, 0), raw[8:], true
}
