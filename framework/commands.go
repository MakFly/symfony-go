package framework

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/event"
	"github.com/MakFly/symfony-go/routing"
)

func registerCommands(b *di.Builder) {
	b.Register(newAboutCommand, di.Named("console.command.about"))
	b.Register(newDebugRouterCommand, di.Named("console.command.debug_router"))
	b.Register(newRouterMatchCommand, di.Named("console.command.router_match"))
	b.Register(newDebugContainerCommand, di.Named("console.command.debug_container"))
	b.Register(newDebugEventDispatcherCommand, di.Named("console.command.debug_event_dispatcher"))
	b.Register(newLintContainerCommand, di.Named("console.command.lint_container"))
	b.Register(newServerStartCommand, di.Named("console.command.server_start"))
	b.Register(newSecretGenerateCommand, di.Named("console.command.secret_generate"))
}

func newAboutCommand(k *Kernel) console.Command {
	return console.NewCommand("about", "Display information about the current project", func(_ context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		bundles := make([]string, 0, len(k.Bundles()))
		for _, bundle := range k.Bundles() {
			bundles = append(bundles, bundle.Name())
		}
		io.Table([]string{"Symfony Go", ""}, [][]string{{"Version", Version}})
		io.Table([]string{"Kernel", ""}, [][]string{
			{"Environment", k.Environment()},
			{"Debug", fmt.Sprint(k.IsDebug())},
			{"Project directory", k.ProjectDir()},
			{"Cache directory", k.CacheDir()},
			{"Log directory", k.LogDir()},
			{"Bundles", strings.Join(bundles, ", ")},
		})
		io.Table([]string{"Go", ""}, [][]string{
			{"Version", runtime.Version()},
			{"OS / Arch", runtime.GOOS + " / " + runtime.GOARCH},
			{"CPUs", fmt.Sprint(runtime.NumCPU())},
		})
		return nil
	})
}

func methodsOf(route *routing.Route) string {
	if len(route.Methods) == 0 {
		return "ANY"
	}
	return strings.Join(route.Methods, "|")
}

func orAny(values []string) string {
	if len(values) == 0 {
		return "ANY"
	}
	return strings.Join(values, "|")
}

func newDebugRouterCommand(router *routing.Router) console.Command {
	return console.NewCommand("debug:router", "Display current routes for an application", func(_ context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		if name := in.Argument("name"); name != "" {
			route := router.Route(name)
			if route == nil {
				return fmt.Errorf("the route %q does not exist", name)
			}
			describeRoute(io, route)
			return nil
		}
		routes := router.Routes()
		if len(routes) == 0 {
			io.Warning("No routes are configured. Declare some in a controller and register it in config/services.go.")
			return nil
		}
		rows := make([][]string, 0, len(routes))
		for _, route := range routes {
			host := route.Host
			if host == "" {
				host = "ANY"
			}
			rows = append(rows, []string{route.Name, methodsOf(route), strings.ToUpper(orAny(route.Schemes)), host, route.Path})
		}
		io.Table([]string{"Name", "Method", "Scheme", "Host", "Path"}, rows)
		return nil
	}).AddArgument("name", console.ArgOptional, "A route name")
}

func describeRoute(io *console.Style, route *routing.Route) {
	keys := func(m map[string]string) string {
		if len(m) == 0 {
			return "NO CUSTOM"
		}
		names := make([]string, 0, len(m))
		for name := range m {
			names = append(names, name)
		}
		sort.Strings(names)
		parts := make([]string, len(names))
		for i, name := range names {
			parts[i] = name + ": " + m[name]
		}
		return strings.Join(parts, "\n")
	}
	defaults := map[string]string{}
	for name, value := range route.Defaults {
		defaults[name] = fmt.Sprint(value)
	}
	host := route.Host
	if host == "" {
		host = "ANY"
	}
	io.Table([]string{"Property", "Value"}, [][]string{
		{"Route Name", route.Name},
		{"Path", route.Path},
		{"Host", host},
		{"Scheme", strings.ToUpper(orAny(route.Schemes))},
		{"Method", methodsOf(route)},
		{"Requirements", keys(route.Requirements)},
		{"Defaults", strings.ReplaceAll(keys(defaults), "NO CUSTOM", "NONE")},
		{"Priority", fmt.Sprint(route.Priority)},
		{"Controller", controllerName(route.Controller)},
	})
}

