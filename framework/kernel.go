// Package framework is the Symfony Go equivalent of the FrameworkBundle and
// of the application Kernel: it assembles the components (HttpKernel,
// Routing, DependencyInjection, EventDispatcher, Console, templates,
// sessions…) into a full-stack framework.
//
// An application describes itself the way a Symfony application does, in Go
// instead of YAML:
//
//	config/bundles.go    which bundles are enabled, per environment
//	config/packages/     the configuration of each bundle
//	config/services.go   the services of the application (constructors)
//	config/routes.go     where the routes come from
//	src/controller/      controllers, declaring their routes next to their actions
//	templates/           templates
//	main.go              bin/console and public/index.php in one binary
package framework

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/httpkernel"
)

// Bundle packages services and configuration for the container.
// Symfony: BundleInterface, together with its DI extension.
type Bundle interface {
	// Name identifies the bundle ("FrameworkBundle").
	Name() string
	// Build registers the services and parameters of the bundle. It runs
	// before the services of the application are registered, so the
	// application can override anything.
	Build(b *di.Builder, k *Kernel) error
}

// Booter is implemented by bundles that act once the container is built.
// Symfony: Bundle::boot().
type Booter interface {
	Boot(c *di.Container) error
}

// Shutdowner is implemented by bundles holding resources to release.
// Symfony: Bundle::shutdown().
type Shutdowner interface {
	Shutdown(ctx context.Context) error
}

// Options describes an application to the kernel.
type Options struct {
	// ProjectDir is the root of the project. Default: [ProjectDir]().
	ProjectDir string
	// Bundles returns the bundles enabled for an environment.
	// Symfony: config/bundles.php.
	Bundles func(env string) []Bundle
	// Services registers the services of the application.
	// Symfony: config/services.yaml.
	Services func(services *di.Builder)
	// Routes declares the routes. When nil, the routes declared by the
	// controllers are loaded. Symfony: config/routes.yaml.
	Routes func(routes *RouteConfigurator)
}

// Kernel is the heart of an application: it builds the service container
// from the bundles and the application configuration, and handles requests.
// Symfony: Kernel (src/Kernel.php).
//
// A Kernel is an http.Handler and is safe for concurrent use once booted.
type Kernel struct {
	env        string
	debug      bool
	projectDir string
	opts       Options
	startTime  time.Time

	mu        sync.Mutex
	booted    bool
	bootErr   error
	bundles   []Bundle
	container *di.Container

	httpKernel *httpkernel.HTTPKernel
	requests   *RequestFactory
	logger     *slog.Logger
}

// NewKernel creates the kernel of an application for an environment
// ("dev", "test", "prod"…). Nothing is built until Boot.
// Symfony: new Kernel($environment, $debug).
func NewKernel(env string, debug bool, opts Options) *Kernel {
	if env == "" {
		env = "dev"
	}
	dir := opts.ProjectDir
	if dir == "" {
		dir = ProjectDir()
	}
	return &Kernel{env: env, debug: debug, projectDir: dir, opts: opts, startTime: time.Now(), logger: slog.New(slog.DiscardHandler)}
}

// ProjectDir locates the root of the project: the APP_PROJECT_DIR
// environment variable when set, otherwise the closest directory, from the
// working directory upwards, that contains a go.mod or a .env file,
// otherwise the working directory. A deployed binary therefore either runs
// from the project directory or sets APP_PROJECT_DIR.
// Symfony: Kernel::getProjectDir(), which looks for composer.json.
func ProjectDir() string {
	if dir := os.Getenv("APP_PROJECT_DIR"); dir != "" {
		return dir
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		for _, marker := range []string{"go.mod", ".env"} {
			if info, err := os.Stat(filepath.Join(dir, marker)); err == nil && !info.IsDir() {
				return dir
			}
		}
		if dir == filepath.Dir(dir) {
			return cwd
		}
	}
}

// Environment returns the environment the kernel runs in.
func (k *Kernel) Environment() string { return k.env }

// IsDebug reports whether debug mode is enabled.
func (k *Kernel) IsDebug() bool { return k.debug }

// ProjectDir returns the root directory of the project.
func (k *Kernel) ProjectDir() string { return k.projectDir }

// CacheDir returns var/cache/<env>.
func (k *Kernel) CacheDir() string { return filepath.Join(k.projectDir, "var", "cache", k.env) }

// LogDir returns var/log.
func (k *Kernel) LogDir() string { return filepath.Join(k.projectDir, "var", "log") }

// StartTime returns when the kernel was created.
func (k *Kernel) StartTime() time.Time { return k.startTime }

// Bundles returns the enabled bundles. It is empty before Boot.
func (k *Kernel) Bundles() []Bundle { return k.bundles }

// Logger returns the logger of the application once booted.
func (k *Kernel) Logger() *slog.Logger { return k.logger }

// Boot builds the container and boots the bundles. It is idempotent: the
// first result, success or failure, is the result of every later call.
//
// A wiring mistake — a missing service, an invalid route, a broken template
// function — is reported here, when the application starts, not when a
// visitor reaches the code that needs it.
func (k *Kernel) Boot() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.booted {
		return k.bootErr
	}
	k.booted = true
	k.bootErr = k.boot()
	return k.bootErr
}

