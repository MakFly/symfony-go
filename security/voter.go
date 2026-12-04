package security

import (
	"context"
	"reflect"
	"slices"
	"strings"
)

// Vote is the opinion of a [Voter] on an access decision. The zero value is
// [VoteAbstain].
type Vote int

const (
	// VoteAbstain means the voter has no opinion
	// (Symfony: VoterInterface::ACCESS_ABSTAIN).
	VoteAbstain Vote = 0
	// VoteGranted means the voter grants access
	// (Symfony: VoterInterface::ACCESS_GRANTED).
	VoteGranted Vote = 1
	// VoteDenied means the voter denies access
	// (Symfony: VoterInterface::ACCESS_DENIED).
	VoteDenied Vote = -1
)

// String returns "granted", "abstain" or "denied". Any other value reads
// "invalid" and is counted as a denial by the [AccessDecisionManager].
func (v Vote) String() string {
	switch v {
	case VoteGranted:
		return "granted"
	case VoteAbstain:
		return "abstain"
	case VoteDenied:
		return "denied"
	default:
		return "invalid"
	}
}

// Voter gives its opinion on whether a token may perform something
// (Symfony: VoterInterface).
//
// Vote receives every attribute of the decision. The convention, followed by
// all the voters of this package, is to abstain when no attribute is
// supported, to grant as soon as one supported attribute is granted and to
// deny otherwise. token is nil for an anonymous visitor.
//
// Voters are called concurrently and must not keep per-call state.
type Voter interface {
	// Vote returns the opinion of the voter on granting attributes on
	// subject to token. subject and token may be nil.
	Vote(ctx context.Context, token *Token, subject any, attributes []string) Vote
}

// VoterFunc adapts a function to the [Voter] interface.
type VoterFunc func(ctx context.Context, token *Token, subject any, attributes []string) Vote

// Vote implements [Voter]. A nil VoterFunc abstains.
func (f VoterFunc) Vote(ctx context.Context, token *Token, subject any, attributes []string) Vote {
	if f == nil {
		return VoteAbstain
	}
	return f(ctx, token, subject, attributes)
}

// NamedVoter is optionally implemented by a [Voter] to choose the name shown
// in the trace of [AccessDecisionManager.DecideWithVotes]. Voters that do not
// implement it are named after their Go type.
type NamedVoter interface {
	Voter
	// VoterName returns the display name of the voter.
	VoterName() string
}

type namedVoter struct {
	Voter
	name string
}

func (v namedVoter) VoterName() string { return v.name }

// WithVoterName wraps voter so that it appears as name in decision traces.
// It is mostly useful for [VoterFunc] and [NewVoter] voters, whose type names
// are not telling. A nil voter is returned unchanged.
func WithVoterName(name string, voter Voter) Voter {
	if voter == nil {
		return nil
	}
	return namedVoter{Voter: voter, name: name}
}

// TypedVoter is the voter returned by [NewVoter].
type TypedVoter[T any] struct {
	attributes []string
	acceptsNil bool
	vote       func(ctx context.Context, attribute string, subject T, token *Token) bool
}

// NewVoter returns a voter for a list of attributes and one type of subject.
// It mirrors Symfony's abstract Voter class: the attributes and the type
// parameter play the role of supports(), voteOnAttribute the role of
// voteOnAttribute().
//
//	security.NewVoter[*Post]([]string{"POST_EDIT", "POST_VIEW"},
//		func(ctx context.Context, attribute string, post *Post, token *security.Token) bool {
//			if token == nil {
//				return attribute == "POST_VIEW" && post.Published
//			}
//			return post.AuthorID == token.UserIdentifier()
//		})
//
// The voter abstains when none of the decision's attributes is listed or when
// the subject is not a T. Otherwise it calls voteOnAttribute for each listed
// attribute, grants at the first true and denies if all return false.
//
// The token is passed through as is, including nil for an anonymous visitor:
// the voter therefore denies anonymous access unless voteOnAttribute
// explicitly returns true for a nil token. The methods of a nil *[Token] are
// safe to call.
//
// A nil subject (no subject given to the decision) is only supported when T
// is an interface type, such as any — use NewVoter[any] for attributes that
// have no subject. For a pointer type T, a typed nil pointer is a T and is
// passed to voteOnAttribute.
//
// A nil voteOnAttribute makes the voter deny every supported decision.
func NewVoter[T any](attributes []string, voteOnAttribute func(ctx context.Context, attribute string, subject T, token *Token) bool) *TypedVoter[T] {
	return &TypedVoter[T]{
		attributes: slices.Clone(attributes),
		acceptsNil: reflect.TypeFor[T]().Kind() == reflect.Interface,
		vote:       voteOnAttribute,
	}
}

// Vote implements [Voter].
func (v *TypedVoter[T]) Vote(ctx context.Context, token *Token, subject any, attributes []string) Vote {
	if v == nil {
		return VoteAbstain
	}
	typed, ok := subject.(T)
	if !ok && (subject != nil || !v.acceptsNil) {
		return VoteAbstain
	}

	vote := VoteAbstain
	for _, attribute := range attributes {
		if !slices.Contains(v.attributes, attribute) {
			continue
		}
		// As soon as one attribute is supported, the default is to deny.
		vote = VoteDenied
		if v.vote != nil && v.vote(ctx, attribute, typed, token) {
			return VoteGranted
		}
	}
	return vote
}

