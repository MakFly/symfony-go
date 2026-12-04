package passwordhasher

import (
	"strconv"
	"testing"
)

// FuzzParsePBKDF2 checks that parsing never panics, that every accepted hash
// respects the documented bounds and that it has a single spelling: encoding
// what was parsed gives back the input, so two different strings can never
// describe the same stored hash.
func FuzzParsePBKDF2(f *testing.F) {
	for _, seed := range []string{
		"",
		"$",
		"$$$$",
		"$pbkdf2-sha256$",
		"$pbkdf2-sha256$i=1000$AAECAwQFBgcICQoLDA0ODw$yRTMTwbMbo9G0VfjobWqerzuuxe7BETNTErBbKKumGQ",
		"$pbkdf2-sha256$i=01000$AAECAwQFBgcICQoLDA0ODw$yRTMTwbMbo9G0VfjobWqerzuuxe7BETNTErBbKKumGQ",
		"$pbkdf2-sha256$i=10000001$AAECAwQFBgcICQoLDA0ODw$yRTMTwbMbo9G0VfjobWqerzuuxe7BETNTErBbKKumGQ",
		"$pbkdf2-sha256$i=1000$AAECAwQFBgcICQoLDA0ODx$yRTMTwbMbo9G0VfjobWqerzuuxe7BETNTErBbKKumGQ",
		"$pbkdf2-sha256$i=1000$AAECAwQFBgcICQoLDA0ODw==$yRTMTwbMbo9G0VfjobWqerzuuxe7BETNTErBbKKumGQ=",
		"$pbkdf2-sha256$i=1000$AAECAwQFBgcICQoLDA0ODw$yRTMTwbMbo9G0VfjobWqerzuuxe7BETNTErBbKKumGQ\n",
		"$pbkdf2-sha256$i=1000$AAECAwQF\r\nBgcICQoLDA0ODw$yRTMTwbMbo9G0VfjobWqerzuuxe7BETNTErBbKKumGQ",
		"$pbkdf2-sha256$i=-1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$pbkdf2-sha256$i=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=65536,t=4,p=1$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNoaGFzaA",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, encoded string) {
		parsed, ok := parsePBKDF2(encoded)
		if !ok {
			if parsed.iterations != 0 || parsed.salt != nil || parsed.key != nil {
				t.Fatalf("rejected hash leaks partial data: %+v", parsed)
			}
			return
		}
		if parsed.iterations < 1 || parsed.iterations > MaxIterations {
			t.Fatalf("accepted %d iterations", parsed.iterations)
		}
		if len(parsed.salt) < pbkdf2MinSalt || len(parsed.salt) > pbkdf2MaxSalt {
			t.Fatalf("accepted a salt of %d bytes", len(parsed.salt))
		}
		if len(parsed.key) < pbkdf2MinKey || len(parsed.key) > pbkdf2MaxKey {
			t.Fatalf("accepted a key of %d bytes", len(parsed.key))
		}
		canonical := pbkdf2Prefix + "i=" + strconv.Itoa(parsed.iterations) +
			"$" + phcBase64.EncodeToString(parsed.salt) +
			"$" + phcBase64.EncodeToString(parsed.key)
		if canonical != encoded {
			t.Fatalf("accepted a non-canonical spelling:\n got  %q\n want %q", encoded, canonical)
		}
	})
}

func TestParsePBKDF2AcceptsEveryGeneratedHash(t *testing.T) {
	for _, iterations := range []int{1, 9, 10, 999, 1000, MinIterations, DefaultIterations, MaxIterations} {
		hasher := &PBKDF2{iterations: iterations}
		if iterations > 1000 {
			// Deriving at these costs is slow; build the string by hand.
			encoded := pbkdf2Prefix + "i=" + strconv.Itoa(iterations) +
				"$" + phcBase64.EncodeToString(make([]byte, pbkdf2SaltLen)) +
				"$" + phcBase64.EncodeToString(make([]byte, pbkdf2KeyLen))
			if parsed, ok := parsePBKDF2(encoded); !ok || parsed.iterations != iterations {
				t.Errorf("parsePBKDF2 rejected a hash with %d iterations", iterations)
			}
			continue
		}
		encoded, err := hasher.Hash("s3cret")
		if err != nil {
			t.Fatalf("Hash: %v", err)
		}
		parsed, ok := parsePBKDF2(encoded)
		if !ok || parsed.iterations != iterations || len(parsed.salt) != pbkdf2SaltLen || len(parsed.key) != pbkdf2KeyLen {
			t.Errorf("parsePBKDF2(%q) = %+v, %t", encoded, parsed, ok)
		}
		if len(encoded) > pbkdf2MaxEncLen {
			t.Errorf("generated hash is longer than the accepted maximum: %d", len(encoded))
		}
	}

	// The largest hash the parser can accept must fit in the length cap.
	largest := pbkdf2Prefix + "i=" + strconv.Itoa(MaxIterations) +
		"$" + phcBase64.EncodeToString(make([]byte, pbkdf2MaxSalt)) +
		"$" + phcBase64.EncodeToString(make([]byte, pbkdf2MaxKey))
	if _, ok := parsePBKDF2(largest); !ok {
		t.Errorf("the largest well-formed hash (%d bytes) is rejected", len(largest))
	}
}
