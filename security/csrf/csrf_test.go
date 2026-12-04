package csrf_test

import (
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/MakFly/symfony-go/security/csrf"
)

var (
	_ csrf.Storage          = (*csrf.MemoryStorage)(nil)
	_ csrf.ClearableStorage = (*csrf.MemoryStorage)(nil)
)

const urlSafeAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

func TestTokenFormat(t *testing.T) {
	storage := csrf.NewMemoryStorage()
	manager := csrf.NewManager(storage)

	token := manager.Token("authenticate")
	if len(token) != csrf.TokenLength {
		t.Fatalf("token length = %d, want %d", len(token), csrf.TokenLength)
	}
	if strings.Trim(token, urlSafeAlphabet) != "" {
		t.Errorf("token %q is not URL-safe base64", token)
	}
	if raw, err := base64.RawURLEncoding.Strict().DecodeString(token); err != nil || len(raw) != 64 {
		t.Errorf("token decodes to %d bytes, err %v; want 64 bytes", len(raw), err)
	}
	if !manager.IsTokenValid("authenticate", token) {
		t.Error("a fresh token is not valid")
	}

	secret, ok := storage.Get("authenticate")
	if !ok || len(secret) != 43 {
		t.Fatalf("stored secret = %q, %t; want 43 characters (256 bits)", secret, ok)
	}
}

func TestTokenIsMaskedOnEveryCall(t *testing.T) {
	storage := csrf.NewMemoryStorage()
	manager := csrf.NewManager(storage)

	first := manager.Token("form")
	secret, _ := storage.Get("form")

	seen := map[string]bool{first: true}
	for range 200 {
		token := manager.Token("form")
		if seen[token] {
			t.Fatalf("the same masked token was returned twice: %q", token)
		}
		seen[token] = true

		// The secret must not show through, in whole or in part.
		if strings.Contains(token, secret) || strings.Contains(token, secret[:16]) {
			t.Fatalf("token %q exposes the stored secret", token)
		}
		// No half of the token repeats from one call to the next.
		if token[:43] == first[:43] || token[43:] == first[43:] {
			t.Fatalf("part of the token is constant across calls: %q / %q", first, token)
		}
	}
	if current, _ := storage.Get("form"); current != secret {
		t.Error("the stored secret changed between calls to Token")
	}
	for token := range seen {
		if !manager.IsTokenValid("form", token) {
			t.Fatalf("an earlier token of the same secret is no longer valid: %q", token)
		}
	}
}

func TestIsTokenValidRejectsMalformedValues(t *testing.T) {
	storage := csrf.NewMemoryStorage()
	manager := csrf.NewManager(storage)
	token := manager.Token("form")
	other := manager.Token("other")
	secret, _ := storage.Get("form")

	flipFirst := "A"
	if token[0] == 'A' {
		flipFirst = "B"
	}
	raw, _ := base64.RawURLEncoding.DecodeString(token)

	tests := []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"token of another id", other},
		{"stored secret itself", secret},
		{"stored secret twice", secret + secret},
		{"truncated by one character", token[:len(token)-1]},
		{"truncated to the pad", token[:43]},
		{"truncated to the masked half", token[43:]},
		{"one character", token[:1]},
		{"extended", token + "A"},
		{"doubled", token + token},
		{"padded", token + "="},
		{"padded to a multiple of four", token + "=="},
		{"leading space", " " + token},
		{"trailing space", token + " "},
		{"trailing newline", token + "\n"},
		{"trailing NUL", token + "\x00"},
		{"newline replacing the last character", token[:len(token)-1] + "\n"},
		{"newline replacing a middle character", token[:40] + "\n" + token[41:]},
		{"carriage return replacing the first character", "\r" + token[1:]},
		{"first character changed", flipFirst + token[1:]},
		{"standard base64 alphabet", base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat("\xff", 64)))},
		{"same bytes, padded standard encoding", base64.StdEncoding.EncodeToString(raw)},
		{"hex encoding", fmt.Sprintf("%x", raw)[:csrf.TokenLength]},
		{"all zero bytes", base64.RawURLEncoding.EncodeToString(make([]byte, 64))},
		{"invalid characters", strings.Repeat("!", csrf.TokenLength)},
		{"non-ASCII characters", strings.Repeat("é", csrf.TokenLength/2)},
		{"very long", strings.Repeat("A", 1<<20)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if manager.IsTokenValid("form", tt.value) {
				t.Errorf("IsTokenValid accepted %q", tt.value)
			}
		})
	}

	if !manager.IsTokenValid("form", token) {
		t.Error("the untouched token is not valid: the table above proves nothing")
	}
}

