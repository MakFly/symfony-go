// Package csrf generates and validates CSRF tokens. It is the Go counterpart
// of Symfony's security-csrf component.
//
// A [Manager] keeps one secret per token id — "authenticate", "logout",
// "delete-item"... — in a [Storage], which the framework backs with the HTTP
// session. The secret never leaves the server as is: every call to
// [Manager.Token] returns a different string, the secret masked with a fresh
// random one-time pad. This is Symfony's mitigation against the BREACH attack,
// where a secret repeated verbatim in compressed responses can be recovered
// byte by byte.
//
// Tokens are URL-safe: they can be placed in a form field, a header or a
// query string without escaping.
package csrf
