package security

import (
	"context"
	"fmt"
	"slices"
)

// Strategy is the way an [AccessDecisionManager] combines the votes of its
// voters (Symfony: the security.access_decision_manager.strategy option). The
// zero value is [StrategyAffirmative].
type Strategy int

const (
	// StrategyAffirmative grants access as soon as one voter grants it
	// (Symfony: AffirmativeStrategy). It is the default.
	StrategyAffirmative Strategy = iota
	// StrategyConsensus grants access when more voters grant than deny
	// (Symfony: ConsensusStrategy).
	StrategyConsensus
	// StrategyUnanimous grants access when no voter denies and at least one
	// grants (Symfony: UnanimousStrategy).
	StrategyUnanimous
	// StrategyPriority follows the first voter that does not abstain
	// (Symfony: PriorityStrategy).
	StrategyPriority
)

// String returns the name of the strategy as written in Symfony's
// configuration: "affirmative", "consensus", "unanimous" or "priority".
func (s Strategy) String() string {
	switch s {
	case StrategyAffirmative:
		return "affirmative"
	case StrategyConsensus:
		return "consensus"
	case StrategyUnanimous:
		return "unanimous"
	case StrategyPriority:
		return "priority"
	default:
		return fmt.Sprintf("Strategy(%d)", int(s))
	}
}

// ParseStrategy converts a configuration value — "affirmative", "consensus",
// "unanimous" or "priority" — to a [Strategy].
func ParseStrategy(name string) (Strategy, error) {
	for _, strategy := range []Strategy{StrategyAffirmative, StrategyConsensus, StrategyUnanimous, StrategyPriority} {
		if strategy.String() == name {
			return strategy, nil
		}
	}
	return StrategyAffirmative, fmt.Errorf("security: unknown access decision strategy %q", name)
}

// ADMOption configures an [AccessDecisionManager].
type ADMOption func(*AccessDecisionManager)

// WithStrategy sets the strategy. The default is [StrategyAffirmative]. A
// value that is not one of the Strategy constants makes every decision a
// denial.
func WithStrategy(strategy Strategy) ADMOption {
	return func(m *AccessDecisionManager) { m.strategy = strategy }
}

// WithAllowIfAllAbstain sets the decision taken when every voter abstains, or
// when there is no voter (Symfony: allow_if_all_abstain). The default is
// false: deny.
func WithAllowIfAllAbstain(allow bool) ADMOption {
	return func(m *AccessDecisionManager) { m.allowIfAllAbstain = allow }
}

// WithAllowIfEqualGrantedDenied sets the decision taken by
// [StrategyConsensus] when as many voters grant as deny, and at least one of
// each did (Symfony: allow_if_equal_granted_denied). The default is true:
// grant. Other strategies ignore it.
func WithAllowIfEqualGrantedDenied(allow bool) ADMOption {
	return func(m *AccessDecisionManager) { m.denyIfEqualGrantedDenied = !allow }
}

// AccessDecisionManager asks voters and combines their votes into a decision
// (Symfony: AccessDecisionManager).
//
// It is immutable and safe for concurrent use. A nil or zero manager has no
// voter and denies everything.
type AccessDecisionManager struct {
	voters            []Voter
	strategy          Strategy
	allowIfAllAbstain bool
	// Stored negated so that the zero value matches the documented default.
	denyIfEqualGrantedDenied bool
}

