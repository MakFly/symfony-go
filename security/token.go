package security

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
)

// Token is the result of a successful authentication: a user, the firewall
// that authenticated it and the roles it was granted
// (Symfony: TokenInterface and its implementations).
//
// A Token is immutable and safe for concurrent use. A nil *Token means
// "anonymous / not authenticated": every method accepts a nil receiver and
// returns the zero value.
//
// Its textual and structured-log representations only expose the user
// identifier, the firewall and the roles — never the user value itself, which
// usually holds a password hash.
type Token struct {
	user       User
	firewall   string
	roles      []string
	remembered bool
	original   *Token
	attributes map[string]any
}

// NewToken returns the token of a user that just proved its identity during
// the current session (Symfony: UsernamePasswordToken, PostAuthenticationToken).
//
// roles defaults to user.Roles() when nil; a non-nil empty slice means "no
// role at all". The slice is copied.
//
// A nil user yields a nil token, i.e. anonymous: there is no such thing as an
// authenticated token without a user. Only a nil interface is detected; a nil
// pointer wrapped in a non-nil User is the caller's bug.
func NewToken(user User, firewall string, roles []string) *Token {
	if user == nil {
		return nil
	}
	if roles == nil {
		roles = user.Roles()
	}
	return &Token{user: user, firewall: firewall, roles: slices.Clone(roles)}
}

// NewRememberMeToken returns the token of a user recognised from a
// remember-me cookie rather than fresh credentials
// (Symfony: RememberMeToken). [Token.IsRemembered] reports true, so the token
// satisfies [IsAuthenticatedRemembered] but not [IsAuthenticatedFully].
//
// Arguments behave as in [NewToken].
func NewRememberMeToken(user User, firewall string, roles []string) *Token {
	token := NewToken(user, firewall, roles)
	if token != nil {
		token.remembered = true
	}
	return token
}

// NewSwitchUserToken returns the token of an impersonation: user is the
// impersonated account and original the token of the impersonator
// (Symfony: SwitchUserToken). The token satisfies [IsImpersonator].
//
// It returns nil when user or original is nil: only an authenticated user can
// impersonate. Other arguments behave as in [NewToken].
func NewSwitchUserToken(user User, firewall string, roles []string, original *Token) *Token {
	if original == nil {
		return nil
	}
	token := NewToken(user, firewall, roles)
	if token != nil {
		token.original = original
	}
	return token
}

// User returns the authenticated user, or nil for a nil token.
func (t *Token) User() User {
	if t == nil {
		return nil
	}
	return t.user
}

// UserIdentifier returns the identifier of the user, or "" for a nil token.
func (t *Token) UserIdentifier() string {
	if t == nil {
		return ""
	}
	return t.user.UserIdentifier()
}

// RoleNames returns a copy of the roles granted to the token, without the
// roles inherited through a [RoleHierarchy] (Symfony: getRoleNames).
func (t *Token) RoleNames() []string {
	if t == nil {
		return nil
	}
	return slices.Clone(t.roles)
}

// Firewall returns the name of the firewall that created the token
// (Symfony: getFirewallName).
func (t *Token) Firewall() string {
	if t == nil {
		return ""
	}
	return t.firewall
}

// IsRemembered reports whether the token comes from a remember-me cookie.
func (t *Token) IsRemembered() bool {
	return t != nil && t.remembered
}

// OriginalToken returns the token of the impersonator when the token was
// created by [NewSwitchUserToken], and nil otherwise
// (Symfony: SwitchUserToken::getOriginalToken).
func (t *Token) OriginalToken() *Token {
	if t == nil {
		return nil
	}
	return t.original
}

// Attribute returns the attribute stored under key
// (Symfony: TokenInterface::getAttribute).
func (t *Token) Attribute(key string) (any, bool) {
	if t == nil {
		return nil, false
	}
	value, ok := t.attributes[key]
	return value, ok
}

// WithAttribute returns a copy of the token carrying the attribute; the
// receiver is left untouched. The value is stored as is: do not mutate it
// afterwards. A nil token stays nil — an anonymous visitor has no attributes.
func (t *Token) WithAttribute(key string, value any) *Token {
	if t == nil {
		return nil
	}
	clone := *t
	clone.attributes = make(map[string]any, len(t.attributes)+1)
	maps.Copy(clone.attributes, t.attributes)
	clone.attributes[key] = value
	return &clone
}

// String implements [fmt.Stringer]. It never prints the user value nor the
// attributes.
func (t *Token) String() string {
	if t == nil {
		return "Token(anonymous)"
	}
	return fmt.Sprintf("Token(user=%q, firewall=%q, roles=%q, remembered=%t, impersonated=%t)",
		t.user.UserIdentifier(), t.firewall, t.roles, t.remembered, t.original != nil)
}

// GoString implements [fmt.GoStringer] with the same redaction as String.
func (t *Token) GoString() string { return t.String() }

// LogValue implements [slog.LogValuer] with the same redaction as String.
func (t *Token) LogValue() slog.Value {
	if t == nil {
		return slog.GroupValue(slog.Bool("authenticated", false))
	}
	return slog.GroupValue(
		slog.Bool("authenticated", true),
		slog.String("user", t.user.UserIdentifier()),
		slog.String("firewall", t.firewall),
		slog.Any("roles", slices.Clone(t.roles)),
		slog.Bool("remembered", t.remembered),
		slog.Bool("impersonated", t.original != nil),
	)
}

type tokenContextKey struct{}

// ContextWithToken returns a context carrying token. It is the Go equivalent
// of Symfony's TokenStorage::setToken: the firewall calls it once per request
// and everything downstream reads the token with [TokenFromContext]. Storing a
// nil token marks the request as anonymous, hiding any token of a parent
// context.
func ContextWithToken(ctx context.Context, token *Token) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, tokenContextKey{}, token)
}

// TokenFromContext returns the token stored by [ContextWithToken], or nil
// (anonymous) when there is none (Symfony: TokenStorage::getToken).
func TokenFromContext(ctx context.Context) *Token {
	if ctx == nil {
		return nil
	}
	token, _ := ctx.Value(tokenContextKey{}).(*Token)
	return token
}
