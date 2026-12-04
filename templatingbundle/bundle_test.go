package templatingbundle_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/MakFly/symfony-go/browserkit"
	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/templatingbundle"
)

type pages struct {
	framework.AbstractController
}

func (c *pages) Routes(r *framework.Routes) {
	r.Get("home", "/", c.home)
	r.Get("contact", "/contact", c.home)
	r.Get("flash", "/flash", c.flash)
	r.Get("boom", "/boom", c.boom)
}

func (c *pages) home(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	return c.Render(r, "home.html.tmpl", framework.TemplateVars{"title": "<Home>"})
}

func (c *pages) flash(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	c.AddFlash(r, "success", "Saved <b>!</b>")
	return c.RedirectToRoute("home", nil)
}

func (c *pages) boom(*httpfoundation.Request) (*httpfoundation.Response, error) {
	return nil, os.ErrDeadlineExceeded
}

const homeTemplate = `{{ extends "base.html.tmpl" }}
{{ define "body" }}<h1>{{ .title }}</h1>
route={{ .app.Route }} env={{ .app.Environment }} debug={{ .app.Debug }} site={{ .site }} user={{ .app.User }} admin={{ .app.IsGranted "ROLE_ADMIN" }}
{{ range .app.Flashes "success" }}<p class="flash">{{ . }}</p>{{ end }}
<a href="{{ path "contact" }}">contact</a> <link href="{{ asset "css/app.css" }}">
<input value="{{ .app.CSRFToken "form" }}">{{ end }}`

type options struct {
	env       string
	debug     bool
	files     map[string]string
	configure func(*templatingbundle.Config)
	services  func(*di.Builder)
}

func boot(t *testing.T, o options) (*framework.Kernel, error) {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"templates/base.html.tmpl": `<html><body>{{ block "body" . }}{{ end }}</body></html>`,
		"templates/home.html.tmpl": homeTemplate,
	}
	for name, content := range o.files {
		files[name] = content
	}
	for name, content := range files {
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
			return []framework.Bundle{
				framework.NewBundle(func(cfg *framework.Config) {
					cfg.Secret = "a-long-random-secret-for-tests"
					cfg.Logger = slog.New(slog.DiscardHandler)
					cfg.Session.Handler = httpfoundation.NewMemorySessionHandler()
				}),
				templatingbundle.New(func(cfg *templatingbundle.Config) {
					cfg.Globals = map[string]any{"site": "acme"}
					cfg.Assets.Version = "7"
					if o.configure != nil {
						o.configure(cfg)
					}
				}),
			}
		},
		Services: func(services *di.Builder) {
			services.Register(func() *pages { return &pages{} })
			if o.services != nil {
				o.services(services)
			}
		},
	})
	t.Cleanup(func() { _ = kernel.Shutdown(context.Background()) })
	return kernel, kernel.Boot()
}

func mustBoot(t *testing.T, o options) (*framework.Kernel, *browserkit.Client) {
	t.Helper()
	kernel, err := boot(t, o)
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	return kernel, browserkit.NewClient(t, kernel)
}

func TestRenderWithAppVariableAndFunctions(t *testing.T) {
	_, client := mustBoot(t, options{debug: true})
	client.Get("/").AssertSuccessful().
		AssertSee("<h1>&lt;Home&gt;</h1>").
		// Without the SecurityBundle there is no user and nothing is granted.
		AssertSee("route=home env=test debug=true site=acme user= admin=false").
		AssertSee(`href="/contact"`).AssertSee(`href="/css/app.css?v=7"`)
	client.Get("/flash").AssertRedirect("/")
	client.Get("/").AssertSee(`<p class="flash">Saved &lt;b&gt;!&lt;/b&gt;</p>`)
	client.Get("/").AssertDontSee(`class="flash"`)
}

func TestErrorTemplatesInProduction(t *testing.T) {
	_, client := mustBoot(t, options{env: "prod", files: map[string]string{
		"templates/error/error404.html.tmpl": `custom 404 {{ .status_text }} on {{ .app.Request.PathInfo }}`,
		"templates/error/error.html.tmpl":    `custom {{ .status_code }} {{ .broken.Field }}`,
	}})
	client.Get("/nope").AssertStatus(404).AssertSee("custom 404 Not Found on /nope")
	// A broken error template falls back to the built-in page.
	client.Get("/boom").AssertStatus(500).AssertSee("Oops! An Error Occurred")
}

