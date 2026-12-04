package passwordhasher

// MigratingHasher hashes with the best hasher while still verifying hashes
// produced by legacy ones (Symfony: MigratingPasswordHasher, the migrate_from
// option). Combined with a password upgrader, stored hashes move to the best
// format as users log in.
//
// The zero value has no hasher: it verifies nothing and refuses to hash.
type MigratingHasher struct {
	best   Hasher
	legacy []Hasher
}

// NewMigratingHasher returns a hasher that hashes with best and verifies with
// best or any of legacy. Nil legacy hashers are ignored.
func NewMigratingHasher(best Hasher, legacy ...Hasher) *MigratingHasher {
	m := &MigratingHasher{best: best}
	for _, hasher := range legacy {
		if hasher != nil {
			m.legacy = append(m.legacy, hasher)
		}
	}
	return m
}

// Hash implements [Hasher] with the best hasher.
func (m *MigratingHasher) Hash(plainPassword string) (string, error) {
	if m == nil || m.best == nil {
		return "", ErrNoHasher
	}
	return m.best.Hash(plainPassword)
}

// Verify implements [Hasher].
//
// A hash is only handed to the hashers it can belong to. When the best hasher
// implements [FormatRecognizer] and recognizes the hash, it alone decides.
// Otherwise, as in Symfony, the best hasher is tried first and the legacy
// hashers are consulted only if the best one says the hash needs a rehash;
// legacy hashers implementing [FormatRecognizer] are skipped for hashes they
// do not recognize.
//
// This matters with permissive legacy hashers: without it, a legacy hasher
// that accepts "password equals stored value" would let the stored hash of
// the best hasher be used as a password.
func (m *MigratingHasher) Verify(hashedPassword, plainPassword string) bool {
	if m == nil || m.best == nil {
		return false
	}
	if recognizer, ok := m.best.(FormatRecognizer); ok {
		if recognizer.Recognizes(hashedPassword) {
			return m.best.Verify(hashedPassword, plainPassword)
		}
	} else {
		if m.best.Verify(hashedPassword, plainPassword) {
			return true
		}
		if !m.best.NeedsRehash(hashedPassword) {
			return false
		}
	}
	for _, hasher := range m.legacy {
		if recognizer, ok := hasher.(FormatRecognizer); ok && !recognizer.Recognizes(hashedPassword) {
			continue
		}
		if hasher.Verify(hashedPassword, plainPassword) {
			return true
		}
	}
	return false
}

// NeedsRehash implements [Hasher]: it is true for every hash the best hasher
// would not produce today, legacy formats included.
func (m *MigratingHasher) NeedsRehash(hashedPassword string) bool {
	if m == nil || m.best == nil {
		return true
	}
	return m.best.NeedsRehash(hashedPassword)
}

// DummyVerify implements [DummyVerifier] at the cost of the best hasher.
func (m *MigratingHasher) DummyVerify(plainPassword string) {
	if m == nil {
		return
	}
	DummyVerify(m.best, plainPassword)
}
