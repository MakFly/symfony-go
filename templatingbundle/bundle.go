// Package templatingbundle integrates the templating component into the
// framework: it gives controllers their Render helper, templates their
// functions (path, url, asset) and their "app" variable, and lets the error
// pages be customised. Symfony: TwigBundle.
//
// It is configured like config/packages/twig.yaml:
//
//	func Templating(cfg *templatingbundle.Config) {
//		cfg.FS = templates.FS // templates embedded in the binary
//		cfg.Globals = map[string]any{"site_name": "ACME"}
//	}
//
// Other bundles and the application extend the templates with services
// implementing Extension — the equivalent of a Twig extension.
package templatingbundle

import (
	"context"
	"fmt"
	"html/template"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/routing"
	"github.com/MakFly/symfony-go/templating"
)

// BundleName is the name of the bundle, for framework.Requirer.
const BundleName = "TemplatingBundle"

// AssetsConfig configures the asset function. Symfony: framework.assets.
type AssetsConfig struct {
	// BasePath prefixes asset paths. Default "/".
	BasePath string
	// Version, when set, is appended as ?v=<version> to bust caches.
	Version string
}

// Config is the configuration of the bundle.
type Config struct {
	// Dir is the templates directory, relative to the project. Default
	// "templates". In debug mode templates are read from this directory on
	// every render, so edits need no rebuild.
	Dir string
	// FS holds the templates embedded in the binary (go:embed). It is used
	// outside of debug mode, or when Dir does not exist, so that a
	// production binary is self-contained.
	FS fs.FS
	// Functions adds template functions.
	Functions template.FuncMap
	// Globals are variables available in every template.
	Globals map[string]any
	Assets  AssetsConfig
}

// Extension is implemented by services extending the templates: functions,
// global variables, and directories of templates under a namespace. A
// service implementing it is picked up automatically.
// Symfony: a Twig extension (twig.extension).
//
//	func (e *BlogExtension) ExtendTemplates(t *templatingbundle.Extender) {
//		t.AddFunction("excerpt", e.excerpt)
//		t.AddNamespace("Blog", blogTemplates) // {{ template "@Blog/_post.html.tmpl" . }}
//	}
type Extension interface {
	ExtendTemplates(t *Extender)
}

// Extender collects what an Extension adds.
type Extender struct {
	functions  template.FuncMap
	globals    map[string]any
	namespaces map[string]fs.FS
}

// AddFunction adds a template function.
func (t *Extender) AddFunction(name string, fn any) { t.functions[name] = fn }

// AddGlobal adds a variable available in every template.
func (t *Extender) AddGlobal(name string, value any) { t.globals[name] = value }

// AddNamespace makes the templates of fsys available as "@name/…".
func (t *Extender) AddNamespace(name string, fsys fs.FS) {
	t.namespaces[strings.TrimPrefix(name, "@")] = fsys
}

// Bundle is the TemplatingBundle.
type Bundle struct {
	configure []func(*Config)
}

// New creates the bundle. Register it after the FrameworkBundle.
func New(configure ...func(*Config)) *Bundle {
	return &Bundle{configure: configure}
}

// Name implements framework.Bundle.
func (*Bundle) Name() string { return BundleName }

// Requires implements framework.Requirer.
func (*Bundle) Requires() []string { return []string{framework.BundleName} }

// Build implements framework.Bundle.
func (tb *Bundle) Build(b *di.Builder, k *framework.Kernel) error {
	cfg := Config{Dir: "templates", Assets: AssetsConfig{BasePath: "/"}}
	for _, configure := range tb.configure {
		configure(&cfg)
	}
	fsys := templatesFS(cfg, k)

	b.Register(func(router *routing.Router, extensions []Extension) *templating.Environment {
		extender := &Extender{functions: template.FuncMap{}, globals: map[string]any{}, namespaces: map[string]fs.FS{}}
		for _, extension := range extensions {
			extension.ExtendTemplates(extender)
		}
		opts := []templating.Option{
			templating.WithDebug(k.IsDebug()),
			templating.WithFunctions(routingFunctions(router, cfg.Assets)),
			templating.WithFunctions(extender.functions),
			// The application has the last word over the extensions.
			templating.WithFunctions(cfg.Functions),
		}
		for name, namespace := range extender.namespaces {
			opts = append(opts, templating.WithNamespace(name, namespace))
		}
		env := templating.New(fsys, opts...)
		for name, value := range extender.globals {
			env.AddGlobal(name, value)
		}
		for name, value := range cfg.Globals {
			env.AddGlobal(name, value)
		}
		return env
	})
	b.Register(func(env *templating.Environment, c *di.Container) *Renderer {
		return &Renderer{env: env, container: c}
	}, di.As[framework.Templates]())
	b.Register(newLintCommand, di.Named("console.command.lint_templates"))
	return nil
}

// Boot implements framework.Booter: the templates environment is built at
// start-up, so that a clash between extensions is reported then.
func (tb *Bundle) Boot(c *di.Container) error {
	_, err := di.Get[*templating.Environment](c)
	return err
}

func templatesFS(cfg Config, k *framework.Kernel) fs.FS {
	dir := cfg.Dir
	if dir != "" && !filepath.IsAbs(dir) {
		dir = filepath.Join(k.ProjectDir(), dir)
	}
	onDisk := false
	if dir != "" {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			onDisk = true
		}
	}
	switch {
	case onDisk && (k.IsDebug() || cfg.FS == nil):
		return os.DirFS(dir)
	case cfg.FS != nil:
		return cfg.FS
	}
	// No templates yet: namespaces contributed by bundles still work.
	return nil
}

