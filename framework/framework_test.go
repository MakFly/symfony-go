package framework_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/browserkit"
	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/event"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/httpkernel"
	"github.com/MakFly/symfony-go/routing"
)

// --- a small application ---------------------------------------------------

type contact struct {
	Name  string   `json:"name"`
	Age   int      `form:"age" json:"age"`
	Tags  []string `json:"tags"`
	Admin *bool    `json:"admin"`
}

// constrained looks like a payload declaring validation constraints.
type constrained struct {
	Name string `json:"name"`
}

func (c *constrained) Constraints(any) {}

// quotaError is an application error with its own status and problem members.
type quotaError struct{}

func (quotaError) Error() string   { return "quota exceeded for account 42" }
func (quotaError) StatusCode() int { return http.StatusTooManyRequests }
func (quotaError) ProblemDetails() map[string]any {
	return map[string]any{"title": "Quota exceeded", "limit": 100, "status": 200}
}

type pages struct {
	framework.AbstractController
}

func (c *pages) Routes(r *framework.Routes) {
	r.Get("home", "/", c.home)
	r.Get("list", "/items/", c.home)
	r.Get("boom", "/boom", c.boom)
	r.Get("panic", "/panic", c.panics)
	r.Get("missing", "/missing", c.missing)
	r.Get("quota", "/quota", c.quota)
	r.Add("flash", "/flash", c.flash)
	r.Add("contact", "/contact", c.contact).SetMethods("POST", "PUT")
	r.Post("constrained", "/constrained", c.constrained)
	r.Get("ip", "/ip", c.ip)
	r.Get("render", "/render", c.render)
	r.Get("me", "/me", c.me)
	r.Get("granted", "/granted", c.granted)
}

func (c *pages) home(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	flashes := r.Session().Flashes("success")
	return httpfoundation.NewResponse(fmt.Sprintf("route=%s flashes=%v token=%t",
		r.Attributes.String("_route"), flashes, framework.CSRFTokenManager(r).Token("form") != "")), nil
}

func (c *pages) boom(*httpfoundation.Request) (*httpfoundation.Response, error) {
	return nil, errors.New("database password is hunter2")
}

func (c *pages) panics(*httpfoundation.Request) (*httpfoundation.Response, error) {
	panic("unexpected nil")
}

func (c *pages) missing(*httpfoundation.Request) (*httpfoundation.Response, error) {
	return nil, c.CreateNotFoundException("no such item, secret id 42")
}

func (c *pages) quota(*httpfoundation.Request) (*httpfoundation.Response, error) {
	return nil, fmt.Errorf("checking quota: %w", quotaError{})
}

func (c *pages) flash(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	c.AddFlash(r, "success", "Saved")
	return c.RedirectToRoute("home", routing.Params{"from": "flash"})
}

func (c *pages) contact(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	var input contact
	if err := c.MapRequestPayload(r, &input); err != nil {
		return nil, err
	}
	return c.JSON(map[string]any{"method": r.Method, "contact": input})
}

func (c *pages) constrained(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	var input constrained
	if err := c.MapRequestPayload(r, &input); err != nil {
		return nil, err
	}
	return c.JSON(input)
}

func (c *pages) ip(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	absolute, err := c.GenerateAbsoluteURL(r, "home", nil)
	if err != nil {
		return nil, err
	}
	return httpfoundation.NewResponse(r.ClientIP() + " " + absolute), nil
}

func (c *pages) render(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	return c.Render(r, "page.html.tmpl", framework.TemplateVars{"name": "Ada"}, http.StatusAccepted)
}

func (c *pages) me(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	if user := c.User(r); user != nil {
		return httpfoundation.NewResponse("user=" + user.UserIdentifier()), nil
	}
	return httpfoundation.NewResponse("anonymous"), nil
}

