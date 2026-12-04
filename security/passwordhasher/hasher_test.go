package passwordhasher_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/security/passwordhasher"
)

var (
	_ passwordhasher.Hasher        = passwordhasher.PlaintextHasher{}
	_ passwordhasher.DummyVerifier = passwordhasher.PlaintextHasher{}
	_ passwordhasher.Hasher        = (*passwordhasher.MigratingHasher)(nil)
	_ passwordhasher.DummyVerifier = (*passwordhasher.MigratingHasher)(nil)
)

func TestPlaintextHasher(t *testing.T) {
	hasher := passwordhasher.PlaintextHasher{}
	long := strings.Repeat("a", passwordhasher.MaxPasswordLength)

	tests := []struct {
		name   string
		hashed string
		plain  string
		want   bool
	}{
		{"match", "s3cret", "s3cret", true},
		{"mismatch", "s3cret", "S3cret", false},
		{"prefix of the stored value", "s3cret", "s3cre", false},
		{"stored value is a prefix", "s3cret", "s3cret!", false},
		{"empty password against an empty stored value", "", "", false},
		{"empty password", "s3cret", "", false},
		{"empty stored value", "", "s3cret", false},
		{"at the length limit", long, long, true},
		{"over the length limit", long + "a", long + "a", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hasher.Verify(tt.hashed, tt.plain); got != tt.want {
				t.Errorf("Verify() = %t, want %t", got, tt.want)
			}
		})
	}

	if hash, err := hasher.Hash("s3cret"); err != nil || hash != "s3cret" {
		t.Errorf("Hash() = %q, %v", hash, err)
	}
	if _, err := hasher.Hash(long + "a"); !errors.Is(err, passwordhasher.ErrPasswordTooLong) {
		t.Errorf("Hash over the limit = %v, want ErrPasswordTooLong", err)
	}
	if hasher.NeedsRehash("anything") {
		t.Error("NeedsRehash() = true")
	}
	hasher.DummyVerify("s3cret")
}

// legacyHasher is a toy legacy scheme: "$legacy$" followed by the reversed
// password. It records what it is asked to verify.
type legacyHasher struct {
	mu       sync.Mutex
	verified []string
}

func (h *legacyHasher) Hash(plain string) (string, error) {
	runes := []rune(plain)
	slices.Reverse(runes)
	return "$legacy$" + string(runes), nil
}

func (h *legacyHasher) Verify(hashed, plain string) bool {
	h.mu.Lock()
	h.verified = append(h.verified, hashed)
	h.mu.Unlock()
	expected, _ := h.Hash(plain)
	return plain != "" && hashed == expected
}

func (h *legacyHasher) NeedsRehash(hashed string) bool {
	return !strings.HasPrefix(hashed, "$legacy$")
}

func (h *legacyHasher) calls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.verified)
}

// recognizingLegacyHasher additionally knows its own format.
type recognizingLegacyHasher struct{ legacyHasher }

func (h *recognizingLegacyHasher) Recognizes(hashed string) bool {
	return strings.HasPrefix(hashed, "$legacy$")
}

