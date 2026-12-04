package security_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/MakFly/symfony-go/security"
)

// Compile-time checks of the contract between the types of the package.
var (
	_ security.PasswordAuthenticatedUser = security.InMemoryUser{}
	_ security.PasswordAuthenticatedUser = (*security.InMemoryUser)(nil)
	_ security.UserProvider              = (*security.InMemoryUserProvider)(nil)
	_ security.PasswordUpgrader          = (*security.InMemoryUserProvider)(nil)
	_ security.UserProvider              = (*security.ChainUserProvider)(nil)
	_ security.PasswordUpgrader          = (*security.ChainUserProvider)(nil)
	_ security.UserChecker               = (*security.ChainUserChecker)(nil)
)

func mustProvider(t *testing.T, users ...security.InMemoryUser) *security.InMemoryUserProvider {
	t.Helper()
	provider, err := security.NewInMemoryUserProvider(users...)
	if err != nil {
		t.Fatalf("NewInMemoryUserProvider: %v", err)
	}
	return provider
}

func TestInMemoryUserProviderLoad(t *testing.T) {
	ctx := context.Background()
	provider := mustProvider(t,
		security.InMemoryUser{Identifier: "alice", HashedPassword: "hash-a", UserRoles: []string{"ROLE_ADMIN"}},
		security.InMemoryUser{Identifier: "bob", HashedPassword: "hash-b"},
	)

	tests := []struct {
		identifier string
		found      bool
	}{
		{"alice", true},
		{"bob", true},
		{"ALICE", false}, // identifiers are matched exactly
		{"alice ", false},
		{"", false},
		{"carol", false},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%q", tt.identifier), func(t *testing.T) {
			user, err := provider.LoadUserByIdentifier(ctx, tt.identifier)
			if !tt.found {
				if user != nil {
					t.Errorf("user = %v, want nil", user)
				}
				if !errors.Is(err, security.ErrUserNotFound) || !errors.Is(err, security.ErrAuthentication) {
					t.Errorf("err = %v, want ErrUserNotFound", err)
				}
				if security.SafeMessage(err) != security.MessageInvalidCredentials {
					t.Errorf("SafeMessage = %q", security.SafeMessage(err))
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if user.UserIdentifier() != tt.identifier {
				t.Errorf("UserIdentifier() = %q", user.UserIdentifier())
			}
		})
	}
}

func TestInMemoryUserProviderReturnsCopies(t *testing.T) {
	ctx := context.Background()
	roles := []string{"ROLE_USER"}
	provider := mustProvider(t, security.InMemoryUser{Identifier: "alice", HashedPassword: "hash", UserRoles: roles})

	roles[0] = "ROLE_SUPER_ADMIN" // the caller's slice must not be retained

	first, _ := provider.LoadUserByIdentifier(ctx, "alice")
	loaded := first.(*security.InMemoryUser)
	loaded.UserRoles[0] = "ROLE_SUPER_ADMIN"
	loaded.HashedPassword = "tampered"
	first.Roles()[0] = "ROLE_SUPER_ADMIN"

	second, _ := provider.LoadUserByIdentifier(ctx, "alice")
	if got := second.Roles(); len(got) != 1 || got[0] != "ROLE_USER" {
		t.Errorf("roles were modified through a loaded user: %v", got)
	}
	if got := second.(security.PasswordAuthenticatedUser).Password(); got != "hash" {
		t.Errorf("password hash was modified through a loaded user: %q", got)
	}
}