func (c *pages) granted(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	if err := c.DenyAccessUnlessGranted(r, "ROLE_ADMIN"); err != nil {
		return nil, err
	}
	return httpfoundation.NewResponse(fmt.Sprintf("admin=%v", c.IsGranted(r, "ROLE_ADMIN"))), nil
}

// Fakes of the contracts other bundles implement.

type fakeTemplates struct{ views map[string]string }

func (f *fakeTemplates) Exists(view string) bool { _, ok := f.views[view]; return ok }
func (f *fakeTemplates) RenderView(_ *httpfoundation.Request, view string, vars map[string]any) (string, error) {
	body, ok := f.views[view]
	if !ok {
		return "", errors.New("template not found: " + view)
	}
	if body == "BROKEN" {
		return "", errors.New("broken template")
	}
	return fmt.Sprintf("%s %v", body, vars), nil
}

type fakeUser struct{ name string }

func (u fakeUser) UserIdentifier() string { return u.name }
func (u fakeUser) Roles() []string        { return []string{"ROLE_ADMIN"} }

type fakeSecurity struct{ user framework.User }

func (f *fakeSecurity) User(context.Context) framework.User { return f.user }
func (f *fakeSecurity) IsGranted(context.Context, string, any) bool {
	return f.user != nil
}
func (f *fakeSecurity) DenyAccessUnlessGranted(context.Context, string, any) error {
	if f.user == nil {
		return httpkernel.AccessDenied("Access Denied.")
	}
	return nil
}

type fakeValidator struct{}

func (fakeValidator) ValidatePayload(_ context.Context, payload any) error {
	if c, ok := payload.(*constrained); ok && c.Name == "" {
		return httpkernel.UnprocessableEntity("name is required")
	}
	return nil
}

type appOptions struct {
	env       string
	debug     bool
	configure func(*framework.Config)
	services  func(*di.Builder)
	routes    func(*framework.RouteConfigurator)
	bundles   []framework.Bundle
	noPages   bool
}

func newApp(t *testing.T, o appOptions) (*framework.Kernel, string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"public/css/app.css": "body{}",
		"public/.htpasswd":   "secret",
		".env":               "APP_SECRET=in-dotenv",
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if o.env == "" {
		o.env = "test"
	}
	kernel := framework.NewKernel(o.env, o.debug, framework.Options{
		ProjectDir: dir,
		Bundles: func(string) []framework.Bundle {
			return append([]framework.Bundle{framework.NewBundle(func(cfg *framework.Config) {
				cfg.Secret = "a-long-random-secret-for-tests"
				cfg.Session.Handler = httpfoundation.NewMemorySessionHandler()
				cfg.Logger = slog.New(slog.DiscardHandler)
				if o.configure != nil {
					o.configure(cfg)
				}
			})}, o.bundles...)
		},
		Services: func(services *di.Builder) {
			if !o.noPages {
				services.Register(func() *pages { return &pages{} })
			}
			if o.services != nil {
				o.services(services)
			}
		},
		Routes: o.routes,
	})
	t.Cleanup(func() { _ = kernel.Shutdown(context.Background()) })
	return kernel, dir
}

func mustBoot(t *testing.T, o appOptions) (*framework.Kernel, *browserkit.Client) {
	t.Helper()
	kernel, _ := newApp(t, o)
	if err := kernel.Boot(); err != nil {
		t.Fatalf("boot: %v", err)
	}
	return kernel, browserkit.NewClient(t, kernel)
}

// --- tests -----------------------------------------------------------------

