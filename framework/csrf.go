package framework

import (
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/security/csrf"
)

// csrfSessionPrefix namespaces the CSRF secrets inside the session.
// Symfony: SessionTokenStorage uses "_csrf".
const csrfSessionPrefix = "_csrf/"

type sessionCSRFStorage struct {
	session *httpfoundation.Session
}

func (s sessionCSRFStorage) Get(id string) (string, bool) {
	v, ok := s.session.Get(csrfSessionPrefix + id).(string)
	return v, ok
}

func (s sessionCSRFStorage) Set(id, value string) { s.session.Set(csrfSessionPrefix+id, value) }

func (s sessionCSRFStorage) Remove(id string) { s.session.Remove(csrfSessionPrefix + id) }

// CSRFTokenManager returns the CSRF token manager of a request, storing its
// secrets in the session. Without sessions, it generates empty tokens and
// validates nothing: a form protected by a CSRF token cannot be submitted,
// which is the safe failure. Symfony: CsrfTokenManagerInterface.
func CSRFTokenManager(r *httpfoundation.Request) *csrf.Manager {
	if !r.HasSession() {
		return csrf.NewManager(nil)
	}
	return csrf.NewManager(sessionCSRFStorage{session: r.Session()})
}

// ClearCSRFTokens forgets every CSRF secret of the session. The
// SecurityBundle calls it when a user logs in, so that tokens issued to the
// anonymous visitor stop being valid.
func ClearCSRFTokens(r *httpfoundation.Request) {
	if !r.HasSession() {
		return
	}
	session := r.Session()
	for key := range session.All() {
		if len(key) > len(csrfSessionPrefix) && key[:len(csrfSessionPrefix)] == csrfSessionPrefix {
			session.Remove(key)
		}
	}
}

// IsCSRFTokenValid checks the token submitted for the given token id.
// Symfony: isCsrfTokenValid().
//
//	if !c.IsCSRFTokenValid(r, "delete-post", r.Post.Get("_token")) {
//		return nil, c.CreateAccessDeniedException("Invalid CSRF token.")
//	}
func (c *AbstractController) IsCSRFTokenValid(r *httpfoundation.Request, id, token string) bool {
	return CSRFTokenManager(r).IsTokenValid(id, token)
}
