// Package securitybundle is the Symfony Go equivalent of the SecurityBundle:
// it protects the application with firewalls, authenticators and access
// control rules, on top of the security component.
//
// It is configured like config/packages/security.yaml:
//
//	func Security(sec *securitybundle.Config) {
//		sec.RoleHierarchy = map[string][]string{"ROLE_ADMIN": {"ROLE_USER"}}
//		sec.Firewall("main", securitybundle.Firewall{
//			FormLogin: &securitybundle.FormLogin{LoginPath: "app_login", CheckPath: "app_login", EnableCSRF: true},
//			Logout:    &securitybundle.Logout{Path: "/logout"},
//		})
//		sec.AccessControl("^/admin", "ROLE_ADMIN")
//		sec.AccessControl("^/profile", "ROLE_USER")
//	}
//
// Users come from the service of the application implementing
// security.UserProvider (typically a repository). Voters are the services
// implementing security.Voter.
//
// Not provided yet: remember-me, login throttling, user impersonation. Put a
// rate limit in front of the login endpoint until throttling exists.
package securitybundle

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/security"
	"github.com/MakFly/symfony-go/security/passwordhasher"
)

// Config is the configuration of the SecurityBundle.
// Symfony: config/packages/security.yaml.
type Config struct {
	// PasswordHasher hashes and verifies passwords. Default: PBKDF2 with
	// the recommended cost. Symfony: password_hashers, 'auto'.
	PasswordHasher passwordhasher.Hasher
	// UserProvider loads users. Default: the service of the application
	// implementing security.UserProvider. Symfony: providers.
	UserProvider security.UserProvider
	// UserChecker runs extra checks when a user logs in (account disabled,
	// locked…). Symfony: user_checker.
	UserChecker security.UserChecker
	// RoleHierarchy lists the roles each role includes.
	// Symfony: role_hierarchy.
	RoleHierarchy map[string][]string
	// Strategy combines the votes of the voters. Default: affirmative.
	// Symfony: access_decision_manager.strategy.
	Strategy security.Strategy

	firewalls []*Firewall
	rules     []*AccessRule
}

// Firewall declares a firewall. The first firewall whose pattern matches a
// request handles it, so order matters. Symfony: firewalls.
func (c *Config) Firewall(name string, firewall Firewall) {
	firewall.name = name
	c.firewalls = append(c.firewalls, &firewall)
}

// AccessControl requires one of the attributes (roles, IS_AUTHENTICATED_FULLY,
// PUBLIC_ACCESS…) for the paths matching pattern. Only the first matching
// rule applies. Symfony: access_control.
//
// A rule also applies to the paths no firewall handles: as nobody can
// authenticate there, they answer 401 unless the rule is PUBLIC_ACCESS. Only
// a Disabled firewall switches the rules off.
func (c *Config) AccessControl(pattern string, attributes ...string) *AccessRule {
	rule := &AccessRule{pattern: pattern, attributes: attributes}
	c.rules = append(c.rules, rule)
	return rule
}

// AccessRule is one access_control entry.
type AccessRule struct {
	pattern    string
	regex      *regexp.Regexp
	methods    []string
	attributes []string
}

// Methods restricts the rule to these HTTP methods. GET includes HEAD.
func (r *AccessRule) Methods(methods ...string) *AccessRule {
	for _, m := range methods {
		r.methods = append(r.methods, strings.ToUpper(m))
	}
	return r
}

func (r *AccessRule) matches(req *httpfoundation.Request) bool {
	if len(r.methods) > 0 {
		found := false
		for _, m := range r.methods {
			// The router answers HEAD with the GET route: a rule for GET
			// covers both, or HEAD would slip past it.
			found = found || m == req.Method || (m == "GET" && req.Method == "HEAD")
		}
		if !found {
			return false
		}
	}
	return r.regex.MatchString(req.PathInfo())
}

// Firewall configures how a part of the application authenticates its
// users. Symfony: one entry of firewalls.
type Firewall struct {
	// Pattern is a regular expression the request path must match. Empty
	// matches everything.
	Pattern string
	// Disabled turns security off for the matching requests: no user, no
	// access control. Symfony: security: false.
	Disabled bool
	// Stateless never reads nor writes the session: the client
	// authenticates on every request (API tokens).
	Stateless bool
	// UserProvider overrides the provider of the configuration.
	UserProvider security.UserProvider

	FormLogin   *FormLogin
	JSONLogin   *JSONLogin
	HTTPBasic   *HTTPBasic
	AccessToken *AccessToken
	// Authenticators are custom authenticators, tried after the built-in
	// ones. Symfony: custom_authenticators.
	Authenticators []Authenticator
	Logout         *Logout
	// EntryPoint replaces what happens when an anonymous visitor reaches a
	// protected resource. Symfony: entry_point.
	EntryPoint func(r *httpfoundation.Request, cause error) (*httpfoundation.Response, error)

	name           string
	regex          *regexp.Regexp
	provider       security.UserProvider
	authenticators []Authenticator
	logoutPath     string
	logoutTarget   string
}

