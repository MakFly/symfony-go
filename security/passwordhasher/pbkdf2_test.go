package passwordhasher_test

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/security/passwordhasher"
)

var (
	_ passwordhasher.Hasher           = (*passwordhasher.PBKDF2)(nil)
	_ passwordhasher.FormatRecognizer = (*passwordhasher.PBKDF2)(nil)
	_ passwordhasher.DummyVerifier    = (*passwordhasher.PBKDF2)(nil)
)

const (
	// testCost keeps the suite fast; production code cannot go that low
	// without the explicit insecure option.
	testCost = 1000

	// knownPassword and knownHash were computed independently with Python's
	// hashlib.pbkdf2_hmac('sha256', b'correct horse', bytes(range(16)), 1000, 32).
	knownPassword = "correct horse"
	knownSalt     = "AAECAwQFBgcICQoLDA0ODw"
	knownKey      = "yRTMTwbMbo9G0VfjobWqerzuuxe7BETNTErBbKKumGQ"
	knownHash     = "$pbkdf2-sha256$i=1000$" + knownSalt + "$" + knownKey
)

func testHasher(t *testing.T) *passwordhasher.PBKDF2 {
	t.Helper()
	return passwordhasher.NewPBKDF2(passwordhasher.WithInsecureIterations(testCost))
}

func TestPBKDF2HashFormat(t *testing.T) {
	hasher := testHasher(t)

	hash, err := hasher.Hash("s3cret")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 5 || parts[0] != "" || parts[1] != "pbkdf2-sha256" || parts[2] != "i=1000" {
		t.Fatalf("hash %q is not $pbkdf2-sha256$i=1000$<salt>$<key>", hash)
	}
	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[3])
	if err != nil || len(salt) != 16 {
		t.Errorf("salt: %d bytes, err %v; want 16 bytes of unpadded base64", len(salt), err)
	}
	key, err := base64.RawStdEncoding.Strict().DecodeString(parts[4])
	if err != nil || len(key) != 32 {
		t.Errorf("key: %d bytes, err %v; want 32 bytes of unpadded base64", len(key), err)
	}
	if strings.Contains(hash, "s3cret") {
		t.Error("hash contains the plain password")
	}

	if !hasher.Verify(hash, "s3cret") {
		t.Error("Verify rejects the password that was hashed")
	}
	if hasher.NeedsRehash(hash) {
		t.Error("a fresh hash needs a rehash")
	}

	// Salts are random: hashing twice never gives the same hash.
	seen := map[string]bool{hash: true}
	for range 20 {
		again, err := hasher.Hash("s3cret")
		if err != nil {
			t.Fatalf("Hash: %v", err)
		}
		if seen[again] {
			t.Fatalf("two hashes of the same password are identical: %q", again)
		}
		seen[again] = true
	}
}