func TestIsTokenValidRejectsEveryCharacterChange(t *testing.T) {
	manager := csrf.NewManager(csrf.NewMemoryStorage())
	token := manager.Token("form")

	for i := range len(token) {
		replacement := byte('A')
		if token[i] == 'A' {
			replacement = 'B'
		}
		tampered := token[:i] + string(replacement) + token[i+1:]
		if manager.IsTokenValid("form", tampered) {
			t.Errorf("changing character %d was accepted: %q", i, tampered)
		}
	}

	// A token has a single spelling: flipping the unused trailing bits of the
	// last character must not yield a second valid one.
	last := strings.IndexByte(urlSafeAlphabet, token[len(token)-1])
	for bits := 1; bits < 16; bits++ {
		alias := token[:len(token)-1] + string(urlSafeAlphabet[last^bits])
		if manager.IsTokenValid("form", alias) {
			t.Errorf("non-canonical or altered last character was accepted: %q", alias)
		}
	}
}

func TestIsTokenValidUnknownIDs(t *testing.T) {
	manager := csrf.NewManager(csrf.NewMemoryStorage())
	token := manager.Token("form")

	tests := []struct {
		id   string
		want bool
	}{
		{"form", true},
		{"Form", false},
		{"form ", false},
		{"", false},
		{"other", false},
	}
	for _, tt := range tests {
		if got := manager.IsTokenValid(tt.id, token); got != tt.want {
			t.Errorf("IsTokenValid(%q) = %t, want %t", tt.id, got, tt.want)
		}
	}

	// The empty id is an id like any other.
	empty := manager.Token("")
	if !manager.IsTokenValid("", empty) || manager.IsTokenValid("form", empty) {
		t.Error("tokens of the empty id are not isolated from other ids")
	}
}

func TestRefreshAndRemove(t *testing.T) {
	storage := csrf.NewMemoryStorage()
	manager := csrf.NewManager(storage)

	old := manager.Token("form")
	untouched := manager.Token("other")
	oldSecret, _ := storage.Get("form")

	refreshed := manager.Refresh("form")
	if len(refreshed) != csrf.TokenLength || !manager.IsTokenValid("form", refreshed) {
		t.Errorf("Refresh returned an invalid token: %q", refreshed)
	}
	if manager.IsTokenValid("form", old) {
		t.Error("a token issued before Refresh is still valid")
	}
	if newSecret, _ := storage.Get("form"); newSecret == oldSecret {
		t.Error("Refresh did not replace the stored secret")
	}
	if !manager.IsTokenValid("form", manager.Token("form")) {
		t.Error("Token after Refresh is not valid")
	}
	if !manager.IsTokenValid("other", untouched) {
		t.Error("Refresh invalidated the token of another id")
	}

	// Refresh also creates the secret of an id that has none.
	created := manager.Refresh("new")
	if !manager.IsTokenValid("new", created) {
		t.Error("Refresh of an unknown id returned an invalid token")
	}

	manager.Remove("form")
	if manager.IsTokenValid("form", refreshed) {
		t.Error("a token is still valid after Remove")
	}
	if _, ok := storage.Get("form"); ok {
		t.Error("Remove left the secret in the storage")
	}
	if !manager.IsTokenValid("other", untouched) {
		t.Error("Remove invalidated the token of another id")
	}
	manager.Remove("form") // removing twice is harmless
	manager.Remove("never-created")

	if afterRemove := manager.Token("form"); !manager.IsTokenValid("form", afterRemove) || manager.IsTokenValid("form", refreshed) {
		t.Error("Token after Remove did not start from a new secret")
	}
}

func TestManagerWithoutStorageFailsClosed(t *testing.T) {
	valid := csrf.NewManager(csrf.NewMemoryStorage()).Token("form")

	for name, manager := range map[string]*csrf.Manager{
		"nil manager": nil,
		"zero value":  {},
		"nil storage": csrf.NewManager(nil),
	} {
		t.Run(name, func(t *testing.T) {
			if got := manager.Token("form"); got != "" {
				t.Errorf("Token() = %q, want empty", got)
			}
			if got := manager.Refresh("form"); got != "" {
				t.Errorf("Refresh() = %q, want empty", got)
			}
			manager.Remove("form")
			for _, value := range []string{"", valid, strings.Repeat("A", csrf.TokenLength)} {
				if manager.IsTokenValid("form", value) {
					t.Errorf("IsTokenValid(%q) = true without storage", value)
				}
			}
		})
	}
}

