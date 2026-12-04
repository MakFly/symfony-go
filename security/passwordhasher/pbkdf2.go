package passwordhasher

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

const (
	// DefaultIterations is the default cost of [PBKDF2]: the iteration count
	// recommended by OWASP for PBKDF2-HMAC-SHA256.
	DefaultIterations = 600_000
	// MinIterations is the lowest cost [WithIterations] accepts.
	MinIterations = 100_000
	// MaxIterations is the highest cost accepted, both when configuring a
	// hasher and when reading a stored hash: a hash announcing more
	// iterations is treated as malformed instead of being computed.
	MaxIterations = 10_000_000

	pbkdf2Prefix    = "$pbkdf2-sha256$"
	pbkdf2SaltLen   = 16
	pbkdf2KeyLen    = 32
	pbkdf2MinSalt   = 8
	pbkdf2MaxSalt   = 64
	pbkdf2MinKey    = 16
	pbkdf2MaxKey    = 64
	pbkdf2MaxEncLen = 256
)

// The PHC string format uses standard base64 without padding. Strict decoding
// rejects non-canonical encodings, so a stored hash has a single valid
// spelling.
var phcBase64 = base64.RawStdEncoding.Strict()

// Option configures a [PBKDF2] hasher.
type Option func(*pbkdf2Options)

type pbkdf2Options struct {
	iterations int
	insecure   bool
}

// WithIterations sets the cost: the number of PBKDF2 iterations used for new
// hashes. n must be between [MinIterations] and [MaxIterations]; the
// constructors refuse anything else. The default is [DefaultIterations].
func WithIterations(n int) Option {
	return func(o *pbkdf2Options) { o.iterations, o.insecure = n, false }
}

// WithInsecureIterations sets the cost without the [MinIterations] floor, so
// that test suites can hash quickly. It is FOR TESTS ONLY: hashes produced
// with a low cost are cheap to brute-force. n must be between 1 and
// [MaxIterations].
func WithInsecureIterations(n int) Option {
	return func(o *pbkdf2Options) { o.iterations, o.insecure = n, true }
}

// PBKDF2 is the default password hasher: PBKDF2-HMAC-SHA256 with a random
// 16-byte salt and a 32-byte key. It stands in for Symfony's "auto" hasher.
//
// Hashes are self-describing strings in the PHC format,
//
//	$pbkdf2-sha256$i=600000$<salt>$<key>
//
// where salt and key are standard base64 without padding. Verification uses
// the parameters stored in the hash, so raising the cost never invalidates
// existing passwords; [PBKDF2.NeedsRehash] reports the ones to upgrade.
//
// Two properties are inherited from HMAC, which PBKDF2 keys with the
// password, and are shared by every standard PBKDF2 implementation: trailing
// NUL bytes are not significant ("pw" and "pw\x00" are the same password),
// and a password longer than 64 bytes is equivalent to its raw SHA-256
// digest. Neither helps guessing a password; reject NUL bytes at validation
// time if they matter to the application.
//
// The zero value is a ready to use hasher with [DefaultIterations].
type PBKDF2 struct {
	iterations int
}

// NewPBKDF2 returns a PBKDF2 hasher. It panics when an option is invalid —
// see [WithIterations] — because a misconfigured password hasher must not
// start. Use [NewPBKDF2Checked] when the options come from user-supplied
// configuration and an error is preferable.
func NewPBKDF2(opts ...Option) *PBKDF2 {
	hasher, err := NewPBKDF2Checked(opts...)
	if err != nil {
		panic(err)
	}
	return hasher
}

// NewPBKDF2Checked is [NewPBKDF2] returning an error matching
// [ErrInvalidCost] instead of panicking.
func NewPBKDF2Checked(opts ...Option) (*PBKDF2, error) {
	options := pbkdf2Options{iterations: DefaultIterations}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	switch {
	case options.iterations > MaxIterations:
		return nil, fmt.Errorf("%w: %d PBKDF2 iterations is above the maximum of %d", ErrInvalidCost, options.iterations, MaxIterations)
	case options.insecure && options.iterations < 1:
		return nil, fmt.Errorf("%w: %d PBKDF2 iterations, need at least 1", ErrInvalidCost, options.iterations)
	case !options.insecure && options.iterations < MinIterations:
		return nil, fmt.Errorf("%w: %d PBKDF2 iterations is below the minimum of %d (tests may use WithInsecureIterations)", ErrInvalidCost, options.iterations, MinIterations)
	}
	return &PBKDF2{iterations: options.iterations}, nil
}

// Iterations returns the cost used for new hashes.
func (p *PBKDF2) Iterations() int {
	if p == nil || p.iterations == 0 {
		return DefaultIterations
	}
	return p.iterations
}