func TestPBKDF2KnownVectors(t *testing.T) {
	// The second vector is the SHA-256 variant of RFC 6070's long test case.
	rfcSalt := base64.RawStdEncoding.EncodeToString([]byte("saltSALTsaltSALTsaltSALTsaltSALTsalt"))
	rfcHash := "$pbkdf2-sha256$i=4096$" + rfcSalt + "$NIyJ28vTKy8y2BS4EW6EzysXNH68GAAYHE4qH7jdU+HGNVGMfaxH6Q"

	tests := []struct {
		name     string
		hash     string
		password string
		want     bool
	}{
		{"reference vector", knownHash, knownPassword, true},
		{"reference vector, wrong password", knownHash, "correct horsf", false},
		{"rfc6070-style vector, 40-byte key", rfcHash, "passwordPASSWORDpassword", true},
		{"rfc6070-style vector, wrong password", rfcHash, "passwordPASSWORDpassworD", false},
	}
	hasher := testHasher(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hasher.Verify(tt.hash, tt.password); got != tt.want {
				t.Errorf("Verify() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestPBKDF2VerifyRejectsWrongPasswords(t *testing.T) {
	hasher := testHasher(t)
	for _, password := range []string{
		"", " ", "correct hors", "correct horse ", " correct horse", "Correct horse",
		"\x00correct horse", "correct\x00horse", "correct horse\n", knownHash, knownKey,
	} {
		if hasher.Verify(knownHash, password) {
			t.Errorf("Verify accepted %q", password)
		}
	}
}

// TestPBKDF2HMACKeyEquivalences pins down the two documented properties that
// PBKDF2 inherits from HMAC. They are part of the standard: a change here
// means that hashes are no longer interoperable PBKDF2-HMAC-SHA256.
func TestPBKDF2HMACKeyEquivalences(t *testing.T) {
	hasher := testHasher(t)

	if !hasher.Verify(knownHash, knownPassword+"\x00") {
		t.Error("trailing NUL bytes became significant")
	}

	long := strings.Repeat("long password ", 6) // 84 bytes, more than a SHA-256 block
	hash, err := hasher.Hash(long)
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	digest := sha256.Sum256([]byte(long))
	if !hasher.Verify(hash, string(digest[:])) {
		t.Error("a long password is no longer equivalent to its SHA-256 digest")
	}
	if hasher.Verify(hash, long[:len(long)-1]) || hasher.Verify(hash, long+"x") {
		t.Error("long passwords that differ verify against each other")
	}
}

func TestPBKDF2VerifyRejectsMalformedAndTamperedHashes(t *testing.T) {
	// Sanity check: the untouched hash verifies, so every rejection below is
	// caused by the modification.
	hasher := testHasher(t)
	if !hasher.Verify(knownHash, knownPassword) {
		t.Fatal("the reference hash does not verify")
	}

	hash := func(iterations, salt, key string) string {
		return "$pbkdf2-sha256$" + iterations + "$" + salt + "$" + key
	}
	b64 := func(n int) string { return base64.RawStdEncoding.EncodeToString(make([]byte, n)) }

	tests := []struct {
		name string
		hash string
	}{
		{"empty", ""},
		{"plain password", knownPassword},
		{"prefix only", "$pbkdf2-sha256$"},
		{"missing leading dollar", strings.TrimPrefix(knownHash, "$")},
		{"other algorithm", strings.Replace(knownHash, "pbkdf2-sha256", "pbkdf2-sha512", 1)},
		{"upper-case algorithm", strings.Replace(knownHash, "pbkdf2-sha256", "PBKDF2-SHA256", 1)},
		{"bcrypt hash", "$2y$13$abcdefghijklmnopqrstuuJ1Qe3nIPBVOjBIkZ1r4uX9yMYlLQEXy"},
		{"argon2id hash", "$argon2id$v=19$m=65536,t=4,p=1$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNoaGFzaA"},
		{"missing key", "$pbkdf2-sha256$i=1000$" + knownSalt},
		{"missing salt and key", "$pbkdf2-sha256$i=1000"},
		{"empty key", hash("i=1000", knownSalt, "")},
		{"empty salt", hash("i=1000", "", knownKey)},
		{"extra field", knownHash + "$extra"},
		{"trailing dollar", knownHash + "$"},
		{"trailing newline", knownHash + "\n"},
		{"trailing carriage return", knownHash + "\r"},
		{"carriage return inside salt", hash("i=1000", knownSalt[:5]+"\r\n"+knownSalt[5:], knownKey)},
		{"trailing space", knownHash + " "},
		{"leading space", " " + knownHash},
		{"trailing NUL", knownHash + "\x00"},

		{"missing iteration key", hash("1000", knownSalt, knownKey)},
		{"wrong iteration key", hash("t=1000", knownSalt, knownKey)},
		{"empty iterations", hash("i=", knownSalt, knownKey)},
		{"zero iterations", hash("i=0", knownSalt, knownKey)},
		{"negative iterations", hash("i=-1000", knownSalt, knownKey)},
		{"signed iterations", hash("i=+1000", knownSalt, knownKey)},
		{"leading zero", hash("i=01000", knownSalt, knownKey)},
		{"space in iterations", hash("i= 1000", knownSalt, knownKey)},
		{"exponent notation", hash("i=1e3", knownSalt, knownKey)},
		{"hexadecimal iterations", hash("i=0x3e8", knownSalt, knownKey)},
		{"underscore in iterations", hash("i=1_000", knownSalt, knownKey)},
		{"fractional iterations", hash("i=1000.0", knownSalt, knownKey)},
		{"non-ASCII digits", hash("i=١٠٠٠", knownSalt, knownKey)},
		{"extra parameter", hash("i=1000,l=32", knownSalt, knownKey)},
		{"just above the maximum", hash(fmt.Sprintf("i=%d", passwordhasher.MaxIterations+1), knownSalt, knownKey)},
		{"way above the maximum", hash("i=99999999", knownSalt, knownKey)},
		{"overflowing int64", hash("i=99999999999999999999", knownSalt, knownKey)},

		{"fewer iterations", hash("i=999", knownSalt, knownKey)},
		{"more iterations", hash("i=1001", knownSalt, knownKey)},
		{"salt changed", hash("i=1000", "AQECAwQFBgcICQoLDA0ODw", knownKey)},
		{"key first character changed", hash("i=1000", knownSalt, "z"+knownKey[1:])},
		{"key last bits changed", hash("i=1000", knownSalt, knownKey[:len(knownKey)-1]+"U")},
		{"key truncated by a character", hash("i=1000", knownSalt, knownKey[:len(knownKey)-1])},
		{"key truncated to 16 bytes", hash("i=1000", knownSalt, knownKey[:22])},
		{"key extended", hash("i=1000", knownSalt, knownKey+"AA")},
		{"salt and key swapped", hash("i=1000", knownKey, knownSalt)},

		{"padded salt", hash("i=1000", knownSalt+"==", knownKey)},
		{"padded key", hash("i=1000", knownSalt, knownKey+"=")},
		{"non-canonical salt encoding", hash("i=1000", knownSalt[:len(knownSalt)-1]+"x", knownKey)},
		{"non-canonical key encoding", hash("i=1000", knownSalt, knownKey[:len(knownKey)-1]+"R")},
		{"url-safe alphabet", hash("i=1000", knownSalt, strings.NewReplacer("+", "-", "/", "_").Replace("++//"+knownKey[4:]))},
		{"invalid base64 in salt", hash("i=1000", "!!!!"+knownSalt[4:], knownKey)},
		{"invalid base64 in key", hash("i=1000", knownSalt, "****"+knownKey[4:])},
		{"newline inside key", hash("i=1000", knownSalt, knownKey[:10]+"\n"+knownKey[10:])},

		{"salt too short", hash("i=1000", b64(7), b64(32))},
		{"salt too long", hash("i=1000", b64(65), b64(32))},
		{"key too short", hash("i=1000", b64(16), b64(15))},
		{"key too long", hash("i=1000", b64(16), b64(65))},
		{"oversized hash", hash("i=1000", knownSalt, knownKey+strings.Repeat("A", 4096))},
		{"megabyte of garbage", strings.Repeat("$pbkdf2-sha256$", 70_000)},
	}
	wellFormed := map[string]bool{
		"more iterations":             true,
		"salt changed":                true,
		"key first character changed": true,
		"key last bits changed":       true,
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if hasher.Verify(tt.hash, knownPassword) {
				t.Errorf("Verify accepted %q", tt.hash)
			}
			// Whatever cannot be parsed must be flagged for a rehash, so that
			// it never looks like a healthy hash. Only tampered hashes that
			// are still well-formed at the configured cost are not flagged.
			if got, want := hasher.NeedsRehash(tt.hash), !wellFormed[tt.name]; got != want {
				t.Errorf("NeedsRehash(%q) = %t, want %t", tt.hash, got, want)
			}
		})
	}
}

func TestPBKDF2RefusesExpensiveHashesQuickly(t *testing.T) {
	hasher := testHasher(t)
	tooExpensive := fmt.Sprintf("$pbkdf2-sha256$i=%d$%s$%s", passwordhasher.MaxIterations+1, knownSalt, knownKey)

	// 1000 derivations at that cost would take hours; refusing them takes
	// microseconds. The bound is deliberately loose, and checked inside the
	// loop so that a regression fails in seconds instead of hanging.
	start := time.Now()
	for range 1000 {
		if hasher.Verify(tooExpensive, knownPassword) {
			t.Fatal("Verify accepted a hash above MaxIterations")
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("refusing oversized hashes took %v: the key is being derived", elapsed)
		}
	}
}

func TestPBKDF2PasswordLengthLimits(t *testing.T) {
	hasher := testHasher(t)
	atLimit := strings.Repeat("a", passwordhasher.MaxPasswordLength)
	overLimit := atLimit + "a"

	hash, err := hasher.Hash(atLimit)
	if err != nil {
		t.Fatalf("Hash at the limit: %v", err)
	}
	if !hasher.Verify(hash, atLimit) {
		t.Error("Verify rejects a password at the limit")
	}
	if hasher.Verify(hash, overLimit) {
		t.Error("Verify accepted a password over the limit")
	}

	got, err := hasher.Hash(overLimit)
	if !errors.Is(err, passwordhasher.ErrPasswordTooLong) || got != "" {
		t.Errorf("Hash over the limit = %q, %v; want ErrPasswordTooLong", got, err)
	}
	if err != nil && strings.Contains(err.Error(), "aaaa") {
		t.Errorf("error contains password material: %v", err)
	}

	// Multi-byte characters count in bytes, like Symfony's strlen().
	multibyte := strings.Repeat("é", passwordhasher.MaxPasswordLength/2+1)
	if _, err := hasher.Hash(multibyte); !errors.Is(err, passwordhasher.ErrPasswordTooLong) {
		t.Errorf("Hash of %d bytes = %v, want ErrPasswordTooLong", len(multibyte), err)
	}
}

func TestPBKDF2EmptyPasswordNeverVerifies(t *testing.T) {
	hasher := testHasher(t)
	hash, err := hasher.Hash("")
	if err != nil {
		t.Fatalf("Hash of the empty password: %v", err)
	}
	if hasher.Verify(hash, "") {
		t.Error("the empty password verified against its own hash")
	}
	if hasher.Verify("", "") {
		t.Error("the empty password verified against an empty hash")
	}
}

func TestPBKDF2NeedsRehash(t *testing.T) {
	low := passwordhasher.NewPBKDF2(passwordhasher.WithInsecureIterations(500))
	mid := passwordhasher.NewPBKDF2(passwordhasher.WithInsecureIterations(1000))
	high := passwordhasher.NewPBKDF2(passwordhasher.WithInsecureIterations(2000))

	midHash, err := mid.Hash("s3cret")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	b64 := func(n int) string { return base64.RawStdEncoding.EncodeToString(make([]byte, n)) }

	tests := []struct {
		name   string
		hasher *passwordhasher.PBKDF2
		hash   string
		want   bool
	}{
		{"same cost", mid, midHash, false},
		{"stored cost is higher", low, midHash, false},
		{"stored cost is lower", high, midHash, true},
		{"stored cost is one below", passwordhasher.NewPBKDF2(passwordhasher.WithInsecureIterations(1001)), midHash, true},
		{"default cost against a cheap hash", passwordhasher.NewPBKDF2(), midHash, true},
		{"zero value against a cheap hash", &passwordhasher.PBKDF2{}, midHash, true},
		{"nil hasher against a cheap hash", nil, midHash, true},
		{"short salt", mid, "$pbkdf2-sha256$i=1000$" + b64(8) + "$" + b64(32), true},
		{"long salt", mid, "$pbkdf2-sha256$i=1000$" + b64(32) + "$" + b64(32), false},
		{"short key", mid, "$pbkdf2-sha256$i=1000$" + b64(16) + "$" + b64(20), true},
		{"long key", mid, "$pbkdf2-sha256$i=1000$" + b64(16) + "$" + b64(64), true},
		{"other algorithm", mid, "$2y$13$abcdefghijklmnopqrstuuJ1Qe3nIPBVOjBIkZ1r4uX9yMYlLQEXy", true},
		{"plaintext", mid, "s3cret", true},
		{"empty", mid, "", true},
		{"malformed", mid, "$pbkdf2-sha256$i=1000$$", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.hasher.NeedsRehash(tt.hash); got != tt.want {
				t.Errorf("NeedsRehash() = %t, want %t", got, tt.want)
			}
		})
	}

	// A hash that needs a rehash still verifies: upgrading is the caller's job.
	if !high.Verify(midHash, "s3cret") {
		t.Error("a hash with an outdated cost no longer verifies")
	}
}

