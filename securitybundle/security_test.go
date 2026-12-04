package securitybundle_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/MakFly/symfony-go/browserkit"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/security"
	"github.com/MakFly/symfony-go/security/passwordhasher"
	"github.com/MakFly/symfony-go/securitybundle"
)

// --- a small application ---------------------------------------------------

type user struct {
	email, password string
	roles           []string
}

func (u *user) UserIdentifier() string { return u.email }
func (u *user) Roles() []string        { return u.roles }
func (u *user) Password() string       { return u.password }

// users is the user provider of the test application: a repository.
type users struct {
	mu      sync.Mutex
	byEmail map[string]*user
	failing error
	upgrade int
}

func (p *users) LoadUserByIdentifier(_ context.Context, identifier string) (security.User, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failing != nil {
		return nil, p.failing
	}
	u, ok := p.byEmail[identifier]
	if !ok {
		return nil, security.ErrUserNotFound
	}
	copied := *u
	return &copied, nil
}

func (p *users) UpgradePassword(_ context.Context, u security.PasswordAuthenticatedUser, hashed string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.byEmail[u.UserIdentifier()].password = hashed
	p.upgrade++
	return nil
}

func (p *users) set(email string, change func(*user)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if change == nil {
		delete(p.byEmail, email)
		return
	}
	change(p.byEmail[email])
}

type note struct{ owner string }

type pages struct {
	framework.AbstractController
}

func (c *pages) Routes(r *framework.Routes) {
	r.Get("home", "/", c.public)
	r.Add("app_login", "/login", c.login)
	r.Get("profile", "/profile", c.whoami)
	r.Get("admin", "/admin/dashboard", c.whoami)
	r.Get("note", "/notes/{owner}", c.note)
	r.Post("json_login", "/json-login", c.whoami)
	r.Get("api_me", "/api/me", c.whoami)
	r.Get("assets", "/assets/app.js", c.public)
}

func (c *pages) public(*httpfoundation.Request) (*httpfoundation.Response, error) {
	return httpfoundation.NewResponse("public"), nil
}

func (c *pages) login(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	return httpfoundation.NewResponse(fmt.Sprintf("error=[%s] last=[%s] token=[%s]",
		securitybundle.LastAuthenticationError(r), securitybundle.LastUsername(r),
		framework.CSRFTokenManager(r).Token("authenticate"))), nil
}

func (c *pages) whoami(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	u := c.User(r)
	if u == nil {
		return httpfoundation.NewResponse("anonymous"), nil
	}
	return httpfoundation.NewResponse(fmt.Sprintf("user=%s admin=%v", u.UserIdentifier(), c.IsGranted(r, "ROLE_ADMIN"))), nil
}

func (c *pages) note(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	if err := c.DenyAccessUnlessGranted(r, "NOTE_VIEW", &note{owner: r.Attributes.String("owner")}); err != nil {
		return nil, err
	}
	return httpfoundation.NewResponse("note"), nil
}

type app struct {
	kernel *framework.Kernel
	users  *users
	hasher *passwordhasher.PBKDF2
}

func fastHasher() *passwordhasher.PBKDF2 {
	return passwordhasher.NewPBKDF2(passwordhasher.WithInsecureIterations(1000))
}

