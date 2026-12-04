package securitybundle

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/MakFly/symfony-go/event"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/httpkernel"
	"github.com/MakFly/symfony-go/security"
	"github.com/MakFly/symfony-go/security/passwordhasher"
)

// FirewallAttribute is the request attribute holding the name of the
// firewall handling the request. Symfony: "_firewall_context".
const FirewallAttribute = "_firewall"

// LoginSuccessEvent is dispatched when a user has just authenticated.
// Symfony: LoginSuccessEvent.
type LoginSuccessEvent struct {
	Request  *httpfoundation.Request
	Token    *security.Token
	Firewall string
}

// LoginFailureEvent is dispatched when an authentication attempt fails.
// Symfony: LoginFailureEvent.
type LoginFailureEvent struct {
	Request  *httpfoundation.Request
	Failure  *security.AuthenticationError
	Firewall string
}

// LogoutEvent is dispatched when a user logs out. Listeners may replace
// Response. Symfony: LogoutEvent.
type LogoutEvent struct {
	Request  *httpfoundation.Request
	Token    *security.Token
	Response *httpfoundation.Response
}

func sessionUserKey(firewall string) string        { return "_security_" + firewall }
func sessionFingerprintKey(firewall string) string { return "_security_" + firewall + ".fingerprint" }

// fingerprint changes when the password of the user changes, so that the
// other sessions of that user are logged out. It is a hash of the password
// hash: the session never holds the hash itself.
func fingerprint(user security.User) string {
	pu, ok := user.(security.PasswordAuthenticatedUser)
	if !ok {
		return ""
	}
	sum := sha256.Sum256([]byte("symfony-go.session-fingerprint\x00" + pu.Password()))
	return hex.EncodeToString(sum[:16])
}

// FirewallListener enforces the firewalls and the access control rules.
// Symfony: Firewall, ContextListener, AuthenticatorManager, AccessListener
// and ExceptionListener.
type FirewallListener struct {
	config      *Config
	dispatcher  *event.Dispatcher
	decisions   *security.AccessDecisionManager
	hasher      passwordhasher.Hasher
	logger      *slog.Logger
	sessionName string
}

// Subscribe implements event.Subscriber.
func (l *FirewallListener) Subscribe(d *event.Dispatcher) {
	// Logout is answered before the router (32): its path needs no route.
	event.Listen(d, l.onLogoutRequest, event.Priority(64))
	// After the router, so that route attributes are available.
	event.Listen(d, l.onRequest, event.Priority(8))
	// Before the error page listener (-128).
	event.Listen(d, l.onException, event.Priority(1))
}

func (l *FirewallListener) firewallFor(r *httpfoundation.Request) *Firewall {
	for _, fw := range l.config.firewalls {
		if fw.regex.MatchString(r.PathInfo()) {
			return fw
		}
	}
	return nil
}

func (l *FirewallListener) firewallByName(name string) *Firewall {
	for _, fw := range l.config.firewalls {
		if fw.name == name {
			return fw
		}
	}
	return nil
}

func (l *FirewallListener) onLogoutRequest(e *httpkernel.RequestEvent) error {
	if !e.IsMainRequest() {
		return nil
	}
	r := e.Request
	fw := l.firewallFor(r)
	if fw == nil || fw.Disabled || fw.Logout == nil || r.PathInfo() != fw.logoutPath {
		return nil
	}
	r.Attributes.Set(FirewallAttribute, fw.name)
	resp, err := l.logout(r, fw)
	if err != nil {
		return err
	}
	e.SetResponse(resp)
	return nil
}