func TestPBKDF2Options(t *testing.T) {
	tests := []struct {
		name    string
		opts    []passwordhasher.Option
		want    int
		wantErr bool
	}{
		{"default", nil, passwordhasher.DefaultIterations, false},
		{"nil option", []passwordhasher.Option{nil}, passwordhasher.DefaultIterations, false},
		{"at the floor", []passwordhasher.Option{passwordhasher.WithIterations(passwordhasher.MinIterations)}, passwordhasher.MinIterations, false},
		{"just below the floor", []passwordhasher.Option{passwordhasher.WithIterations(passwordhasher.MinIterations - 1)}, 0, true},
		{"test-like cost without the test option", []passwordhasher.Option{passwordhasher.WithIterations(1000)}, 0, true},
		{"zero", []passwordhasher.Option{passwordhasher.WithIterations(0)}, 0, true},
		{"negative", []passwordhasher.Option{passwordhasher.WithIterations(-600_000)}, 0, true},
		{"at the ceiling", []passwordhasher.Option{passwordhasher.WithIterations(passwordhasher.MaxIterations)}, passwordhasher.MaxIterations, false},
		{"above the ceiling", []passwordhasher.Option{passwordhasher.WithIterations(passwordhasher.MaxIterations + 1)}, 0, true},
		{"insecure low cost", []passwordhasher.Option{passwordhasher.WithInsecureIterations(1)}, 1, false},
		{"insecure zero", []passwordhasher.Option{passwordhasher.WithInsecureIterations(0)}, 0, true},
		{"insecure negative", []passwordhasher.Option{passwordhasher.WithInsecureIterations(-1)}, 0, true},
		{"insecure above the ceiling", []passwordhasher.Option{passwordhasher.WithInsecureIterations(passwordhasher.MaxIterations + 1)}, 0, true},
		{"last option wins: insecure", []passwordhasher.Option{passwordhasher.WithIterations(700_000), passwordhasher.WithInsecureIterations(10)}, 10, false},
		{"last option wins: the floor applies again", []passwordhasher.Option{passwordhasher.WithInsecureIterations(10), passwordhasher.WithIterations(10)}, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hasher, err := passwordhasher.NewPBKDF2Checked(tt.opts...)
			if tt.wantErr {
				if !errors.Is(err, passwordhasher.ErrInvalidCost) || hasher != nil {
					t.Errorf("NewPBKDF2Checked() = %v, %v; want ErrInvalidCost", hasher, err)
				}
			} else if err != nil || hasher.Iterations() != tt.want {
				t.Errorf("NewPBKDF2Checked() = %v, %v; want %d iterations", hasher, err, tt.want)
			}

			defer func() {
				if recovered := recover(); (recovered != nil) != tt.wantErr {
					t.Errorf("NewPBKDF2 panic = %v, want panic: %t", recovered, tt.wantErr)
				}
			}()
			if got := passwordhasher.NewPBKDF2(tt.opts...); got.Iterations() != tt.want {
				t.Errorf("NewPBKDF2().Iterations() = %d, want %d", got.Iterations(), tt.want)
			}
		})
	}
}