func newRouterMatchCommand(router *routing.Router) console.Command {
	return console.NewCommand("router:match", "Help debug routes by simulating a path info match", func(_ context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		ctx := router.DefaultContext()
		ctx.Path = in.Argument("path_info")
		ctx.Method = strings.ToUpper(in.Option("method"))
		if scheme := in.Option("scheme"); scheme != "" {
			ctx.Scheme = scheme
		}
		if host := in.Option("host"); host != "" {
			ctx.Host = host
		}
		match, err := router.Match(ctx)
		var notAllowed *routing.MethodNotAllowedError
		switch {
		case errors.As(err, &notAllowed):
			io.Error(fmt.Sprintf(`None of the routes match the path "%s" for the method %s (allowed: %s)`, ctx.Path, ctx.Method, strings.Join(notAllowed.Allowed, ", ")))
			return console.Exit(1)
		case err != nil:
			io.Error(fmt.Sprintf(`None of the routes match the path "%s"`, ctx.Path))
			return console.Exit(1)
		}
		if match.Redirect != "" {
			io.Success(fmt.Sprintf(`Route "%s" matches after a redirection to %s`, match.Route.Name, match.Redirect))
		} else {
			io.Success(fmt.Sprintf(`Route "%s" matches`, match.Route.Name))
		}
		describeRoute(io, match.Route)
		return nil
	}).
		AddArgument("path_info", console.ArgRequired, "A path info").
		AddOption("method", "", console.ValueRequired, "Set the HTTP method", "GET").
		AddOption("scheme", "", console.ValueRequired, "Set the URI scheme (usually http or https)").
		AddOption("host", "", console.ValueRequired, "Set the URI host")
}

func tagNames(tags []di.Tag) string {
	names := make([]string, len(tags))
	for i, tag := range tags {
		names[i] = tag.Name
	}
	return strings.Join(names, ", ")
}

func newDebugContainerCommand(c *di.Container) console.Command {
	return console.NewCommand("debug:container", "Display current services for an application", func(_ context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		if in.OptionBool("parameters") {
			params := c.Parameters()
			names := make([]string, 0, len(params))
			for name := range params {
				names = append(names, name)
			}
			sort.Strings(names)
			rows := make([][]string, len(names))
			for i, name := range names {
				value := fmt.Sprint(params[name])
				// Never print secrets on a terminal that may be shared or logged.
				if strings.Contains(name, "secret") || strings.Contains(name, "password") {
					value = "******"
				}
				rows[i] = []string{name, value}
			}
			io.Title("Symfony Go Container Parameters")
			io.Table([]string{"Parameter", "Value"}, rows)
			return nil
		}

		definitions := c.Definitions()
		if name := in.Argument("name"); name != "" {
			var matches []di.Info
			for _, info := range definitions {
				if info.ID == name {
					matches = []di.Info{info}
					break
				}
				if strings.Contains(strings.ToLower(info.ID), strings.ToLower(name)) {
					matches = append(matches, info)
				}
			}
			switch len(matches) {
			case 0:
				return fmt.Errorf("no service matches %q", name)
			case 1:
				info := matches[0]
				ctor := info.Constructor
				if ctor == "" {
					ctor = "(pre-built instance)"
				}
				io.Title(fmt.Sprintf(`Information for Service "%s"`, info.ID))
				io.Table([]string{"Option", "Value"}, [][]string{
					{"Service ID", info.ID},
					{"Type", info.Type},
					{"Constructor", ctor},
					{"Tags", tagNames(info.Tags)},
					{"Aliases", strings.Join(info.Aliases, "\n")},
					{"Registered at", info.Origin},
				})
				return nil
			}
			definitions = matches
		}

		tag := in.Option("tag")
		var rows [][]string
		for _, info := range definitions {
			if tag != "" {
				found := false
				for _, t := range info.Tags {
					found = found || t.Name == tag
				}
				if !found {
					continue
				}
			}
			ctor := info.Constructor
			if ctor == "" {
				ctor = "-"
			}
			rows = append(rows, []string{info.ID, ctor, tagNames(info.Tags)})
		}
		if tag != "" {
			io.Title(fmt.Sprintf(`Symfony Go Container Services Tagged with "%s" Tag`, tag))
		} else {
			io.Title("Symfony Go Container Services")
		}
		io.Table([]string{"Service ID", "Constructor", "Tags"}, rows)
		return nil
	}).
		AddArgument("name", console.ArgOptional, "A service id, or a part of it").
		AddOption("parameters", "", console.ValueNone, "Display parameters for an application").
		AddOption("tag", "", console.ValueRequired, "Show all services with a specific tag")
}

