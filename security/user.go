package security

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
)

// MaxUserIdentifierLength is the longest identifier a login form should accept
// before calling a [UserProvider] (Symfony: UserBadge::MAX_USERNAME_LENGTH).
// It is not enforced by this package.
const MaxUserIdentifierLength = 4096

// User is an authenticated principal (Symfony: UserInterface).
//
// Implementations must be safe for concurrent reads: a user is shared by every
// goroutine that holds its [Token].
type User interface {
	// UserIdentifier returns the unique, public identifier of the user:
	// e-mail, username, API key id...
	UserIdentifier() string
	// Roles returns the roles granted to the user, e.g. "ROLE_USER".
	Roles() []string
}

// PasswordAuthenticatedUser is a [User] that logs in with a password
// (Symfony: PasswordAuthenticatedUserInterface).
type PasswordAuthenticatedUser interface {
	User
	// Password returns the HASHED password, never the plain one.
	Password() string
}

// EquatableUser lets a user decide whether a freshly reloaded user is still
// the same account (Symfony: EquatableInterface). See [UserHasChanged].
type EquatableUser interface {
	// IsEqualTo reports whether other represents the same, unchanged account.
	IsEqualTo(other User) bool
}

// UserProvider loads users from wherever they are stored
// (Symfony: UserProviderInterface).
type UserProvider interface {
	// LoadUserByIdentifier returns the user with the given identifier. When
	// there is none, the error matches errors.Is(err, ErrUserNotFound); any
	// other error means the lookup itself failed.
	LoadUserByIdentifier(ctx context.Context, identifier string) (User, error)
}

// PasswordUpgrader is optionally implemented by a [UserProvider] able to store
// a new password hash after a successful login whose hash needs a rehash
// (Symfony: PasswordUpgraderInterface).
type PasswordUpgrader interface {
	// UpgradePassword stores newHashedPassword for user. It returns an error
	// matching [ErrUnsupportedUser] when the user is not managed by this
	// provider.
	UpgradePassword(ctx context.Context, user PasswordAuthenticatedUser, newHashedPassword string) error
}

// UserChecker runs account status checks around authentication
// (Symfony: UserCheckerInterface). Both methods return nil to let the user in,
// or an error — usually built with [NewAccountStatusError] — to reject it.
type UserChecker interface {
	// CheckPreAuth runs before the credentials are verified. A distinctive
	// public message returned from here reveals that the account exists.
	CheckPreAuth(user User) error
	// CheckPostAuth runs after the credentials were verified, with the token
	// that is about to be stored.
	CheckPostAuth(user User, token *Token) error
}

// ChainUserChecker runs several checkers in order and stops at the first
// error (Symfony: ChainUserChecker). The zero value checks nothing.
type ChainUserChecker struct {
	checkers []UserChecker
}

// NewChainUserChecker returns a checker running checkers in order. Nil
// checkers are ignored.
func NewChainUserChecker(checkers ...UserChecker) *ChainUserChecker {
	chain := &ChainUserChecker{}
	for _, checker := range checkers {
		if checker != nil {
			chain.checkers = append(chain.checkers, checker)
		}
	}
	return chain
}

// CheckPreAuth implements [UserChecker].
func (c *ChainUserChecker) CheckPreAuth(user User) error {
	if c == nil {
		return nil
	}
	for _, checker := range c.checkers {
		if err := checker.CheckPreAuth(user); err != nil {
			return err
		}
	}
	return nil
}

// CheckPostAuth implements [UserChecker].
func (c *ChainUserChecker) CheckPostAuth(user User, token *Token) error {
	if c == nil {
		return nil
	}
	for _, checker := range c.checkers {
		if err := checker.CheckPostAuth(user, token); err != nil {
			return err
		}
	}
	return nil
}

