package security_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MakFly/symfony-go/security"
)

const (
	G = security.VoteGranted
	A = security.VoteAbstain
	D = security.VoteDenied
)

// fixedVoters returns voters casting the given votes and a counter of how
// many of them were called.
func fixedVoters(votes ...security.Vote) ([]security.Voter, *int) {
	called := new(int)
	voters := make([]security.Voter, len(votes))
	for i, vote := range votes {
		voters[i] = security.VoterFunc(func(context.Context, *security.Token, any, []string) security.Vote {
			*called++
			return vote
		})
	}
	return voters, called
}

func TestAccessDecisionManagerStrategies(t *testing.T) {
	allowAbstain := security.WithAllowIfAllAbstain(true)
	denyEqual := security.WithAllowIfEqualGrantedDenied(false)
	allowEqual := security.WithAllowIfEqualGrantedDenied(true)

	tests := []struct {
		strategy  security.Strategy
		votes     []security.Vote
		opts      []security.ADMOption
		want      bool
		wantCalls int
	}{
		// Affirmative: one grant is enough; stops at the first grant.
		{security.StrategyAffirmative, []security.Vote{G}, nil, true, 1},
		{security.StrategyAffirmative, []security.Vote{D, G, D}, nil, true, 2},
		{security.StrategyAffirmative, []security.Vote{A, A, G}, nil, true, 3},
		{security.StrategyAffirmative, []security.Vote{D, D}, nil, false, 2},
		{security.StrategyAffirmative, []security.Vote{A, D, A}, nil, false, 3},
		{security.StrategyAffirmative, []security.Vote{A, D, A}, []security.ADMOption{allowAbstain}, false, 3},
		{security.StrategyAffirmative, []security.Vote{A, A}, nil, false, 2},
		{security.StrategyAffirmative, []security.Vote{A, A}, []security.ADMOption{allowAbstain}, true, 2},
		{security.StrategyAffirmative, nil, nil, false, 0},
		{security.StrategyAffirmative, nil, []security.ADMOption{allowAbstain}, true, 0},
		{security.StrategyAffirmative, []security.Vote{D}, []security.ADMOption{denyEqual}, false, 1},

		// Consensus: majority wins; every voter is called.
		{security.StrategyConsensus, []security.Vote{G, G, D}, nil, true, 3},
		{security.StrategyConsensus, []security.Vote{G, D, D}, nil, false, 3},
		{security.StrategyConsensus, []security.Vote{G, A, A}, nil, true, 3},
		{security.StrategyConsensus, []security.Vote{D, A, A}, nil, false, 3},
		{security.StrategyConsensus, []security.Vote{G, D}, nil, true, 2},
		{security.StrategyConsensus, []security.Vote{G, D}, []security.ADMOption{allowEqual}, true, 2},
		{security.StrategyConsensus, []security.Vote{G, D}, []security.ADMOption{denyEqual}, false, 2},
		{security.StrategyConsensus, []security.Vote{D, G, A, G, D}, []security.ADMOption{denyEqual}, false, 5},
		{security.StrategyConsensus, []security.Vote{G, D}, []security.ADMOption{denyEqual, allowAbstain}, false, 2},
		{security.StrategyConsensus, []security.Vote{A, A}, nil, false, 2},
		{security.StrategyConsensus, []security.Vote{A, A}, []security.ADMOption{allowAbstain}, true, 2},
		{security.StrategyConsensus, []security.Vote{A, A}, []security.ADMOption{allowEqual}, false, 2},
		{security.StrategyConsensus, []security.Vote{A, A}, []security.ADMOption{denyEqual, allowAbstain}, true, 2},
		{security.StrategyConsensus, nil, nil, false, 0},
		{security.StrategyConsensus, nil, []security.ADMOption{allowAbstain}, true, 0},

		// Unanimous: one denial is enough; stops at the first denial.
		{security.StrategyUnanimous, []security.Vote{G, G}, nil, true, 2},
		{security.StrategyUnanimous, []security.Vote{G, A}, nil, true, 2},
		{security.StrategyUnanimous, []security.Vote{G, D, G}, nil, false, 2},
		{security.StrategyUnanimous, []security.Vote{D, G}, nil, false, 1},
		{security.StrategyUnanimous, []security.Vote{A, D}, []security.ADMOption{allowAbstain}, false, 2},
		{security.StrategyUnanimous, []security.Vote{A, A}, nil, false, 2},
		{security.StrategyUnanimous, []security.Vote{A, A}, []security.ADMOption{allowAbstain}, true, 2},
		{security.StrategyUnanimous, nil, nil, false, 0},
		{security.StrategyUnanimous, nil, []security.ADMOption{allowAbstain}, true, 0},

		// Priority: the first voter with an opinion decides.
		{security.StrategyPriority, []security.Vote{G, D}, nil, true, 1},
		{security.StrategyPriority, []security.Vote{D, G}, nil, false, 1},
		{security.StrategyPriority, []security.Vote{A, D, G}, nil, false, 2},
		{security.StrategyPriority, []security.Vote{A, G, D}, nil, true, 2},
		{security.StrategyPriority, []security.Vote{A, D, G}, []security.ADMOption{allowAbstain}, false, 2},
		{security.StrategyPriority, []security.Vote{A, A}, nil, false, 2},
		{security.StrategyPriority, []security.Vote{A, A}, []security.ADMOption{allowAbstain}, true, 2},
		{security.StrategyPriority, nil, nil, false, 0},
		{security.StrategyPriority, nil, []security.ADMOption{allowAbstain}, true, 0},

		// Invalid votes count as denials, whatever the strategy.
		{security.StrategyAffirmative, []security.Vote{42}, []security.ADMOption{allowAbstain}, false, 1},
		{security.StrategyAffirmative, []security.Vote{2}, nil, false, 1},
		{security.StrategyConsensus, []security.Vote{G, 42, -7}, nil, false, 3},
		{security.StrategyUnanimous, []security.Vote{G, 42}, nil, false, 2},
		{security.StrategyPriority, []security.Vote{42, G}, nil, false, 1},

		// Unknown strategies deny without asking anybody.
		{security.Strategy(99), []security.Vote{G, G}, []security.ADMOption{allowAbstain}, false, 0},
		{security.Strategy(-1), nil, []security.ADMOption{allowAbstain}, false, 0},
	}
	for _, tt := range tests {
		name := fmt.Sprintf("%v/%v/%d options", tt.strategy, tt.votes, len(tt.opts))
		t.Run(name, func(t *testing.T) {
			voters, called := fixedVoters(tt.votes...)
			opts := append([]security.ADMOption{security.WithStrategy(tt.strategy)}, tt.opts...)
			manager := security.NewAccessDecisionManager(voters, opts...)

			if got := manager.Decide(context.Background(), nil, []string{"X"}, nil); got != tt.want {
				t.Errorf("Decide() = %t, want %t", got, tt.want)
			}
			if *called != tt.wantCalls {
				t.Errorf("voters called = %d, want %d", *called, tt.wantCalls)
			}

			*called = 0
			decision := manager.DecideWithVotes(context.Background(), nil, []string{"X"}, nil)
			if decision.Granted != tt.want {
				t.Errorf("DecideWithVotes().Granted = %t, want %t", decision.Granted, tt.want)
			}
			if len(decision.Votes) != tt.wantCalls || *called != tt.wantCalls {
				t.Errorf("trace has %d votes for %d calls, want %d", len(decision.Votes), *called, tt.wantCalls)
			}
			if decision.Strategy != tt.strategy {
				t.Errorf("trace strategy = %v, want %v", decision.Strategy, tt.strategy)
			}
		})
	}
}

