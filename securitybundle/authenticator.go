package securitybundle

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/httpkernel"
	"github.com/MakFly/symfony-go/security"
)

// Passport is what an authenticator extracts from a request: who claims to
// be authenticating, and the proof. Symfony: Passport and its badges.
type Passport struct {
	// UserIdentifier is used to load the user from the provider.
	UserIdentifier string
	// Password is the plain password to verify against the hash of the
	// user. Leave it nil when the authenticator validated the credentials
	// itself (an API token). Symfony: PasswordCredentials versus
	// SelfValidatingPassport.
	Password *string
	// User skips the provider when the authenticator already loaded it.
	User security.User
	// CSRFTokenID and CSRFToken, when the id is set, require a valid CSRF
	// token. Symfony: CsrfTokenBadge.
	CSRFTokenID string
	CSRFToken   string
	// Attributes are copied to the security token.
	Attributes map[string]any
}

// Authenticator authenticates requests. Symfony: AuthenticatorInterface.
type Authenticator interface {
	// Supports reports whether the request carries credentials this
	// authenticator understands. It must be cheap: it runs on every request.
	Supports(r *httpfoundation.Request) bool
	// Authenticate extracts the credentials. A *security.AuthenticationError
	// is an authentication failure; any other error is returned to the
	// kernel as is (an invalid body is a 400, not a failed login).
	Authenticate(r *httpfoundation.Request) (*Passport, error)
	// OnAuthenticationSuccess may answer the request (redirect); a nil
	// response lets the request continue to its controller.
	OnAuthenticationSuccess(r *httpfoundation.Request, token *security.Token) (*httpfoundation.Response, error)
	// OnAuthenticationFailure may answer the request (401, redirect to the
	// form); a nil response lets the request continue anonymously.
	OnAuthenticationFailure(r *httpfoundation.Request, failure *security.AuthenticationError) (*httpfoundation.Response, error)
}

const (
	lastErrorKey    = "_security.last_error"
	lastUsernameKey = "_security.last_username"
)

func targetPathKey(firewall string) string { return "_security." + firewall + ".target_path" }

// LastAuthenticationError returns, once, the message of the last failed
// login, for the login form to display. It is a message safe to show: it
// never reveals whether the account exists.
// Symfony: AuthenticationUtils::getLastAuthenticationError().
func LastAuthenticationError(r *httpfoundation.Request) string {
	if !r.HasSession() {
		return ""
	}
	message, _ := r.Session().Remove(lastErrorKey).(string)
	return message
}

// LastUsername returns the identifier typed in the last login attempt, to
// pre-fill the form. Symfony: AuthenticationUtils::getLastUsername().
func LastUsername(r *httpfoundation.Request) string {
	if !r.HasSession() {
		return ""
	}
	return r.Session().GetString(lastUsernameKey)
}

type formLoginAuthenticator struct {
	firewall  string
	config    FormLogin
	loginPath string
	checkPath string
	target    string
}

func (a *formLoginAuthenticator) Supports(r *httpfoundation.Request) bool {
	return r.Method == http.MethodPost && r.PathInfo() == a.checkPath
}

func (a *formLoginAuthenticator) Authenticate(r *httpfoundation.Request) (*Passport, error) {
	username := strings.TrimSpace(r.Post.Get(a.config.UsernameParameter))
	password := r.Post.Get(a.config.PasswordParameter)
	if len(username) <= security.MaxUserIdentifierLength {
		r.Session().Set(lastUsernameKey, username)
	}
	if username == "" || password == "" {
		return nil, security.NewBadCredentialsError()
	}
	passport := &Passport{UserIdentifier: username, Password: &password}
	if a.config.EnableCSRF {
		passport.CSRFTokenID = a.config.CSRFTokenID
		passport.CSRFToken = r.Post.Get(a.config.CSRFParameter)
	}
	return passport, nil
}

func (a *formLoginAuthenticator) OnAuthenticationSuccess(r *httpfoundation.Request, _ *security.Token) (*httpfoundation.Response, error) {
	session := r.Session()
	session.Remove(lastErrorKey)
	session.Remove(lastUsernameKey)
	target := a.target
	// The saved target is a path of this application recorded by the entry
	// point, never a value sent by the client: no open redirect.
	if saved, _ := session.Remove(targetPathKey(a.firewall)).(string); saved != "" && !a.config.AlwaysUseDefaultTargetPath && isLocalPath(saved) {
		target = saved
	}
	return httpfoundation.NewRedirectResponse(target), nil
}

func (a *formLoginAuthenticator) OnAuthenticationFailure(r *httpfoundation.Request, failure *security.AuthenticationError) (*httpfoundation.Response, error) {
	r.Session().Set(lastErrorKey, failure.MessageKey())
	return httpfoundation.NewRedirectResponse(a.loginPath), nil
}