// UserHasChanged reports whether refreshed, reloaded from a [UserProvider],
// differs from original in a way that must invalidate a stored [Token]
// (Symfony: the hasUserChanged check of the session ContextListener).
//
// When original implements [EquatableUser] its answer is final. Otherwise the
// users differ when their identifiers differ, when their password hashes
// differ (compared in constant time; a user without password differs from one
// with a password), or when their sets of roles differ.
//
// Two nil users are equal; a nil and a non-nil user differ.
func UserHasChanged(original, refreshed User) bool {
	if original == nil || refreshed == nil {
		return original != nil || refreshed != nil
	}
	if equatable, ok := original.(EquatableUser); ok {
		return !equatable.IsEqualTo(refreshed)
	}

	originalPassword, originalHasPassword := original.(PasswordAuthenticatedUser)
	refreshedPassword, refreshedHasPassword := refreshed.(PasswordAuthenticatedUser)
	if originalHasPassword != refreshedHasPassword {
		return true
	}
	if originalHasPassword && subtle.ConstantTimeCompare([]byte(originalPassword.Password()), []byte(refreshedPassword.Password())) != 1 {
		return true
	}

	if original.UserIdentifier() != refreshed.UserIdentifier() {
		return true
	}
	return !sameRoleSet(original.Roles(), refreshed.Roles())
}

func sameRoleSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

// InMemoryUser is the user of the [InMemoryUserProvider]
// (Symfony: InMemoryUser). It implements [PasswordAuthenticatedUser].
//
// Its textual and structured-log representations redact the password hash.
type InMemoryUser struct {
	// Identifier is the unique identifier of the user.
	Identifier string
	// HashedPassword is the password hash, as produced by a
	// passwordhasher.Hasher. An empty hash can never be verified.
	HashedPassword string
	// UserRoles are the roles of the user.
	UserRoles []string
}

// UserIdentifier implements [User].
func (u InMemoryUser) UserIdentifier() string { return u.Identifier }

// Roles implements [User]. It returns a copy.
func (u InMemoryUser) Roles() []string { return slices.Clone(u.UserRoles) }

// Password implements [PasswordAuthenticatedUser].
func (u InMemoryUser) Password() string { return u.HashedPassword }

// String implements [fmt.Stringer] without the password hash.
func (u InMemoryUser) String() string {
	return fmt.Sprintf("InMemoryUser(%q, roles=%q)", u.Identifier, u.UserRoles)
}

// GoString implements [fmt.GoStringer] without the password hash.
func (u InMemoryUser) GoString() string { return u.String() }

// LogValue implements [slog.LogValuer] without the password hash.
func (u InMemoryUser) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("identifier", u.Identifier),
		slog.Any("roles", slices.Clone(u.UserRoles)),
	)
}

func (u InMemoryUser) clone() *InMemoryUser {
	u.UserRoles = slices.Clone(u.UserRoles)
	return &u
}

// InMemoryUserProvider serves users from memory (Symfony: the "memory" user
// provider). It is meant for tests, prototypes and a handful of back-office
// accounts declared in configuration.
//
// Unlike Symfony's provider, identifiers are matched exactly: they are not
// lower-cased. The zero value is an empty provider.
type InMemoryUserProvider struct {
	mu    sync.RWMutex
	users map[string]*InMemoryUser
}

// NewInMemoryUserProvider returns a provider serving users. It fails when an
// identifier is empty or declared twice.
func NewInMemoryUserProvider(users ...InMemoryUser) (*InMemoryUserProvider, error) {
	provider := &InMemoryUserProvider{}
	for _, user := range users {
		if err := provider.CreateUser(user); err != nil {
			return nil, err
		}
	}
	return provider, nil
}

