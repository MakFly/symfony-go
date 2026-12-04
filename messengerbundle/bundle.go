// Package messengerbundle integrates the messenger component into the
// framework: a message bus service, transports declared by DSN, handlers
// discovered among the services, and the worker commands.
// Symfony: the framework.messenger configuration.
//
//	func Messenger(cfg *messengerbundle.Config) {
//		cfg.Transport("async", os.Getenv("MESSENGER_TRANSPORT_DSN")) // file://var/messenger/async
//		cfg.Transport("failed", "file://var/messenger/failed")
//		cfg.FailureTransport = "failed"
//		messengerbundle.Route[message.SendWelcomeEmail](cfg, "async")
//	}
//
// A message that is not routed to a transport is handled immediately, in
// the process that dispatched it.
package messengerbundle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/MakFly/symfony-go/console"
	"github.com/MakFly/symfony-go/database"
	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/messenger"
	"github.com/MakFly/symfony-go/messenger/doctrinetransport"
	"github.com/MakFly/symfony-go/messenger/redistransport"
	"github.com/MakFly/symfony-go/messenger/symfonyserializer"
)

// BundleName is the name of the bundle, for framework.Requirer.
const BundleName = "MessengerBundle"

// TagHandler marks the services implementing Handler.
// Symfony: messenger.message_handler.
const TagHandler = "messenger.message_handler"

// Handler is implemented by services handling messages. A service
// implementing it is registered automatically.
//
// Symfony marks a class with #[AsMessageHandler] and finds the message type
// from the argument of __invoke. Here the service registers its typed
// handler functions itself:
//
//	func (h *WelcomeEmailHandler) RegisterHandlers(r *messenger.HandlerRegistry) {
//		messenger.Handle(r, h.Handle) // func(ctx context.Context, m SendWelcomeEmail) error
//	}
type Handler interface {
	RegisterHandlers(r *messenger.HandlerRegistry)
}

// Config is the configuration of the bundle.
type Config struct {
	// FailureTransport names the transport receiving the messages that
	// still fail after their retries. Symfony: failure_transport.
	FailureTransport string
	// Retry is the retry strategy of the workers. Default: 3 retries,
	// starting at 1s and doubling. Symfony: retry_strategy.
	Retry messenger.RetryStrategy

	transports map[string]string
	order      []string
	routes     []func(types *messenger.TypeRegistry, routing *messenger.Routing) error
	phpClasses []func(serializer *doctrinetransport.Serializer) error
	factories  map[string]TransportFactory
}

// FactoryContext is what a TransportFactory receives to build a transport.
type FactoryContext struct {
	// Name is the name the transport is declared under.
	Name string
	// Container gives access to the services of the application: the
	// database, a logger…
	Container *di.Container
	// Symfony is the serializer holding the PHP classes declared with
	// PHPClass, for the transports that exchange messages with a Symfony
	// PHP application.
	Symfony *symfonyserializer.Serializer
	// Serializer is the JSON serializer of the Go-only transports.
	Serializer messenger.Serializer
}

// TransportFactory builds the transport of a DSN.
type TransportFactory func(dsn string, fc FactoryContext) (messenger.Transport, error)

// TransportFactory registers the factory of the DSNs starting with
// "<scheme>://". It is how a package outside of the framework module — one
// that needs a third-party client library — adds its transport:
//
//	cfg.TransportFactory("amqp", amqptransport.Factory)
//	cfg.Transport("orders", "amqp://guest:guest@localhost:5672/%2f/messages")
//
// The transports of such schemes are created when the application boots,
// once the services are available. A factory for a built-in scheme
// replaces it. Symfony: a service tagged messenger.transport_factory.
func (c *Config) TransportFactory(scheme string, factory TransportFactory) {
	if c.factories == nil {
		c.factories = map[string]TransportFactory{}
	}
	c.factories[strings.ToLower(strings.TrimSuffix(scheme, "://"))] = factory
}

// dsnScheme returns the scheme of a DSN, lowercased, or "".
func dsnScheme(dsn string) string {
	scheme, _, found := strings.Cut(dsn, "://")
	if !found {
		return ""
	}
	return strings.ToLower(scheme)
}

