// Package security is the Go counterpart of Symfony's security-core component.
//
// It contains the building blocks that are independent of HTTP:
//
//   - users and user providers ([User], [UserProvider], [InMemoryUserProvider],
//     [ChainUserProvider], [UserChecker]);
//   - the authenticated [Token], which a firewall stores in the request context
//     with [ContextWithToken] (the equivalent of Symfony's TokenStorage);
//   - the error families ([AuthenticationError], [AccessDeniedError]);
//   - authorization: [RoleHierarchy], [Voter] and the built-in voters,
//     [AccessDecisionManager] and [AuthorizationChecker].
//
// Password hashing lives in the passwordhasher sub-package and CSRF protection
// in the csrf sub-package. Firewalls, authenticators, access control rules and
// entry points belong to the HTTP layer, which is built on top of this package.
//
// # Conventions
//
// A nil *[Token] means "anonymous / not authenticated" everywhere: every
// function and method of this package accepts it, and no voter grants anything
// but [PublicAccess] to it.
//
// Zero values are safe: the zero [Vote] is [VoteAbstain], a zero or nil
// [AccessDecisionManager] denies everything, and an unknown [Strategy] denies
// everything.
//
// Errors carry two messages. Error() is meant for logs and never contains
// password material or the submitted identifier. [AuthenticationError.MessageKey]
// (or [SafeMessage] for arbitrary errors) is the only text that may be shown to
// an end user; by default it does not distinguish an unknown user from a wrong
// password, like Symfony's hide_user_not_found.
//
// All types are safe for concurrent use once constructed.
package security