func (l *FirewallListener) onRequest(e *httpkernel.RequestEvent) error {
	if !e.IsMainRequest() {
		return nil
	}
	r := e.Request
	fw := l.firewallFor(r)
	if fw != nil && fw.Disabled {
		// Symfony: security: false. No user and no access control.
		return nil
	}

	var token *security.Token
	if fw != nil {
		r.Attributes.Set(FirewallAttribute, fw.name)
		if !fw.Stateless && l.hasSessionCookie(r) {
			restored, err := l.restoreToken(r, fw)
			if err != nil {
				return err
			}
			token = restored
		}

		for _, authenticator := range fw.authenticators {
			if !authenticator.Supports(r) {
				continue
			}
			resp, authenticated, err := l.authenticate(r, fw, authenticator)
			if err != nil {
				return err
			}
			if authenticated != nil {
				token = authenticated
			}
			if resp != nil {
				l.setToken(r, token)
				e.SetResponse(resp)
				return nil
			}
			break
		}
	}
	l.setToken(r, token)

	// The rules apply even when no firewall handles the request: nobody can
	// be authenticated there, so a protected path answers 401 instead of
	// being served to everyone. (Symfony skips access_control in that case;
	// failing closed is the safer reading of the same configuration.)
	for _, rule := range l.config.rules {
		if !rule.matches(r) {
			continue
		}
		if !l.decisions.Decide(r.Context(), token, rule.attributes, r) {
			denied := security.NewAccessDeniedError("")
			denied.Attributes = rule.attributes
			denied.Subject = r
			return denied
		}
		break
	}
	return nil
}

func (l *FirewallListener) hasSessionCookie(r *httpfoundation.Request) bool {
	if !r.HasSession() {
		return false
	}
	_, err := r.Cookie(l.sessionName)
	return err == nil
}

// setToken makes the token available to the rest of the request: through
// the request context, where AuthorizationChecker and the controller helpers
// read it.
func (l *FirewallListener) setToken(r *httpfoundation.Request, token *security.Token) {
	r.SetContext(security.ContextWithToken(r.Context(), token))
}

// restoreToken rebuilds the token of a user who logged in on a previous
// request. The user is reloaded from the provider every time, so that a
// deleted user, or one whose password changed, is logged out at once.
func (l *FirewallListener) restoreToken(r *httpfoundation.Request, fw *Firewall) (*security.Token, error) {
	session := r.Session()
	identifier := session.GetString(sessionUserKey(fw.name))
	if identifier == "" {
		return nil, nil
	}
	forget := func() {
		session.Remove(sessionUserKey(fw.name))
		session.Remove(sessionFingerprintKey(fw.name))
	}
	user, err := fw.provider.LoadUserByIdentifier(r.Context(), identifier)
	if err != nil {
		if errors.Is(err, security.ErrUserNotFound) {
			forget()
			return nil, nil
		}
		// The provider is failing (database down): answering as if the
		// user were logged out would be wrong, so the request fails.
		return nil, fmt.Errorf("security: cannot reload the user: %w", err)
	}
	if user == nil {
		forget()
		return nil, nil
	}
	stored := session.GetString(sessionFingerprintKey(fw.name))
	if subtle.ConstantTimeCompare([]byte(stored), []byte(fingerprint(user))) != 1 {
		l.logger.Info("security: the user changed, logging out", "firewall", fw.name)
		forget()
		return nil, nil
	}
	if l.config.UserChecker != nil {
		if err := l.config.UserChecker.CheckPreAuth(user); err != nil {
			forget()
			return nil, nil
		}
	}
	return security.NewToken(user, fw.name, nil), nil
}