func isLocalPath(target string) bool {
	return strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//") && !strings.Contains(target, `\`)
}

type jsonLoginAuthenticator struct {
	config    JSONLogin
	checkPath string
}

func (a *jsonLoginAuthenticator) Supports(r *httpfoundation.Request) bool {
	return r.Method == http.MethodPost && r.PathInfo() == a.checkPath && r.ContentFormat() == "json"
}

func (a *jsonLoginAuthenticator) Authenticate(r *httpfoundation.Request) (*Passport, error) {
	body, err := r.Content()
	if err != nil {
		return nil, httpkernel.BadRequest("Invalid JSON.", err)
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, httpkernel.BadRequest("Invalid JSON.", err)
	}
	username, ok1 := data[a.config.UsernamePath].(string)
	password, ok2 := data[a.config.PasswordPath].(string)
	if !ok1 || !ok2 {
		return nil, httpkernel.BadRequest("The keys \"" + a.config.UsernamePath + "\" and \"" + a.config.PasswordPath + "\" must be provided as strings.")
	}
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return nil, security.NewBadCredentialsError()
	}
	return &Passport{UserIdentifier: username, Password: &password}, nil
}

func (a *jsonLoginAuthenticator) OnAuthenticationSuccess(*httpfoundation.Request, *security.Token) (*httpfoundation.Response, error) {
	return nil, nil
}

func (a *jsonLoginAuthenticator) OnAuthenticationFailure(_ *httpfoundation.Request, failure *security.AuthenticationError) (*httpfoundation.Response, error) {
	return httpfoundation.NewJSONResponse(map[string]string{"error": failure.MessageKey()}, http.StatusUnauthorized)
}

type httpBasicAuthenticator struct {
	realm string
}

func (a *httpBasicAuthenticator) Supports(r *httpfoundation.Request) bool {
	_, _, ok := r.BasicAuth()
	return ok
}

func (a *httpBasicAuthenticator) Authenticate(r *httpfoundation.Request) (*Passport, error) {
	username, password, _ := r.BasicAuth()
	if username == "" || password == "" {
		return nil, security.NewBadCredentialsError()
	}
	return &Passport{UserIdentifier: username, Password: &password}, nil
}

func (a *httpBasicAuthenticator) OnAuthenticationSuccess(*httpfoundation.Request, *security.Token) (*httpfoundation.Response, error) {
	return nil, nil
}

func (a *httpBasicAuthenticator) challenge() string {
	return `Basic realm="` + strings.ReplaceAll(a.realm, `"`, "") + `", charset="UTF-8"`
}

func (a *httpBasicAuthenticator) OnAuthenticationFailure(_ *httpfoundation.Request, failure *security.AuthenticationError) (*httpfoundation.Response, error) {
	return nil, httpkernel.Unauthorized(a.challenge(), failure.MessageKey(), failure)
}

type accessTokenAuthenticator struct {
	handler AccessTokenHandler
	realm   string
}

func bearerToken(r *httpfoundation.Request) (string, bool) {
	header := r.Header.Get("Authorization")
	if len(header) < 7 || !strings.EqualFold(header[:7], "Bearer ") {
		return "", false
	}
	return strings.TrimSpace(header[7:]), true
}

func (a *accessTokenAuthenticator) Supports(r *httpfoundation.Request) bool {
	_, ok := bearerToken(r)
	return ok
}

func (a *accessTokenAuthenticator) Authenticate(r *httpfoundation.Request) (*Passport, error) {
	token, _ := bearerToken(r)
	if token == "" {
		return nil, security.NewBadCredentialsError()
	}
	identifier, err := a.handler.UserIdentifier(r.Context(), token)
	if err != nil {
		var authErr *security.AuthenticationError
		if errors.As(err, &authErr) {
			return nil, authErr
		}
		return nil, security.NewAuthenticationError("", err)
	}
	if identifier == "" {
		return nil, security.NewBadCredentialsError()
	}
	return &Passport{UserIdentifier: identifier}, nil
}

func (a *accessTokenAuthenticator) OnAuthenticationSuccess(*httpfoundation.Request, *security.Token) (*httpfoundation.Response, error) {
	return nil, nil
}

func (a *accessTokenAuthenticator) challenge(invalid bool) string {
	challenge := "Bearer"
	if a.realm != "" {
		challenge += ` realm="` + strings.ReplaceAll(a.realm, `"`, "") + `"`
		if invalid {
			challenge += ","
		}
	}
	if invalid {
		challenge += ` error="invalid_token"`
	}
	return challenge
}

func (a *accessTokenAuthenticator) OnAuthenticationFailure(_ *httpfoundation.Request, failure *security.AuthenticationError) (*httpfoundation.Response, error) {
	return nil, httpkernel.Unauthorized(a.challenge(true), failure.MessageKey(), failure)
}
