package passwordhasher

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
)

// MaxPasswordLength is the longest password, in bytes, that hashers accept
// (Symfony: PasswordHasherInterface::MAX_PASSWORD_LENGTH). Longer passwords
// are refused when hashing and never verify, which bounds the work an
// attacker can trigger with one request.
const MaxPasswordLength = 4096

var (
	// ErrPasswordTooLong is returned by Hash for passwords longer than
	// [MaxPasswordLength] (Symfony: InvalidPasswordException).
	ErrPasswordTooLong = errors.New("passwordhasher: password is too long")
	// ErrInvalidCost is returned when a hasher is configured with a cost
	// outside of the accepted range.
	ErrInvalidCost = errors.New("passwordhasher: invalid cost")
	// ErrNoHasher is returned by a [MigratingHasher] that has no hasher to
	// hash with.
	ErrNoHasher = errors.New("passwordhasher: no hasher configured")
)

// Hasher hashes and verifies passwords (Symfony: PasswordHasherInterface).
//
// Implementations must be safe for concurrent use.
type Hasher interface {
	// Hash returns a self-describing hash of plainPassword, salt included.
	Hash(plainPassword string) (string, error)
	// Verify reports whether plainPassword matches hashedPassword. It returns
	// false, and never panics, for malformed hashes.
	Verify(hashedPassword, plainPassword string) bool
	// NeedsRehash reports whether hashedPassword should be replaced by a
	// fresh hash at the next successful login: outdated cost or another
	// algorithm.
	NeedsRehash(hashedPassword string) bool
}

// FormatRecognizer is optionally implemented by a [Hasher] able to tell, from
// the hash alone, whether it produced it. [MigratingHasher] uses it to hand a
// hash only to the hashers it belongs to.
type FormatRecognizer interface {
	// Recognizes reports whether hashedPassword is in the format of this
	// hasher, whatever its cost.
	Recognizes(hashedPassword string) bool
}

// DummyVerifier is optionally implemented by a [Hasher] to give [DummyVerify]
// an operation that costs exactly what a real verification costs.
type DummyVerifier interface {
	// DummyVerify spends the time of a failed Verify of plainPassword.
	DummyVerify(plainPassword string)
}

// DummyVerify spends about as much time as h.Verify would on an up-to-date
// hash, and discards the result. Call it when the user does not exist, so that
// the response time does not reveal which identifiers are registered:
//
//	user, err := provider.LoadUserByIdentifier(ctx, identifier)
//	if err != nil {
//		passwordhasher.DummyVerify(hasher, plainPassword)
//		return security.NewBadCredentialsError()
//	}
//
// Hashers implementing [DummyVerifier] — every hasher of this package — are
// asked directly. For any other hasher the password is hashed and the hash
// thrown away, which costs one key derivation at the current cost, like a
// verification.
//
// The equalisation is only as good as the stored hashes are up to date: a
// user whose hash still uses an older, cheaper cost or a legacy algorithm
// verifies faster than the dummy until that hash is upgraded. A nil hasher is
// a no-op.
func DummyVerify(h Hasher, plainPassword string) {
	if h == nil {
		return
	}
	if dummy, ok := h.(DummyVerifier); ok {
		dummy.DummyVerify(plainPassword)
		return
	}
	_, _ = h.Hash(plainPassword)
}

// PlaintextHasher does not hash anything: the "hash" is the password itself
// (Symfony: PlaintextPasswordHasher).
//
// It is UNSAFE and exists for tests only, where real hashing would be slow.
// Never use it for stored passwords, not even as a legacy hasher of a
// [MigratingHasher]: whoever reads the database then holds every password.
type PlaintextHasher struct{}

// Hash implements [Hasher]. It returns the password unchanged.
func (PlaintextHasher) Hash(plainPassword string) (string, error) {
	if len(plainPassword) > MaxPasswordLength {
		return "", ErrPasswordTooLong
	}
	return plainPassword, nil
}

// Verify implements [Hasher]. Empty passwords never verify, so that an
// account stored without password cannot be opened with an empty one.
func (PlaintextHasher) Verify(hashedPassword, plainPassword string) bool {
	if plainPassword == "" || len(plainPassword) > MaxPasswordLength {
		return false
	}
	// Comparing digests keeps the comparison constant-time without revealing
	// the length of the stored value.
	stored := sha256.Sum256([]byte(hashedPassword))
	given := sha256.Sum256([]byte(plainPassword))
	return subtle.ConstantTimeCompare(stored[:], given[:]) == 1
}

// NeedsRehash implements [Hasher]. It always returns false.
func (PlaintextHasher) NeedsRehash(string) bool { return false }

// DummyVerify implements [DummyVerifier].
func (PlaintextHasher) DummyVerify(plainPassword string) {
	PlaintextHasher{}.Verify("", plainPassword)
}