func TestInMemoryUserProviderRejectsInvalidUsers(t *testing.T) {
	tests := []struct {
		name  string
		users []security.InMemoryUser
	}{
		{"empty identifier", []security.InMemoryUser{{Identifier: ""}}},
		{"duplicate identifier", []security.InMemoryUser{{Identifier: "alice"}, {Identifier: "alice", HashedPassword: "other"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider, err := security.NewInMemoryUserProvider(tt.users...)
			if err == nil || provider != nil {
				t.Errorf("NewInMemoryUserProvider() = %v, %v; want an error", provider, err)
			}
		})
	}

	var zero security.InMemoryUserProvider
	if err := zero.CreateUser(security.InMemoryUser{Identifier: "alice"}); err != nil {
		t.Fatalf("CreateUser on the zero value: %v", err)
	}
	if err := zero.CreateUser(security.InMemoryUser{Identifier: "alice"}); err == nil {
		t.Error("CreateUser accepted a duplicate")
	}
	var nilProvider *security.InMemoryUserProvider
	if err := nilProvider.CreateUser(security.InMemoryUser{Identifier: "alice"}); err == nil {
		t.Error("CreateUser on a nil provider did not fail")
	}
	if _, err := nilProvider.LoadUserByIdentifier(context.Background(), "alice"); !errors.Is(err, security.ErrUserNotFound) {
		t.Errorf("nil provider: err = %v, want ErrUserNotFound", err)
	}
}

type otherUser struct{ id string }

func (u otherUser) UserIdentifier() string { return u.id }
func (u otherUser) Roles() []string        { return nil }
func (u otherUser) Password() string       { return "x" }

func TestInMemoryUserProviderUpgradePassword(t *testing.T) {
	ctx := context.Background()
	provider := mustProvider(t, security.InMemoryUser{Identifier: "alice", HashedPassword: "old", UserRoles: []string{"ROLE_USER"}})

	tests := []struct {
		name        string
		user        security.PasswordAuthenticatedUser
		hash        string
		unsupported bool
		wantErr     bool
		wantStored  string
	}{
		{"foreign user type", otherUser{"alice"}, "new", true, true, "old"},
		{"unknown user", security.InMemoryUser{Identifier: "carol"}, "new", true, true, "old"},
		{"nil user", nil, "new", true, true, "old"},
		{"empty hash", security.InMemoryUser{Identifier: "alice"}, "", false, true, "old"},
		{"value user", security.InMemoryUser{Identifier: "alice"}, "new-1", false, false, "new-1"},
		{"pointer user", &security.InMemoryUser{Identifier: "alice"}, "new-2", false, false, "new-2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := provider.UpgradePassword(ctx, tt.user, tt.hash)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %t", err, tt.wantErr)
			}
			if got := errors.Is(err, security.ErrUnsupportedUser); got != tt.unsupported {
				t.Errorf("errors.Is(err, ErrUnsupportedUser) = %t, want %t", got, tt.unsupported)
			}
			user, _ := provider.LoadUserByIdentifier(ctx, "alice")
			if got := user.(security.PasswordAuthenticatedUser).Password(); got != tt.wantStored {
				t.Errorf("stored hash = %q, want %q", got, tt.wantStored)
			}
			if got := user.Roles(); len(got) != 1 || got[0] != "ROLE_USER" {
				t.Errorf("roles changed after upgrade: %v", got)
			}
		})
	}
}

func TestInMemoryUserProviderConcurrency(t *testing.T) {
	ctx := context.Background()
	provider := mustProvider(t, security.InMemoryUser{Identifier: "alice", HashedPassword: "h"})

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 50 {
				_ = provider.CreateUser(security.InMemoryUser{Identifier: fmt.Sprintf("user-%d-%d", i, j)})
				if _, err := provider.LoadUserByIdentifier(ctx, "alice"); err != nil {
					t.Errorf("LoadUserByIdentifier: %v", err)
				}
				_ = provider.UpgradePassword(ctx, security.InMemoryUser{Identifier: "alice"}, fmt.Sprintf("h-%d-%d", i, j))
			}
		}()
	}
	wg.Wait()
}

func TestInMemoryUserRedactsPasswordHash(t *testing.T) {
	const hash = "$pbkdf2-sha256$i=600000$c2FsdA$aGFzaA"
	user := security.InMemoryUser{Identifier: "alice", HashedPassword: hash, UserRoles: []string{"ROLE_USER"}}

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	logger.Info("login", "user", user, "pointer", &user)

	outputs := map[string]string{
		"%v":   fmt.Sprintf("%v", user),
		"%+v":  fmt.Sprintf("%+v", user),
		"%#v":  fmt.Sprintf("%#v", user),
		"%s":   fmt.Sprintf("%s", &user),
		"%+v*": fmt.Sprintf("%+v", &user),
		"%#v*": fmt.Sprintf("%#v", &user),
		"slog": logs.String(),
	}
	for format, output := range outputs {
		if strings.Contains(output, "pbkdf2") || strings.Contains(output, "aGFzaA") {
			t.Errorf("%s leaks the password hash: %s", format, output)
		}
		if !strings.Contains(output, "alice") {
			t.Errorf("%s does not mention the identifier: %s", format, output)
		}
	}
}

type failingProvider struct{ err error }

func (p failingProvider) LoadUserByIdentifier(context.Context, string) (security.User, error) {
	return nil, p.err
}

// brokenProvider breaks the UserProvider contract by returning neither a user
// nor an error.
type brokenProvider struct{}

func (brokenProvider) LoadUserByIdentifier(context.Context, string) (security.User, error) {
	return nil, nil
}