// authenticate runs one authenticator. It returns the response to send, if
// any, and the token when authentication succeeded.
func (l *FirewallListener) authenticate(r *httpfoundation.Request, fw *Firewall, authenticator Authenticator) (*httpfoundation.Response, *security.Token, error) {
	fail := func(failure *security.AuthenticationError) (*httpfoundation.Response, *security.Token, error) {
		l.logger.Info("security: authentication failed", "firewall", fw.name, "reason", failure.Error(), "ip", r.ClientIP())
		if err := event.Dispatch(l.dispatcher, &LoginFailureEvent{Request: r, Failure: failure, Firewall: fw.name}); err != nil {
			return nil, nil, err
		}
		resp, err := authenticator.OnAuthenticationFailure(r, failure)
		return resp, nil, err
	}
	asFailure := func(err error) (*security.AuthenticationError, bool) {
		var failure *security.AuthenticationError
		if errors.As(err, &failure) {
			return failure, true
		}
		return nil, false
	}

	passport, err := authenticator.Authenticate(r)
	if err != nil {
		if failure, ok := asFailure(err); ok {
			return fail(failure)
		}
		return nil, nil, err
	}
	if passport == nil {
		return nil, nil, errors.New("security: the authenticator returned neither a passport nor an error")
	}

	// The CSRF token is checked first: it is cheap and must not depend on
	// whether the account exists.
	if passport.CSRFTokenID != "" && !framework.CSRFTokenManager(r).IsTokenValid(passport.CSRFTokenID, passport.CSRFToken) {
		return fail(security.NewCustomUserMessageError("Invalid CSRF token."))
	}

	user := passport.User
	if user == nil {
		if passport.UserIdentifier == "" || len(passport.UserIdentifier) > security.MaxUserIdentifierLength {
			return fail(security.NewBadCredentialsError())
		}
		loaded, err := fw.provider.LoadUserByIdentifier(r.Context(), passport.UserIdentifier)
		switch {
		case errors.Is(err, security.ErrUserNotFound) || (err == nil && loaded == nil):
			if passport.Password != nil {
				// Spend the time a real verification takes, so that the
				// response time does not reveal which accounts exist.
				passwordhasher.DummyVerify(l.hasher, *passport.Password)
			}
			return fail(security.NewUserNotFoundError(passport.UserIdentifier))
		case err != nil:
			if failure, ok := asFailure(err); ok {
				return fail(failure)
			}
			return nil, nil, fmt.Errorf("security: cannot load the user: %w", err)
		}
		user = loaded
	}

	checker := l.config.UserChecker
	if checker != nil {
		if err := checker.CheckPreAuth(user); err != nil {
			if failure, ok := asFailure(err); ok {
				return fail(failure)
			}
			return fail(security.NewAuthenticationError("", err))
		}
	}

	if passport.Password != nil {
		pu, ok := user.(security.PasswordAuthenticatedUser)
		if !ok {
			l.logger.Error("security: the user type has no password but the authenticator verifies one", "type", fmt.Sprintf("%T", user))
			passwordhasher.DummyVerify(l.hasher, *passport.Password)
			return fail(security.NewBadCredentialsError())
		}
		if !l.hasher.Verify(pu.Password(), *passport.Password) {
			return fail(security.NewBadCredentialsError())
		}
		if l.hasher.NeedsRehash(pu.Password()) {
			l.upgradePassword(r, fw, pu, *passport.Password)
			// The upgrade changed the stored hash: reload so the session
			// fingerprint matches what the provider returns from now on.
			if reloaded, err := fw.provider.LoadUserByIdentifier(r.Context(), user.UserIdentifier()); err == nil && reloaded != nil {
				user = reloaded
			}
		}
	}

	token := security.NewToken(user, fw.name, nil)
	for key, value := range passport.Attributes {
		token = token.WithAttribute(key, value)
	}
	if checker != nil {
		if err := checker.CheckPostAuth(user, token); err != nil {
			if failure, ok := asFailure(err); ok {
				return fail(failure)
			}
			return fail(security.NewAuthenticationError("", err))
		}
	}

	if !fw.Stateless && r.HasSession() {
		session := r.Session()
		// A new identifier defeats session fixation; the CSRF secrets of
		// the anonymous session must not survive the login either.
		if err := session.Migrate(true); err != nil {
			return nil, nil, fmt.Errorf("security: cannot regenerate the session: %w", err)
		}
		framework.ClearCSRFTokens(r)
		session.Set(sessionUserKey(fw.name), user.UserIdentifier())
		session.Set(sessionFingerprintKey(fw.name), fingerprint(user))
	}
	l.setToken(r, token)
	l.logger.Info("security: user authenticated", "firewall", fw.name, "user", user.UserIdentifier())

	if err := event.Dispatch(l.dispatcher, &LoginSuccessEvent{Request: r, Token: token, Firewall: fw.name}); err != nil {
		return nil, nil, err
	}
	resp, err := authenticator.OnAuthenticationSuccess(r, token)
	if err != nil {
		return nil, nil, err
	}
	return resp, token, nil
}

// upgradePassword re-hashes the password with the current algorithm and
// cost. It is best effort: failing to upgrade must not fail the login.
func (l *FirewallListener) upgradePassword(r *httpfoundation.Request, fw *Firewall, user security.PasswordAuthenticatedUser, plain string) {
	upgrader, ok := fw.provider.(security.PasswordUpgrader)
	if !ok {
		return
	}
	hashed, err := l.hasher.Hash(plain)
	if err != nil {
		l.logger.Warn("security: cannot rehash the password", "error", err)
		return
	}
	if err := upgrader.UpgradePassword(r.Context(), user, hashed); err != nil {
		l.logger.Warn("security: cannot store the upgraded password hash", "error", err)
	}
}

