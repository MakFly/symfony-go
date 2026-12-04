// Package passwordhasher hashes and verifies passwords. It is the Go
// counterpart of Symfony's password-hasher component.
//
// The default hasher, [PBKDF2], is PBKDF2-HMAC-SHA256 from the standard
// library with the iteration count recommended by OWASP. It plays the role of
// Symfony's "auto" hasher; bcrypt and argon2 are not available because this
// module only depends on the standard library.
//
// [MigratingHasher] keeps verifying legacy hashes while new ones are written
// with the best hasher, and [DummyVerify] lets a login endpoint spend the same
// time on unknown users as on known ones.
//
// # Guarantees
//
// Every [Hasher] of this package is safe for concurrent use, compares in
// constant time, never panics on malformed hashes, never puts password
// material in an error and refuses passwords longer than [MaxPasswordLength]
// bytes to bound the cost of a request. An empty password never verifies.
package passwordhasher