func TestChainUserProviderLoad(t *testing.T) {
	ctx := context.Background()
	first := mustProvider(t, security.InMemoryUser{Identifier: "alice", HashedPassword: "first"})
	second := mustProvider(t,
		security.InMemoryUser{Identifier: "alice", HashedPassword: "second"},
		security.InMemoryUser{Identifier: "bob", HashedPassword: "second"},
	)
	down := errors.New("database is down")

	tests := []struct {
		name       string
		chain      *security.ChainUserProvider
		identifier string
		wantHash   string
		wantErr    error
	}{
		{"first provider wins", security.NewChainUserProvider(first, second), "alice", "first", nil},
		{"falls through to the next provider", security.NewChainUserProvider(first, second), "bob", "second", nil},
		{"unknown everywhere", security.NewChainUserProvider(first, second), "carol", "", security.ErrUserNotFound},
		{"bare sentinel is a miss", security.NewChainUserProvider(failingProvider{security.ErrUserNotFound}, second), "bob", "second", nil},
		{"wrapped sentinel is a miss", security.NewChainUserProvider(failingProvider{fmt.Errorf("sql: %w", security.ErrUserNotFound)}, second), "bob", "second", nil},
		{"provider failure stops the chain", security.NewChainUserProvider(failingProvider{down}, second), "bob", "", down},
		{"failure after a miss", security.NewChainUserProvider(first, failingProvider{down}), "bob", "", down},
		{"failure is not reached after a hit", security.NewChainUserProvider(first, failingProvider{down}), "alice", "first", nil},
		{"provider breaking the contract is skipped", security.NewChainUserProvider(brokenProvider{}, second), "bob", "second", nil},
		{"only a broken provider", security.NewChainUserProvider(brokenProvider{}), "bob", "", security.ErrUserNotFound},
		{"nil providers are ignored", security.NewChainUserProvider(nil, second, nil), "bob", "second", nil},
		{"empty chain", security.NewChainUserProvider(), "alice", "", security.ErrUserNotFound},
		{"zero value", &security.ChainUserProvider{}, "alice", "", security.ErrUserNotFound},
		{"nil chain", nil, "alice", "", security.ErrUserNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			user, err := tt.chain.LoadUserByIdentifier(ctx, tt.identifier)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				if user != nil {
					t.Errorf("user = %v, want nil", user)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := user.(security.PasswordAuthenticatedUser).Password(); got != tt.wantHash {
				t.Errorf("password = %q, want %q", got, tt.wantHash)
			}
		})
	}
}

type failingUpgrader struct {
	failingProvider
	upgradeErr error
}

func (p failingUpgrader) UpgradePassword(context.Context, security.PasswordAuthenticatedUser, string) error {
	return p.upgradeErr
}

func TestChainUserProviderUpgradePassword(t *testing.T) {
	ctx := context.Background()
	disk := errors.New("disk full")
	alice := security.InMemoryUser{Identifier: "alice"}

	t.Run("first supporting provider is upgraded", func(t *testing.T) {
		first := mustProvider(t, security.InMemoryUser{Identifier: "bob", HashedPassword: "old"})
		second := mustProvider(t, security.InMemoryUser{Identifier: "alice", HashedPassword: "old"})
		chain := security.NewChainUserProvider(failingProvider{security.ErrUserNotFound}, first, second)

		if err := chain.UpgradePassword(ctx, alice, "new"); err != nil {
			t.Fatalf("UpgradePassword: %v", err)
		}
		user, _ := second.LoadUserByIdentifier(ctx, "alice")
		if got := user.(security.PasswordAuthenticatedUser).Password(); got != "new" {
			t.Errorf("hash = %q, want new", got)
		}
		user, _ = first.LoadUserByIdentifier(ctx, "bob")
		if got := user.(security.PasswordAuthenticatedUser).Password(); got != "old" {
			t.Errorf("another user's hash changed: %q", got)
		}
	})

	tests := []struct {
		name        string
		chain       *security.ChainUserProvider
		wantErr     error
		unsupported bool
	}{
		{"no upgrader in the chain", security.NewChainUserProvider(failingProvider{}), security.ErrUnsupportedUser, true},
		{"nobody supports the user", security.NewChainUserProvider(mustProvider(t)), security.ErrUnsupportedUser, true},
		{"upgrader failure is returned", security.NewChainUserProvider(failingUpgrader{upgradeErr: disk}, mustProvider(t, alice)), disk, false},
		{"empty chain", security.NewChainUserProvider(), security.ErrUnsupportedUser, true},
		{"nil chain", nil, security.ErrUnsupportedUser, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.chain.UpgradePassword(ctx, alice, "new")
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want %v", err, tt.wantErr)
			}
			if got := errors.Is(err, security.ErrUnsupportedUser); got != tt.unsupported {
				t.Errorf("errors.Is(err, ErrUnsupportedUser) = %t, want %t", got, tt.unsupported)
			}
		})
	}
}

type recordingChecker struct {
	name    string
	calls   *[]string
	preErr  error
	postErr error
}