func (l *FirewallListener) logout(r *httpfoundation.Request, fw *Firewall) (*httpfoundation.Response, error) {
	var token *security.Token
	if !fw.Stateless && l.hasSessionCookie(r) {
		restored, err := l.restoreToken(r, fw)
		if err != nil {
			// Logging out must work even when the provider is down.
			l.logger.Warn("security: cannot reload the user while logging out", "error", err)
		}
		token = restored
	}
	if !fw.Stateless && r.HasSession() {
		if err := r.Session().Invalidate(); err != nil {
			return nil, fmt.Errorf("security: cannot invalidate the session: %w", err)
		}
	}
	l.setToken(r, nil)
	logoutEvent := &LogoutEvent{Request: r, Token: token, Response: httpfoundation.NewRedirectResponse(fw.logoutTarget)}
	if err := event.Dispatch(l.dispatcher, logoutEvent); err != nil {
		return nil, err
	}
	if logoutEvent.Response == nil {
		return nil, errors.New("security: a LogoutEvent listener removed the response")
	}
	return logoutEvent.Response, nil
}

// onException turns security errors into the right HTTP behaviour: an
// anonymous visitor is asked to authenticate, an authenticated user who
// lacks permission gets a 403.
func (l *FirewallListener) onException(e *httpkernel.ExceptionEvent) error {
	err := e.Err()
	var failure *security.AuthenticationError
	isAuthFailure := errors.As(err, &failure)
	isDenied := errors.Is(err, security.ErrAccessDenied)
	if !isAuthFailure && !isDenied {
		return nil
	}
	// An error already mapped to an HTTP status (by an authenticator) is
	// left to the error page.
	var coder httpkernel.StatusCoder
	if errors.As(err, &coder) {
		return nil
	}

	r := e.Request
	token := security.TokenFromContext(r.Context())
	if isDenied && token != nil {
		l.logger.Info("security: access denied", "user", token.UserIdentifier(), "path", r.PathInfo())
		e.SetError(httpkernel.AccessDenied(security.MessageAccessDenied, err))
		return nil
	}

	fw := l.firewallByName(r.Attributes.String(FirewallAttribute))
	if fw == nil {
		e.SetError(httpkernel.Unauthorized("", "Full authentication is required to access this resource.", err))
		return nil
	}
	resp, entryErr := l.startAuthentication(r, fw, err)
	if entryErr != nil {
		e.SetError(entryErr)
		return nil
	}
	e.SetResponse(resp)
	return nil
}

// startAuthentication is the entry point of a firewall: what an anonymous
// visitor gets when reaching a protected resource.
func (l *FirewallListener) startAuthentication(r *httpfoundation.Request, fw *Firewall, cause error) (*httpfoundation.Response, error) {
	const message = "Full authentication is required to access this resource."
	if fw.EntryPoint != nil {
		return fw.EntryPoint(r, cause)
	}
	// With several authenticators the entry point is, in this order: the
	// login form, the bearer token challenge, the HTTP Basic challenge.
	// Set Firewall.EntryPoint to choose another one.
	for _, authenticator := range fw.authenticators {
		if a, ok := authenticator.(*formLoginAuthenticator); ok {
			// Remember where the visitor was going, for plain page views.
			if r.Method == http.MethodGet && !r.IsXMLHTTPRequest() && r.HasSession() {
				r.Session().Set(targetPathKey(fw.name), r.URL.RequestURI())
			}
			return httpfoundation.NewRedirectResponse(a.loginPath), nil
		}
	}
	for _, authenticator := range fw.authenticators {
		if a, ok := authenticator.(*accessTokenAuthenticator); ok {
			return nil, httpkernel.Unauthorized(a.challenge(false), message, cause)
		}
	}
	for _, authenticator := range fw.authenticators {
		if a, ok := authenticator.(*httpBasicAuthenticator); ok {
			return nil, httpkernel.Unauthorized(a.challenge(), message, cause)
		}
	}
	return nil, httpkernel.Unauthorized("", message, cause)
}