func TestAccessDecisionManagerDefaults(t *testing.T) {
	ctx := context.Background()

	t.Run("default strategy is affirmative", func(t *testing.T) {
		voters, _ := fixedVoters(D, G)
		if !security.NewAccessDecisionManager(voters).Decide(ctx, nil, []string{"X"}, nil) {
			t.Error("default strategy did not grant on a single grant")
		}
		var zero security.Strategy
		if zero != security.StrategyAffirmative {
			t.Errorf("zero Strategy = %v, want affirmative", zero)
		}
	})

	t.Run("consensus tie is granted by default", func(t *testing.T) {
		voters, _ := fixedVoters(G, D)
		manager := security.NewAccessDecisionManager(voters, security.WithStrategy(security.StrategyConsensus))
		if !manager.Decide(ctx, nil, []string{"X"}, nil) {
			t.Error("consensus tie was denied by default")
		}
	})

	t.Run("managers without voters deny", func(t *testing.T) {
		managers := map[string]*security.AccessDecisionManager{
			"nil":           nil,
			"zero value":    {},
			"no voter":      security.NewAccessDecisionManager(nil),
			"nil voters":    security.NewAccessDecisionManager([]security.Voter{nil, nil}),
			"nil option":    security.NewAccessDecisionManager(nil, nil),
			"empty voters":  security.NewAccessDecisionManager([]security.Voter{}),
			"unanimous":     security.NewAccessDecisionManager(nil, security.WithStrategy(security.StrategyUnanimous)),
			"deny-if-equal": security.NewAccessDecisionManager(nil, security.WithAllowIfEqualGrantedDenied(true)),
		}
		token := security.NewToken(security.InMemoryUser{Identifier: "admin", UserRoles: []string{"ROLE_SUPER_ADMIN"}}, "main", nil)
		for name, manager := range managers {
			for _, attributes := range [][]string{nil, {}, {"ROLE_SUPER_ADMIN"}, {security.PublicAccess}} {
				if manager.Decide(ctx, token, attributes, nil) {
					t.Errorf("%s manager granted %v", name, attributes)
				}
				if decision := manager.DecideWithVotes(ctx, token, attributes, nil); decision.Granted || len(decision.Votes) != 0 {
					t.Errorf("%s manager: DecideWithVotes(%v) = %+v", name, attributes, decision)
				}
			}
		}
	})

	t.Run("voters slice is copied", func(t *testing.T) {
		voters, _ := fixedVoters(D)
		manager := security.NewAccessDecisionManager(voters)
		granting, _ := fixedVoters(G)
		voters[0] = granting[0]
		if manager.Decide(ctx, nil, []string{"X"}, nil) {
			t.Error("manager follows later changes of its voters slice")
		}
	})
}