func (c recordingChecker) CheckPreAuth(security.User) error {
	*c.calls = append(*c.calls, c.name+".pre")
	return c.preErr
}

func (c recordingChecker) CheckPostAuth(security.User, *security.Token) error {
	*c.calls = append(*c.calls, c.name+".post")
	return c.postErr
}

func TestChainUserChecker(t *testing.T) {
	user := security.InMemoryUser{Identifier: "alice"}
	token := security.NewToken(user, "main", nil)
	locked := security.NewAccountStatusError(security.MessageAccountLocked)

	var calls []string
	chain := security.NewChainUserChecker(
		recordingChecker{name: "a", calls: &calls},
		nil,
		recordingChecker{name: "b", calls: &calls, preErr: locked, postErr: locked},
		recordingChecker{name: "c", calls: &calls},
	)

	if err := chain.CheckPreAuth(user); err != locked {
		t.Errorf("CheckPreAuth = %v, want the error of the second checker", err)
	}
	if err := chain.CheckPostAuth(user, token); err != locked {
		t.Errorf("CheckPostAuth = %v, want the error of the second checker", err)
	}
	if got, want := strings.Join(calls, ","), "a.pre,b.pre,a.post,b.post"; got != want {
		t.Errorf("calls = %s, want %s (the chain stops at the first error)", got, want)
	}

	for name, empty := range map[string]*security.ChainUserChecker{
		"empty": security.NewChainUserChecker(),
		"zero":  {},
		"nil":   nil,
	} {
		if err := empty.CheckPreAuth(user); err != nil {
			t.Errorf("%s chain: CheckPreAuth = %v", name, err)
		}
		if err := empty.CheckPostAuth(user, nil); err != nil {
			t.Errorf("%s chain: CheckPostAuth = %v", name, err)
		}
	}
}

type equatableUser struct {
	otherUser
	equal bool
}

func (u equatableUser) IsEqualTo(security.User) bool { return u.equal }

type passwordlessUser struct {
	id    string
	roles []string
}

func (u passwordlessUser) UserIdentifier() string { return u.id }
func (u passwordlessUser) Roles() []string        { return u.roles }

func TestUserHasChanged(t *testing.T) {
	base := security.InMemoryUser{Identifier: "alice", HashedPassword: "hash", UserRoles: []string{"ROLE_USER", "ROLE_EDITOR"}}

	tests := []struct {
		name      string
		original  security.User
		refreshed security.User
		want      bool
	}{
		{"identical", base, base, false},
		{"value and pointer", base, &base, false},
		{"roles in another order", base, security.InMemoryUser{Identifier: "alice", HashedPassword: "hash", UserRoles: []string{"ROLE_EDITOR", "ROLE_USER"}}, false},
		{"duplicated roles", base, security.InMemoryUser{Identifier: "alice", HashedPassword: "hash", UserRoles: []string{"ROLE_EDITOR", "ROLE_USER", "ROLE_USER"}}, false},
		{"password changed", base, security.InMemoryUser{Identifier: "alice", HashedPassword: "other", UserRoles: base.UserRoles}, true},
		{"password removed", base, security.InMemoryUser{Identifier: "alice", UserRoles: base.UserRoles}, true},
		{"identifier changed", base, security.InMemoryUser{Identifier: "alice2", HashedPassword: "hash", UserRoles: base.UserRoles}, true},
		{"role removed", base, security.InMemoryUser{Identifier: "alice", HashedPassword: "hash", UserRoles: []string{"ROLE_USER"}}, true},
		{"role added", base, security.InMemoryUser{Identifier: "alice", HashedPassword: "hash", UserRoles: []string{"ROLE_USER", "ROLE_EDITOR", "ROLE_ADMIN"}}, true},
		{"all roles removed", base, security.InMemoryUser{Identifier: "alice", HashedPassword: "hash"}, true},
		{"became passwordless", base, passwordlessUser{"alice", base.UserRoles}, true},
		{"gained a password", passwordlessUser{"alice", base.UserRoles}, base, true},
		{"passwordless unchanged", passwordlessUser{"alice", nil}, passwordlessUser{"alice", []string{}}, false},
		{"equatable says equal despite differences", equatableUser{otherUser{"alice"}, true}, base, false},
		{"equatable says different despite equality", equatableUser{otherUser{"alice"}, false}, equatableUser{otherUser{"alice"}, false}, true},
		{"both nil", nil, nil, false},
		{"original nil", nil, base, true},
		{"refreshed nil", base, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := security.UserHasChanged(tt.original, tt.refreshed); got != tt.want {
				t.Errorf("UserHasChanged() = %t, want %t", got, tt.want)
			}
		})
	}
}