// RolePrefix is the prefix of the attributes handled by [RoleVoter] and
// [RoleHierarchyVoter].
const RolePrefix = "ROLE_"

// RoleVoter votes on attributes starting with [RolePrefix] by looking for
// them among the roles of the token (Symfony: RoleVoter).
//
// It abstains when no attribute is a role, grants when the token holds at
// least one of the role attributes and denies otherwise — in particular for a
// nil token or a token without roles. The zero value is ready to use.
type RoleVoter struct{}

// Vote implements [Voter].
func (RoleVoter) Vote(_ context.Context, token *Token, _ any, attributes []string) Vote {
	var roles []string
	if token != nil {
		roles = token.roles
	}
	return voteOnRoles(roles, attributes)
}

// RoleHierarchyVoter is a [RoleVoter] that also grants the roles inherited
// through a [RoleHierarchy] (Symfony: RoleHierarchyVoter). The zero value
// behaves like [RoleVoter].
type RoleHierarchyVoter struct {
	hierarchy *RoleHierarchy
}

// NewRoleHierarchyVoter returns a voter resolving roles through hierarchy. A
// nil hierarchy is an empty one.
func NewRoleHierarchyVoter(hierarchy *RoleHierarchy) *RoleHierarchyVoter {
	return &RoleHierarchyVoter{hierarchy: hierarchy}
}

// Vote implements [Voter].
func (v *RoleHierarchyVoter) Vote(_ context.Context, token *Token, _ any, attributes []string) Vote {
	if token == nil {
		return voteOnRoles(nil, attributes)
	}
	if v == nil || v.hierarchy == nil {
		return voteOnRoles(token.roles, attributes)
	}
	if !slices.ContainsFunc(attributes, isRoleAttribute) {
		return VoteAbstain
	}
	return voteOnRoles(v.hierarchy.ReachableRoleNames(token.roles), attributes)
}

func isRoleAttribute(attribute string) bool {
	return strings.HasPrefix(attribute, RolePrefix)
}

func voteOnRoles(roles, attributes []string) Vote {
	vote := VoteAbstain
	for _, attribute := range attributes {
		if !isRoleAttribute(attribute) {
			continue
		}
		vote = VoteDenied
		if slices.Contains(roles, attribute) {
			return VoteGranted
		}
	}
	return vote
}

// Attributes handled by [AuthenticatedVoter]. They carry the same names as in
// Symfony so that access rules can be ported unchanged.
const (
	// IsAuthenticatedFully is granted to users who entered their credentials
	// during the current session: not anonymous, not remembered.
	IsAuthenticatedFully = "IS_AUTHENTICATED_FULLY"
	// IsAuthenticatedRemembered is granted to every authenticated user,
	// whether fully authenticated or recognised by a remember-me cookie.
	IsAuthenticatedRemembered = "IS_AUTHENTICATED_REMEMBERED"
	// IsAuthenticated is granted to every authenticated user.
	IsAuthenticated = "IS_AUTHENTICATED"
	// IsRemembered is granted only to users recognised by a remember-me
	// cookie.
	IsRemembered = "IS_REMEMBERED"
	// IsImpersonator is granted to users currently impersonating another
	// user (see [NewSwitchUserToken]).
	IsImpersonator = "IS_IMPERSONATOR"
	// PublicAccess is granted to everybody, anonymous visitors included, but
	// only when it is the sole attribute of the decision.
	PublicAccess = "PUBLIC_ACCESS"
)

// AuthenticatedVoter votes on the IS_AUTHENTICATED_* family of attributes and
// on [PublicAccess] (Symfony: AuthenticatedVoter). The zero value is ready to
// use.
//
// A decision whose only attribute is [PublicAccess] is granted. Otherwise the
// voter abstains when no attribute belongs to the family ([PublicAccess]
// mixed with other attributes is ignored, as in Symfony), grants as soon as
// one is satisfied by the token and denies if none is. A nil token satisfies
// none of them.
type AuthenticatedVoter struct{}

// Vote implements [Voter].
func (AuthenticatedVoter) Vote(_ context.Context, token *Token, _ any, attributes []string) Vote {
	if len(attributes) == 1 && attributes[0] == PublicAccess {
		return VoteGranted
	}

	vote := VoteAbstain
	for _, attribute := range attributes {
		var satisfied bool
		switch attribute {
		case IsAuthenticatedFully:
			satisfied = token != nil && !token.remembered
		case IsAuthenticatedRemembered, IsAuthenticated:
			satisfied = token != nil
		case IsRemembered:
			satisfied = token != nil && token.remembered
		case IsImpersonator:
			satisfied = token != nil && token.original != nil
		default:
			continue
		}
		if satisfied {
			return VoteGranted
		}
		vote = VoteDenied
	}
	return vote
}