func (k *Kernel) boot() error {
	if k.opts.Bundles != nil {
		k.bundles = k.opts.Bundles(k.env)
	}
	names := map[string]bool{}
	for _, bundle := range k.bundles {
		if names[bundle.Name()] {
			return fmt.Errorf("kernel: the bundle %q is registered twice", bundle.Name())
		}
		if requirer, ok := bundle.(Requirer); ok {
			for _, required := range requirer.Requires() {
				if !names[required] {
					return fmt.Errorf("kernel: %s needs %s: register it before %s in config/bundles.go", bundle.Name(), required, bundle.Name())
				}
			}
		}
		names[bundle.Name()] = true
	}

	b := di.NewBuilder()
	b.SetParameter("kernel.environment", k.env)
	b.SetParameter("kernel.debug", k.debug)
	b.SetParameter("kernel.project_dir", k.projectDir)
	b.SetParameter("kernel.cache_dir", k.CacheDir())
	b.SetParameter("kernel.logs_dir", k.LogDir())
	b.Set(k)

	for _, bundle := range k.bundles {
		if err := bundle.Build(b, k); err != nil {
			return fmt.Errorf("kernel: cannot build %s: %w", bundle.Name(), err)
		}
	}
	if k.opts.Services != nil {
		k.opts.Services(b)
	}

	container, err := b.Build()
	if err != nil {
		return fmt.Errorf("kernel: cannot build the container: %w", err)
	}
	k.container = container

	if logger, err := di.Get[*slog.Logger](container); err == nil {
		k.logger = logger
	}
	for _, bundle := range k.bundles {
		if booter, ok := bundle.(Booter); ok {
			if err := booter.Boot(container); err != nil {
				return fmt.Errorf("kernel: cannot boot %s: %w", bundle.Name(), err)
			}
		}
	}

	// The HTTP side is optional: a kernel without FrameworkBundle can still
	// run console commands.
	if hk, err := di.Get[*httpkernel.HTTPKernel](container); err == nil {
		k.httpKernel = hk
	}
	if rf, err := di.Get[*RequestFactory](container); err == nil {
		k.requests = rf
	}
	return nil
}

// LoadRoutes declares the routes of the application on rc: it runs
// Options.Routes (config/routes.go), or imports the routes declared by the
// controllers when the application has none. The FrameworkBundle calls it
// once the controllers are built.
func (k *Kernel) LoadRoutes(rc *RouteConfigurator) {
	if k.opts.Routes != nil {
		k.opts.Routes(rc)
		return
	}
	rc.ImportControllers()
}

// HasBundle reports whether a bundle with this name is enabled.
func (k *Kernel) HasBundle(name string) bool {
	for _, bundle := range k.bundles {
		if bundle.Name() == name {
			return true
		}
	}
	return false
}

// Container returns the service container. It boots the kernel if needed
// and panics when the kernel cannot boot: call Boot first to handle the
// error. Symfony: Kernel::getContainer().
func (k *Kernel) Container() *di.Container {
	if err := k.Boot(); err != nil {
		panic(err)
	}
	return k.container
}

// Shutdown releases the resources held by the bundles, in reverse order.
// Symfony: Kernel::shutdown().
func (k *Kernel) Shutdown(ctx context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.booted || k.bootErr != nil {
		return nil
	}
	var errs []error
	for i := len(k.bundles) - 1; i >= 0; i-- {
		if s, ok := k.bundles[i].(Shutdowner); ok {
			if err := s.Shutdown(ctx); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", k.bundles[i].Name(), err))
			}
		}
	}
	return errors.Join(errs...)
}

// Handle turns a request into a response through the HttpKernel events.
// The returned error is one no listener could convert into a response.
// Symfony: Kernel::handle().
func (k *Kernel) Handle(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	if err := k.Boot(); err != nil {
		return nil, err
	}
	if k.httpKernel == nil {
		return nil, errors.New("kernel: cannot handle requests: FrameworkBundle is not enabled in config/bundles.go")
	}
	return k.httpKernel.Handle(r, httpkernel.MainRequest)
}

// ServeHTTP makes the kernel an http.Handler: the front controller.
// Symfony: public/index.php.
func (k *Kernel) ServeHTTP(w http.ResponseWriter, raw *http.Request) {
	start := time.Now()
	if err := k.Boot(); err != nil {
		// The details go to the log, never to the visitor.
		k.logger.Error("the kernel cannot boot", "error", err)
		slog.Error("the kernel cannot boot", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	var req *httpfoundation.Request
	if k.requests != nil {
		req = k.requests.Create(raw)
	} else {
		req = httpfoundation.NewRequest(raw)
	}

	resp, err := k.Handle(req)
	if err != nil {
		k.logger.Error("unhandled error", "error", err, "method", raw.Method, "path", raw.URL.Path)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	if err := resp.Send(w, req.Request); err != nil {
		// The status line is already sent: all that is left is to log.
		k.logger.Error("cannot send the response", "error", err, "method", raw.Method, "path", raw.URL.Path)
	}
	if k.httpKernel != nil {
		if err := k.httpKernel.Terminate(req, resp); err != nil {
			k.logger.Error("a kernel.terminate listener failed", "error", err)
		}
	}

	level := slog.LevelInfo
	if resp.IsServerError() {
		level = slog.LevelError
	}
	// Formatting the line costs allocations on every request: skip it when
	// the logger would drop it.
	if !k.logger.Enabled(raw.Context(), level) {
		return
	}
	k.logger.Log(raw.Context(), level, "request",
		"method", raw.Method,
		"path", raw.URL.Path,
		"status", resp.StatusCode,
		"route", req.Attributes.String("_route"),
		"duration", time.Since(start).Round(time.Microsecond).String(),
	)
}

// TB is the part of testing.TB the test helpers need.
type TB interface {
	Helper()
	Fatalf(format string, args ...any)
	Cleanup(func())
}