// Hash implements [Hasher]. It returns [ErrPasswordTooLong] for passwords
// longer than [MaxPasswordLength].
func (p *PBKDF2) Hash(plainPassword string) (string, error) {
	if len(plainPassword) > MaxPasswordLength {
		return "", ErrPasswordTooLong
	}
	salt := make([]byte, pbkdf2SaltLen)
	// crypto/rand.Read never fails: it aborts the program if the system
	// source of randomness is unavailable.
	rand.Read(salt)
	iterations := p.Iterations()
	key, err := pbkdf2.Key(sha256.New, plainPassword, salt, iterations, pbkdf2KeyLen)
	if err != nil {
		return "", fmt.Errorf("passwordhasher: deriving key: %w", err)
	}
	return pbkdf2Prefix + "i=" + strconv.Itoa(iterations) +
		"$" + phcBase64.EncodeToString(salt) +
		"$" + phcBase64.EncodeToString(key), nil
}

// Verify implements [Hasher]. It returns false for an empty password, a
// password longer than [MaxPasswordLength], a malformed hash or a hash
// announcing more than [MaxIterations] iterations.
func (p *PBKDF2) Verify(hashedPassword, plainPassword string) bool {
	if plainPassword == "" || len(plainPassword) > MaxPasswordLength {
		return false
	}
	parsed, ok := parsePBKDF2(hashedPassword)
	if !ok {
		return false
	}
	key, err := pbkdf2.Key(sha256.New, plainPassword, parsed.salt, parsed.iterations, len(parsed.key))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(key, parsed.key) == 1
}

// NeedsRehash implements [Hasher]. It returns true when the hash is not a
// valid PBKDF2-SHA256 hash, when it was computed with fewer iterations than
// this hasher is configured with, or when its salt or key is not of the size
// this hasher produces.
func (p *PBKDF2) NeedsRehash(hashedPassword string) bool {
	parsed, ok := parsePBKDF2(hashedPassword)
	if !ok {
		return true
	}
	return parsed.iterations < p.Iterations() ||
		len(parsed.salt) < pbkdf2SaltLen ||
		len(parsed.key) != pbkdf2KeyLen
}

// Recognizes implements [FormatRecognizer]: it reports whether hashedPassword
// claims to be a PBKDF2-SHA256 hash, even a malformed or outdated one.
func (p *PBKDF2) Recognizes(hashedPassword string) bool {
	return strings.HasPrefix(hashedPassword, pbkdf2Prefix)
}

// DummyVerify implements [DummyVerifier]: it derives a key at the configured
// cost and throws it away, taking the same shortcuts as Verify for passwords
// that can never match.
func (p *PBKDF2) DummyVerify(plainPassword string) {
	if plainPassword == "" || len(plainPassword) > MaxPasswordLength {
		return
	}
	var salt [pbkdf2SaltLen]byte
	var expected [pbkdf2KeyLen]byte
	key, err := pbkdf2.Key(sha256.New, plainPassword, salt[:], p.Iterations(), pbkdf2KeyLen)
	if err != nil {
		return
	}
	subtle.ConstantTimeCompare(key, expected[:])
}

type pbkdf2Hash struct {
	iterations int
	salt       []byte
	key        []byte
}

// parsePBKDF2 decodes "$pbkdf2-sha256$i=<n>$<salt>$<key>". It accepts a
// single spelling of each hash and bounds every parameter before any
// expensive work happens.
func parsePBKDF2(encoded string) (pbkdf2Hash, bool) {
	// encoding/base64 skips CR and LF even in strict mode: refuse them here,
	// or a hash would have several valid spellings.
	if len(encoded) > pbkdf2MaxEncLen || strings.ContainsAny(encoded, "\r\n") {
		return pbkdf2Hash{}, false
	}
	rest, ok := strings.CutPrefix(encoded, pbkdf2Prefix)
	if !ok {
		return pbkdf2Hash{}, false
	}
	parts := strings.Split(rest, "$")
	if len(parts) != 3 {
		return pbkdf2Hash{}, false
	}

	digits, ok := strings.CutPrefix(parts[0], "i=")
	if !ok || len(digits) == 0 || len(digits) > len(strconv.Itoa(MaxIterations)) || digits[0] == '0' {
		return pbkdf2Hash{}, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return pbkdf2Hash{}, false
		}
	}
	iterations, err := strconv.Atoi(digits)
	if err != nil || iterations < 1 || iterations > MaxIterations {
		return pbkdf2Hash{}, false
	}

	salt, err := phcBase64.DecodeString(parts[1])
	if err != nil || len(salt) < pbkdf2MinSalt || len(salt) > pbkdf2MaxSalt {
		return pbkdf2Hash{}, false
	}
	key, err := phcBase64.DecodeString(parts[2])
	if err != nil || len(key) < pbkdf2MinKey || len(key) > pbkdf2MaxKey {
		return pbkdf2Hash{}, false
	}
	return pbkdf2Hash{iterations: iterations, salt: salt, key: key}, true
}