func newStandardManager(opts ...security.ADMOption) *security.AccessDecisionManager {
	hierarchy := security.NewRoleHierarchy(map[string][]string{"ROLE_ADMIN": {"ROLE_USER"}})
	return security.NewAccessDecisionManager([]security.Voter{
		security.AuthenticatedVoter{},
		security.NewRoleHierarchyVoter(hierarchy),
		newPostVoter(nil),
	}, opts...)
}

func TestAccessDecisionManagerWithBuiltInVoters(t *testing.T) {
	ctx := context.Background()
	admin := security.NewToken(security.InMemoryUser{Identifier: "admin", UserRoles: []string{"ROLE_ADMIN"}}, "main", nil)
	alice := security.NewToken(security.InMemoryUser{Identifier: "alice", UserRoles: []string{"ROLE_USER"}}, "main", nil)
	remembered := security.NewRememberMeToken(security.InMemoryUser{Identifier: "alice", UserRoles: []string{"ROLE_USER"}}, "main", nil)
	noRoles := security.NewToken(security.InMemoryUser{Identifier: "ghost"}, "main", nil)
	draft := &post{author: "alice"}

	tests := []struct {
		name       string
		opts       []security.ADMOption
		token      *security.Token
		attributes []string
		subject    any
		want       bool
	}{
		{"admin has ROLE_ADMIN", nil, admin, []string{"ROLE_ADMIN"}, nil, true},
		{"admin inherits ROLE_USER", nil, admin, []string{"ROLE_USER"}, nil, true},
		{"user lacks ROLE_ADMIN", nil, alice, []string{"ROLE_ADMIN"}, nil, false},
		{"user without roles", nil, noRoles, []string{"ROLE_USER"}, nil, false},
		{"user without roles is still authenticated", nil, noRoles, []string{security.IsAuthenticatedFully}, nil, true},
		{"anonymous lacks ROLE_USER", nil, nil, []string{"ROLE_USER"}, nil, false},
		{"anonymous is not authenticated", nil, nil, []string{security.IsAuthenticated}, nil, false},
		{"anonymous has public access", nil, nil, []string{security.PublicAccess}, nil, true},
		{"remembered is not fully authenticated", nil, remembered, []string{security.IsAuthenticatedFully}, nil, false},
		{"remembered is authenticated", nil, remembered, []string{security.IsAuthenticatedRemembered}, nil, true},
		{"author edits its post", nil, alice, []string{"POST_EDIT"}, draft, true},
		{"admin is not the author", nil, admin, []string{"POST_EDIT"}, draft, false},
		{"anonymous cannot edit", nil, nil, []string{"POST_EDIT"}, draft, false},
		{"unknown attribute: all abstain", nil, admin, []string{"UNKNOWN"}, nil, false},
		{"unknown attribute with allow-if-all-abstain", []security.ADMOption{security.WithAllowIfAllAbstain(true)}, nil, []string{"UNKNOWN"}, nil, true},
		{"no attribute: all abstain", nil, admin, nil, nil, false},
		{"empty attributes: all abstain", nil, admin, []string{}, nil, false},
		{"empty attribute name: all abstain", nil, admin, []string{""}, nil, false},
		{"post attribute without subject: all abstain", nil, alice, []string{"POST_EDIT"}, nil, false},

		// Several attributes: an "or" inside each voter, one vote per voter.
		{"affirmative: any attribute", nil, alice, []string{"ROLE_ADMIN", "ROLE_USER"}, nil, true},
		{"affirmative: role or post right", nil, admin, []string{"ROLE_ADMIN", "POST_EDIT"}, draft, true},
		{"affirmative: none of the attributes", nil, alice, []string{"ROLE_ADMIN", "ROLE_EDITOR"}, nil, false},
		{"unanimous: one voter denies its attribute", []security.ADMOption{security.WithStrategy(security.StrategyUnanimous)}, admin, []string{"ROLE_ADMIN", "POST_EDIT"}, draft, false},
		{"unanimous: every concerned voter grants", []security.ADMOption{security.WithStrategy(security.StrategyUnanimous)}, alice, []string{"ROLE_USER", "POST_EDIT"}, draft, true},
		{"unanimous: or inside the role voter", []security.ADMOption{security.WithStrategy(security.StrategyUnanimous)}, alice, []string{"ROLE_ADMIN", "ROLE_USER"}, nil, true},
		{"consensus: tie between role and post voters", []security.ADMOption{security.WithStrategy(security.StrategyConsensus)}, admin, []string{"ROLE_ADMIN", "POST_EDIT"}, draft, true},
		{"consensus: tie denied on request", []security.ADMOption{security.WithStrategy(security.StrategyConsensus), security.WithAllowIfEqualGrantedDenied(false)}, admin, []string{"ROLE_ADMIN", "POST_EDIT"}, draft, false},
		{"priority: role voter comes before the post voter", []security.ADMOption{security.WithStrategy(security.StrategyPriority)}, admin, []string{"ROLE_ADMIN", "POST_EDIT"}, draft, true},
		{"priority: authenticated voter comes first", []security.ADMOption{security.WithStrategy(security.StrategyPriority)}, remembered, []string{security.IsAuthenticatedFully, "ROLE_USER"}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manager := newStandardManager(tt.opts...)
			if got := manager.Decide(ctx, tt.token, tt.attributes, tt.subject); got != tt.want {
				t.Errorf("Decide() = %t, want %t", got, tt.want)
			}
		})
	}
}