// blogExtension is what a bundle (or the application) registers to extend
// the templates.
type blogExtension struct{}

func (blogExtension) ExtendTemplates(t *templatingbundle.Extender) {
	t.AddFunction("shout", func(s string) string { return strings.ToUpper(s) + "!" })
	t.AddFunction("asset", func(string) string { return "overridden-by-extension" })
	t.AddGlobal("site", "from-extension")
	t.AddGlobal("blog_name", "Go blog")
	t.AddNamespace("@Blog", fstest.MapFS{
		"_post.html.tmpl": {Data: []byte(`<article>{{ shout .title }} in {{ .blog_name }}</article>`)},
	})
}

func TestExtensionsAddFunctionsGlobalsAndNamespaces(t *testing.T) {
	_, client := mustBoot(t, options{
		files: map[string]string{
			"templates/home.html.tmpl": `{{ template "@Blog/_post.html.tmpl" . }} site={{ .site }} {{ asset "x" }}`,
		},
		services: func(b *di.Builder) { b.Set(blogExtension{}) },
	})
	client.Get("/").AssertSuccessful().
		AssertSee("<article>&lt;HOME&gt;! in Go blog</article>").
		// The configuration of the application wins over an extension's
		// global; an extension may replace a built-in function.
		AssertSee("site=acme").AssertSee("overridden-by-extension")
}

func TestEmbeddedTemplatesAndMissingDirectory(t *testing.T) {
	embedded := fstest.MapFS{"home.html.tmpl": {Data: []byte(`embedded {{ .title }}`)}}
	t.Run("production prefers the embedded copy", func(t *testing.T) {
		_, client := mustBoot(t, options{env: "prod", configure: func(cfg *templatingbundle.Config) { cfg.FS = embedded }})
		client.Get("/").AssertSuccessful().AssertSee("embedded &lt;Home&gt;")
	})
	t.Run("debug reads the directory", func(t *testing.T) {
		_, client := mustBoot(t, options{debug: true, configure: func(cfg *templatingbundle.Config) { cfg.FS = embedded }})
		client.Get("/").AssertSuccessful().AssertSee("<h1>&lt;Home&gt;</h1>")
	})
	t.Run("no templates at all", func(t *testing.T) {
		kernel, client := mustBoot(t, options{debug: true, configure: func(cfg *templatingbundle.Config) { cfg.Dir = "absent" }})
		client.Get("/").AssertStatus(500).AssertSee("template not found")
		if code, out := lint(t, kernel); code != 0 || !strings.Contains(out, "All 0 template files") {
			t.Fatalf("lint: %d %s", code, out)
		}
	})
}

func lint(t *testing.T, kernel *framework.Kernel) (int, string) {
	t.Helper()
	cmd, err := di.GetNamed[console.Command](kernel.Container(), "console.command.lint_templates")
	if err != nil {
		t.Fatal(err)
	}
	tester := console.NewCommandTester(cmd)
	code := tester.Execute(context.Background())
	return code, tester.Display() + tester.ErrorDisplay()
}

func TestLintCommand(t *testing.T) {
	kernel, _ := mustBoot(t, options{})
	if code, out := lint(t, kernel); code != 0 || !strings.Contains(out, "All 2 template files contain valid syntax") {
		t.Fatalf("lint: %d %s", code, out)
	}
	kernel, _ = mustBoot(t, options{files: map[string]string{"templates/broken.html.tmpl": "{{ if }}"}})
	if code, out := lint(t, kernel); code != 1 || !strings.Contains(out, "broken.html.tmpl") {
		t.Fatalf("lint: %d %s", code, out)
	}
}

func TestBundleNeedsTheFrameworkBundle(t *testing.T) {
	kernel := framework.NewKernel("test", true, framework.Options{ProjectDir: t.TempDir(), Bundles: func(string) []framework.Bundle {
		return []framework.Bundle{templatingbundle.New()}
	}})
	if err := kernel.Boot(); err == nil || !strings.Contains(err.Error(), "TemplatingBundle needs FrameworkBundle") {
		t.Fatalf("err = %v", err)
	}
}