func TestSessionAndFlash(t *testing.T) {
	_, client := mustBoot(t, appOptions{debug: true})

	first := client.Get("/").AssertSuccessful().AssertSee("route=home flashes=[] token=true")
	// The session was started: the cookie is HttpOnly and Lax, not Secure
	// over plain HTTP, and the page is private.
	cookie := first.Header.Get("Set-Cookie")
	for _, want := range []string{"SFGOSESSID=", "HttpOnly", "SameSite=Lax", "Path=/"} {
		if !strings.Contains(cookie, want) {
			t.Errorf("cookie %q should contain %q", cookie, want)
		}
	}
	if strings.Contains(cookie, "Secure") {
		t.Errorf("cookie must not be Secure over http: %q", cookie)
	}
	first.AssertHeader("Cache-Control", "max-age=0, must-revalidate, private")

	client.Get("/flash").AssertRedirect("/?from=flash")
	client.Get("/").AssertSee("flashes=[Saved]")
	client.Get("/").AssertSee("flashes=[]")
}

func TestSecureCookieBehindATrustedProxy(t *testing.T) {
	_, client := mustBoot(t, appOptions{configure: func(cfg *framework.Config) {
		cfg.TrustedProxies = []string{"192.0.2.0/24"} // httptest's RemoteAddr is 192.0.2.1
	}})
	resp := client.Get("/", "X-Forwarded-Proto", "https", "X-Forwarded-For", "203.0.113.9", "X-Forwarded-Host", "shop.example")
	if !strings.Contains(resp.Header.Get("Set-Cookie"), "Secure") {
		t.Fatalf("the session cookie must be Secure behind an HTTPS proxy: %q", resp.Header.Get("Set-Cookie"))
	}
	client.Get("/ip", "X-Forwarded-Proto", "https", "X-Forwarded-For", "203.0.113.9", "X-Forwarded-Host", "shop.example").
		AssertSee("203.0.113.9 https://shop.example/")

	// Without trusting the proxy, the forged headers are ignored.
	_, untrusted := mustBoot(t, appOptions{})
	untrusted.Get("/ip", "X-Forwarded-Proto", "https", "X-Forwarded-For", "203.0.113.9").AssertSee("192.0.2.1 http://localhost/")
}

func TestRoutingBehaviours(t *testing.T) {
	_, client := mustBoot(t, appOptions{})
	client.Get("/items?page=2").AssertStatus(http.StatusMovedPermanently).AssertRedirect("/items/?page=2")
	client.Get("/nope").AssertStatus(http.StatusNotFound)
	client.Delete("/contact").AssertStatus(http.StatusMethodNotAllowed).AssertHeader("Allow", "POST, PUT")
	// HEAD is answered like GET, without a body.
	head := client.Request("HEAD", "/", nil)
	if head.StatusCode != 200 || head.Body != "" {
		t.Fatalf("HEAD: %d %q", head.StatusCode, head.Body)
	}
}

func TestBundleRoutesAreImportedUnderAPrefix(t *testing.T) {
	// What a bundle exports for the application to mount.
	bundleRoutes := func(r *framework.Routes) {
		r.Get("dashboard", "/", func(*httpfoundation.Request) (*httpfoundation.Response, error) {
			return httpfoundation.NewResponse("dashboard"), nil
		})
	}
	kernel, client := mustBoot(t, appOptions{routes: func(routes *framework.RouteConfigurator) {
		routes.ImportControllers()
		routes.Import("/admin", "admin_", bundleRoutes)
	}})
	client.Get("/admin").AssertSuccessful().AssertSee("dashboard")
	client.Get("/").AssertSuccessful()
	router := di.MustGet[*routing.Router](kernel.Container())
	if path, err := router.Generate("admin_dashboard", nil); err != nil || path != "/admin" {
		t.Fatalf("Generate = %q, %v", path, err)
	}
}