// Renderer renders templates for requests, adding the "app" variable. It
// implements framework.Templates.
type Renderer struct {
	env       *templating.Environment
	container *di.Container
}

// Exists implements framework.Templates.
func (r *Renderer) Exists(view string) bool { return r.env.Exists(view) }

// RenderView implements framework.Templates.
func (r *Renderer) RenderView(req *httpfoundation.Request, view string, vars map[string]any) (string, error) {
	data := make(map[string]any, len(vars)+1)
	for name, value := range vars {
		data[name] = value
	}
	if _, taken := data["app"]; !taken && req != nil {
		data["app"] = &AppVariable{container: r.container, request: req}
	}
	return r.env.RenderString(view, data)
}

func routingFunctions(router *routing.Router, assets AssetsConfig) template.FuncMap {
	params := func(pairs []any) (routing.Params, error) {
		if len(pairs)%2 != 0 {
			return nil, fmt.Errorf("route parameters must be given as name, value pairs")
		}
		out := routing.Params{}
		for i := 0; i < len(pairs); i += 2 {
			name, ok := pairs[i].(string)
			if !ok {
				return nil, fmt.Errorf("route parameter names must be strings, got %T", pairs[i])
			}
			out[name] = pairs[i+1]
		}
		return out, nil
	}
	return template.FuncMap{
		// path generates the path of a route:
		// {{ path "blog_show" "slug" .post.Slug }}
		"path": func(name string, pairs ...any) (string, error) {
			p, err := params(pairs)
			if err != nil {
				return "", err
			}
			return router.Generate(name, p)
		},
		// url generates the absolute URL of a route, from the default URI.
		"url": func(name string, pairs ...any) (string, error) {
			p, err := params(pairs)
			if err != nil {
				return "", err
			}
			return router.GenerateURL(name, p)
		},
		// asset returns the public path of a file of the public/ directory.
		"asset": func(path string) string {
			base := "/" + strings.Trim(assets.BasePath, "/")
			if base != "/" {
				base += "/"
			}
			out := base + strings.TrimLeft(path, "/")
			if assets.Version != "" {
				out += "?v=" + url.QueryEscape(assets.Version)
			}
			return out
		},
	}
}

func newLintCommand(env *templating.Environment) console.Command {
	return console.NewCommand("lint:templates", "Lint the templates and report the ones that do not parse", func(_ context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		if errs := env.Lint(); len(errs) > 0 {
			messages := make([]string, len(errs))
			for i, e := range errs {
				messages[i] = e.Error()
			}
			io.Error(messages...)
			return console.Exit(1)
		}
		io.Success(fmt.Sprintf("All %d template files contain valid syntax.", len(env.Templates())))
		return nil
	}).SetAliases("lint:twig")
}

// AppVariable is the "app" variable every template rendered for a request
// receives. Symfony: the app global of Twig.
//
//	{{ .app.Environment }}                         app.environment
//	{{ .app.Route }}                               app.current_route
//	{{ range .app.Flashes "success" }}…{{ end }}   app.flashes('success')
//	{{ .app.Request.Query.Get "page" }}            app.request.query.get('page')
//	{{ if .app.IsGranted "ROLE_ADMIN" }}…{{ end }} is_granted('ROLE_ADMIN')
//	{{ .app.CSRFToken "delete-post" }}             csrf_token('delete-post')
//
// Inside a range or with block the dot changes: use $.app there.
type AppVariable struct {
	container *di.Container
	request   *httpfoundation.Request
}

// Request returns the current request.
func (a *AppVariable) Request() *httpfoundation.Request { return a.request }

// Environment returns the kernel environment ("dev", "prod"…).
func (a *AppVariable) Environment() string {
	env, _ := di.GetParameter[string](a.container, "kernel.environment")
	return env
}

// Debug reports whether debug mode is on.
func (a *AppVariable) Debug() bool {
	debug, _ := di.GetParameter[bool](a.container, "kernel.debug")
	return debug
}

// Route returns the name of the matched route.
func (a *AppVariable) Route() string { return a.request.Attributes.String("_route") }

// Session returns the session, or nil when sessions are disabled.
func (a *AppVariable) Session() *httpfoundation.Session {
	if !a.request.HasSession() {
		return nil
	}
	return a.request.Session()
}

// Flashes returns and removes the flash messages of one kind. Without
// sessions it returns nothing.
func (a *AppVariable) Flashes(kind string) []string {
	if !a.request.HasSession() {
		return nil
	}
	return a.request.Session().Flashes(kind)
}

// AllFlashes returns and removes every flash message, by kind.
func (a *AppVariable) AllFlashes() map[string][]string {
	if !a.request.HasSession() {
		return nil
	}
	return a.request.Session().AllFlashes()
}

// User returns the authenticated user, or nil — also without the
// SecurityBundle. Symfony: app.user.
func (a *AppVariable) User() framework.User {
	security, err := di.Get[framework.Security](a.container)
	if err != nil {
		return nil
	}
	return security.User(a.request.Context())
}

// IsGranted reports whether the current user is granted the attribute.
// Without the SecurityBundle nothing is granted. Symfony: is_granted().
func (a *AppVariable) IsGranted(attribute string, subject ...any) bool {
	security, err := di.Get[framework.Security](a.container)
	if err != nil {
		return false
	}
	var on any
	if len(subject) > 0 {
		on = subject[0]
	}
	return security.IsGranted(a.request.Context(), attribute, on)
}

// CSRFToken returns a CSRF token for a form. Symfony: csrf_token().
//
//	<input type="hidden" name="_token" value="{{ $.app.CSRFToken "delete-post" }}">
func (a *AppVariable) CSRFToken(id string) string {
	return framework.CSRFTokenManager(a.request).Token(id)
}