// Transport declares a transport from its DSN: "sync://", "in-memory://",
// or "file://<directory>" (a durable spool directory; a relative directory
// is relative to the project), or "doctrine://default?queue_name=…": the
// messenger_messages table of the application's database, shared with
// Symfony PHP applications (it needs the DatabaseBundle, and the PHP class
// of each message: see PHPClass), or "redis://…" / "rediss://…": a Redis
// stream, shared with Symfony PHP applications the same way (see the
// redistransport package; Redis need not be up at boot). Symfony:
// transports.
func (c *Config) Transport(name, dsn string) {
	if c.transports == nil {
		c.transports = map[string]string{}
	}
	if _, exists := c.transports[name]; !exists {
		c.order = append(c.order, name)
	}
	c.transports[name] = dsn
}

// Route sends the messages of type M to the given transports instead of
// handling them immediately, and makes M serializable so that it can travel
// through them. Symfony: routing.
func Route[M any](c *Config, transports ...string) {
	c.routes = append(c.routes, func(types *messenger.TypeRegistry, routing *messenger.Routing) error {
		if err := messenger.RegisterMessage[M](types); err != nil {
			return err
		}
		messenger.Route[M](routing, transports...)
		return nil
	})
}

// Bundle is the MessengerBundle.
// PHPClass declares the PHP class the message type M travels as on the
// doctrine:// and redis:// transports, which share their table or stream
// with a Symfony PHP application: `App\Message\OrderPaid`. The JSON field
// names of M must be the property names of that class.
//
//	cfg.Transport("go", "doctrine://default?queue_name=go")
//	messengerbundle.Route[OrderPaid](cfg, "go")
//	messengerbundle.PHPClass[OrderPaid](cfg, `App\Message\OrderPaid`)
//
// On the Symfony side the transport must use the serializer
// messenger.transport.symfony_serializer. See the doctrinetransport package.
func PHPClass[M any](c *Config, phpClass string) {
	c.phpClasses = append(c.phpClasses, func(serializer *doctrinetransport.Serializer) error {
		return doctrinetransport.Map[M](serializer, phpClass)
	})
}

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

// runtime holds what the bus, the worker and the commands share.
type runtime struct {
	config     *Config
	handlers   *messenger.HandlerRegistry
	routing    *messenger.Routing
	transports map[string]messenger.Transport
	order      []string
	bus        *messenger.MessageBus
	logger     *slog.Logger

	// The doctrine:// transports need the database, a service that only
	// exists once the container is built: they are created in Boot, like
	// the transports of the factories registered by the application.
	senders    messenger.SenderMap
	doctrine   map[string]string
	deferred   map[string]string
	phpClasses *doctrinetransport.Serializer
	serializer messenger.Serializer
}

