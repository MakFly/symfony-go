package security_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/MakFly/symfony-go/security"
)

func TestNewTokenRoles(t *testing.T) {
	user := security.InMemoryUser{Identifier: "alice", UserRoles: []string{"ROLE_USER", "ROLE_EDITOR"}}

	tests := []struct {
		name  string
		user  security.User
		roles []string
		want  []string
	}{
		{"nil roles default to the user's", user, nil, []string{"ROLE_USER", "ROLE_EDITOR"}},
		{"explicit roles replace the user's", user, []string{"ROLE_API"}, []string{"ROLE_API"}},
		{"empty non-nil roles mean no role", user, []string{}, []string{}},
		{"user without roles", security.InMemoryUser{Identifier: "bob"}, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token := security.NewToken(tt.user, "main", tt.roles)
			if got := token.RoleNames(); !slices.Equal(got, tt.want) {
				t.Errorf("RoleNames() = %v, want %v", got, tt.want)
			}
			if token.Firewall() != "main" || token.UserIdentifier() != tt.user.UserIdentifier() {
				t.Errorf("Firewall() = %q, UserIdentifier() = %q", token.Firewall(), token.UserIdentifier())
			}
			if token.IsRemembered() || token.OriginalToken() != nil {
				t.Error("a plain token is neither remembered nor an impersonation")
			}
		})
	}
}

func TestTokenIsImmutable(t *testing.T) {
	roles := []string{"ROLE_USER"}
	token := security.NewToken(security.InMemoryUser{Identifier: "alice"}, "main", roles)

	roles[0] = "ROLE_ADMIN"
	token.RoleNames()[0] = "ROLE_ADMIN"
	if got := token.RoleNames(); !slices.Equal(got, []string{"ROLE_USER"}) {
		t.Errorf("roles were modified from outside: %v", got)
	}

	withA := token.WithAttribute("a", 1)
	withAB := withA.WithAttribute("b", 2)
	withA2 := withA.WithAttribute("a", 3)

	if _, ok := token.Attribute("a"); ok {
		t.Error("WithAttribute modified its receiver")
	}
	if _, ok := withA.Attribute("b"); ok {
		t.Error("WithAttribute modified its receiver's attributes")
	}
	if v, ok := withA.Attribute("a"); !ok || v != 1 {
		t.Errorf("Attribute(a) = %v, %t; want 1, true", v, ok)
	}
	if v, ok := withAB.Attribute("a"); !ok || v != 1 {
		t.Errorf("attribute a was not carried over: %v, %t", v, ok)
	}
	if v, _ := withA2.Attribute("a"); v != 3 {
		t.Errorf("attribute a was not replaced in the copy: %v", v)
	}
	if v, ok := withAB.Attribute("missing"); ok || v != nil {
		t.Errorf("Attribute(missing) = %v, %t", v, ok)
	}
	if withAB.UserIdentifier() != "alice" || withAB.Firewall() != "main" || !slices.Equal(withAB.RoleNames(), []string{"ROLE_USER"}) {
		t.Error("WithAttribute lost the identity of the token")
	}
}

func TestTokenKinds(t *testing.T) {
	admin := security.InMemoryUser{Identifier: "admin", UserRoles: []string{"ROLE_ADMIN"}}
	alice := security.InMemoryUser{Identifier: "alice", UserRoles: []string{"ROLE_USER"}}

	remembered := security.NewRememberMeToken(alice, "main", nil)
	if !remembered.IsRemembered() {
		t.Error("NewRememberMeToken: IsRemembered() = false")
	}
	if !remembered.WithAttribute("k", "v").IsRemembered() {
		t.Error("WithAttribute lost the remember-me flag")
	}

	original := security.NewToken(admin, "main", nil)
	switched := security.NewSwitchUserToken(alice, "main", nil, original)
	if switched.OriginalToken() != original || switched.UserIdentifier() != "alice" {
		t.Errorf("NewSwitchUserToken: %v", switched)
	}
	if switched.IsRemembered() {
		t.Error("an impersonation token is not remembered")
	}
	if !slices.Equal(switched.RoleNames(), []string{"ROLE_USER"}) {
		t.Errorf("impersonation token has roles %v, want those of the impersonated user", switched.RoleNames())
	}
	if switched.WithAttribute("k", "v").OriginalToken() != original {
		t.Error("WithAttribute lost the original token")
	}
}

