package framework

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/event"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/httpkernel"
	"github.com/MakFly/symfony-go/routing"
)

// BundleName is the name of the FrameworkBundle, for Requirer.
const BundleName = "FrameworkBundle"

// Tags used by the FrameworkBundle. Services get them automatically by
// implementing the matching interface (autoconfiguration).
const (
	// TagEventSubscriber marks services implementing event.Subscriber.
	// Symfony: kernel.event_subscriber.
	TagEventSubscriber = "kernel.event_subscriber"
	// TagCommand marks services implementing console.Command.
	// Symfony: console.command.
	TagCommand = "console.command"
	// TagController marks services implementing RoutedController.
	// Symfony: controller.service_arguments.
	TagController = "controller"
)

// CookieSecure tells when the session cookie gets the Secure attribute.
type CookieSecure string

const (
	// CookieSecureAuto sets Secure when the request uses HTTPS. Default.
	CookieSecureAuto CookieSecure = "auto"
	// CookieSecureAlways always sets Secure.
	CookieSecureAlways CookieSecure = "always"
	// CookieSecureNever never sets Secure.
	CookieSecureNever CookieSecure = "never"
)

// SessionConfig configures sessions. Symfony: framework.session.
type SessionConfig struct {
	// Enabled turns sessions on. Default true.
	Enabled bool
	// Handler stores the sessions. Default: files under var/sessions/<env>,
	// and the memory of the process in the test environment.
	Handler httpfoundation.SessionHandler
	// Name is the name of the session cookie. Default "SFGOSESSID".
	Name string
	// IdleTimeout is how long an unused session is kept. Default 24 minutes
	// (PHP's session.gc_maxlifetime).
	IdleTimeout time.Duration
	// CookieLifetime is the lifetime of the cookie. Zero means until the
	// browser is closed.
	CookieLifetime time.Duration
	CookiePath     string // default "/"
	CookieDomain   string
	CookieSecure   CookieSecure  // default CookieSecureAuto
	CookieSameSite http.SameSite // default Lax
}

// RouterConfig configures the router. Symfony: framework.router.
type RouterConfig struct {
	// DefaultURI is the base of the absolute URLs generated outside of a
	// request (console commands), e.g. "https://example.com".
	// Symfony: framework.router.default_uri.
	DefaultURI string
}

// Config is the configuration of the FrameworkBundle.
// Symfony: config/packages/framework.yaml.
type Config struct {
	// Secret is used to sign and derive security-sensitive values. Set it
	// from the APP_SECRET environment variable.
	Secret string
	// HTTPMethodOverride lets a POST form declare another method with a
	// "_method" field. Default false. Symfony: http_method_override.
	HTTPMethodOverride bool
	// TrustedProxies lists the reverse proxies (IPs, CIDR ranges, or
	// "private_ranges") whose X-Forwarded-* headers are trusted. Empty means
	// none. Symfony: trusted_proxies.
	TrustedProxies []string
	// TrustedHosts lists regular expressions; a request whose Host header
	// matches none of them is answered 400. Empty accepts any host, which
	// lets a client choose the host of the absolute URLs the application
	// generates (password reset links, redirects): set it in production.
	// Matching ignores case and the port. Symfony: trusted_hosts.
	//
	//	cfg.TrustedHosts = []string{`^example\.com$`, `^(.+\.)?example\.org$`}
	TrustedHosts []string
	// MaxBodySize bounds request bodies. Default 10 MiB.
	MaxBodySize int64
	Session     SessionConfig
	Router      RouterConfig
	// Logger replaces the default logger: text on stderr in dev, JSON on
	// stderr in prod, nothing in test.
	Logger *slog.Logger
}

// FrameworkBundle wires the HTTP core of the framework: events, routing,
// the HTTP kernel, sessions, error pages, logging and the core console
// commands. Everything else — templates, validation, security, messaging,
// the database — is a separate bundle. Symfony: FrameworkBundle.
type FrameworkBundle struct {
	configure []func(*Config)
	config    Config
	kernel    *Kernel
}

// NewBundle creates the FrameworkBundle. Each function receives the
// configuration, pre-filled with the defaults, to adjust it.
// Symfony: config/packages/framework.php.
func NewBundle(configure ...func(*Config)) *FrameworkBundle {
	return &FrameworkBundle{configure: configure}
}