// Build implements framework.Bundle.
func (mb *Bundle) Build(b *di.Builder, k *framework.Kernel) error {
	cfg := &Config{}
	for _, configure := range mb.configure {
		configure(cfg)
	}
	di.Autoconfigure[Handler](b, TagHandler)

	rt := &runtime{
		config:     cfg,
		handlers:   messenger.NewHandlerRegistry(),
		routing:    messenger.NewRouting(),
		transports: map[string]messenger.Transport{},
		order:      append([]string(nil), cfg.order...),
		logger:     slog.New(slog.DiscardHandler),
	}
	types := messenger.NewTypeRegistry()
	for _, route := range cfg.routes {
		if err := route(types, rt.routing); err != nil {
			return fmt.Errorf("messenger.routing: %w", err)
		}
	}

	// The sync transport hands messages back to the bus, which is built
	// from the transports: break the cycle with a late-bound bus.
	lateBus := messenger.BusFunc(func(ctx context.Context, message any, stamps ...messenger.Stamp) (messenger.Envelope, error) {
		return rt.bus.Dispatch(ctx, message, stamps...)
	})
	rt.phpClasses = doctrinetransport.NewSerializer()
	for _, declare := range cfg.phpClasses {
		if err := declare(rt.phpClasses); err != nil {
			return fmt.Errorf("messenger: %w", err)
		}
	}
	serializer := messenger.NewJSONSerializer(types)
	senders := messenger.SenderMap{}
	rt.senders, rt.doctrine, rt.deferred, rt.serializer = senders, map[string]string{}, map[string]string{}, serializer
	for _, name := range rt.order {
		dsn := cfg.transports[name]
		if dsn == "" {
			return fmt.Errorf("messenger: the transport %q has an empty DSN; is its environment variable defined?", name)
		}
		if _, custom := cfg.factories[dsnScheme(dsn)]; custom {
			rt.deferred[name] = dsn
			continue
		}
		if (doctrinetransport.Factory{}).Supports(dsn) {
			rt.doctrine[name] = dsn
			continue
		}
		if (redistransport.Factory{}).Supports(dsn) {
			// Needs no service, and connects at its first command: created
			// now, while Redis may well be down.
			transport, err := redistransport.Factory{Serializer: rt.phpClasses}.Create(dsn, messenger.TransportOptions{Name: name})
			if err != nil {
				return fmt.Errorf("messenger: transport %q: %w", name, err)
			}
			rt.transports[name] = transport
			senders[name] = transport
			continue
		}
		transport, err := messenger.NewTransportFromDSN(projectRelativeDSN(dsn, k.ProjectDir()), messenger.TransportOptions{
			Name:       name,
			Serializer: serializer,
			Bus:        lateBus,
		})
		if err != nil {
			return fmt.Errorf("messenger: transport %q: %w", name, err)
		}
		rt.transports[name] = transport
		senders[name] = transport
	}
	if cfg.FailureTransport != "" {
		if _, declared := cfg.transports[cfg.FailureTransport]; !declared {
			return fmt.Errorf("messenger: the failure transport %q is not a declared transport", cfg.FailureTransport)
		}
	}

	rt.bus = messenger.NewBus(
		messenger.AddBusNameStampMiddleware("messenger.bus.default"),
		messenger.SendMessageMiddleware(rt.routing, senders),
		messenger.HandleMessageMiddleware(rt.handlers),
	)
	b.Set(rt)
	b.Set(rt.bus, di.Named("messenger.bus.default"), di.As[messenger.Bus]())

	b.Register(newConsumeCommand, di.Named("console.command.messenger_consume"))
	b.Register(newStatsCommand, di.Named("console.command.messenger_stats"))
	b.Register(newFailedRetryCommand, di.Named("console.command.messenger_failed_retry"))
	return nil
}

// Boot implements framework.Booter: it registers the handlers, which can
// only be built once the container is.
func (mb *Bundle) Boot(c *di.Container) error {
	rt, err := di.Get[*runtime](c)
	if err != nil {
		return err
	}
	if logger, err := di.Get[*slog.Logger](c); err == nil {
		rt.logger = logger
	}
	for _, name := range rt.order {
		dsn, ok := rt.deferred[name]
		if !ok {
			continue
		}
		transport, err := rt.config.factories[dsnScheme(dsn)](dsn, FactoryContext{Name: name, Container: c, Symfony: rt.phpClasses, Serializer: rt.serializer})
		if err == nil && transport == nil {
			err = errors.New("the factory returned no transport")
		}
		if err != nil {
			return fmt.Errorf("messenger: transport %q: %w", name, err)
		}
		rt.transports[name] = transport
		rt.senders[name] = transport
	}
	if len(rt.doctrine) > 0 {
		db, err := di.Get[*database.DB](c)
		if err != nil {
			return fmt.Errorf("messenger: a doctrine:// transport stores its messages in the database of the application: enable the DatabaseBundle: %w", err)
		}
		factory := doctrinetransport.Factory{DB: db, Serializer: rt.phpClasses}
		for _, name := range rt.order {
			dsn, ok := rt.doctrine[name]
			if !ok {
				continue
			}
			transport, err := factory.Create(dsn, messenger.TransportOptions{Name: name})
			if err != nil {
				return fmt.Errorf("messenger: transport %q: %w", name, err)
			}
			rt.transports[name] = transport
			rt.senders[name] = transport
		}
	}
	handlers, err := di.Tagged[Handler](c, TagHandler)
	if err != nil {
		return err
	}
	for _, handler := range handlers {
		handler.RegisterHandlers(rt.handlers)
	}
	return nil
}