func newUsers(t *testing.T, hasher passwordhasher.Hasher) *users {
	t.Helper()
	hash := func(plain string) string {
		h, err := hasher.Hash(plain)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	return &users{byEmail: map[string]*user{
		"alice@example.com": {email: "alice@example.com", password: hash("alice-pass"), roles: []string{"ROLE_USER"}},
		"root@example.com":  {email: "root@example.com", password: hash("root-pass"), roles: []string{"ROLE_ADMIN"}},
	}}
}

func defaultSecurity(sec *securitybundle.Config) {
	sec.RoleHierarchy = map[string][]string{"ROLE_ADMIN": {"ROLE_USER"}}
	sec.Firewall("assets", securitybundle.Firewall{Pattern: "^/assets/", Disabled: true})
	sec.Firewall("api", securitybundle.Firewall{
		Pattern:   "^/api/",
		Stateless: true,
		AccessToken: &securitybundle.AccessToken{Realm: "api", Handler: securitybundle.AccessTokenHandlerFunc(func(_ context.Context, token string) (string, error) {
			if token == "alice-token" {
				return "alice@example.com", nil
			}
			return "", errors.New("unknown token")
		})},
		HTTPBasic: &securitybundle.HTTPBasic{},
	})
	sec.Firewall("main", securitybundle.Firewall{
		FormLogin: &securitybundle.FormLogin{LoginPath: "app_login", CheckPath: "app_login", EnableCSRF: true},
		JSONLogin: &securitybundle.JSONLogin{CheckPath: "json_login"},
		Logout:    &securitybundle.Logout{},
	})
	sec.AccessControl("^/admin", "ROLE_ADMIN")
	sec.AccessControl("^/profile", "ROLE_USER")
	sec.AccessControl("^/api/", security.IsAuthenticatedFully)
}

func boot(t *testing.T, hasher *passwordhasher.PBKDF2, configure func(*securitybundle.Config)) (*app, error) {
	t.Helper()
	if hasher == nil {
		hasher = fastHasher()
	}
	provider := newUsers(t, fastHasher())
	kernel := framework.NewKernel("test", true, framework.Options{
		ProjectDir: t.TempDir(),
		Bundles: func(string) []framework.Bundle {
			return []framework.Bundle{
				framework.NewBundle(),
				securitybundle.New(func(sec *securitybundle.Config) {
					sec.PasswordHasher = hasher
					configure(sec)
				}),
			}
		},
		Services: func(services *di.Builder) {
			services.Set(provider)
			services.Register(func() *pages { return &pages{} })
			// A voter of the application: a note is visible to its owner.
			services.Set(security.NewVoter([]string{"NOTE_VIEW"}, func(_ context.Context, _ string, n *note, token *security.Token) bool {
				return token != nil && strings.HasPrefix(token.UserIdentifier(), n.owner+"@")
			}))
		},
	})
	err := kernel.Boot()
	t.Cleanup(func() { _ = kernel.Shutdown(context.Background()) })
	return &app{kernel: kernel, users: provider, hasher: hasher}, err
}

func mustBoot(t *testing.T) (*app, *browserkit.Client) {
	t.Helper()
	a, err := boot(t, nil, defaultSecurity)
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	return a, browserkit.NewClient(t, a.kernel)
}

var tokenPattern = regexp.MustCompile(`token=\[([^\]]*)\]`)

func csrfToken(t *testing.T, client *browserkit.Client) string {
	t.Helper()
	m := tokenPattern.FindStringSubmatch(client.Get("/login").AssertSuccessful().Body)
	if m == nil || m[1] == "" {
		t.Fatal("no CSRF token in the login page")
	}
	return m[1]
}

func login(t *testing.T, client *browserkit.Client, email, password string) *browserkit.Response {
	t.Helper()
	return client.PostForm("/login", url.Values{
		"_username":   {email},
		"_password":   {password},
		"_csrf_token": {csrfToken(t, client)},
	})
}

// --- tests -----------------------------------------------------------------

func TestFormLoginFlow(t *testing.T) {
	_, client := mustBoot(t)

	client.Get("/").AssertSuccessful().AssertSee("public")
	client.Get("/profile?tab=security").AssertRedirect("/login")

	// Wrong password and unknown account are indistinguishable.
	login(t, client, "alice@example.com", "wrong").AssertRedirect("/login")
	client.Get("/login").AssertSee("error=[Invalid credentials.]").AssertSee("last=[alice@example.com]")
	login(t, client, "nobody@example.com", "whatever").AssertRedirect("/login")
	client.Get("/login").AssertSee("error=[Invalid credentials.]")
	// The error is shown once.
	client.Get("/login").AssertSee("error=[]")
	login(t, client, "", "").AssertRedirect("/login")

	before, _ := client.Cookie("SFGOSESSID")
	// After logging in, the user lands on the page they asked for.
	login(t, client, "alice@example.com", "alice-pass").AssertRedirect("/profile?tab=security")
	after, _ := client.Cookie("SFGOSESSID")
	if before == "" || after == "" || before == after {
		t.Fatalf("the session id must change on login (fixation): before=%q after=%q", before, after)
	}

	client.Get("/profile").AssertSuccessful().AssertSee("user=alice@example.com admin=false").
		AssertHeader("Cache-Control", "max-age=0, must-revalidate, private")
	client.Get("/admin/dashboard").AssertStatus(http.StatusForbidden)
	client.Get("/logout").AssertRedirect("/")
	client.Get("/profile").AssertRedirect("/login")
	login(t, client, "alice@example.com", "alice-pass").AssertRedirect("/profile")
	// Without a page to go back to, login lands on the default target.
	client.Get("/logout").AssertRedirect("/")
	login(t, client, "alice@example.com", "alice-pass").AssertRedirect("/")
}

func TestLoginRequiresAValidCSRFToken(t *testing.T) {
	_, client := mustBoot(t)
	for _, token := range []string{"", strings.Repeat("A", 86)} {
		client.PostForm("/login", url.Values{
			"_username": {"alice@example.com"}, "_password": {"alice-pass"}, "_csrf_token": {token},
		}).AssertRedirect("/login")
		client.Get("/login").AssertSee("error=[Invalid CSRF token.]")
		client.Get("/profile").AssertRedirect("/login")
	}
	// A token issued to another visitor is useless.
	_, other := mustBoot(t)
	stolen := csrfToken(t, other)
	client.PostForm("/login", url.Values{
		"_username": {"alice@example.com"}, "_password": {"alice-pass"}, "_csrf_token": {stolen},
	}).AssertRedirect("/login")
	client.Get("/profile").AssertRedirect("/login")
}

func TestRoleHierarchyAndVoters(t *testing.T) {
	a, client := mustBoot(t)
	login(t, client, "root@example.com", "root-pass").AssertRedirect("/")
	client.Get("/admin/dashboard").AssertSuccessful().AssertSee("user=root@example.com admin=true")
	// ROLE_ADMIN includes ROLE_USER.
	client.Get("/profile").AssertSuccessful()
	// The application voter: only the owner sees a note.
	client.Get("/notes/root").AssertSuccessful().AssertSee("note")
	client.Get("/notes/alice").AssertStatus(http.StatusForbidden)

	// An anonymous visitor denied by a controller is sent to the login page.
	anonymous := browserkit.NewClient(t, a.kernel)
	anonymous.Get("/notes/alice").AssertRedirect("/login")
	// The disabled firewall has no security at all.
	anonymous.Get("/assets/app.js").AssertSuccessful()
}

func TestSessionFollowsTheUserRecord(t *testing.T) {
	t.Run("password change logs the other sessions out", func(t *testing.T) {
		a, client := mustBoot(t)
		login(t, client, "alice@example.com", "alice-pass").AssertRedirect("/")
		client.Get("/profile").AssertSuccessful()
		newHash, _ := a.hasher.Hash("new-pass")
		a.users.set("alice@example.com", func(u *user) { u.password = newHash })
		client.Get("/profile").AssertRedirect("/login")
	})
	t.Run("deleted user is logged out", func(t *testing.T) {
		a, client := mustBoot(t)
		login(t, client, "alice@example.com", "alice-pass").AssertRedirect("/")
		a.users.set("alice@example.com", nil)
		client.Get("/profile").AssertRedirect("/login")
	})
	t.Run("role change applies at once", func(t *testing.T) {
		a, client := mustBoot(t)
		login(t, client, "alice@example.com", "alice-pass").AssertRedirect("/")
		client.Get("/admin/dashboard").AssertStatus(http.StatusForbidden)
		a.users.set("alice@example.com", func(u *user) { u.roles = []string{"ROLE_ADMIN"} })
		client.Get("/admin/dashboard").AssertSuccessful()
	})
	t.Run("provider outage is an error, not a logout", func(t *testing.T) {
		a, client := mustBoot(t)
		login(t, client, "alice@example.com", "alice-pass").AssertRedirect("/")
		a.users.mu.Lock()
		a.users.failing = errors.New("database is down")
		a.users.mu.Unlock()
		client.Get("/profile").AssertStatus(http.StatusInternalServerError)
		// Logging in during the outage fails loudly too.
		fresh := browserkit.NewClient(t, a.kernel)
		a.users.mu.Lock()
		a.users.failing = nil
		a.users.mu.Unlock()
		token := csrfToken(t, fresh)
		a.users.mu.Lock()
		a.users.failing = errors.New("database is down")
		a.users.mu.Unlock()
		fresh.PostForm("/login", url.Values{"_username": {"alice@example.com"}, "_password": {"alice-pass"}, "_csrf_token": {token}}).
			AssertStatus(http.StatusInternalServerError)
		// Back to normal: the session was not destroyed.
		a.users.mu.Lock()
		a.users.failing = nil
		a.users.mu.Unlock()
		client.Get("/profile").AssertSuccessful()
	})
}

func TestStatelessAPI(t *testing.T) {
	_, client := mustBoot(t)

	client.Get("/api/me", "Accept", "application/json").
		AssertStatus(http.StatusUnauthorized).
		AssertHeader("WWW-Authenticate", `Bearer realm="api"`).
		AssertHeader("Content-Type", "application/problem+json")
	client.Get("/api/me", "Authorization", "Bearer nope").
		AssertStatus(http.StatusUnauthorized).
		AssertHeader("WWW-Authenticate", `Bearer realm="api", error="invalid_token"`)

	resp := client.Get("/api/me", "Authorization", "Bearer alice-token").AssertSuccessful().AssertSee("user=alice@example.com")
	if resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("a stateless firewall must not start a session: %v", resp.Header)
	}
	// The token authenticates one request only.
	client.Get("/api/me").AssertStatus(http.StatusUnauthorized)

	// HTTP Basic on the same firewall.
	basic := func(user, pass string) *browserkit.Response {
		req, _ := http.NewRequest("GET", "/", nil)
		req.SetBasicAuth(user, pass)
		return client.Get("/api/me", "Authorization", req.Header.Get("Authorization"))
	}
	basic("alice@example.com", "alice-pass").AssertSuccessful().AssertSee("user=alice@example.com")
	basic("alice@example.com", "wrong").AssertStatus(http.StatusUnauthorized)
	// A session cookie of the main firewall does not authenticate the API.
	login(t, client, "alice@example.com", "alice-pass")
	client.Get("/api/me").AssertStatus(http.StatusUnauthorized)
}