func TestTokenWithoutUserIsAnonymous(t *testing.T) {
	admin := security.NewToken(security.InMemoryUser{Identifier: "admin"}, "main", nil)
	alice := security.InMemoryUser{Identifier: "alice"}

	tokens := map[string]*security.Token{
		"NewToken(nil user)":             security.NewToken(nil, "main", []string{"ROLE_ADMIN"}),
		"NewRememberMeToken(nil user)":   security.NewRememberMeToken(nil, "main", []string{"ROLE_ADMIN"}),
		"NewSwitchUserToken(nil user)":   security.NewSwitchUserToken(nil, "main", nil, admin),
		"NewSwitchUserToken(nil origin)": security.NewSwitchUserToken(alice, "main", nil, nil),
	}
	for name, token := range tokens {
		if token != nil {
			t.Errorf("%s = %v, want nil", name, token)
		}
	}
}

func TestNilToken(t *testing.T) {
	var token *security.Token

	if token.User() != nil || token.UserIdentifier() != "" || token.RoleNames() != nil || token.Firewall() != "" {
		t.Error("accessors of a nil token do not return zero values")
	}
	if token.IsRemembered() || token.OriginalToken() != nil {
		t.Error("a nil token is neither remembered nor an impersonation")
	}
	if v, ok := token.Attribute("k"); ok || v != nil {
		t.Errorf("Attribute on nil token = %v, %t", v, ok)
	}
	if got := token.WithAttribute("k", "v"); got != nil {
		t.Errorf("WithAttribute on nil token = %v, want nil", got)
	}
	if got := token.String(); got != "Token(anonymous)" {
		t.Errorf("String() = %q", got)
	}
	_ = token.GoString()
	_ = token.LogValue()
}

// leakyUser has no redaction of its own: printing it shows the hash.
type leakyUser struct {
	ID   string
	Hash string
}

func (u leakyUser) UserIdentifier() string { return u.ID }
func (u leakyUser) Roles() []string        { return []string{"ROLE_USER"} }
func (u leakyUser) Password() string       { return u.Hash }

func TestTokenRedactsUserAndAttributes(t *testing.T) {
	token := security.NewToken(leakyUser{ID: "alice", Hash: "HASH-MATERIAL"}, "main", nil).
		WithAttribute("api_key", "ATTRIBUTE-SECRET")

	var logs bytes.Buffer
	slog.New(slog.NewTextHandler(&logs, nil)).Info("request", "token", token)

	outputs := map[string]string{
		"%v":   fmt.Sprintf("%v", token),
		"%+v":  fmt.Sprintf("%+v", token),
		"%#v":  fmt.Sprintf("%#v", token),
		"%s":   fmt.Sprintf("%s", token),
		"slog": logs.String(),
	}
	for format, output := range outputs {
		if strings.Contains(output, "HASH-MATERIAL") || strings.Contains(output, "ATTRIBUTE-SECRET") {
			t.Errorf("%s leaks secrets: %s", format, output)
		}
		if !strings.Contains(output, "alice") || !strings.Contains(output, "main") || !strings.Contains(output, "ROLE_USER") {
			t.Errorf("%s misses identifier, firewall or roles: %s", format, output)
		}
	}
}

func TestTokenContext(t *testing.T) {
	token := security.NewToken(security.InMemoryUser{Identifier: "alice"}, "main", nil)
	type foreignKey struct{}

	tests := []struct {
		name string
		ctx  context.Context
		want *security.Token
	}{
		{"no token", context.Background(), nil},
		{"nil context", nil, nil},
		{"stored token", security.ContextWithToken(context.Background(), token), token},
		{"stored on a nil context", security.ContextWithToken(nil, token), token},
		{"child context", context.WithValue(security.ContextWithToken(context.Background(), token), foreignKey{}, 1), token},
		{"nil token hides the parent's", security.ContextWithToken(security.ContextWithToken(context.Background(), token), nil), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := security.TokenFromContext(tt.ctx); got != tt.want {
				t.Errorf("TokenFromContext() = %v, want %v", got, tt.want)
			}
		})
	}
}
