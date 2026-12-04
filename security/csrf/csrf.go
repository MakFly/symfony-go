package csrf

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"sync"
)

// TokenLength is the length in characters of every token returned by
// [Manager.Token] and [Manager.Refresh]: the unpadded URL-safe base64 of a
// 32-byte pad followed by the 32-byte masked secret.
const TokenLength = 86

// secretLength is the size in bytes of a stored secret: 256 bits.
const secretLength = 32

// Strict decoding rejects non-canonical encodings: a token has exactly one
// valid spelling.
var tokenEncoding = base64.RawURLEncoding.Strict()

// Storage persists the secret of each token id for one client
// (Symfony: TokenStorageInterface). The framework backs it with the HTTP
// session; [MemoryStorage] is provided for tests.
//
// A Storage must be scoped to a single client: sharing one between users
// would let them forge each other's tokens. Values are opaque strings chosen
// by the [Manager].
type Storage interface {
	// Get returns the value stored under id, and whether there is one.
	Get(id string) (string, bool)
	// Set stores value under id, replacing any previous value.
	Set(id string, value string)
	// Remove deletes the value stored under id, if any.
	Remove(id string)
}

// ClearableStorage is optionally implemented by a [Storage] able to drop all
// its tokens at once, typically on login and logout
// (Symfony: ClearableTokenStorageInterface).
type ClearableStorage interface {
	Storage
	// Clear removes every stored value.
	Clear()
}

// Manager generates and validates CSRF tokens
// (Symfony: CsrfTokenManagerInterface).
//
// A Manager is safe for concurrent use, and serializes its own accesses to
// the storage. That guarantee stops at the Manager: when each request builds
// its own Manager over a storage shared by the requests of one session, two
// concurrent first calls to Token for the same id may each create a secret,
// and the tokens of the one stored first stop validating. Making that atomic
// is the job of the storage (session locking).
//
// A Manager without storage — the zero value, or NewManager(nil) — fails
// closed: it returns empty tokens and validates nothing.
type Manager struct {
	// mu makes "read the secret or create it" atomic for the goroutines
	// sharing this Manager.
	mu      sync.Mutex
	storage Storage
}

// NewManager returns a manager keeping its secrets in storage.
func NewManager(storage Storage) *Manager {
	return &Manager{storage: storage}
}

// Token returns a token for id, creating and storing the underlying secret on
// first use (Symfony: CsrfTokenManager::getToken).
//
// The secret is masked with a new random pad on every call: two calls return
// different strings that are both valid until the secret is refreshed or
// removed. The result is [TokenLength] characters of unpadded URL-safe
// base64.
//
// A value stored under id that was not written by a Manager is replaced by a
// new secret.
func (m *Manager) Token(id string) string {
	if m == nil || m.storage == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if stored, ok := m.storage.Get(id); ok {
		if secret, ok := decodeSecret(stored); ok {
			return mask(secret)
		}
		// The stored value is not one of ours: replace it rather than hand
		// out a token that could never be validated.
	}
	return m.generate(id)
}

// Refresh replaces the secret of id and returns a token for the new one
// (Symfony: CsrfTokenManager::refreshToken). Tokens issued before are no
// longer valid.
func (m *Manager) Refresh(id string) string {
	if m == nil || m.storage == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.generate(id)
}

// Remove deletes the secret of id (Symfony: CsrfTokenManager::removeToken).
// Tokens issued for it are no longer valid.
func (m *Manager) Remove(id string) {
	if m == nil || m.storage == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.storage.Remove(id)
}

// IsTokenValid reports whether value is a token issued for id and still
// valid (Symfony: CsrfTokenManager::isTokenValid).
//
// It returns false when no secret is stored for id, and for any value that is
// not exactly a token produced by [Manager.Token] or [Manager.Refresh]:
// empty, truncated, padded, of another alphabet... The comparison with the
// secret runs in constant time. Validating does not consume the token.
func (m *Manager) IsTokenValid(id, value string) bool {
	if m == nil || m.storage == nil {
		return false
	}
	given, ok := unmask(value)
	if !ok {
		return false
	}
	m.mu.Lock()
	stored, ok := m.storage.Get(id)
	m.mu.Unlock()
	if !ok {
		return false
	}
	secret, ok := decodeSecret(stored)
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare(given, secret) == 1
}

// generate stores a new secret for id and returns a token for it. The caller
// holds m.mu.
func (m *Manager) generate(id string) string {
	secret := make([]byte, secretLength)
	// crypto/rand.Read never fails: it aborts the program if the system
	// source of randomness is unavailable.
	rand.Read(secret)
	m.storage.Set(id, tokenEncoding.EncodeToString(secret))
	return mask(secret)
}

func decodeSecret(stored string) ([]byte, bool) {
	if len(stored) != tokenEncoding.EncodedLen(secretLength) {
		return nil, false
	}
	secret, err := tokenEncoding.DecodeString(stored)
	if err != nil || len(secret) != secretLength {
		return nil, false
	}
	return secret, true
}

// mask returns base64url(pad || secret XOR pad) with a fresh random pad.
func mask(secret []byte) string {
	buf := make([]byte, 2*secretLength)
	pad, masked := buf[:secretLength], buf[secretLength:]
	rand.Read(pad)
	subtle.XORBytes(masked, secret, pad)
	return tokenEncoding.EncodeToString(buf)
}

// unmask reverses mask. It reports false for anything that is not a
// well-formed token.
func unmask(token string) ([]byte, bool) {
	if len(token) != TokenLength {
		return nil, false
	}
	buf, err := tokenEncoding.DecodeString(token)
	// The decoder skips CR and LF even in strict mode. Together with the
	// length check above, requiring the full decoded size rejects them.
	if err != nil || len(buf) != 2*secretLength {
		return nil, false
	}
	secret := make([]byte, secretLength)
	subtle.XORBytes(secret, buf[secretLength:], buf[:secretLength])
	return secret, true
}

// MemoryStorage is a [Storage] kept in memory, for tests and for programs
// serving a single client. It is safe for concurrent use and its zero value
// is ready to use.
type MemoryStorage struct {
	mu     sync.RWMutex
	values map[string]string
}

// NewMemoryStorage returns an empty in-memory storage.
func NewMemoryStorage() *MemoryStorage {
	return &MemoryStorage{}
}

// Get implements [Storage].
func (s *MemoryStorage) Get(id string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	value, ok := s.values[id]
	return value, ok
}

// Set implements [Storage].
func (s *MemoryStorage) Set(id string, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = make(map[string]string)
	}
	s.values[id] = value
}

// Remove implements [Storage].
func (s *MemoryStorage) Remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.values, id)
}

// Clear implements [ClearableStorage].
func (s *MemoryStorage) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.values)
}