type namedTestVoter struct{ name string }

func (namedTestVoter) Vote(context.Context, *security.Token, any, []string) security.Vote {
	return security.VoteAbstain
}
func (v namedTestVoter) VoterName() string { return v.name }

func TestDecideWithVotesTrace(t *testing.T) {
	ctx := context.Background()
	alice := security.NewToken(security.InMemoryUser{Identifier: "alice", UserRoles: []string{"ROLE_USER"}}, "main", nil)
	draft := &post{author: "bob"}

	manager := security.NewAccessDecisionManager([]security.Voter{
		security.AuthenticatedVoter{},
		security.RoleVoter{},
		namedTestVoter{name: "custom"},
		namedTestVoter{name: ""},
		security.WithVoterName("post_voter", newPostVoter(nil)),
		security.VoterFunc(func(context.Context, *security.Token, any, []string) security.Vote { return 42 }),
		security.WithVoterName("never_called", security.RoleVoter{}),
	}, security.WithStrategy(security.StrategyUnanimous))

	attributes := []string{"POST_EDIT"}
	decision := manager.DecideWithVotes(ctx, alice, attributes, draft)

	if decision.Granted {
		t.Error("Granted = true, want false")
	}
	if decision.Strategy != security.StrategyUnanimous || decision.Subject != draft {
		t.Errorf("Strategy = %v, Subject = %v", decision.Strategy, decision.Subject)
	}
	attributes[0] = "MUTATED"
	if !slices.Equal(decision.Attributes, []string{"POST_EDIT"}) {
		t.Errorf("Attributes = %v, want a copy of the input", decision.Attributes)
	}

	want := []security.VoterVote{
		{Voter: "security.AuthenticatedVoter", Vote: security.VoteAbstain},
		{Voter: "security.RoleVoter", Vote: security.VoteAbstain},
		{Voter: "custom", Vote: security.VoteAbstain},
		{Voter: "security_test.namedTestVoter", Vote: security.VoteAbstain},
		{Voter: "post_voter", Vote: security.VoteDenied},
	}
	if !slices.Equal(decision.Votes, want) {
		t.Errorf("Votes =\n  %+v\nwant\n  %+v", decision.Votes, want)
	}

	// Invalid votes are reported as the denial they are counted as.
	invalid := security.NewAccessDecisionManager([]security.Voter{
		security.VoterFunc(func(context.Context, *security.Token, any, []string) security.Vote { return 42 }),
	})
	trace := invalid.DecideWithVotes(ctx, alice, []string{"X"}, nil)
	if len(trace.Votes) != 1 || trace.Votes[0].Vote != security.VoteDenied || trace.Votes[0].Voter != "security.VoterFunc" {
		t.Errorf("trace of an invalid vote = %+v", trace.Votes)
	}

	if security.WithVoterName("x", nil) != nil {
		t.Error("WithVoterName(nil) is not nil")
	}
}