func TestErrorPages(t *testing.T) {
	t.Run("debug shows the error", func(t *testing.T) {
		_, client := mustBoot(t, appOptions{debug: true})
		client.Get("/boom").AssertStatus(500).AssertSee("database password is hunter2").AssertSee("Error chain")
		client.Get("/panic").AssertStatus(500).AssertSee("panic: unexpected nil").AssertSee("Stack trace").AssertSee("framework_test.go")
		client.Get("/missing").AssertStatus(404).AssertSee("no such item, secret id 42")
		client.Get("/boom", "Accept", "application/json").AssertStatus(500).
			AssertHeader("Content-Type", "application/problem+json").AssertSee("hunter2")
	})
	t.Run("production hides it", func(t *testing.T) {
		_, client := mustBoot(t, appOptions{env: "prod", debug: false})
		for _, path := range []string{"/boom", "/panic"} {
			client.Get(path).AssertStatus(500).AssertSee("Oops! An Error Occurred").
				AssertDontSee("hunter2").AssertDontSee("unexpected nil").AssertDontSee("framework_test.go")
		}
		client.Get("/missing").AssertStatus(404).AssertDontSee("secret id 42")
		client.Get("/boom", "Accept", "application/json").AssertStatus(500).
			AssertJSON(map[string]any{"type": "https://tools.ietf.org/html/rfc2616#section-10", "title": "An error occurred", "status": 500, "detail": "Internal Server Error"})
		client.Get("/nope").AssertStatus(404).AssertSee(`The server returned a "404 Not Found"`)
	})
	t.Run("an error extends the problem document, never its status", func(t *testing.T) {
		_, client := mustBoot(t, appOptions{env: "prod"})
		client.Get("/quota", "Accept", "application/json").AssertStatus(http.StatusTooManyRequests).
			AssertJSON(map[string]any{
				"type": "https://tools.ietf.org/html/rfc2616#section-10", "title": "Quota exceeded",
				"status": 429, "detail": "Too Many Requests", "limit": 100,
			}).AssertDontSee("account 42")
	})
	t.Run("production uses the error templates of the templates service", func(t *testing.T) {
		templates := &fakeTemplates{views: map[string]string{
			"error/error404.html.tmpl": "custom 404",
			"error/error.html.tmpl":    "BROKEN",
		}}
		_, client := mustBoot(t, appOptions{env: "prod", services: func(b *di.Builder) {
			b.Set(templates, di.As[framework.Templates]())
		}})
		client.Get("/nope").AssertStatus(404).AssertSee("custom 404 map[status_code:404 status_text:Not Found]")
		// A broken error template falls back to the built-in page.
		client.Get("/boom").AssertStatus(500).AssertSee("Oops! An Error Occurred")
	})
	t.Run("welcome page when there is no route", func(t *testing.T) {
		_, client := mustBoot(t, appOptions{debug: true, noPages: true})
		client.Get("/").AssertStatus(404).AssertSee("Welcome to Symfony Go")
		_, prod := mustBoot(t, appOptions{env: "prod", noPages: true})
		prod.Get("/").AssertStatus(404).AssertDontSee("Welcome to Symfony Go")
	})
}

func TestHelpersBackedByOtherBundles(t *testing.T) {
	t.Run("without the bundles, the helper names the one to enable", func(t *testing.T) {
		_, client := mustBoot(t, appOptions{debug: true})
		client.Get("/render").AssertStatus(500).AssertSee("TemplatingBundle is not enabled")
		client.Get("/granted").AssertStatus(500).AssertSee("authorization needs the SecurityBundle")
		client.Get("/me").AssertSuccessful().AssertSee("anonymous")
		client.JSON("POST", "/constrained", map[string]string{"name": ""}).AssertStatus(500).
			AssertSee("declares validation constraints but the ValidatorBundle is not enabled")
		// A payload without constraints needs no validator.
		client.JSON("POST", "/contact", map[string]any{"name": "Ada", "age": 36}).AssertSuccessful()
	})
	t.Run("with services implementing the contracts", func(t *testing.T) {
		security := &fakeSecurity{}
		_, client := mustBoot(t, appOptions{services: func(b *di.Builder) {
			b.Set(&fakeTemplates{views: map[string]string{"page.html.tmpl": "page"}}, di.As[framework.Templates]())
			b.Set(security, di.As[framework.Security]())
			b.Set(fakeValidator{}, di.As[framework.PayloadValidator]())
		}})
		client.Get("/render").AssertStatus(http.StatusAccepted).AssertSee("page map[name:Ada]")
		client.Get("/me").AssertSee("anonymous")
		client.Get("/granted").AssertStatus(http.StatusForbidden)
		security.user = fakeUser{name: "root"}
		client.Get("/me").AssertSee("user=root")
		client.Get("/granted").AssertSuccessful().AssertSee("admin=true")
		client.JSON("POST", "/constrained", map[string]string{"name": ""}).AssertStatus(http.StatusUnprocessableEntity)
		client.JSON("POST", "/constrained", map[string]string{"name": "x"}).AssertSuccessful()
	})
}