func TestPBKDF2DefaultCost(t *testing.T) {
	if passwordhasher.DefaultIterations != 600_000 {
		t.Fatalf("DefaultIterations = %d, want the OWASP recommendation of 600000", passwordhasher.DefaultIterations)
	}
	var nilHasher *passwordhasher.PBKDF2
	for name, hasher := range map[string]*passwordhasher.PBKDF2{
		"NewPBKDF2()": passwordhasher.NewPBKDF2(),
		"zero value":  {},
		"nil":         nilHasher,
	} {
		if got := hasher.Iterations(); got != 600_000 {
			t.Errorf("%s: Iterations() = %d, want 600000", name, got)
		}
	}

	if testing.Short() {
		t.Skip("skipping the full-cost round trip in short mode")
	}
	// The zero value must hash at full cost, never at "zero iterations".
	var zero passwordhasher.PBKDF2
	hash, err := zero.Hash("s3cret")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if !strings.HasPrefix(hash, "$pbkdf2-sha256$i=600000$") {
		t.Errorf("zero-value hash = %q, want the default cost", hash)
	}
	if !passwordhasher.NewPBKDF2().Verify(hash, "s3cret") || zero.Verify(hash, "S3cret") {
		t.Error("full-cost round trip failed")
	}
	if zero.NeedsRehash(hash) {
		t.Error("a default-cost hash needs a rehash with the default hasher")
	}
}

