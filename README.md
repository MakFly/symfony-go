# Symfony Go

[![CI](https://github.com/MakFly/symfony-go/actions/workflows/ci.yml/badge.svg)](https://github.com/MakFly/symfony-go/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/MakFly/symfony-go)](https://github.com/MakFly/symfony-go/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/MakFly/symfony-go.svg)](https://pkg.go.dev/github.com/MakFly/symfony-go)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A Go web framework that does for Symfony what [Laravel Go](https://laravel.com/blog/introducing-laravel-for-go) does for Laravel: the same concepts, the same vocabulary and the same developer experience as the PHP framework, written in idiomatic Go on top of the standard library.

> [!NOTE]
> This is an unofficial project. It is not affiliated with, endorsed by or sponsored by Symfony SAS.

> [!WARNING]
> Experimental, pre-1.0 software: APIs change between minor versions, and it has not been audited. Read the [limitations](#limitations) before putting it in front of users.

It is meant as the Go companion of a Symfony PHP application rather than its replacement: the PHP monolith keeps the business rules, and services written with Symfony Go take the work that waits on the network — payment providers, e-mail, webhooks — exchanging messages with it through Symfony Messenger. [`examples/symfony-interop`](examples/symfony-interop) runs both sides together.

## Table of contents

- [Principles](#principles)
- [Getting started](#getting-started)
- [What it looks like](#what-it-looks-like)
- [Architecture](#architecture)
- [Request lifecycle](#request-lifecycle)
- [Symfony to Symfony Go](#symfony-to-symfony-go)
- [What is included](#what-is-included)
- [Working with a Symfony PHP application](#working-with-a-symfony-php-application)
- [Benchmark](#benchmark)
- [Limitations](#limitations)
- [Development](#development)
- [Release history](#release-history)
- [License](#license)

## Principles

- **Built on `net/http`**, with no third-party web framework. The kernel is an `http.Handler`, and a `Request` embeds the standard `*http.Request`.
- **Zero dependencies**: the framework module only uses the standard library. Only the application imports a database driver.
- **Components stay standalone**, as in Symfony: `routing`, `di`, `event`, `console`, `validator`, `messenger`, `database`… work without the framework.
- **One bundle per feature**: the framework only keeps the HTTP core. Templates, validation, security, messaging and the database are bundles you enable in `config/bundles.go`.
- **Idiomatic Go rather than a line-by-line port**: a returned error replaces an exception, a Go type replaces an event name, generics replace magic strings.
- **Explicit wiring**: Go does not scan directories. A service is one line in `config/services.go`; autowiring and autoconfiguration do the rest.
- **Fail at boot**: a missing service, a circular dependency, an invalid route, a required bundle that is not enabled, a weak secret in production — all are reported when the application starts, not on the first request.

## Getting started

Install the `symfony-go` command, the counterpart of the `symfony` command:

```sh
curl -fsSL https://raw.githubusercontent.com/MakFly/symfony-go/main/install.sh | sh
```

Or with Go:

```sh
go install github.com/MakFly/symfony-go/cmd/symfony-go@latest
```

The script downloads the binary of the latest release (macOS and Linux, amd64 and arm64), verifies its SHA-256 checksum and installs it in `~/.local/bin`. On Windows, download the `.zip` from the [releases](https://github.com/MakFly/symfony-go/releases) or use `go install`.

| Variable | Effect |
|---|---|
| `SYMFONY_GO_VERSION=v0.1.5` | Install a specific version instead of the latest one |
| `SYMFONY_GO_INSTALL_DIR=/usr/local/bin` | Install somewhere else than `~/.local/bin` |

Create an application. This needs Go 1.26 or later, and network access to download the framework and the SQLite driver:

```sh
symfony-go new my-project
cd my-project
bin/console migrations:migrate   # creates var/data.db
bin/console server:start         # http://127.0.0.1:8000
go test ./...
```

The `go.mod` of the application requires the framework version that matches the command: `symfony-go` v0.3.0 creates applications on Symfony Go v0.3.0. Pass `--framework-version=v0.2.0` to pick another one.

An application has the MVC structure of a Symfony project:

```
my-project/
├── bin/console              shortcut for `go run .`
├── config/
│   ├── bundles.go           enabled bundles, per environment
│   ├── packages/            configuration of each bundle, and the database driver
│   ├── routes.go            where the routes come from
│   └── services.go          services of the application
├── migrations/              versioned SQL migrations
├── public/                  static files
├── src/
│   ├── kernel.go
│   ├── controller/          C: receives the request, returns the response
│   ├── entity/              M: the business structs
│   ├── repository/          M: data access
│   ├── service/             business logic
│   └── command/  eventsubscriber/
├── templates/               V
├── tests/
├── .env  .env.test
└── main.go                  bin/console and public/index.php in a single binary
```

## What it looks like

The model: an entity is a struct, a repository reads and writes it.

```go
// src/entity/post.go
type Post struct {
	ID        int64     // primary key generated by the database
	Title     string
	Slug      string
	Published bool
	CreatedAt time.Time // column created_at
}

// src/repository/post_repository.go
type PostRepository struct {
	*database.Repository[entity.Post] // Find, FindBy, FindOneBy, Count, Save, Delete…
}

func (r *PostRepository) FindPublished(ctx context.Context) ([]*entity.Post, error) {
	return r.FindBy(ctx, database.Criteria{"published": true}, database.OrderBy("created_at", database.Desc))
}
```

The controller declares its routes next to its actions (the counterpart of `#[Route]` attributes), queries the model and hands the result to the view:

```go
type BlogController struct {
	framework.AbstractController
	posts *repository.PostRepository
}

// Constructor arguments are autowired by type.
func NewBlogController(posts *repository.PostRepository) *BlogController {
	return &BlogController{posts: posts}
}

func (c *BlogController) Routes(r *framework.Routes) {
	blog := r.Group("/blog", "blog_")
	blog.Get("index", "/", c.Index)
	blog.Get("show", "/{slug}", c.Show)
}

func (c *BlogController) Show(r *httpfoundation.Request) (*httpfoundation.Response, error) {
	post, err := c.posts.FindPublishedBySlug(r.Context(), r.Attributes.String("slug"))
	if errors.Is(err, database.ErrNotFound) {
		return nil, c.CreateNotFoundException("Post not found", err)
	}
	if err != nil {
		return nil, err
	}
	return c.Render(r, "blog/show.html.tmpl", framework.TemplateVars{"post": post})
}
```

Services and bundles are plain Go:

```go
// config/services.go
func Services(services *di.Builder) {
	services.Register(repository.NewPostRepository)
	services.Register(controller.NewBlogController)
}

// config/bundles.go
func Bundles(env string) []framework.Bundle {
	return []framework.Bundle{
		framework.NewBundle(packages.Framework),
		templatingbundle.New(packages.Templating),
		validatorbundle.New(),
		databasebundle.New(packages.Database),
	}
}
```

## Architecture

Dependencies only go one way. Components import nothing but the standard library; `framework` knows no bundle; each bundle connects one component to the framework.

```
  ┌───────────────────────────────────────────────────────────────────┐
  │                 application  (generated skeleton)                 │
  └─────────────────────────────────┬─────────────────────────────────┘
                                    │
                                    ▼
  ┌───────────────────────────────────────────────────────────────────┐
  │  templatingbundle   validatorbundle   securitybundle              │
  │  messengerbundle    databasebundle                                │
  └────────────┬───────────────────────────────────────┬──────────────┘
               │                                       │
               ▼                                       │
  ┌──────────────────────────┐                         │
  │        framework         │   kernel, HTTP core,    │
  │                          │   extension contracts   │
  └────────────┬─────────────┘                         │
               │                                       │
               ▼                                       ▼
  ┌───────────────────────────────────────────────────────────────────┐
  │  httpkernel   httpfoundation   routing   di   event   console     │
  │  dotenv   security/csrf                                           │
  │  ───────────────────────────────────────────────────────────────  │
  │  templating   validator   security   messenger   database         │
  │                                                                   │
  │  components: standard library only                                │
  └───────────────────────────────────────────────────────────────────┘
```

`framework` only imports the first row of components. What another bundle provides, it asks the container for through a contract (`framework.Templates`, `framework.Security`, `framework.PayloadValidator`, `framework.ProblemDetailer`), and it names the bundle to enable when nobody implements it.

A bundle plugs in through:

- `Build` and `Boot` to register its services, `Shutdown` to release its resources;
- `Requires` to declare the bundles it needs before it;
- autoconfigured services: controllers, commands, subscribers, voters, message handlers;
- `templatingbundle.Extension` to add functions, global variables and template directories (`@Bundle/…`);
- a routes function the application mounts under the prefix of its choice with `routes.Import("/admin", "admin_", bundle.Routes)`.

## Request lifecycle

The same as HttpKernel, with typed events. Numbers are listener priorities.

```
  http.Request
       │
       ▼
  ┌──────────────────┐   SessionListener (128)   lazy session
  │   RequestEvent   │   FirewallListener (64)   logout
  │  kernel.request  │   RouterListener (32)     route -> attributes
  └────────┬─────────┘   FirewallListener (8)    authentication, access_control
           │
           ▼
  ┌──────────────────┐
  │ ControllerEvent  │   the controller can be replaced or wrapped
  └────────┬─────────┘
           │
           ▼
     controller(r) ──── error or panic ─────┐
           │                                ▼
           │                      ┌──────────────────┐   FirewallListener (1)   401 / 403 / login
           │                      │  ExceptionEvent  │   ErrorListener (-128)   HTML page or problem+json
           │                      └────────┬─────────┘
           ▼                               │
  ┌──────────────────┐                     │
  │  ResponseEvent   │ ◄───────────────────┘
  └────────┬─────────┘   SessionListener (-1000)  save, cookie
           │
           ▼
    response sent  ──►  TerminateEvent
```

## Symfony to Symfony Go

| Symfony | Symfony Go |
|---|---|
| `src/Kernel.php`, `bin/console`, `public/index.php` | `src/kernel.go`, `main.go` (`framework.Run`) |
| `config/bundles.php` | `config/bundles.go` |
| `config/packages/*.yaml` | `config/packages/*.go` (functions receiving a typed config) |
| `services.yaml`, autowiring | `services.Register(constructor)`, autowiring by type |
| `autoconfigure`, tags | autoconfiguration by implemented interface |
| `'@service'`, `'%param%'`, `bind` | `di.Ref`, `di.Param`, `di.Arg` |
| `#[Route('/blog/{slug}', name: 'blog_show')]` | `r.Get("blog_show", "/blog/{slug}", c.Show)` in `Routes()` |
| `{page<\d+>?1}` | identical (RE2 regular expressions) |
| routes of a bundle: `resource`, `prefix` | `routes.Import("/admin", "admin_", bundle.Routes)` |
| `throw $this->createNotFoundException()` | `return nil, c.CreateNotFoundException("…")` |
| `EventSubscriberInterface` | `event.Subscriber` + `event.Listen(d, func(e *Evt) error)` |
| `kernel.request`, `kernel.exception`… | `*httpkernel.RequestEvent`, `*httpkernel.ExceptionEvent`… |
| `#[AsCommand]`, `execute()` | `console.Command`: `Configure` + `Execute(ctx, in, out) error` |
| `SymfonyStyle` | `console.NewStyle(in, out)` |
| Twig `{% extends %}` / `{% block %}` | `{{ extends "base.html.tmpl" }}` / `{{ block }}` / `{{ define }}` |
| Twig extension | a service implementing `templatingbundle.Extension` |
| `path('route', {slug: x})` | `{{ path "route" "slug" .x }}` |
| `app.user`, `app.flashes('ok')`, `csrf_token('id')` | `{{ .app.User }}`, `{{ .app.Flashes "ok" }}`, `{{ $.app.CSRFToken "id" }}` |
| `#[Assert\NotBlank]`, `loadValidatorMetadata()` | `Constraints(m)`: `m.Property(&p.Title, validator.NotBlank{})` |
| `#[MapRequestPayload]` | `c.MapRequestPayload(r, &input)` (400 / 415 / 422) |
| `#[ORM\Entity]`, `#[ORM\Column]` | a struct, snake_case columns or a `db:"…"` tag |
| `ServiceEntityRepository`, `findBy()`, `findOneBy()` | `database.Repository[T]`, `FindBy`, `FindOneBy` |
| `persist()` + `flush()`, `remove()` | `repo.Save(ctx, e)`, `repo.Delete(ctx, e)` |
| `wrapInTransaction()` | `db.Transaction(ctx, func(ctx) error)` |
| `DATABASE_URL`, `doctrine:migrations:migrate` | identical, `migrations:migrate` (alias `doctrine:migrations:migrate`) |
| `security.yaml`: firewalls, `access_control` | `securitybundle.Config`: `sec.Firewall(…)`, `sec.AccessControl(…)` |
| `Voter`, `isGranted()`, `denyAccessUnlessGranted()` | `security.NewVoter[T]`, `c.IsGranted`, `c.DenyAccessUnlessGranted` |
| `#[AsMessageHandler]`, `MessageBusInterface` | `messengerbundle.Handler`, `messenger.Bus` |
| `MESSENGER_TRANSPORT_DSN`, `messenger:consume` | `cfg.Transport("async", dsn)`, `messenger:consume` |
| `doctrine://default?queue_name=…` transport | identical: same table, same message format (see below) |
| `redis://…/stream/group/consumer` transport | identical: same stream entries, shared consumer groups |
| `amqp://…/%2f/messages` transport | identical topology and delay queues, in its own module `messenger/amqptransport` |
| `messenger:consume --keepalive` | `messenger:consume --keepalive=30` (on by default) |
| `HttpClientInterface`, `retry_failed`, `MockHttpClient` | `httpclient.Client`, `httpclient.WithRetry`, `httpclient.MockTransport` |
| `framework.trusted_hosts` | `cfg.TrustedHosts` |
| `WebTestCase`, `KernelBrowser`, `loginUser()` | `framework.BootTest`, `browserkit.Client`, `securitybundle.LoginUser` |
| `.env`, `.env.local`, `.env.$APP_ENV` | identical, same precedence |
| `symfony new` | `symfony-go new` |

## What is included

| Package | Role | Symfony counterpart |
|---|---|---|
| `httpfoundation` | Request, Response, sessions, flash messages, HTTP cache, trusted proxies | HttpFoundation |
| `httpkernel` | lifecycle, events, HTTP errors | HttpKernel |
| `routing` | URL matching and generation | Routing |
| `di` | container, autowiring, autoconfiguration, aliases, tags, parameters | DependencyInjection |
| `event` | typed dispatcher, priorities, subscribers | EventDispatcher |
| `console` | application, commands, input, style, testers | Console |
| `dotenv` | `.env` files and their precedence | Dotenv |
| `templating` | inheritance, includes, namespaces, contextual escaping (on `html/template`) | Twig |
| `validator` | about forty constraints, with Symfony's messages and codes | Validator |
| `security` (+ `passwordhasher`, `csrf`) | users, roles, voters, PBKDF2 hashing, CSRF tokens | Security Core, PasswordHasher, Security CSRF |
| `messenger` | bus, handlers, middleware, `sync`, `in-memory` and `file` transports, worker, retries | Messenger |
| `messenger/symfonyserializer` | the message format of Symfony's JSON serializer: body, PHP class and stamps in headers | `messenger.transport.symfony_serializer` |
| `messenger/doctrinetransport` | transport on Symfony's `messenger_messages` table (PostgreSQL, MySQL, MariaDB, SQLite) | Doctrine Messenger bridge |
| `messenger/redistransport` | transport on Redis Streams and consumer groups, with a built-in client | Redis Messenger bridge |
| `messenger/amqptransport` | transport for RabbitMQ, with Symfony's exchange, queues and delay queues; a separate Go module, as it needs a client library | AMQP Messenger bridge |
| `httpclient` | client for calling other services: timeout, size limit, errors for 4xx/5xx, retries, circuit breaker, mock transport | HttpClient |
| `database` | connection from `DATABASE_URL`, transactions, generic repositories, migrations (SQLite, PostgreSQL, MySQL) | Doctrine DBAL, Migrations, and part of the ORM |
| `framework` | Kernel, FrameworkBundle (HTTP core), `AbstractController`, error pages, commands | FrameworkBundle |
| `templatingbundle` | `Render`, `path`/`url`/`asset` functions, `app` variable, extensions | TwigBundle |
| `validatorbundle` | payload validation, 422 response | `framework.validation` |
| `securitybundle` | firewalls, `form_login`, `json_login`, `http_basic`, `access_token`, logout, `access_control` | SecurityBundle |
| `messengerbundle` | bus, transports from a DSN, worker commands | `framework.messenger` |
| `databasebundle` | connection as a service, migration commands | DoctrineBundle, DoctrineMigrationsBundle |
| `browserkit` | test client with cookies and assertions | BrowserKit, WebTestCase |
| `skeleton`, `cmd/symfony-go` | application skeleton and installer | symfony/skeleton, Symfony CLI |

Commands of the FrameworkBundle: `about`, `debug:router`, `router:match`, `debug:container`, `debug:event-dispatcher`, `lint:container`, `server:start`, `secret:generate`. Bundles add `lint:templates`, `migrations:migrate`, `migrations:status`, `migrations:rollback`, `messenger:consume`, `messenger:stats`, `messenger:failed:retry`.

## Working with a Symfony PHP application

A Symfony Go service and a Symfony PHP application that share a database can send messages to each other: the `doctrine://` transport of Symfony Go reads and writes the `messenger_messages` table of Symfony's Doctrine transport, with the same claiming query and the same message format.

```
  ┌───────────────┐   OrderPaid     ┌──────────────────────┐                ┌──────────────┐
  │               │ ──────────────► │  messenger_messages  │ ─────────────► │              │      ┌────────────┐
  │  Symfony PHP  │                 │   queue_name = go    │                │  Symfony Go  │ ───► │  provider  │
  │               │                 ├──────────────────────┤                │              │ HTTP └────────────┘
  │               │ ◄────────────── │   queue_name = php   │ ◄───────────── │              │
  └───────────────┘   ReceiptSent   └──────────────────────┘                └──────────────┘
```

On the PHP side, the transports use the JSON serializer (the default one writes PHP's own format, which only PHP reads):

```yaml
# config/packages/messenger.yaml
framework:
    messenger:
        transports:
            go:
                dsn: 'doctrine://default?queue_name=go'
                serializer: messenger.transport.symfony_serializer
        routing:
            App\Message\OrderPaid: go
```

On the Go side, each message type declares the PHP class it travels as, and its JSON names are the PHP property names:

```go
type OrderPaid struct {
	OrderID int    `json:"orderId"`
	Email   string `json:"email"`
}

messengerbundle.New(func(cfg *messengerbundle.Config) {
	cfg.Transport("go", "doctrine://default?queue_name=go")
	messengerbundle.PHPClass[OrderPaid](cfg, `App\Message\OrderPaid`)
})
```

Two other transports speak to Symfony the same way, when the applications do not share a database:

```go
// Redis Streams: built in.
cfg.Transport("go", "redis://localhost:6379/messages/symfony")

// RabbitMQ: its own module, as it needs a client library.
//   go get github.com/MakFly/symfony-go/messenger/amqptransport
cfg.TransportFactory("amqp", amqptransport.Factory) // and "amqps" for TLS
cfg.Transport("go", "amqp://guest:guest@localhost:5672/%2f/messages")
```

Each has its own check against a real Symfony application, next to its code: `messenger/redistransport/interop` and `messenger/amqptransport/interop`.

Then `bin/console messenger:consume go` handles what PHP dispatched. A handler that calls a third party uses `httpclient`, which retries what is safe to retry and stops calling a service that is down:

```go
resp, err := provider.Post(ctx, "receipts", httpclient.JSON(payload), httpclient.IdempotencyKey(orderID))
```

[`examples/symfony-interop`](examples/symfony-interop) is this scenario with a real Symfony application built from the official skeleton, a Go service and a stand-in provider; `./run.sh` runs it and checks the outcome, on PostgreSQL or on MySQL (`DB=mysql`), and the CI runs both on every push.

Delivery is at least once: a handler must tolerate being run twice. A message sent inside `db.Transaction` is stored if and only if the transaction commits.

## Benchmark

Two twin applications — same routes, same templates, same validation rules, same query on the same SQLite file — one served by Symfony Go, the other by Symfony 8.1 on FrankenPHP, in classic mode and in worker mode.

**In one sentence:** on what belongs to the framework (routing, controller, JSON, templates, validation), Symfony Go handles 2 to 7 times more requests than Symfony PHP in worker mode with 20 times less memory at rest; on the route that reads SQLite, the two are level on throughput and PHP has the better tail latency.

Measured on 4 December 2026: median of 3 runs of 6 seconds, server limited to 4 cores, Go 1.27.4 against PHP 8.5.13, FrankenPHP 1.14.1 and Symfony 8.1.13.

### Throughput at 64 concurrent connections

| Scenario | Symfony Go | PHP worker | PHP classic | Go vs worker |
|---|---:|---:|---:|---:|
| Plain text `GET /plaintext` | 137,031 req/s | 31,555 | 13,369 | 4.3× |
| JSON `GET /json` | 115,313 | 31,417 | 13,614 | 3.7× |
| Template `GET /hello/{name}` | 56,176 | 24,331 | 11,195 | 2.3× |
| Validation `POST /api/validate` | 67,748 | 18,466 | 8,358 | 3.7× |
| Database + template `GET /posts` | 7,580 | 8,634 | 5,756 | 0.9× |

### Latency at 64 concurrent connections (p50 / p99, in ms)

| Scenario | Symfony Go | PHP worker | PHP classic |
|---|---:|---:|---:|
| Plain text | 0.16 / 5.3 | 1.97 / 5.0 | 4.61 / 12 |
| JSON | 0.17 / 6.0 | 1.99 / 4.9 | 4.54 / 11 |
| Template | 0.27 / 9.1 | 2.54 / 6.5 | 5.36 / 15 |
| Validation | 0.24 / 8.0 | 2.92 / 12 | 7.15 / 20 |
| Database + template | 3.87 / 44 | 7.11 / 18 | 11 / 22 |

### The database route at three load levels

| Connections | Symfony Go | PHP worker | p99 Go | p99 PHP worker |
|---:|---:|---:|---:|---:|
| 1 | 2,887 req/s | 2,540 | 3.9 ms | 0.6 ms |
| 64 | 7,580 | 8,634 | 44 ms | 18 ms |
| 256 | 12,248 | 10,529 | 95 ms | 51 ms |

### Memory, startup, image size

| Target | Memory at rest | Memory after load | Start to first response | Image |
|---|---:|---:|---:|---:|
| Symfony Go | 3 MB | 42 MB | 128 ms | 20 MB |
| Symfony PHP (worker) | 68 MB | 138 MB | 286 ms | 977 MB |
| Symfony PHP (classic) | 65 MB | 139 MB | 278 ms | 977 MB |

### How to read it

- **The framework itself is clearly faster in Go.** Without a database, the gap with worker mode goes from 2.3× (template) to 4.3× (plain text) at 64 connections, and widens at 256 connections (4.3× to 7.3×): PHP levels off around 31,000 requests per second while Go keeps climbing to 210,000.
- **Worker mode matters a lot for PHP.** It roughly doubles the throughput of classic mode. Comparing Go to classic mode alone would show a 5× to 14× gap, which would not be honest.
- **With SQLite, the gap disappears.** Throughput is in the same range on both sides (Go ahead at 1 and 256 connections, PHP ahead at 64), and Go's tail latency is 2 to 7 times worse. The CPU profile of the route shows half of the time going to system calls of the pure-Go SQLite driver (`modernc.org/sqlite`), in WAL locking. PHP uses the C SQLite library.
- **Go's tail latency is not better than PHP worker's** on the routes without a database (p99 of 5 to 9 ms against 5 to 12 ms), even though its median is ten times lower: measurements are taken at saturation.

> [!IMPORTANT]
> Read these numbers with their limits in mind:
>
> - **One machine**, an Apple Silicon laptop running Docker in a virtual machine; the server and the load generator share it, and there is no real network.
> - **SQLite only**, which is the least favourable case for Go (pure-Go driver against a C library). PostgreSQL and MySQL were not measured.
> - **Tiny requests**: small responses, no session, no authentication. A real application spends most of its time in I/O, where the gap between frameworks weighs less.
> - **Image sizes are not comparable as they are**: the PHP image is built in a single stage and keeps Composer and the build tools; the FrankenPHP base image alone is 853 MB.
> - **Three runs of six seconds** are enough to see 2× gaps, not to settle a 10 to 15 % one, such as on the database route.

Both sides run in production mode: OPcache without revalidation, preloading, authoritative class map and a warmed-up cache for PHP; a static binary for Go. Responses were checked to be equivalent before measuring, and worker mode was checked to be really active.

Reproduce it with Docker and Python 3 (about fifteen minutes):

```sh
cd benchmarks && ./run.sh
```

The full method, the tables for 1, 64 and 256 connections and the raw output of the load generator are in [`benchmarks/`](benchmarks/README.md) (in French).

## Limitations

- **`database` is a mapper, not an ORM**: no unit of work, no identity map, no lazy loading, no relation handling, no composite keys. Reading a related entity is a second, explicit query.
- **MySQL and MariaDB do not undo a failed migration.** SQLite, PostgreSQL, MySQL 8.4 and MariaDB 11 are all tested against a real server, but on the last two a schema change is committed at once: a migration that fails halfway stays partially applied, and the error says so. For the same reason the `doctrine://` transport never creates its table inside a transaction there: call `Setup` at start-up if your first message is sent inside `db.Transaction`.
- **Code review**: the security, validation and messaging code has been reviewed once, with fixes; the review of `console` was only partial. Nothing has had an independent audit.
- **Missing components**: Form, Translation, Mailer, Cache, Serializer, HttpClient, Scheduler, Workflow, the profiler and debug toolbar, `make:*` commands.
- **Security**: no "remember me", no login throttling, no impersonation (`switch_user`). Put a rate limiter in front of the login endpoint. Logout answers any request to its path, without CSRF token, as Symfony does by default.
- **Sessions**: no locking; two concurrent requests from the same visitor overwrite each other, the last one saved wins.
- **Messenger**: delivery is at least once on every transport, so a handler must tolerate being run twice. A worker that dies keeps its message until the transport's redelivery timeout; a handler that is merely slow keeps it through keep-alives, on by default (file, database, Redis).
- **Compatibility with Symfony is checked against two versions**: 7.4, the long-term support release, and the latest stable one (8.1 at the time of writing), with a real application of each on every transport. Older versions were not run.
- **Redis transport**: a single server only — no Sentinel, no Cluster — and only the PHP serializer of phpredis or none. Each worker needs its own consumer name: Go generates one, PHP workers must set the `consumer` option themselves.
- **AMQP transport**: configured from the DSN only, and it refuses the Symfony options it does not support (exchange bindings and flags, queue flags, `persistent`, the read, write and RPC timeouts, `sasl_method`). Delays are capped at about 48 days, RabbitMQ's limit, and a handler slower than the broker's `consumer_timeout` has its message delivered again: AMQP has no keep-alive.
- **HttpClient**: responses are read entirely in memory, there is no streaming and no multiplexing.
- **Templates**: the syntax is that of `html/template`, not Twig (no `|` filters, no `parent()`).
- **Hashing**: PBKDF2-SHA256 only, because bcrypt and argon2 are not in the standard library.
- **Container**: it relies on reflection; a wiring mistake shows up at boot, not at compile time.
- **The tests of the skeleton only run in a generated application**, because the framework module ships no driver: in this repository they are skipped, and the test of `skeleton` generates an application and runs them.

## Development

To work on the framework itself, build the command from a clone: it then points the applications it creates at that clone with a `replace` directive.

```sh
git clone https://github.com/MakFly/symfony-go.git && cd symfony-go
go build -o bin/symfony-go ./cmd/symfony-go
bin/symfony-go new ../my-project   # or --framework=<directory> with any build of the command
```

Checks:

```sh
gofmt -l .                                      # no output expected
go vet ./...
go test -race ./...                             # downloads the SQLite driver on the first run
go test -short ./...                            # offline: skips the generated application
(cd database/sqlitetest && go test -race ./...) # the data layer and the doctrine transport against a real SQLite
```

Against PostgreSQL and MySQL (or MariaDB), with throw-away servers:

```sh
docker run -d --name sfgo-pg -e POSTGRES_PASSWORD=postgres -p 127.0.0.1:55432:5432 postgres:17-alpine
(cd database/pgtest && TEST_POSTGRES_URL=postgresql://postgres:postgres@127.0.0.1:55432/postgres go test -race ./...)

docker run -d --name sfgo-mysql -e MYSQL_ROOT_PASSWORD=root -p 127.0.0.1:53306:3306 mysql:8.4
(cd database/mysqltest && TEST_MYSQL_URL=mysql://root:root@127.0.0.1:53306/mysql go test -race ./...)

examples/symfony-interop/run.sh                 # both frameworks, end to end, on PostgreSQL (Docker)
DB=mysql examples/symfony-interop/run.sh        # the same on MySQL
SYMFONY=7.4 examples/symfony-interop/run.sh     # against Symfony 7.4 instead of the latest stable version
```

The Redis and RabbitMQ transports, against real servers and against a real Symfony application:

```sh
docker run -d --name sfgo-redis -p 127.0.0.1:56379:6379 redis:7-alpine
TEST_REDIS_URL=redis://127.0.0.1:56379 go test -race ./messenger/redistransport/... ./messengerbundle/
messenger/redistransport/interop/run.sh

docker run -d --name sfgo-rabbit -p 127.0.0.1:55672:5672 rabbitmq:4-management-alpine
(cd messenger/amqptransport && TEST_AMQP_URL=amqp://guest:guest@127.0.0.1:55672/ go test -race ./...)
messenger/amqptransport/interop/run.sh
```

Each of these scripts takes `SYMFONY=7.4` too, prints the version of Symfony the PHP image really holds, and fails if it is not the one asked for.

The test of `skeleton` installs an application in a temporary directory, then runs `go mod tidy`, `go vet`, `go test` and the migration commands in it: a generated application is verified on every run.

`database/sqlitetest`, `database/pgtest` and `database/mysqltest` are separate Go modules: they need a driver, which the framework module must not ship. So is `messenger/amqptransport`, the one package applications import that has a third-party dependency.

Two scripts verify the distribution without publishing anything:

```sh
scripts/test-install.sh     # install.sh against a fake release served on localhost, refusals included
scripts/e2e-published.sh    # release rehearsal: a tag in a throw-away repository, go install, symfony-go new, tests
```

The release procedure is described in [`RELEASING.md`](RELEASING.md) (in French).

## Release history

What each version brought, most recent first. The binaries and their checksums are on the [releases page](https://github.com/MakFly/symfony-go/releases).

### Unreleased

Nothing yet.

### v0.1.5 — 4 December 2026

No change in the framework: `messenger/amqptransport` stays at v0.1.4.

- **Symfony 7.4**: the examples and the transport checks run against a real Symfony 7.4 application as well as the latest stable version (`SYMFONY=7.4 ./run.sh`), in the CI too. No change was needed in the transports.

### v0.1.4 — 4 December 2026

- **Redis transport** (`redis://`): Redis Streams and consumer groups, compatible with Symfony's Redis transport, with a client written on the standard library.
- **AMQP transport** (`amqp://`), in its own module `messenger/amqptransport` (tagged `messenger/amqptransport/v0.1.4`): compatible with Symfony's AMQP transport, delayed messages and retries included.
- **Keep-alive**: a worker keeps the message a slow handler is working on, every 30 seconds by default (`messenger:consume --keepalive`), instead of letting it be delivered to a second worker.
- `messengerbundle`: `cfg.TransportFactory` lets a package outside of the framework add its transport.
- Fixes in `messenger`: an undecodable message parked in the failure transport keeps its origin, and no longer spins when that transport is consumed with itself.

To check before upgrading:

- **`Length` now measures the empty string**, as Symfony does: `Length{Min: 12}` rejects `""`, and therefore a `string` field missing from the input. Use a `*string` for an optional field with a minimum length.
- **The 422 response no longer echoes values**: `{{ value }}` and `{{ compared_value }}` are shown as `***` in `title` and `detail` and removed from `parameters`, so that a password confirmation does not send the password back. The full message stays available server-side.
- A value of the wrong type in loosely typed input (`any`, `map[string]any`) is a violation answered 422, and a payload nested too deeply is a 400; both were a 500.
- Keep-alive is on by default: a long handler adds one write to its transport every 30 seconds. `--keepalive=0` turns it off.

### v0.1.3 — 4 December 2026

There is no v0.1.2.

- **MySQL and MariaDB**: the data layer and the `doctrine://` Messenger transport are tested against MySQL 8.4 and MariaDB 11, and the transport now supports them. The example with Symfony PHP runs on MySQL as well (`DB=mysql`).
- A migration that fails on MySQL or MariaDB says that it may be partially applied.

### v0.1.1 — 4 December 2026

- **Security fixes.** `access_control` rules now apply to paths no firewall handles, which answer 401 instead of being served to everyone; a rule restricted to `GET` also covers `HEAD`. `EqualTo` and `IdenticalTo` fail when the compared field is absent instead of being switched off. If you relied on the previous behaviour of `access_control`, review your rules before upgrading.
- **Working with Symfony PHP**: the `doctrine://` Messenger transport (PostgreSQL, SQLite), on the table and in the format of Symfony's Doctrine transport; `examples/symfony-interop`.
- **`httpclient`**: timeout, response size limit, errors for 4xx and 5xx, retries, circuit breaker, mock transport.
- **`TrustedHosts`** option, the counterpart of `trusted_hosts`.
- PostgreSQL tested against a real server.
- Fixes in `validator` (`Unique`, `JSON`, `URL`, `Date`, `DivisibleBy`), `messenger` (replay from the failure transport, retry delays) and `console` (combined short options, wide characters, concurrent output).

### v0.1.0 — 4 December 2026

- First release: the components, the framework and its bundles, the `symfony-go` command and the application skeleton, `install.sh`, and the benchmark against Symfony PHP.

## License

[MIT](LICENSE).