// NewAccessDecisionManager returns a manager asking voters in the given
// order; the order matters for [StrategyPriority] and for which voters are
// skipped once a decision is reached. Nil voters are ignored and the slice is
// copied.
func NewAccessDecisionManager(voters []Voter, opts ...ADMOption) *AccessDecisionManager {
	m := &AccessDecisionManager{}
	for _, voter := range voters {
		if voter != nil {
			m.voters = append(m.voters, voter)
		}
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// Decide reports whether token is granted attributes on subject
// (Symfony: AccessDecisionManager::decide). token may be nil (anonymous) and
// subject may be nil.
//
// Each voter is called once, in order, with the whole list of attributes, as
// Symfony does since 5.4. The voters of this package grant when ANY of the
// attributes they support is granted, so several attributes behave as an "or"
// inside each voter; the strategy then combines one vote per voter, never one
// vote per attribute. To require ALL of several attributes, call Decide once
// per attribute — which is what [AuthorizationChecker] does by taking a
// single attribute. An empty list of attributes makes the built-in voters
// abstain, hence a denial unless [WithAllowIfAllAbstain] is set.
//
// The votes are combined as follows; voters after the deciding one are not
// called:
//
//   - [StrategyAffirmative]: granted at the first voter that grants; denied
//     if none grants and at least one denies;
//   - [StrategyConsensus]: every voter is called; granted if more voters
//     grant than deny, denied if more deny than grant; on a tie with at least
//     one vote each way, [WithAllowIfEqualGrantedDenied] decides (default:
//     granted);
//   - [StrategyUnanimous]: denied at the first voter that denies; granted if
//     none denies and at least one grants;
//   - [StrategyPriority]: the first voter that does not abstain decides.
//
// When every voter abstains — or there is no voter — the decision is
// [WithAllowIfAllAbstain] (default: denied). A vote that is not one of the
// three Vote constants counts as a denial. An unknown strategy denies without
// calling any voter.
func (m *AccessDecisionManager) Decide(ctx context.Context, token *Token, attributes []string, subject any) bool {
	return m.decide(ctx, token, attributes, subject, nil)
}

// VoterVote is one line of a decision trace: a voter and what it voted.
type VoterVote struct {
	// Voter is the name of the voter: its [NamedVoter] name or its Go type.
	Voter string
	// Vote is the vote it cast, after normalisation of invalid values to
	// [VoteDenied].
	Vote Vote
}

// Decision is the outcome of [AccessDecisionManager.DecideWithVotes] together
// with the trace of how it was reached, for profilers and debug commands
// (Symfony: TraceableAccessDecisionManager).
type Decision struct {
	// Granted is the decision, identical to what Decide returns.
	Granted bool
	// Strategy is the strategy that combined the votes.
	Strategy Strategy
	// Attributes are the attributes that were decided.
	Attributes []string
	// Subject is the subject that was decided on, or nil.
	Subject any
	// Votes lists, in call order, the voters that were asked. Voters placed
	// after the one that settled the decision are not called and therefore
	// absent.
	Votes []VoterVote
}

// DecideWithVotes behaves exactly like [AccessDecisionManager.Decide] and
// also reports the vote of every voter that was asked.
func (m *AccessDecisionManager) DecideWithVotes(ctx context.Context, token *Token, attributes []string, subject any) Decision {
	decision := Decision{Attributes: slices.Clone(attributes), Subject: subject}
	if m != nil {
		decision.Strategy = m.strategy
	}
	decision.Granted = m.decide(ctx, token, attributes, subject, &decision.Votes)
	return decision
}

func (m *AccessDecisionManager) decide(ctx context.Context, token *Token, attributes []string, subject any, trace *[]VoterVote) bool {
	if m == nil {
		return false
	}
	switch m.strategy {
	case StrategyAffirmative, StrategyConsensus, StrategyUnanimous, StrategyPriority:
	default:
		return false
	}

	var granted, denied int
	for _, voter := range m.voters {
		vote := voter.Vote(ctx, token, subject, attributes)
		if vote != VoteGranted && vote != VoteAbstain {
			vote = VoteDenied
		}
		if trace != nil {
			*trace = append(*trace, VoterVote{Voter: voterName(voter), Vote: vote})
		}

		switch vote {
		case VoteGranted:
			if m.strategy == StrategyAffirmative || m.strategy == StrategyPriority {
				return true
			}
			granted++
		case VoteDenied:
			if m.strategy == StrategyUnanimous || m.strategy == StrategyPriority {
				return false
			}
			denied++
		}
	}

	switch m.strategy {
	case StrategyAffirmative:
		// Reaching this point means that nobody granted.
		if denied > 0 {
			return false
		}
	case StrategyConsensus:
		if granted > denied {
			return true
		}
		if denied > granted {
			return false
		}
		if granted > 0 {
			return !m.denyIfEqualGrantedDenied
		}
	case StrategyUnanimous:
		// Reaching this point means that nobody denied.
		if granted > 0 {
			return true
		}
	}
	return m.allowIfAllAbstain
}

func voterName(voter Voter) string {
	if named, ok := voter.(NamedVoter); ok {
		if name := named.VoterName(); name != "" {
			return name
		}
	}
	return fmt.Sprintf("%T", voter)
}

// AuthorizationChecker answers "is the current user allowed to do this?"
// (Symfony: AuthorizationChecker, the service behind isGranted() and
// denyAccessUnlessGranted()).
//
// Where Symfony reads the current token from the TokenStorage, this checker
// reads it from the context, where the firewall stored it with
// [ContextWithToken]. A context without token is an anonymous visitor. To
// check an explicit token, call [AccessDecisionManager.Decide] directly.
//
// A nil or zero checker denies everything.
type AuthorizationChecker struct {
	manager *AccessDecisionManager
}

// NewAuthorizationChecker returns a checker deciding with manager.
func NewAuthorizationChecker(manager *AccessDecisionManager) *AuthorizationChecker {
	return &AuthorizationChecker{manager: manager}
}

// IsGranted reports whether the token of ctx is granted attribute on subject
// (Symfony: AuthorizationChecker::isGranted). subject may be nil.
func (c *AuthorizationChecker) IsGranted(ctx context.Context, attribute string, subject any) bool {
	if c == nil {
		return false
	}
	return c.manager.Decide(ctx, TokenFromContext(ctx), []string{attribute}, subject)
}

// DenyAccessUnlessGranted returns nil when the token of ctx is granted
// attribute on subject, and an [*AccessDeniedError] carrying the attribute and
// the subject otherwise (Symfony: denyAccessUnlessGranted).
func (c *AuthorizationChecker) DenyAccessUnlessGranted(ctx context.Context, attribute string, subject any) error {
	if c.IsGranted(ctx, attribute, subject) {
		return nil
	}
	err := NewAccessDeniedError("")
	err.Attributes = []string{attribute}
	err.Subject = subject
	return err
}