// projectRelativeDSN makes the directory of a file:// DSN relative to the
// project rather than to the working directory of the process.
func projectRelativeDSN(dsn, projectDir string) string {
	const scheme = "file://"
	if !strings.HasPrefix(dsn, scheme) {
		return dsn
	}
	rest := strings.TrimPrefix(dsn, scheme)
	dir, query, hasQuery := strings.Cut(rest, "?")
	if dir == "" || strings.HasPrefix(dir, "/") {
		return dsn
	}
	out := scheme + filepath.ToSlash(filepath.Join(projectDir, filepath.FromSlash(dir)))
	if hasQuery {
		out += "?" + query
	}
	return out
}

func (rt *runtime) receiverNames() []string {
	var names []string
	for _, name := range rt.order {
		if _, sync := rt.transports[name].(*messenger.SyncTransport); sync {
			continue
		}
		if name == rt.config.FailureTransport {
			continue
		}
		names = append(names, name)
	}
	return names
}

func (rt *runtime) workerOptions(in *console.Input, io *console.Style) ([]messenger.WorkerOption, error) {
	opts := []messenger.WorkerOption{messenger.WithLogger(rt.logger)}
	if rt.config.Retry != nil {
		opts = append(opts, messenger.WithDefaultRetryStrategy(rt.config.Retry))
	}
	if rt.config.FailureTransport != "" {
		opts = append(opts, messenger.WithFailureTransport(rt.transports[rt.config.FailureTransport]))
	}
	if in.OptionGiven("limit") {
		limit, err := in.OptionInt("limit")
		if err != nil || limit <= 0 {
			return nil, errors.New(`option "limit" must be a positive integer`)
		}
		opts = append(opts, messenger.WithLimit(limit))
	}
	if in.OptionGiven("time-limit") {
		seconds, err := in.OptionInt("time-limit")
		if err != nil || seconds <= 0 {
			return nil, errors.New(`option "time-limit" must be a positive number of seconds`)
		}
		opts = append(opts, messenger.WithTimeLimit(time.Duration(seconds)*time.Second))
	}
	if in.OptionGiven("keepalive") {
		seconds, err := in.OptionInt("keepalive")
		if err != nil || seconds < 0 {
			return nil, errors.New(`option "keepalive" must be a number of seconds, 0 to disable`)
		}
		opts = append(opts, messenger.WithKeepalive(time.Duration(seconds)*time.Second))
	}
	opts = append(opts,
		messenger.OnMessageHandled(func(_ context.Context, env messenger.Envelope) {
			io.Output().WritelnAt(console.VerbosityVerbose, fmt.Sprintf(" <info>✔</info> handled %T", env.Message()))
		}),
		messenger.OnMessageFailed(func(_ context.Context, env messenger.Envelope, err error, willRetry bool) {
			outcome := "giving up"
			if willRetry {
				outcome = "will retry"
			}
			io.Output().Writeln(fmt.Sprintf(" <error>✘</error> %T failed (%s): %s", env.Message(), outcome, console.Escape(err.Error())))
		}),
	)
	return opts, nil
}

func plural(n int) string {
	if n > 1 {
		return "s"
	}
	return ""
}