func TestPBKDF2Recognizes(t *testing.T) {
	hasher := testHasher(t)
	tests := map[string]bool{
		knownHash:                           true,
		"$pbkdf2-sha256$i=1$broken":         true, // claims the format, even if malformed
		"$pbkdf2-sha256$":                   true,
		"$pbkdf2-sha512$i=1000$c2FsdA$aGFz": false,
		"$2y$13$abcdefghijklmnopqrstuu":     false,
		"pbkdf2-sha256$i=1000$c2FsdA$aGFz":  false,
		"":                                  false,
		"plain":                             false,
	}
	for hash, want := range tests {
		if got := hasher.Recognizes(hash); got != want {
			t.Errorf("Recognizes(%q) = %t, want %t", hash, got, want)
		}
	}
}

func TestPBKDF2Concurrency(t *testing.T) {
	hasher := testHasher(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			password := fmt.Sprintf("password-%d", i)
			for range 10 {
				hash, err := hasher.Hash(password)
				if err != nil {
					t.Errorf("Hash: %v", err)
					return
				}
				if !hasher.Verify(hash, password) || hasher.Verify(hash, password+"x") || hasher.NeedsRehash(hash) {
					t.Errorf("round trip failed for %q", hash)
				}
				hasher.DummyVerify(password)
			}
		}()
	}
	wg.Wait()
}