func TestMapRequestPayloadDecoding(t *testing.T) {
	_, client := mustBoot(t, appOptions{configure: func(cfg *framework.Config) {
		cfg.MaxBodySize = 256
		cfg.HTTPMethodOverride = true
	}})

	client.JSON("POST", "/contact", map[string]any{"name": "Ada", "age": 36, "tags": []string{"a"}, "admin": true}).
		AssertSuccessful().
		AssertJSON(map[string]any{"method": "POST", "contact": map[string]any{"name": "Ada", "age": 36, "tags": []string{"a"}, "admin": true}})

	// A form, with a method override and repeated fields.
	client.PostForm("/contact", url.Values{"_method": {"put"}, "name": {"Bob"}, "age": {"40"}, "tags[]": {"x", "y"}, "admin": {"on"}}).
		AssertSuccessful().
		AssertJSON(map[string]any{"method": "PUT", "contact": map[string]any{"name": "Bob", "age": 40, "tags": []string{"x", "y"}, "admin": true}})
	// An override to anything else than PUT, PATCH or DELETE is ignored.
	client.PostForm("/contact", url.Values{"_method": {"GET"}, "name": {"Bob"}, "age": {"40"}}).
		AssertSuccessful().AssertSee(`"method":"POST"`)

	client.PostForm("/contact", url.Values{"name": {"Bob"}, "age": {"forty"}}).AssertStatus(http.StatusBadRequest)
	client.Request("POST", "/contact", strings.NewReader("{"), "Content-Type", "application/json").AssertStatus(http.StatusBadRequest)
	client.JSON("POST", "/contact", map[string]any{"name": "x", "unknown": true}).AssertStatus(http.StatusBadRequest)
	client.Request("POST", "/contact", strings.NewReader("<a/>"), "Content-Type", "application/xml").AssertStatus(http.StatusUnsupportedMediaType)
	client.Request("POST", "/contact", strings.NewReader("name=x"), "Content-Type", "text/plain").AssertStatus(http.StatusUnsupportedMediaType)
	client.JSON("POST", "/contact", map[string]any{"name": strings.Repeat("x", 500), "age": 20}).AssertStatus(http.StatusRequestEntityTooLarge)
}

// needy is a bundle that requires another one.
type needy struct{ requires string }

func (needy) Name() string                               { return "NeedyBundle" }
func (needy) Build(*di.Builder, *framework.Kernel) error { return nil }
func (n needy) Requires() []string                       { return []string{n.requires} }