// Name implements Bundle.
func (*FrameworkBundle) Name() string { return BundleName }

// Config returns the resolved configuration, once the bundle is built.
func (fb *FrameworkBundle) Config() Config { return fb.config }

// Build implements Bundle.
func (fb *FrameworkBundle) Build(b *di.Builder, k *Kernel) error {
	fb.kernel = k
	cfg := Config{
		Secret:      os.Getenv("APP_SECRET"),
		MaxBodySize: httpfoundation.DefaultMaxBodySize,
		Session: SessionConfig{
			Enabled:        true,
			Name:           "SFGOSESSID",
			IdleTimeout:    24 * time.Minute,
			CookiePath:     "/",
			CookieSecure:   CookieSecureAuto,
			CookieSameSite: http.SameSiteLaxMode,
		},
		Router: RouterConfig{DefaultURI: os.Getenv("DEFAULT_URI")},
	}
	for _, configure := range fb.configure {
		configure(&cfg)
	}
	if err := fb.validate(&cfg, k); err != nil {
		return err
	}
	fb.config = cfg

	b.SetParameter("kernel.secret", cfg.Secret)
	b.Set(fb)

	// Autoconfiguration: implementing the interface is enough.
	di.Autoconfigure[event.Subscriber](b, TagEventSubscriber)
	di.Autoconfigure[console.Command](b, TagCommand)
	di.Autoconfigure[RoutedController](b, TagController)
	di.AutoconfigureInit(b, func(c *di.Container, aware ContainerAware) error {
		aware.SetContainer(c)
		return nil
	})

	logger := cfg.Logger
	if logger == nil {
		logger = defaultLogger(k)
	}
	b.Set(logger)
	b.Set(event.NewDispatcher())

	// The router starts empty so that any service may depend on it; the
	// routes are loaded in Boot, once the controllers can be built.
	router, err := routing.NewRouter(routing.NewCollection())
	if err != nil {
		return err
	}
	if cfg.Router.DefaultURI != "" {
		u, err := url.Parse(cfg.Router.DefaultURI)
		if err != nil || u.Host == "" {
			return fmt.Errorf("framework.router.default_uri %q is not an absolute URL", cfg.Router.DefaultURI)
		}
		router.SetDefaultContext(routing.RequestContext{Scheme: u.Scheme, Host: u.Host})
	}
	b.Set(router)

	b.Register(func(d *event.Dispatcher) *httpkernel.HTTPKernel { return httpkernel.New(d, nil) })

	trusted, err := httpfoundation.ParseTrustedProxies(cfg.TrustedProxies...)
	if err != nil {
		return fmt.Errorf("framework.trusted_proxies: %w", err)
	}
	b.Set(&RequestFactory{trusted: trusted, maxBody: cfg.MaxBodySize, methodOverride: cfg.HTTPMethodOverride})

	if cfg.Session.Enabled {
		handler := cfg.Session.Handler
		if handler == nil {
			if k.Environment() == "test" {
				handler = httpfoundation.NewMemorySessionHandler()
			} else {
				files := httpfoundation.NewFileSessionHandler(filepath.Join(k.ProjectDir(), "var", "sessions", k.Environment()))
				if _, err := files.GC(); err != nil {
					logger.Warn("cannot purge the expired sessions", "error", err)
				}
				handler = files
			}
		}
		b.Set(handler, di.Named("session.handler"), di.As[httpfoundation.SessionHandler]())
		b.Register(func(h httpfoundation.SessionHandler, l *slog.Logger) *SessionListener {
			return &SessionListener{config: cfg.Session, handler: h, logger: l}
		})
	}

	if len(cfg.TrustedHosts) > 0 {
		hosts := &HostListener{}
		for _, pattern := range cfg.TrustedHosts {
			re, err := regexp.Compile("(?i)" + pattern)
			if err != nil {
				return fmt.Errorf("framework.trusted_hosts: invalid pattern %q: %w", pattern, err)
			}
			hosts.patterns = append(hosts.patterns, re)
		}
		b.Set(hosts)
	}

	b.Register(func(router *routing.Router, l *slog.Logger) *RouterListener {
		return &RouterListener{router: router, logger: l, debug: k.IsDebug()}
	})
	b.Register(func(c *di.Container, l *slog.Logger) *ErrorListener {
		return &ErrorListener{container: c, logger: l, debug: k.IsDebug()}
	})

	registerCommands(b)
	return nil
}