func TestStrategyStringAndParse(t *testing.T) {
	names := map[security.Strategy]string{
		security.StrategyAffirmative: "affirmative",
		security.StrategyConsensus:   "consensus",
		security.StrategyUnanimous:   "unanimous",
		security.StrategyPriority:    "priority",
	}
	for strategy, name := range names {
		if got := strategy.String(); got != name {
			t.Errorf("%d.String() = %q, want %q", int(strategy), got, name)
		}
		parsed, err := security.ParseStrategy(name)
		if err != nil || parsed != strategy {
			t.Errorf("ParseStrategy(%q) = %v, %v", name, parsed, err)
		}
	}
	if got := security.Strategy(99).String(); got != "Strategy(99)" {
		t.Errorf("unknown strategy String() = %q", got)
	}
	for _, name := range []string{"", "Affirmative", "unanimous ", "Strategy(99)", "veto"} {
		if _, err := security.ParseStrategy(name); err == nil {
			t.Errorf("ParseStrategy(%q) did not fail", name)
		}
	}
}

func TestAuthorizationChecker(t *testing.T) {
	checker := security.NewAuthorizationChecker(newStandardManager())
	admin := security.NewToken(security.InMemoryUser{Identifier: "admin", UserRoles: []string{"ROLE_ADMIN"}}, "main", nil)
	alice := security.NewToken(security.InMemoryUser{Identifier: "alice", UserRoles: []string{"ROLE_USER"}}, "main", nil)
	draft := &post{author: "alice"}

	tests := []struct {
		name      string
		checker   *security.AuthorizationChecker
		ctx       context.Context
		attribute string
		subject   any
		want      bool
	}{
		{"token from the context", checker, security.ContextWithToken(context.Background(), admin), "ROLE_USER", nil, true},
		{"insufficient role", checker, security.ContextWithToken(context.Background(), alice), "ROLE_ADMIN", nil, false},
		{"subject is passed to voters", checker, security.ContextWithToken(context.Background(), alice), "POST_EDIT", draft, true},
		{"context without token is anonymous", checker, context.Background(), "ROLE_USER", nil, false},
		{"anonymous has public access", checker, context.Background(), security.PublicAccess, nil, true},
		{"explicit nil token is anonymous", checker, security.ContextWithToken(context.Background(), nil), security.IsAuthenticated, nil, false},
		{"empty attribute", checker, security.ContextWithToken(context.Background(), admin), "", nil, false},
		{"nil checker", nil, security.ContextWithToken(context.Background(), admin), "ROLE_ADMIN", nil, false},
		{"zero checker", &security.AuthorizationChecker{}, security.ContextWithToken(context.Background(), admin), "ROLE_ADMIN", nil, false},
		{"checker without manager", security.NewAuthorizationChecker(nil), security.ContextWithToken(context.Background(), admin), security.PublicAccess, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.checker.IsGranted(tt.ctx, tt.attribute, tt.subject); got != tt.want {
				t.Errorf("IsGranted() = %t, want %t", got, tt.want)
			}

			err := tt.checker.DenyAccessUnlessGranted(tt.ctx, tt.attribute, tt.subject)
			if tt.want {
				if err != nil {
					t.Errorf("DenyAccessUnlessGranted() = %v, want nil", err)
				}
				return
			}
			var denied *security.AccessDeniedError
			if !errors.As(err, &denied) || !errors.Is(err, security.ErrAccessDenied) {
				t.Fatalf("DenyAccessUnlessGranted() = %v, want an AccessDeniedError", err)
			}
			if !slices.Equal(denied.Attributes, []string{tt.attribute}) || denied.Subject != tt.subject {
				t.Errorf("error carries %v / %v", denied.Attributes, denied.Subject)
			}
			if denied.Error() != security.MessageAccessDenied {
				t.Errorf("Error() = %q", denied.Error())
			}
		})
	}
}

func TestAuthorizationConcurrency(t *testing.T) {
	manager := newStandardManager(security.WithStrategy(security.StrategyConsensus))
	checker := security.NewAuthorizationChecker(manager)
	admin := security.NewToken(security.InMemoryUser{Identifier: "admin", UserRoles: []string{"ROLE_ADMIN"}}, "main", nil)
	ctx := security.ContextWithToken(context.Background(), admin)

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				if !checker.IsGranted(ctx, "ROLE_USER", nil) {
					t.Error("IsGranted(ROLE_USER) = false")
				}
				decision := manager.DecideWithVotes(ctx, admin.WithAttribute("k", "v"), []string{"POST_EDIT"}, &post{author: "bob"})
				if decision.Granted || !strings.Contains(decision.Votes[len(decision.Votes)-1].Voter, "TypedVoter") {
					t.Errorf("unexpected decision: %+v", decision)
				}
			}
		}()
	}
	wg.Wait()
}