func newDebugEventDispatcherCommand(dispatcher *event.Dispatcher) console.Command {
	return console.NewCommand("debug:event-dispatcher", "Display configured listeners for an application", func(_ context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		filter := strings.ToLower(in.Argument("event"))
		grouped := map[string][][]string{}
		var events []string
		for _, info := range dispatcher.Listeners() {
			if filter != "" && !strings.Contains(strings.ToLower(info.Event), filter) {
				continue
			}
			if _, seen := grouped[info.Event]; !seen {
				events = append(events, info.Event)
			}
			order := fmt.Sprintf("#%d", len(grouped[info.Event])+1)
			grouped[info.Event] = append(grouped[info.Event], []string{order, info.Name, fmt.Sprint(info.Priority)})
		}
		if len(events) == 0 {
			io.Warning("No listeners are registered.")
			return nil
		}
		io.Title("Registered Listeners Grouped by Event")
		for _, name := range events {
			io.Section(fmt.Sprintf(`"%s" event`, name))
			io.Table([]string{"Order", "Callable", "Priority"}, grouped[name])
		}
		return nil
	}).AddArgument("event", console.ArgOptional, "An event type, or a part of it")
}

func newLintContainerCommand(c *di.Container) console.Command {
	return console.NewCommand("lint:container", "Ensure that the services are wired correctly and can be built", func(_ context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		// Reaching this command means the container compiled: every
		// argument is resolvable and there is no circular reference. What
		// is left to check is that the constructors actually succeed.
		var failures []string
		for _, info := range c.Definitions() {
			if _, err := di.GetNamed[any](c, info.ID); err != nil {
				failures = append(failures, err.Error())
			}
		}
		if len(failures) > 0 {
			io.Error(failures...)
			return console.Exit(1)
		}
		io.Success(fmt.Sprintf("The container was linted successfully: all %d services are injected with values that are compatible with their type declarations.", len(c.Definitions())))
		return nil
	})
}

func newSecretGenerateCommand() console.Command {
	return console.NewCommand("secret:generate", "Generate a random value for APP_SECRET", func(_ context.Context, _ *console.Input, out *console.Output) error {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			return fmt.Errorf("cannot generate a secret: %w", err)
		}
		out.Writeln(hex.EncodeToString(buf))
		return nil
	}).SetHelp("Put the value in the real environment of the server, or in <info>.env.local</info>, never in a committed file:\n\n  APP_SECRET=$(bin/console secret:generate)")
}

func newServerStartCommand(k *Kernel) console.Command {
	defaultPort := os.Getenv("PORT")
	if defaultPort == "" {
		defaultPort = "8000"
	}
	return console.NewCommand("server:start", "Run the application with the built-in HTTP server", func(ctx context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		addr := net.JoinHostPort(in.Option("host"), in.Option("port"))
		listener, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("cannot listen on %s: %w", addr, err)
		}
		server := &http.Server{
			Handler:           k.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       2 * time.Minute,
			BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
		}
		io.Success(fmt.Sprintf("Server listening on http://%s", listener.Addr()))
		io.Comment(fmt.Sprintf("Environment: <info>%s</info>, debug: <info>%v</info>. Quit the server with CONTROL-C.", k.Environment(), k.IsDebug()))

		serveErr := make(chan error, 1)
		go func() { serveErr <- server.Serve(listener) }()
		select {
		case err := <-serveErr:
			return fmt.Errorf("the server stopped: %w", err)
		case <-ctx.Done():
		}
		// Let the requests in flight finish, within a bound.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("the server did not stop cleanly: %w", err)
		}
		io.Writeln("Server stopped.")
		return nil
	}).
		AddOption("port", "p", console.ValueRequired, "The port to listen on (default: $PORT, else 8000)", defaultPort).
		AddOption("host", "", console.ValueRequired, "The address to listen on", "127.0.0.1").
		SetAliases("serve").
		SetHelp("The server answers with the files of <info>public/</info> when they exist, and with the application otherwise.\nUse <info>--host=0.0.0.0</info> to accept connections from other machines.")
}

// Handler returns the kernel behind a static file server for the public/
// directory of the project: a request for an existing file of public/ is
// answered with that file, everything else goes to the application.
// Symfony: the web server document root (public/) with index.php as
// fallback.
func (k *Kernel) Handler() http.Handler {
	public := filepath.Join(k.projectDir, "public")
	if info, err := os.Stat(public); err != nil || !info.IsDir() {
		return k
	}
	files := http.Dir(public)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && servable(r.URL.Path) {
			// http.Dir refuses to leave its root, whatever the path.
			if f, err := files.Open(path.Clean("/" + r.URL.Path)); err == nil {
				defer f.Close()
				if info, err := f.Stat(); err == nil && !info.IsDir() {
					http.ServeContent(w, r, info.Name(), info.ModTime(), f)
					return
				}
			}
		}
		k.ServeHTTP(w, r)
	})
}

// servable rejects the root and any path with a hidden segment (.env, .git).
func servable(urlPath string) bool {
	if urlPath == "" || urlPath == "/" {
		return false
	}
	for _, segment := range strings.Split(urlPath, "/") {
		if strings.HasPrefix(segment, ".") {
			return false
		}
	}
	return true
}

func controllerName(controller any) string {
	if controller == nil {
		return "-"
	}
	return funcName(controller)
}