func TestBootFailsFast(t *testing.T) {
	type broken struct{ framework.AbstractController }
	tests := map[string]struct {
		options appOptions
		want    string
	}{
		"missing service": {appOptions{services: func(b *di.Builder) {
			b.Register(func(missing *bytes.Buffer) *broken { return &broken{} })
		}}, "cannot autowire service"},
		"invalid route": {appOptions{routes: func(r *framework.RouteConfigurator) {
			r.Get("bad", "/bad/{id<(>}", func(*httpfoundation.Request) (*httpfoundation.Response, error) { return nil, nil })
		}}, "invalid routes"},
		"nil controller": {appOptions{routes: func(r *framework.RouteConfigurator) {
			r.Get("nil", "/nil", nil)
		}}, `route "nil" has no controller`},
		"weak secret in production": {appOptions{env: "prod", configure: func(cfg *framework.Config) { cfg.Secret = "changeme" }}, "too weak for production"},
		"bad proxy":                 {appOptions{configure: func(cfg *framework.Config) { cfg.TrustedProxies = []string{"not-an-ip"} }}, "trusted_proxies"},
		"bad default uri":           {appOptions{configure: func(cfg *framework.Config) { cfg.Router.DefaultURI = "example.com" }}, "not an absolute URL"},
		"samesite none not secure": {appOptions{configure: func(cfg *framework.Config) {
			cfg.Session.CookieSameSite = http.SameSiteNoneMode
			cfg.Session.CookieSecure = framework.CookieSecureNever
		}}, "must be Secure"},
		"missing required bundle": {appOptions{bundles: []framework.Bundle{needy{requires: "MailerBundle"}}}, "NeedyBundle needs MailerBundle"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			kernel, _ := newApp(t, tt.options)
			err := kernel.Boot()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.want)
			}
			// The failure is remembered, and a request gets a plain 500.
			if again := kernel.Boot(); again == nil {
				t.Fatal("Boot must keep failing")
			}
			browserkit.NewClient(t, kernel).Get("/").AssertStatus(500).AssertDontSee(tt.want)
		})
	}

	t.Run("a satisfied requirement boots", func(t *testing.T) {
		kernel, _ := newApp(t, appOptions{bundles: []framework.Bundle{needy{requires: framework.BundleName}}})
		if err := kernel.Boot(); err != nil {
			t.Fatal(err)
		}
		if !kernel.HasBundle("NeedyBundle") || kernel.HasBundle("Nope") {
			t.Fatal("HasBundle")
		}
	})
	t.Run("a requirement registered too late is refused", func(t *testing.T) {
		kernel := framework.NewKernel("test", true, framework.Options{ProjectDir: t.TempDir(), Bundles: func(string) []framework.Bundle {
			return []framework.Bundle{needy{requires: framework.BundleName}, framework.NewBundle()}
		}})
		if err := kernel.Boot(); err == nil || !strings.Contains(err.Error(), "register it before NeedyBundle") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("duplicate bundle", func(t *testing.T) {
		kernel := framework.NewKernel("test", true, framework.Options{ProjectDir: t.TempDir(), Bundles: func(string) []framework.Bundle {
			return []framework.Bundle{framework.NewBundle(), framework.NewBundle()}
		}})
		if err := kernel.Boot(); err == nil || !strings.Contains(err.Error(), "registered twice") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("no framework bundle", func(t *testing.T) {
		kernel := framework.NewKernel("test", true, framework.Options{ProjectDir: t.TempDir()})
		if err := kernel.Boot(); err != nil {
			t.Fatal(err)
		}
		browserkit.NewClient(t, kernel).Get("/").AssertStatus(500)
	})
}

func TestStaticFilesHandler(t *testing.T) {
	kernel, _ := newApp(t, appOptions{})
	client := browserkit.NewClient(t, kernel.Handler())
	client.Get("/css/app.css").AssertSuccessful().AssertSee("body{}")
	client.Get("/.htpasswd").AssertStatus(404).AssertDontSee("secret")
	client.Get("/css/../../.env").AssertDontSee("in-dotenv")
	client.Get("/css").AssertStatus(404)
	client.Get("/").AssertSuccessful().AssertSee("route=home")
	// Only safe methods reach the files.
	client.PostForm("/css/app.css", url.Values{}).AssertStatus(404)
}

func runCommand(t *testing.T, kernel *framework.Kernel, id string, args ...string) (int, string) {
	t.Helper()
	cmd, err := di.GetNamed[console.Command](kernel.Container(), id)
	if err != nil {
		t.Fatal(err)
	}
	tester := console.NewCommandTester(cmd)
	code := tester.Execute(context.Background(), args...)
	return code, tester.Display() + tester.ErrorDisplay()
}

type counter struct{ requests int }

func (c *counter) Subscribe(d *event.Dispatcher) {
	event.Listen(d, func(e *httpkernel.RequestEvent) error { c.requests++; return nil })
}

func TestAutoconfigurationAndCommands(t *testing.T) {
	sub := &counter{}
	kernel, client := mustBoot(t, appOptions{debug: true, services: func(b *di.Builder) {
		b.Set(sub)
		b.SetParameter("app.secret_key", "s3cr3t")
		b.Register(func() console.Command {
			return console.NewCommand("app:ping", "Ping", func(_ context.Context, _ *console.Input, out *console.Output) error {
				out.Writeln("pong")
				return nil
			})
		}, di.Named("app.ping"))
	}})
	client.Get("/")
	client.Get("/ip")
	if sub.requests != 2 {
		t.Fatalf("the subscriber saw %d requests", sub.requests)
	}

	checks := map[string][]string{
		"console.command.debug_router":           {"home", "/items/", "POST|PUT"},
		"console.command.debug_container":        {"framework_test.pages", "kernel.event_subscriber"},
		"console.command.debug_event_dispatcher": {"*httpkernel.RequestEvent", "RouterListener"},
		"console.command.lint_container":         {"linted successfully"},
		"console.command.about":                  {"Environment", "test", "FrameworkBundle"},
		"app.ping":                               {"pong"},
	}
	for id, wants := range checks {
		code, out := runCommand(t, kernel, id)
		if code != 0 {
			t.Errorf("%s exited with %d:\n%s", id, code, out)
		}
		for _, want := range wants {
			if !strings.Contains(out, want) {
				t.Errorf("%s: output should contain %q:\n%s", id, want, out)
			}
		}
	}
	// Secrets are masked.
	if _, out := runCommand(t, kernel, "console.command.debug_container", "--parameters"); strings.Contains(out, "s3cr3t") || strings.Contains(out, "a-long-random-secret") || !strings.Contains(out, "kernel.environment") {
		t.Fatalf("parameters: %s", out)
	}
	if code, out := runCommand(t, kernel, "console.command.router_match", "/contact"); code != 1 || !strings.Contains(out, "allowed: POST, PUT") {
		t.Fatalf("router:match: %d %s", code, out)
	}
	if code, out := runCommand(t, kernel, "console.command.router_match", "/items"); code != 0 || !strings.Contains(out, "after a redirection") {
		t.Fatalf("router:match: %d %s", code, out)
	}
	if code, out := runCommand(t, kernel, "console.command.secret_generate"); code != 0 || len(strings.TrimSpace(out)) != 64 {
		t.Fatalf("secret:generate: %d %q", code, out)
	}
}

func TestRunWith(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("APP_ENV=dev\nAPP_SECRET=from-dotenv-0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_PROJECT_DIR", dir)
	for _, name := range []string{"APP_ENV", "APP_DEBUG", "APP_SECRET", "SYMFONY_DOTENV_VARS"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}

	var seenEnv string
	var seenDebug bool
	newKernel := func(env string, debug bool) *framework.Kernel {
		seenEnv, seenDebug = env, debug
		return framework.NewKernel(env, debug, framework.Options{
			Bundles: func(string) []framework.Bundle { return []framework.Bundle{framework.NewBundle()} },
		})
	}
	run := func(args ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		code := framework.RunWith(context.Background(), args, strings.NewReader(""), &stdout, &stderr, newKernel)
		return code, stdout.String() + stderr.String()
	}

	code, out := run("list")
	if code != 0 || seenEnv != "dev" || !seenDebug || !strings.Contains(out, "debug:router") || !strings.Contains(out, "server:start") {
		t.Fatalf("list: code=%d env=%s debug=%v\n%s", code, seenEnv, seenDebug, out)
	}
	// --env selects the environment and wins over .env; prod turns debug off.
	code, out = run("about", "--env=prod")
	if code != 0 || seenEnv != "prod" || seenDebug || !strings.Contains(out, "prod") {
		t.Fatalf("about --env=prod: code=%d env=%s debug=%v\n%s", code, seenEnv, seenDebug, out)
	}
	os.Unsetenv("APP_ENV")
	if code, _ = run("about", "--no-debug"); code != 0 || seenEnv != "dev" || seenDebug {
		t.Fatalf("--no-debug: code=%d env=%s debug=%v", code, seenEnv, seenDebug)
	}
	if code, out = run("nope"); code != 1 || !strings.Contains(out, `Command "nope" is not defined`) {
		t.Fatalf("unknown command: code=%d\n%s", code, out)
	}

	t.Setenv("APP_DEBUG", "maybe")
	if code, out = run("list"); code != 1 || !strings.Contains(out, "APP_DEBUG must be a boolean") {
		t.Fatalf("bad APP_DEBUG: code=%d\n%s", code, out)
	}
	os.Unsetenv("APP_DEBUG")

	// A kernel that cannot boot is reported, with a non-zero exit code.
	if err := os.WriteFile(filepath.Join(dir, ".env.prod"), []byte("APP_SECRET=short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out = run("list", "-e", "prod"); code != 1 || !strings.Contains(out, "too weak for production") {
		t.Fatalf("weak secret: code=%d\n%s", code, out)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.local"), []byte("BROKEN LINE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Unsetenv("APP_ENV")
	if code, out = run("list"); code != 1 || !strings.Contains(out, ".env.local:1") {
		t.Fatalf("broken .env: code=%d\n%s", code, out)
	}
}

func TestTrustedHosts(t *testing.T) {
	_, client := mustBoot(t, appOptions{configure: func(cfg *framework.Config) {
		cfg.TrustedHosts = []string{`^example\.com$`, `^(.+\.)?example\.org$`}
	}})
	for host, want := range map[string]int{
		"http://example.com":          http.StatusOK,
		"http://EXAMPLE.com:8080":     http.StatusOK, // case and port are ignored
		"http://api.example.org":      http.StatusOK,
		"http://example.com.evil.net": http.StatusBadRequest,
		"http://evil.net":             http.StatusBadRequest,
		"http://localhost":            http.StatusBadRequest,
	} {
		client.SetBaseURL(host)
		client.Get("/").AssertStatus(want)
	}

	// Without the option every host is served, as before.
	_, open := mustBoot(t, appOptions{})
	open.SetBaseURL("http://anything.test")
	open.Get("/").AssertSuccessful()

	// A pattern that does not compile stops the boot.
	kernel, _ := newApp(t, appOptions{configure: func(cfg *framework.Config) { cfg.TrustedHosts = []string{"("} }})
	if err := kernel.Boot(); err == nil || !strings.Contains(err.Error(), "trusted_hosts") {
		t.Fatalf("expected a trusted_hosts error, got %v", err)
	}
}

func TestClearCSRFTokensForgetsEveryToken(t *testing.T) {
	r := httpfoundation.NewRequest(httptest.NewRequest(http.MethodGet, "/", nil))
	r.SetSession(httpfoundation.NewSession(context.Background(), httpfoundation.NewMemorySessionHandler(), "sid", "", time.Hour))
	manager := framework.CSRFTokenManager(r)
	// The empty id is a legal token id like any other.
	tokens := map[string]string{"": manager.Token(""), "authenticate": manager.Token("authenticate")}

	framework.ClearCSRFTokens(r)

	for id, token := range tokens {
		if framework.CSRFTokenManager(r).IsTokenValid(id, token) {
			t.Errorf("the token of id %q survived ClearCSRFTokens", id)
		}
	}
}