// Name returns the name of the firewall.
func (f *Firewall) Name() string { return f.name }

// FormLogin authenticates with a login form posted to CheckPath.
// Symfony: form_login. LoginPath and CheckPath are paths or route names.
type FormLogin struct {
	// LoginPath is where the form is displayed, and where anonymous
	// visitors are redirected. Default "/login".
	LoginPath string
	// CheckPath is where the form is posted. Default: LoginPath.
	CheckPath string
	// DefaultTargetPath is where the user lands after logging in when they
	// were not redirected from a protected page. Default "/".
	DefaultTargetPath string
	// AlwaysUseDefaultTargetPath ignores the page the user came from.
	AlwaysUseDefaultTargetPath bool
	// UsernameParameter and PasswordParameter are the form fields.
	// Defaults "_username" and "_password".
	UsernameParameter string
	PasswordParameter string
	// EnableCSRF requires a valid CSRF token in the CSRFParameter field
	// (default "_csrf_token") for the token id CSRFTokenID (default
	// "authenticate"). Enable it: it prevents login CSRF.
	EnableCSRF    bool
	CSRFParameter string
	CSRFTokenID   string
}

// JSONLogin authenticates with a JSON document {"username", "password"}
// posted to CheckPath. On success the request continues to the controller
// of CheckPath. Symfony: json_login.
type JSONLogin struct {
	CheckPath    string // path or route name
	UsernamePath string // default "username"
	PasswordPath string // default "password"
}

// HTTPBasic authenticates with the Authorization: Basic header.
// Symfony: http_basic.
type HTTPBasic struct {
	Realm string // default "Secured Area"
}

// AccessToken authenticates with the Authorization: Bearer header.
// Symfony: access_token.
type AccessToken struct {
	Handler AccessTokenHandler
	Realm   string
}

// AccessTokenHandler turns an access token into the identifier of its user.
// Symfony: AccessTokenHandlerInterface.
type AccessTokenHandler interface {
	// UserIdentifier returns the identifier of the user the token belongs
	// to, or an error when the token is unknown, expired or revoked.
	UserIdentifier(ctx context.Context, accessToken string) (string, error)
}

// AccessTokenHandlerFunc adapts a function to AccessTokenHandler.
type AccessTokenHandlerFunc func(ctx context.Context, accessToken string) (string, error)

// UserIdentifier implements AccessTokenHandler.
func (f AccessTokenHandlerFunc) UserIdentifier(ctx context.Context, accessToken string) (string, error) {
	return f(ctx, accessToken)
}

// Logout logs the user out when Path is requested, then redirects to
// Target. Symfony: logout.
type Logout struct {
	Path   string // path or route name, default "/logout"
	Target string // path or route name, default "/"
}

func (c *Config) validate() error {
	if len(c.firewalls) == 0 {
		return fmt.Errorf("security: no firewall is configured; declare one with Config.Firewall")
	}
	names := map[string]bool{}
	for _, fw := range c.firewalls {
		if fw.name == "" {
			return fmt.Errorf("security: a firewall needs a name")
		}
		if names[fw.name] {
			return fmt.Errorf("security: the firewall %q is declared twice", fw.name)
		}
		names[fw.name] = true
		re, err := regexp.Compile(fw.Pattern)
		if err != nil {
			return fmt.Errorf("security: firewall %q: invalid pattern: %w", fw.name, err)
		}
		fw.regex = re
		if fw.Disabled {
			continue
		}
		if fw.Stateless && fw.FormLogin != nil {
			return fmt.Errorf("security: firewall %q: form_login needs the session and cannot be used on a stateless firewall", fw.name)
		}
		if fw.AccessToken != nil && fw.AccessToken.Handler == nil {
			return fmt.Errorf("security: firewall %q: access_token needs a Handler", fw.name)
		}
		if fw.JSONLogin != nil && fw.JSONLogin.CheckPath == "" {
			return fmt.Errorf("security: firewall %q: json_login needs a CheckPath", fw.name)
		}
	}
	for _, rule := range c.rules {
		re, err := regexp.Compile(rule.pattern)
		if err != nil {
			return fmt.Errorf("security: access_control %q: invalid pattern: %w", rule.pattern, err)
		}
		rule.regex = re
		// An empty attribute list would silently protect nothing.
		if len(rule.attributes) == 0 {
			return fmt.Errorf("security: access_control %q requires no attribute; use security.PublicAccess to open a path explicitly", rule.pattern)
		}
	}
	return nil
}
