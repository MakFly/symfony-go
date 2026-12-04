package security_test

import (
	"context"
	"io"
	"testing"

	"github.com/MakFly/symfony-go/security"
)

var (
	_ security.Voter = security.RoleVoter{}
	_ security.Voter = (*security.RoleHierarchyVoter)(nil)
	_ security.Voter = security.AuthenticatedVoter{}
	_ security.Voter = security.VoterFunc(nil)
	_ security.Voter = (*security.TypedVoter[int])(nil)
)

func TestVoteZeroValueAndString(t *testing.T) {
	var zero security.Vote
	if zero != security.VoteAbstain {
		t.Fatalf("zero Vote = %v, want VoteAbstain", zero)
	}
	tests := map[security.Vote]string{
		security.VoteGranted: "granted",
		security.VoteAbstain: "abstain",
		security.VoteDenied:  "denied",
		security.Vote(42):    "invalid",
	}
	for vote, want := range tests {
		if got := vote.String(); got != want {
			t.Errorf("Vote(%d).String() = %q, want %q", int(vote), got, want)
		}
	}
}

func userToken(roles ...string) *security.Token {
	if roles == nil {
		roles = []string{}
	}
	return security.NewToken(security.InMemoryUser{Identifier: "alice"}, "main", roles)
}

func TestRoleVoter(t *testing.T) {
	tests := []struct {
		name       string
		token      *security.Token
		attributes []string
		want       security.Vote
	}{
		{"role held", userToken("ROLE_USER"), []string{"ROLE_USER"}, security.VoteGranted},
		{"role not held", userToken("ROLE_USER"), []string{"ROLE_ADMIN"}, security.VoteDenied},
		{"one of several roles held", userToken("ROLE_USER"), []string{"ROLE_ADMIN", "ROLE_USER"}, security.VoteGranted},
		{"none of several roles held", userToken("ROLE_USER"), []string{"ROLE_ADMIN", "ROLE_EDITOR"}, security.VoteDenied},
		{"not a role attribute", userToken("ROLE_USER"), []string{"POST_EDIT"}, security.VoteAbstain},
		{"non-role attribute held as a role", userToken("POST_EDIT"), []string{"POST_EDIT"}, security.VoteAbstain},
		{"role among non-role attributes", userToken("ROLE_USER"), []string{"POST_EDIT", "ROLE_USER"}, security.VoteGranted},
		{"prefix is case sensitive", userToken("role_user"), []string{"role_user"}, security.VoteAbstain},
		{"role match is exact", userToken("ROLE_USER"), []string{"ROLE_USER "}, security.VoteDenied},
		{"prefix alone", userToken("ROLE_USER"), []string{"ROLE_"}, security.VoteDenied},
		{"no attribute", userToken("ROLE_USER"), nil, security.VoteAbstain},
		{"empty attribute", userToken("ROLE_USER", ""), []string{""}, security.VoteAbstain},
		{"token without roles", userToken(), []string{"ROLE_USER"}, security.VoteDenied},
		{"anonymous on a role", nil, []string{"ROLE_USER"}, security.VoteDenied},
		{"anonymous on a non-role", nil, []string{"POST_EDIT"}, security.VoteAbstain},
		{"hierarchy is not applied", userToken("ROLE_ADMIN"), []string{"ROLE_USER"}, security.VoteDenied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (security.RoleVoter{}).Vote(context.Background(), tt.token, nil, tt.attributes); got != tt.want {
				t.Errorf("Vote() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRoleHierarchyVoter(t *testing.T) {
	hierarchy := security.NewRoleHierarchy(map[string][]string{
		"ROLE_ADMIN":       {"ROLE_USER"},
		"ROLE_SUPER_ADMIN": {"ROLE_ADMIN"},
		"ROLE_LOOP_A":      {"ROLE_LOOP_B"},
		"ROLE_LOOP_B":      {"ROLE_LOOP_A"},
	})
	withHierarchy := security.NewRoleHierarchyVoter(hierarchy)

	tests := []struct {
		name       string
		voter      *security.RoleHierarchyVoter
		token      *security.Token
		attributes []string
		want       security.Vote
	}{
		{"own role", withHierarchy, userToken("ROLE_ADMIN"), []string{"ROLE_ADMIN"}, security.VoteGranted},
		{"inherited role", withHierarchy, userToken("ROLE_ADMIN"), []string{"ROLE_USER"}, security.VoteGranted},
		{"transitively inherited role", withHierarchy, userToken("ROLE_SUPER_ADMIN"), []string{"ROLE_USER"}, security.VoteGranted},
		{"inheritance does not go upwards", withHierarchy, userToken("ROLE_USER"), []string{"ROLE_ADMIN"}, security.VoteDenied},
		{"cyclic hierarchy", withHierarchy, userToken("ROLE_LOOP_B"), []string{"ROLE_LOOP_A"}, security.VoteGranted},
		{"cyclic hierarchy, unrelated role", withHierarchy, userToken("ROLE_LOOP_B"), []string{"ROLE_USER"}, security.VoteDenied},
		{"not a role attribute", withHierarchy, userToken("ROLE_ADMIN"), []string{"POST_EDIT"}, security.VoteAbstain},
		{"no attribute", withHierarchy, userToken("ROLE_ADMIN"), nil, security.VoteAbstain},
		{"token without roles", withHierarchy, userToken(), []string{"ROLE_USER"}, security.VoteDenied},
		{"anonymous on a role", withHierarchy, nil, []string{"ROLE_USER"}, security.VoteDenied},
		{"anonymous on a non-role", withHierarchy, nil, []string{"POST_EDIT"}, security.VoteAbstain},
		{"nil hierarchy grants own role", security.NewRoleHierarchyVoter(nil), userToken("ROLE_ADMIN"), []string{"ROLE_ADMIN"}, security.VoteGranted},
		{"nil hierarchy inherits nothing", security.NewRoleHierarchyVoter(nil), userToken("ROLE_ADMIN"), []string{"ROLE_USER"}, security.VoteDenied},
		{"zero voter inherits nothing", &security.RoleHierarchyVoter{}, userToken("ROLE_ADMIN"), []string{"ROLE_USER"}, security.VoteDenied},
		{"nil voter inherits nothing", nil, userToken("ROLE_ADMIN"), []string{"ROLE_USER"}, security.VoteDenied},
		{"nil voter, anonymous", nil, nil, []string{"ROLE_USER"}, security.VoteDenied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.voter.Vote(context.Background(), tt.token, nil, tt.attributes); got != tt.want {
				t.Errorf("Vote() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAuthenticatedVoter(t *testing.T) {
	alice := security.InMemoryUser{Identifier: "alice"}
	full := security.NewToken(alice, "main", nil)
	remembered := security.NewRememberMeToken(alice, "main", nil)
	impersonating := security.NewSwitchUserToken(alice, "main", nil, security.NewToken(security.InMemoryUser{Identifier: "admin"}, "main", nil))

	const (
		granted = security.VoteGranted
		denied  = security.VoteDenied
		abstain = security.VoteAbstain
	)
	tests := []struct {
		name       string
		attributes []string
		// expected votes for: anonymous, remembered, fully authenticated, impersonating
		want [4]security.Vote
	}{
		{"IS_AUTHENTICATED_FULLY", []string{security.IsAuthenticatedFully}, [4]security.Vote{denied, denied, granted, granted}},
		{"IS_AUTHENTICATED_REMEMBERED", []string{security.IsAuthenticatedRemembered}, [4]security.Vote{denied, granted, granted, granted}},
		{"IS_AUTHENTICATED", []string{security.IsAuthenticated}, [4]security.Vote{denied, granted, granted, granted}},
		{"IS_REMEMBERED", []string{security.IsRemembered}, [4]security.Vote{denied, granted, denied, denied}},
		{"IS_IMPERSONATOR", []string{security.IsImpersonator}, [4]security.Vote{denied, denied, denied, granted}},
		{"PUBLIC_ACCESS alone", []string{security.PublicAccess}, [4]security.Vote{granted, granted, granted, granted}},
		{"PUBLIC_ACCESS with a foreign attribute", []string{security.PublicAccess, "ROLE_ADMIN"}, [4]security.Vote{abstain, abstain, abstain, abstain}},
		{"PUBLIC_ACCESS twice", []string{security.PublicAccess, security.PublicAccess}, [4]security.Vote{abstain, abstain, abstain, abstain}},
		{"PUBLIC_ACCESS does not rescue a failed check", []string{security.PublicAccess, security.IsAuthenticatedFully}, [4]security.Vote{denied, denied, granted, granted}},
		{"any of several", []string{security.IsRemembered, security.IsAuthenticatedFully}, [4]security.Vote{denied, granted, granted, granted}},
		{"supported after unsupported", []string{"ROLE_ADMIN", security.IsAuthenticated}, [4]security.Vote{denied, granted, granted, granted}},
		{"unsupported attribute", []string{"ROLE_ADMIN"}, [4]security.Vote{abstain, abstain, abstain, abstain}},
		{"lower case is not supported", []string{"is_authenticated"}, [4]security.Vote{abstain, abstain, abstain, abstain}},
		{"no attribute", nil, [4]security.Vote{abstain, abstain, abstain, abstain}},
		{"empty attribute", []string{""}, [4]security.Vote{abstain, abstain, abstain, abstain}},
	}
	tokens := []struct {
		name  string
		token *security.Token
	}{
		{"anonymous", nil},
		{"remembered", remembered},
		{"full", full},
		{"impersonating", impersonating},
	}
	for _, tt := range tests {
		for i, tok := range tokens {
			t.Run(tt.name+"/"+tok.name, func(t *testing.T) {
				if got := (security.AuthenticatedVoter{}).Vote(context.Background(), tok.token, nil, tt.attributes); got != tt.want[i] {
					t.Errorf("Vote() = %v, want %v", got, tt.want[i])
				}
			})
		}
	}
}

func TestAttributeConstantsMatchSymfony(t *testing.T) {
	tests := map[string]string{
		security.IsAuthenticatedFully:      "IS_AUTHENTICATED_FULLY",
		security.IsAuthenticatedRemembered: "IS_AUTHENTICATED_REMEMBERED",
		security.IsAuthenticated:           "IS_AUTHENTICATED",
		security.IsRemembered:              "IS_REMEMBERED",
		security.IsImpersonator:            "IS_IMPERSONATOR",
		security.PublicAccess:              "PUBLIC_ACCESS",
		security.RolePrefix:                "ROLE_",
	}
	for got, want := range tests {
		if got != want {
			t.Errorf("constant = %q, want %q", got, want)
		}
	}
}

type post struct {
	author    string
	published bool
}

type comment struct{}

func newPostVoter(calls *[]string) *security.TypedVoter[*post] {
	return security.NewVoter[*post]([]string{"POST_VIEW", "POST_EDIT"},
		func(_ context.Context, attribute string, p *post, token *security.Token) bool {
			if calls != nil {
				*calls = append(*calls, attribute)
			}
			if p == nil {
				return false
			}
			switch attribute {
			case "POST_VIEW":
				return p.published || p.author == token.UserIdentifier()
			case "POST_EDIT":
				return token != nil && p.author == token.UserIdentifier()
			}
			return false
		})
}

func TestTypedVoter(t *testing.T) {
	alice := security.NewToken(security.InMemoryUser{Identifier: "alice"}, "main", nil)
	bob := security.NewToken(security.InMemoryUser{Identifier: "bob"}, "main", nil)
	draft := &post{author: "alice"}
	published := &post{author: "alice", published: true}

	tests := []struct {
		name       string
		token      *security.Token
		subject    any
		attributes []string
		want       security.Vote
		wantCalls  int
	}{
		{"author edits", alice, draft, []string{"POST_EDIT"}, security.VoteGranted, 1},
		{"stranger edits", bob, draft, []string{"POST_EDIT"}, security.VoteDenied, 1},
		{"stranger views a published post", bob, published, []string{"POST_VIEW"}, security.VoteGranted, 1},
		{"stranger views a draft", bob, draft, []string{"POST_VIEW"}, security.VoteDenied, 1},
		{"anonymous is denied by default", nil, draft, []string{"POST_EDIT"}, security.VoteDenied, 1},
		{"anonymous granted when the callback says so", nil, published, []string{"POST_VIEW"}, security.VoteGranted, 1},
		{"unlisted attribute", alice, draft, []string{"POST_DELETE"}, security.VoteAbstain, 0},
		{"role attribute", alice, draft, []string{"ROLE_USER"}, security.VoteAbstain, 0},
		{"no attribute", alice, draft, nil, security.VoteAbstain, 0},
		{"attribute match is exact", alice, draft, []string{"post_edit"}, security.VoteAbstain, 0},
		{"subject of another type", alice, &comment{}, []string{"POST_EDIT"}, security.VoteAbstain, 0},
		{"subject by value instead of pointer", alice, post{author: "alice"}, []string{"POST_EDIT"}, security.VoteAbstain, 0},
		{"no subject", alice, nil, []string{"POST_EDIT"}, security.VoteAbstain, 0},
		{"typed nil subject reaches the callback", alice, (*post)(nil), []string{"POST_EDIT"}, security.VoteDenied, 1},
		{"grants if any listed attribute grants", bob, published, []string{"POST_EDIT", "POST_VIEW"}, security.VoteGranted, 2},
		{"stops at the first grant", alice, draft, []string{"POST_EDIT", "POST_VIEW"}, security.VoteGranted, 1},
		{"denies if all listed attributes deny", bob, draft, []string{"POST_EDIT", "POST_VIEW"}, security.VoteDenied, 2},
		{"unlisted attributes are skipped", bob, draft, []string{"ROLE_ADMIN", "POST_EDIT", "OTHER"}, security.VoteDenied, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			voter := newPostVoter(&calls)
			if got := voter.Vote(context.Background(), tt.token, tt.subject, tt.attributes); got != tt.want {
				t.Errorf("Vote() = %v, want %v", got, tt.want)
			}
			if len(calls) != tt.wantCalls {
				t.Errorf("callback called for %v, want %d calls", calls, tt.wantCalls)
			}
		})
	}
}

func TestTypedVoterSubjectTypes(t *testing.T) {
	ctx := context.Background()
	alice := security.NewToken(security.InMemoryUser{Identifier: "alice"}, "main", nil)
	always := func(context.Context, string, any, *security.Token) bool { return true }

	t.Run("any supports every subject and no subject", func(t *testing.T) {
		voter := security.NewVoter[any]([]string{"FEATURE_X"}, always)
		for _, subject := range []any{nil, 42, "s", &post{}, (*post)(nil)} {
			if got := voter.Vote(ctx, alice, subject, []string{"FEATURE_X"}); got != security.VoteGranted {
				t.Errorf("subject %#v: Vote() = %v, want granted", subject, got)
			}
		}
		if got := voter.Vote(ctx, alice, nil, []string{"OTHER"}); got != security.VoteAbstain {
			t.Errorf("unlisted attribute: Vote() = %v, want abstain", got)
		}
	})

	t.Run("interface subject", func(t *testing.T) {
		var seen []bool
		voter := security.NewVoter[io.Reader]([]string{"READ"},
			func(_ context.Context, _ string, r io.Reader, _ *security.Token) bool {
				seen = append(seen, r == nil)
				return r != nil
			})
		if got := voter.Vote(ctx, alice, io.Reader(nil), []string{"READ"}); got != security.VoteDenied {
			t.Errorf("no subject: Vote() = %v, want denied by the callback", got)
		}
		if got := voter.Vote(ctx, alice, &post{}, []string{"READ"}); got != security.VoteAbstain {
			t.Errorf("subject not implementing the interface: Vote() = %v, want abstain", got)
		}
		if len(seen) != 1 || !seen[0] {
			t.Errorf("callback calls = %v, want one call with a nil subject", seen)
		}
	})

	t.Run("value subject", func(t *testing.T) {
		voter := security.NewVoter[post]([]string{"POST_VIEW"},
			func(_ context.Context, _ string, p post, _ *security.Token) bool { return p.published })
		if got := voter.Vote(ctx, alice, post{published: true}, []string{"POST_VIEW"}); got != security.VoteGranted {
			t.Errorf("value subject: Vote() = %v, want granted", got)
		}
		if got := voter.Vote(ctx, alice, &post{published: true}, []string{"POST_VIEW"}); got != security.VoteAbstain {
			t.Errorf("pointer subject for a value voter: Vote() = %v, want abstain", got)
		}
		if got := voter.Vote(ctx, alice, nil, []string{"POST_VIEW"}); got != security.VoteAbstain {
			t.Errorf("no subject for a value voter: Vote() = %v, want abstain", got)
		}
	})
}

func TestTypedVoterFailsClosed(t *testing.T) {
	ctx := context.Background()
	alice := security.NewToken(security.InMemoryUser{Identifier: "alice"}, "main", nil)

	tests := []struct {
		name  string
		voter *security.TypedVoter[*post]
		want  security.Vote
	}{
		{"nil callback denies supported decisions", security.NewVoter[*post]([]string{"POST_EDIT"}, nil), security.VoteDenied},
		{"no attribute listed", security.NewVoter([]string{}, func(context.Context, string, *post, *security.Token) bool { return true }), security.VoteAbstain},
		{"nil attribute list", security.NewVoter(nil, func(context.Context, string, *post, *security.Token) bool { return true }), security.VoteAbstain},
		{"zero voter", &security.TypedVoter[*post]{}, security.VoteAbstain},
		{"nil voter", nil, security.VoteAbstain},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.voter.Vote(ctx, alice, &post{author: "alice"}, []string{"POST_EDIT"}); got != tt.want {
				t.Errorf("Vote() = %v, want %v", got, tt.want)
			}
		})
	}

	// The attribute list is copied at construction.
	attributes := []string{"POST_EDIT"}
	voter := security.NewVoter(attributes, func(context.Context, string, *post, *security.Token) bool { return true })
	attributes[0] = "POST_DELETE"
	if got := voter.Vote(ctx, alice, &post{}, []string{"POST_DELETE"}); got != security.VoteAbstain {
		t.Errorf("voter follows later changes of its attribute slice: %v", got)
	}
}

func TestVoterFunc(t *testing.T) {
	ctx := context.Background()
	var nilFunc security.VoterFunc
	if got := nilFunc.Vote(ctx, nil, nil, []string{"X"}); got != security.VoteAbstain {
		t.Errorf("nil VoterFunc: Vote() = %v, want abstain", got)
	}

	var gotSubject any
	var gotAttributes []string
	voter := security.VoterFunc(func(_ context.Context, token *security.Token, subject any, attributes []string) security.Vote {
		gotSubject, gotAttributes = subject, attributes
		if token == nil {
			return security.VoteDenied
		}
		return security.VoteGranted
	})
	if got := voter.Vote(ctx, nil, "subject", []string{"X", "Y"}); got != security.VoteDenied {
		t.Errorf("Vote() = %v, want denied", got)
	}
	if gotSubject != "subject" || len(gotAttributes) != 2 {
		t.Errorf("arguments not passed through: %v, %v", gotSubject, gotAttributes)
	}
}