func (fb *FrameworkBundle) validate(cfg *Config, k *Kernel) error {
	if cfg.MaxBodySize <= 0 {
		return fmt.Errorf("framework.max_body_size must be positive, got %d", cfg.MaxBodySize)
	}
	if cfg.Session.Enabled {
		if cfg.Session.Name == "" {
			return fmt.Errorf("framework.session.name cannot be empty")
		}
		if cfg.Session.IdleTimeout <= 0 {
			return fmt.Errorf("framework.session.idle_timeout must be positive")
		}
		switch cfg.Session.CookieSecure {
		case CookieSecureAuto, CookieSecureAlways, CookieSecureNever:
		default:
			return fmt.Errorf("framework.session.cookie_secure must be auto, always or never, got %q", cfg.Session.CookieSecure)
		}
		if cfg.Session.CookieSameSite == http.SameSiteNoneMode && cfg.Session.CookieSecure == CookieSecureNever {
			return fmt.Errorf("framework.session: a SameSite=None cookie must be Secure")
		}
	}
	// A predictable secret defeats everything derived from it. Refuse to
	// start in production rather than run with a placeholder.
	if k.Environment() == "prod" {
		if len(cfg.Secret) < 16 || strings.Contains(strings.ToLower(cfg.Secret), "changeme") {
			return fmt.Errorf("framework.secret is missing or too weak for production: set APP_SECRET to a random value of at least 16 characters (see the secret:generate command)")
		}
	}
	return nil
}

func defaultLogger(k *Kernel) *slog.Logger {
	switch {
	case k.Environment() == "test":
		return slog.New(slog.DiscardHandler)
	case k.IsDebug():
		return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	default:
		return slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}
}

// Boot implements Booter: it subscribes the event subscribers and loads the
// routes.
func (fb *FrameworkBundle) Boot(c *di.Container) error {
	dispatcher, err := di.Get[*event.Dispatcher](c)
	if err != nil {
		return err
	}
	subscribers, err := di.Tagged[event.Subscriber](c, TagEventSubscriber)
	if err != nil {
		return err
	}
	for _, subscriber := range subscribers {
		dispatcher.AddSubscriber(subscriber)
	}

	controllers, err := di.Tagged[RoutedController](c, TagController)
	if err != nil {
		return err
	}
	collection := routing.NewCollection()
	fb.kernel.LoadRoutes(&RouteConfigurator{
		Routes:      routing.NewConfigurator[httpkernel.Controller](collection),
		controllers: controllers,
	})
	for _, route := range collection.All() {
		if controller, ok := route.Controller.(httpkernel.Controller); !ok || controller == nil {
			return fmt.Errorf("route %q has no controller", route.Name)
		}
	}
	router, err := di.Get[*routing.Router](c)
	if err != nil {
		return err
	}
	if err := router.Load(collection); err != nil {
		return fmt.Errorf("invalid routes: %w", err)
	}
	return nil
}

// RequestFactory creates the Request objects from the standard requests,
// applying the framework configuration (trusted proxies, body limit, method
// override).
type RequestFactory struct {
	trusted        *httpfoundation.TrustedProxies
	maxBody        int64
	methodOverride bool
}

// Create wraps a standard request.
func (f *RequestFactory) Create(raw *http.Request) *httpfoundation.Request {
	r := httpfoundation.NewRequest(raw)
	r.MaxBodySize = f.maxBody
	r.SetTrustedProxies(f.trusted)
	if f.methodOverride && r.Method == http.MethodPost {
		override := r.Header.Get("X-HTTP-Method-Override")
		if override == "" {
			override = r.Post.Get("_method")
		}
		switch method := strings.ToUpper(override); method {
		case http.MethodPut, http.MethodPatch, http.MethodDelete:
			r.Method = method
		}
	}
	return r
}