func newConsumeCommand(rt *runtime) console.Command {
	return console.NewCommand("messenger:consume", "Consume messages", func(ctx context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		names := in.ArgumentArray("receivers")
		if len(names) == 0 {
			names = rt.receiverNames()
		}
		if len(names) == 0 {
			return errors.New("no transport to consume: declare one with Config.Transport")
		}
		receivers := map[string]messenger.Receiver{}
		for _, name := range names {
			transport, ok := rt.transports[name]
			if !ok {
				known := append([]string(nil), rt.order...)
				sort.Strings(known)
				return fmt.Errorf("the receiver %q does not exist; valid receivers are: %s", name, strings.Join(known, ", "))
			}
			if _, sync := transport.(*messenger.SyncTransport); sync {
				return fmt.Errorf("the transport %q is synchronous: its messages are handled when they are dispatched", name)
			}
			receivers[name] = transport
		}
		opts, err := rt.workerOptions(in, io)
		if err != nil {
			return err
		}
		opts = append(opts, messenger.WithReceiverOrder(names...))
		if in.OptionBool("stop-when-empty") {
			opts = append(opts, messenger.WithStopWhenEmpty())
		}

		io.Success(fmt.Sprintf("Consuming messages from transport%s \"%s\".", plural(len(names)), strings.Join(names, ", ")))
		io.Comment("Quit the worker with CONTROL-C. The message being handled is finished first.")
		return messenger.NewWorker(receivers, rt.bus, opts...).Run(ctx)
	}).
		AddArgument("receivers", console.ArgOptional|console.ArgIsArray, "Names of the receivers/transports to consume in order of priority").
		AddOption("limit", "l", console.ValueRequired, "Limit the number of received messages").
		AddOption("time-limit", "t", console.ValueRequired, "The time limit in seconds the worker can handle new messages").
		AddOption("keepalive", "", console.ValueRequired, "Seconds between two keep-alives of the message being handled, so that a slow handler keeps its message (0 disables, default 30)").
		AddOption("stop-when-empty", "", console.ValueNone, "Stop once the transports are empty")
}

func newStatsCommand(rt *runtime) console.Command {
	return console.NewCommand("messenger:stats", "Show the message count for one or more transports", func(ctx context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		if len(rt.order) == 0 {
			io.Warning("No transport is configured: every message is handled synchronously.")
			return nil
		}
		var rows [][]string
		var uncountable []string
		for _, name := range rt.order {
			counter, ok := rt.transports[name].(messenger.MessageCounter)
			if !ok {
				uncountable = append(uncountable, name)
				continue
			}
			count, err := counter.MessageCount(ctx)
			if err != nil {
				return fmt.Errorf("cannot count the messages of %q: %w", name, err)
			}
			rows = append(rows, []string{name, fmt.Sprint(count)})
		}
		io.Table([]string{"Transport", "Count"}, rows)
		io.Comment("The count only includes the messages that are ready to be consumed: delayed and in-flight messages are not counted.")
		if len(uncountable) > 0 {
			io.Note(fmt.Sprintf("Unable to get the message count for: %s.", strings.Join(uncountable, ", ")))
		}
		return nil
	})
}

func newFailedRetryCommand(rt *runtime) console.Command {
	return console.NewCommand("messenger:failed:retry", "Retry the messages of the failure transport", func(ctx context.Context, in *console.Input, out *console.Output) error {
		io := console.NewStyle(in, out)
		name := rt.config.FailureTransport
		if name == "" {
			return errors.New("no failure transport is configured: set Config.FailureTransport")
		}
		transport := rt.transports[name]
		counter, ok := transport.(messenger.MessageCounter)
		if !ok {
			return fmt.Errorf("the failure transport %q cannot count its messages", name)
		}
		count, err := counter.MessageCount(ctx)
		if err != nil {
			return err
		}
		if count == 0 {
			io.Success("No failed messages were found.")
			return nil
		}
		opts, err := rt.workerOptions(in, io)
		if err != nil {
			return err
		}
		// A message that fails again goes back to the failure transport:
		// each one is tried exactly once per run, so a poison message
		// cannot spin the command forever.
		opts = append(opts, messenger.WithLimit(count), messenger.WithStopWhenEmpty())
		io.Comment(fmt.Sprintf("Retrying %d failed message%s.", count, plural(count)))
		if err := messenger.NewWorker(map[string]messenger.Receiver{name: transport}, rt.bus, opts...).Run(ctx); err != nil {
			return err
		}
		left, err := counter.MessageCount(ctx)
		if err != nil {
			return err
		}
		if left > 0 {
			verb := "remain"
			if left == 1 {
				verb = "remains"
			}
			io.Warning(fmt.Sprintf("%d message%s failed again and %s in the failure transport.", left, plural(left), verb))
			return console.Exit(1)
		}
		io.Success("All failed messages were handled.")
		return nil
	}).
		AddOption("limit", "l", console.ValueRequired, "Limit the number of retried messages").
		AddOption("keepalive", "", console.ValueRequired, "Seconds between two keep-alives of the message being handled, so that a slow handler keeps its message (0 disables, default 30)").
		AddOption("time-limit", "t", console.ValueRequired, "The time limit in seconds")
}