func TestForeignStoredValues(t *testing.T) {
	zeroToken := base64.RawURLEncoding.EncodeToString(make([]byte, 64))

	tests := []struct {
		name   string
		stored string
	}{
		{"empty", ""},
		{"not base64", "not a secret!"},
		{"too short", base64.RawURLEncoding.EncodeToString(make([]byte, 31))},
		{"too long", base64.RawURLEncoding.EncodeToString(make([]byte, 33))},
		{"padded", base64.URLEncoding.EncodeToString(make([]byte, 32))},
		{"trailing newline", base64.RawURLEncoding.EncodeToString(make([]byte, 32)) + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			storage := csrf.NewMemoryStorage()
			storage.Set("form", tt.stored)
			manager := csrf.NewManager(storage)

			// A value the manager did not write validates nothing — not even
			// the all-zero token that would match an all-zero secret.
			for _, value := range []string{"", tt.stored, zeroToken} {
				if manager.IsTokenValid("form", value) {
					t.Errorf("IsTokenValid(%q) = true against a foreign stored value", value)
				}
			}

			token := manager.Token("form")
			if !manager.IsTokenValid("form", token) {
				t.Error("Token did not replace the foreign value by a usable secret")
			}
			if current, _ := storage.Get("form"); current == tt.stored {
				t.Error("the foreign value is still stored")
			}
		})
	}
}

func TestTokensAreBoundToTheirStorage(t *testing.T) {
	alice := csrf.NewManager(csrf.NewMemoryStorage())
	mallory := csrf.NewManager(csrf.NewMemoryStorage())

	aliceToken := alice.Token("transfer")
	malloryToken := mallory.Token("transfer")

	if alice.IsTokenValid("transfer", malloryToken) {
		t.Error("a token of another client's storage was accepted")
	}
	if !alice.IsTokenValid("transfer", aliceToken) || !mallory.IsTokenValid("transfer", malloryToken) {
		t.Error("clients cannot validate their own tokens")
	}

	// Two managers over the same storage — one per request — agree.
	shared := csrf.NewMemoryStorage()
	token := csrf.NewManager(shared).Token("form")
	if !csrf.NewManager(shared).IsTokenValid("form", token) {
		t.Error("a token is not valid for another manager of the same storage")
	}
}

func TestManagerConcurrency(t *testing.T) {
	manager := csrf.NewManager(csrf.NewMemoryStorage())

	const goroutines = 32
	tokens := make([][]string, goroutines)
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				token := manager.Token("shared")
				tokens[i] = append(tokens[i], token)
				if !manager.IsTokenValid("shared", token) {
					t.Error("a token is not valid right after being issued")
				}
				// Unrelated ids churn in parallel.
				own := fmt.Sprintf("own-%d", i)
				manager.IsTokenValid(own, manager.Refresh(own))
				manager.Remove(own)
			}
		}()
	}
	wg.Wait()

	// The secret was created exactly once: no goroutine lost the race and
	// received a token of an overwritten secret.
	for i := range tokens {
		for _, token := range tokens[i] {
			if !manager.IsTokenValid("shared", token) {
				t.Fatalf("goroutine %d holds a token of a secret that was overwritten", i)
			}
		}
	}
}

func TestMemoryStorage(t *testing.T) {
	for name, storage := range map[string]*csrf.MemoryStorage{
		"NewMemoryStorage": csrf.NewMemoryStorage(),
		"zero value":       {},
	} {
		t.Run(name, func(t *testing.T) {
			if value, ok := storage.Get("a"); ok || value != "" {
				t.Errorf("Get on an empty storage = %q, %t", value, ok)
			}
			storage.Remove("a")
			storage.Clear()

			storage.Set("a", "1")
			storage.Set("b", "")
			storage.Set("a", "2")
			if value, ok := storage.Get("a"); !ok || value != "2" {
				t.Errorf("Get(a) = %q, %t; want 2, true", value, ok)
			}
			if value, ok := storage.Get("b"); !ok || value != "" {
				t.Errorf("Get(b) = %q, %t; want an empty value that exists", value, ok)
			}

			storage.Remove("a")
			if _, ok := storage.Get("a"); ok {
				t.Error("Get(a) after Remove")
			}
			if _, ok := storage.Get("b"); !ok {
				t.Error("Remove(a) removed b")
			}

			storage.Set("c", "3")
			storage.Clear()
			for _, id := range []string{"a", "b", "c"} {
				if _, ok := storage.Get(id); ok {
					t.Errorf("Get(%s) after Clear", id)
				}
			}
			storage.Set("d", "4")
			if value, _ := storage.Get("d"); value != "4" {
				t.Error("storage is unusable after Clear")
			}
		})
	}
}

func TestClearingTheStorageInvalidatesEveryToken(t *testing.T) {
	storage := csrf.NewMemoryStorage()
	manager := csrf.NewManager(storage)
	tokens := map[string]string{"authenticate": manager.Token("authenticate"), "logout": manager.Token("logout")}

	var clearable csrf.ClearableStorage = storage
	clearable.Clear()

	for id, token := range tokens {
		if manager.IsTokenValid(id, token) {
			t.Errorf("token of %q survived Clear", id)
		}
	}
}