func TestJSONLogin(t *testing.T) {
	_, client := mustBoot(t)
	client.JSON("POST", "/json-login", map[string]string{"username": "alice@example.com", "password": "nope"}).
		AssertStatus(http.StatusUnauthorized).
		AssertJSON(map[string]string{"error": "Invalid credentials."})
	client.JSON("POST", "/json-login", map[string]any{"username": "alice@example.com", "password": 42}).
		AssertStatus(http.StatusBadRequest)
	client.Request("POST", "/json-login", strings.NewReader("{not json"), "Content-Type", "application/json").
		AssertStatus(http.StatusBadRequest)
	// Not JSON: the authenticator does not apply, the request is anonymous.
	client.PostForm("/json-login", url.Values{"username": {"alice@example.com"}}).AssertSee("anonymous")

	client.JSON("POST", "/json-login", map[string]string{"username": "alice@example.com", "password": "alice-pass"}).
		AssertSuccessful().AssertSee("user=alice@example.com")
	client.Get("/profile").AssertSuccessful()
}

func TestLoginUserHelper(t *testing.T) {
	a, client := mustBoot(t)
	u, _ := a.users.LoadUserByIdentifier(context.Background(), "root@example.com")
	client.SetCookie(securitybundle.LoginUser(t, a.kernel, u, "main"))
	client.Get("/admin/dashboard").AssertSuccessful().AssertSee("user=root@example.com")
}