func TestMigratingHasher(t *testing.T) {
	best := testHasher(t)
	outdated := passwordhasher.NewPBKDF2(passwordhasher.WithInsecureIterations(10))
	legacy := &legacyHasher{}
	migrating := passwordhasher.NewMigratingHasher(best, nil, legacy)

	bestHash, _ := best.Hash("s3cret")
	outdatedHash, _ := outdated.Hash("s3cret")
	legacyHash, _ := legacy.Hash("s3cret")

	tests := []struct {
		name        string
		hash        string
		password    string
		wantVerify  bool
		wantRehash  bool
		legacyAsked bool
	}{
		{"best hash", bestHash, "s3cret", true, false, false},
		{"best hash, wrong password", bestHash, "wrong", false, false, false},
		{"outdated cost", outdatedHash, "s3cret", true, true, false},
		{"outdated cost, wrong password", outdatedHash, "wrong", false, true, false},
		{"legacy hash", legacyHash, "s3cret", true, true, true},
		{"legacy hash, wrong password", legacyHash, "wrong", false, true, true},
		{"legacy hash, empty password", legacyHash, "", false, true, true},
		{"malformed best hash is not handed to legacy hashers", "$pbkdf2-sha256$i=1000$broken", "s3cret", false, true, false},
		{"unknown format", "garbage", "s3cret", false, true, true},
		{"empty hash", "", "s3cret", false, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := legacy.calls()
			if got := migrating.Verify(tt.hash, tt.password); got != tt.wantVerify {
				t.Errorf("Verify() = %t, want %t", got, tt.wantVerify)
			}
			if got := legacy.calls() > before; got != tt.legacyAsked {
				t.Errorf("legacy hasher asked = %t, want %t", got, tt.legacyAsked)
			}
			if got := migrating.NeedsRehash(tt.hash); got != tt.wantRehash {
				t.Errorf("NeedsRehash() = %t, want %t", got, tt.wantRehash)
			}
		})
	}

	t.Run("hashes with the best hasher", func(t *testing.T) {
		hash, err := migrating.Hash("s3cret")
		if err != nil || !best.Recognizes(hash) || !best.Verify(hash, "s3cret") || migrating.NeedsRehash(hash) {
			t.Errorf("Hash() = %q, %v; want an up-to-date hash of the best hasher", hash, err)
		}
		if _, err := migrating.Hash(strings.Repeat("a", passwordhasher.MaxPasswordLength+1)); !errors.Is(err, passwordhasher.ErrPasswordTooLong) {
			t.Errorf("Hash over the limit = %v, want ErrPasswordTooLong", err)
		}
	})

	t.Run("legacy recognizers only see their own hashes", func(t *testing.T) {
		recognizing := &recognizingLegacyHasher{}
		m := passwordhasher.NewMigratingHasher(best, recognizing)
		if m.Verify("garbage", "s3cret") || recognizing.calls() != 0 {
			t.Error("a legacy hasher was asked about a hash it does not recognize")
		}
		if !m.Verify(legacyHash, "s3cret") || recognizing.calls() != 1 {
			t.Error("a legacy hasher was not asked about its own hash")
		}
	})
}

func TestMigratingHasherStoredHashIsNotAPassword(t *testing.T) {
	// With a permissive legacy hasher such as PlaintextHasher, the stored
	// hash of the best hasher must never be accepted as a password, not even
	// when that hash is outdated and therefore "needs a rehash".
	best := testHasher(t)
	outdated := passwordhasher.NewPBKDF2(passwordhasher.WithInsecureIterations(10))
	migrating := passwordhasher.NewMigratingHasher(best, passwordhasher.PlaintextHasher{})

	current, _ := best.Hash("s3cret")
	old, _ := outdated.Hash("s3cret")

	for name, hash := range map[string]string{"current": current, "outdated": old} {
		if migrating.Verify(hash, hash) {
			t.Errorf("%s hash was accepted as its own password", name)
		}
		if !migrating.Verify(hash, "s3cret") {
			t.Errorf("%s hash no longer verifies the real password", name)
		}
	}
	if !migrating.Verify("legacy-plain", "legacy-plain") {
		t.Error("the legacy plaintext value no longer verifies")
	}
}

// opaqueHasher does not implement FormatRecognizer, like a third-party
// hasher: MigratingHasher then follows Symfony's algorithm.
type opaqueHasher struct {
	inner      *passwordhasher.PBKDF2
	needRehash bool
}

func (h opaqueHasher) Hash(plain string) (string, error) { return h.inner.Hash(plain) }
func (h opaqueHasher) Verify(hashed, plain string) bool  { return h.inner.Verify(hashed, plain) }
func (h opaqueHasher) NeedsRehash(string) bool           { return h.needRehash }

func TestMigratingHasherWithoutFormatRecognition(t *testing.T) {
	legacyHash, _ := (&legacyHasher{}).Hash("s3cret")
	inner := testHasher(t)
	bestHash, _ := inner.Hash("s3cret")

	tests := []struct {
		name        string
		needRehash  bool
		hash        string
		password    string
		want        bool
		legacyAsked bool
	}{
		{"best verifies", false, bestHash, "s3cret", true, false},
		{"best rejects an up-to-date hash: final", false, bestHash, "wrong", false, false},
		{"up-to-date for best: legacy is not consulted", false, legacyHash, "s3cret", false, false},
		{"needs rehash: legacy is consulted", true, legacyHash, "s3cret", true, true},
		{"needs rehash: legacy rejects", true, legacyHash, "wrong", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			legacy := &legacyHasher{}
			migrating := passwordhasher.NewMigratingHasher(opaqueHasher{inner, tt.needRehash}, legacy)
			if got := migrating.Verify(tt.hash, tt.password); got != tt.want {
				t.Errorf("Verify() = %t, want %t", got, tt.want)
			}
			if got := legacy.calls() > 0; got != tt.legacyAsked {
				t.Errorf("legacy hasher asked = %t, want %t", got, tt.legacyAsked)
			}
		})
	}
}