// CreateUser adds a user (Symfony: InMemoryUserProvider::createUser). It fails
// when the identifier is empty or already taken: silently replacing an account
// would be a security hazard.
func (p *InMemoryUserProvider) CreateUser(user InMemoryUser) error {
	if p == nil {
		return errors.New("security: nil InMemoryUserProvider")
	}
	if user.Identifier == "" {
		return errors.New("security: in-memory user with an empty identifier")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := p.users[user.Identifier]; exists {
		return fmt.Errorf("security: in-memory user %q is declared twice", user.Identifier)
	}
	if p.users == nil {
		p.users = make(map[string]*InMemoryUser)
	}
	p.users[user.Identifier] = user.clone()
	return nil
}

// LoadUserByIdentifier implements [UserProvider]. The returned user is a
// *[InMemoryUser] copy: modifying it does not affect the provider.
func (p *InMemoryUserProvider) LoadUserByIdentifier(_ context.Context, identifier string) (User, error) {
	if p == nil {
		return nil, NewUserNotFoundError(identifier)
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	user, ok := p.users[identifier]
	if !ok {
		return nil, NewUserNotFoundError(identifier)
	}
	return user.clone(), nil
}

// UpgradePassword implements [PasswordUpgrader]: it replaces the stored hash,
// in memory only. It returns an error matching [ErrUnsupportedUser] when user
// is not an [InMemoryUser] known to this provider.
func (p *InMemoryUserProvider) UpgradePassword(_ context.Context, user PasswordAuthenticatedUser, newHashedPassword string) error {
	switch user.(type) {
	case InMemoryUser, *InMemoryUser:
	default:
		return fmt.Errorf("%w: %T is not an InMemoryUser", ErrUnsupportedUser, user)
	}
	if p == nil {
		return ErrUnsupportedUser
	}
	if newHashedPassword == "" {
		return errors.New("security: refusing to store an empty password hash")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	stored, ok := p.users[user.UserIdentifier()]
	if !ok {
		return fmt.Errorf("%w: unknown in-memory user", ErrUnsupportedUser)
	}
	upgraded := stored.clone()
	upgraded.HashedPassword = newHashedPassword
	p.users[upgraded.Identifier] = upgraded
	return nil
}

// ChainUserProvider asks several providers in turn
// (Symfony: ChainUserProvider). The zero value knows no user.
type ChainUserProvider struct {
	providers []UserProvider
}

// NewChainUserProvider returns a provider trying providers in order. Nil
// providers are ignored.
func NewChainUserProvider(providers ...UserProvider) *ChainUserProvider {
	chain := &ChainUserProvider{}
	for _, provider := range providers {
		if provider != nil {
			chain.providers = append(chain.providers, provider)
		}
	}
	return chain
}

// LoadUserByIdentifier implements [UserProvider]. It returns the user of the
// first provider that knows the identifier. A provider failing with anything
// but [ErrUserNotFound] stops the chain and its error is returned: a broken
// provider must not silently change who can log in.
func (c *ChainUserProvider) LoadUserByIdentifier(ctx context.Context, identifier string) (User, error) {
	if c != nil {
		for _, provider := range c.providers {
			user, err := provider.LoadUserByIdentifier(ctx, identifier)
			if err == nil {
				if user == nil {
					// A provider breaking its contract must not yield a
					// nil user that callers would dereference.
					continue
				}
				return user, nil
			}
			if !errors.Is(err, ErrUserNotFound) {
				return nil, err
			}
		}
	}
	return nil, NewUserNotFoundError(identifier)
}

// UpgradePassword implements [PasswordUpgrader] by forwarding to every
// provider that implements it, until one accepts the user. Providers answering
// [ErrUnsupportedUser] are skipped; any other error is returned. When no
// provider accepts the user the error matches [ErrUnsupportedUser].
func (c *ChainUserProvider) UpgradePassword(ctx context.Context, user PasswordAuthenticatedUser, newHashedPassword string) error {
	if c != nil {
		for _, provider := range c.providers {
			upgrader, ok := provider.(PasswordUpgrader)
			if !ok {
				continue
			}
			err := upgrader.UpgradePassword(ctx, user, newHashedPassword)
			if err == nil {
				return nil
			}
			if !errors.Is(err, ErrUnsupportedUser) {
				return err
			}
		}
	}
	return fmt.Errorf("%w: no provider of the chain can upgrade the password", ErrUnsupportedUser)
}