func TestPasswordHashIsUpgradedOnLogin(t *testing.T) {
	// The stored hashes use a cost of 1000; the application now asks for 2000.
	stronger := passwordhasher.NewPBKDF2(passwordhasher.WithInsecureIterations(2000))
	a, err := boot(t, stronger, defaultSecurity)
	if err != nil {
		t.Fatal(err)
	}
	client := browserkit.NewClient(t, a.kernel)
	login(t, client, "alice@example.com", "alice-pass").AssertRedirect("/")
	if a.users.upgrade != 1 {
		t.Fatalf("expected one password upgrade, got %d", a.users.upgrade)
	}
	u, _ := a.users.LoadUserByIdentifier(context.Background(), "alice@example.com")
	if stronger.NeedsRehash(u.(*user).password) || !stronger.Verify(u.(*user).password, "alice-pass") {
		t.Fatal("the stored hash was not upgraded correctly")
	}
	// The session survives its own upgrade.
	client.Get("/profile").AssertSuccessful()
}

func TestMisconfigurationStopsTheBoot(t *testing.T) {
	tests := map[string]struct {
		configure func(*securitybundle.Config)
		want      string
	}{
		"no firewall": {func(*securitybundle.Config) {}, "no firewall is configured"},
		"duplicate firewall": {func(s *securitybundle.Config) {
			s.Firewall("a", securitybundle.Firewall{})
			s.Firewall("a", securitybundle.Firewall{})
		}, "declared twice"},
		"invalid pattern": {func(s *securitybundle.Config) { s.Firewall("a", securitybundle.Firewall{Pattern: "("}) }, "invalid pattern"},
		"stateless form login": {func(s *securitybundle.Config) {
			s.Firewall("a", securitybundle.Firewall{Stateless: true, FormLogin: &securitybundle.FormLogin{}})
		}, "cannot be used on a stateless firewall"},
		"unknown route": {func(s *securitybundle.Config) {
			s.Firewall("a", securitybundle.Firewall{FormLogin: &securitybundle.FormLogin{LoginPath: "nope"}})
		}, "neither a path nor a route name"},
		"access token no handler": {func(s *securitybundle.Config) {
			s.Firewall("a", securitybundle.Firewall{AccessToken: &securitybundle.AccessToken{}})
		}, "needs a Handler"},
		"rule without attribute": {func(s *securitybundle.Config) { s.Firewall("a", securitybundle.Firewall{}); s.AccessControl("^/admin") }, "requires no attribute"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := boot(t, nil, tt.configure)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}

	t.Run("no user provider", func(t *testing.T) {
		kernel := framework.NewKernel("test", true, framework.Options{
			ProjectDir: t.TempDir(),
			Bundles: func(string) []framework.Bundle {
				return []framework.Bundle{framework.NewBundle(), securitybundle.New(func(s *securitybundle.Config) {
					s.Firewall("main", securitybundle.Firewall{HTTPBasic: &securitybundle.HTTPBasic{}})
				})}
			},
		})
		if err := kernel.Boot(); err == nil || !strings.Contains(err.Error(), "has no user provider") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("security before framework", func(t *testing.T) {
		kernel := framework.NewKernel("test", true, framework.Options{
			ProjectDir: t.TempDir(),
			Bundles: func(string) []framework.Bundle {
				return []framework.Bundle{securitybundle.New(defaultSecurity), framework.NewBundle()}
			},
		})
		if err := kernel.Boot(); err == nil || !strings.Contains(err.Error(), "SecurityBundle needs FrameworkBundle") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAccessControlAppliesOutsideOfEveryFirewall(t *testing.T) {
	// The only firewall covers /admin: /profile is handled by none. Its
	// access_control rule must still hold — failing open here would publish
	// a page the configuration says is protected.
	a, err := boot(t, nil, func(sec *securitybundle.Config) {
		sec.Firewall("admin", securitybundle.Firewall{Pattern: "^/admin", HTTPBasic: &securitybundle.HTTPBasic{}})
		sec.AccessControl("^/profile", "ROLE_USER")
		sec.AccessControl("^/assets/", security.PublicAccess)
	})
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	client := browserkit.NewClient(t, a.kernel)

	client.Get("/profile").AssertStatus(http.StatusUnauthorized)
	// Nobody can authenticate there, credentials included.
	req, _ := http.NewRequest("GET", "/", nil)
	req.SetBasicAuth("alice@example.com", "alice-pass")
	client.Get("/profile", "Authorization", req.Header.Get("Authorization")).AssertStatus(http.StatusUnauthorized)

	// Paths without rule, and paths opened explicitly, stay reachable.
	client.Get("/").AssertSuccessful().AssertSee("public")
	client.Get("/assets/app.js").AssertSuccessful()
}

func TestDisabledFirewallSkipsAccessControl(t *testing.T) {
	// Symfony: security: false. The rule below is deliberately shadowed.
	a, err := boot(t, nil, func(sec *securitybundle.Config) {
		sec.Firewall("assets", securitybundle.Firewall{Pattern: "^/assets/", Disabled: true})
		sec.Firewall("main", securitybundle.Firewall{HTTPBasic: &securitybundle.HTTPBasic{}})
		sec.AccessControl("^/", "ROLE_USER")
	})
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	client := browserkit.NewClient(t, a.kernel)
	client.Get("/assets/app.js").AssertSuccessful()
	client.Get("/").AssertStatus(http.StatusUnauthorized)
}

func TestAccessRuleForGETAlsoCoversHEAD(t *testing.T) {
	// The router answers HEAD with the GET route, so a rule written for GET
	// must not let HEAD through.
	a, err := boot(t, nil, func(sec *securitybundle.Config) {
		sec.Firewall("main", securitybundle.Firewall{HTTPBasic: &securitybundle.HTTPBasic{}})
		sec.AccessControl("^/profile", "ROLE_USER").Methods("GET")
	})
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	client := browserkit.NewClient(t, a.kernel)
	client.Get("/profile").AssertStatus(http.StatusUnauthorized)
	client.Request(http.MethodHead, "/profile", nil).AssertStatus(http.StatusUnauthorized)
}