func TestMigratingHasherWithoutBestHasherFailsClosed(t *testing.T) {
	legacy := &legacyHasher{}
	legacyHash, _ := legacy.Hash("s3cret")

	for name, hasher := range map[string]*passwordhasher.MigratingHasher{
		"nil":         nil,
		"zero value":  {},
		"nil best":    passwordhasher.NewMigratingHasher(nil),
		"only legacy": passwordhasher.NewMigratingHasher(nil, legacy, passwordhasher.PlaintextHasher{}),
	} {
		t.Run(name, func(t *testing.T) {
			if hash, err := hasher.Hash("s3cret"); !errors.Is(err, passwordhasher.ErrNoHasher) || hash != "" {
				t.Errorf("Hash() = %q, %v; want ErrNoHasher", hash, err)
			}
			if hasher.Verify(legacyHash, "s3cret") || hasher.Verify("s3cret", "s3cret") {
				t.Error("Verify() = true without a best hasher")
			}
			if !hasher.NeedsRehash(legacyHash) {
				t.Error("NeedsRehash() = false without a best hasher")
			}
			hasher.DummyVerify("s3cret")
		})
	}
}

// countingHasher records which methods are called.
type countingHasher struct {
	hashed, verified, dummied int
}

func (h *countingHasher) Hash(string) (string, error) { h.hashed++; return "hash", nil }
func (h *countingHasher) Verify(string, string) bool  { h.verified++; return false }
func (h *countingHasher) NeedsRehash(string) bool     { return false }

type countingDummyHasher struct{ countingHasher }

func (h *countingDummyHasher) DummyVerify(string) { h.dummied++ }

func TestDummyVerify(t *testing.T) {
	t.Run("nil hasher", func(t *testing.T) {
		passwordhasher.DummyVerify(nil, "s3cret")
	})

	t.Run("hasher with its own dummy", func(t *testing.T) {
		hasher := &countingDummyHasher{}
		passwordhasher.DummyVerify(hasher, "s3cret")
		if hasher.dummied != 1 || hasher.hashed != 0 || hasher.verified != 0 {
			t.Errorf("calls = %+v, want a single DummyVerify", hasher)
		}
	})

	t.Run("third-party hasher spends one derivation", func(t *testing.T) {
		hasher := &countingHasher{}
		passwordhasher.DummyVerify(hasher, "s3cret")
		if hasher.hashed != 1 || hasher.verified != 0 {
			t.Errorf("calls = %+v, want a single Hash", hasher)
		}
	})

	t.Run("migrating hasher delegates to the best hasher", func(t *testing.T) {
		best, legacy := &countingDummyHasher{}, &countingDummyHasher{}
		passwordhasher.DummyVerify(passwordhasher.NewMigratingHasher(best, legacy), "s3cret")
		if best.dummied != 1 || legacy.dummied != 0 || legacy.hashed != 0 {
			t.Errorf("best = %+v, legacy = %+v", best, legacy)
		}
	})

	t.Run("accepts any password without panicking", func(t *testing.T) {
		hasher := testHasher(t)
		for _, password := range []string{"", "s3cret", strings.Repeat("a", passwordhasher.MaxPasswordLength+1)} {
			passwordhasher.DummyVerify(hasher, password)
			passwordhasher.DummyVerify(passwordhasher.PlaintextHasher{}, password)
		}
	})
}

func TestDummyVerifyCostsARealVerification(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping the timing comparison in short mode")
	}
	// Enough iterations for the derivation to dwarf everything else.
	hasher := passwordhasher.NewPBKDF2(passwordhasher.WithIterations(passwordhasher.MinIterations))
	hash, err := hasher.Hash("s3cret")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}

	fastest := func(f func()) time.Duration {
		best := time.Duration(-1)
		for range 3 {
			start := time.Now()
			f()
			if elapsed := time.Since(start); best < 0 || elapsed < best {
				best = elapsed
			}
		}
		return best
	}
	verify := fastest(func() { hasher.Verify(hash, "wrong password") })
	dummy := fastest(func() { passwordhasher.DummyVerify(hasher, "wrong password") })

	// Only the lower bound is asserted, loosely: it proves that the dummy
	// really derives a key, without making the test sensitive to scheduling.
	if dummy < verify/4 {
		t.Errorf("DummyVerify took %v while Verify took %v: the dummy is not doing the work", dummy, verify)
	}
}
