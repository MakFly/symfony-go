# Symfony Go

Un framework web Go qui fait pour Symfony ce que [Laravel Go](https://laravel.com/blog/introducing-laravel-for-go) fait pour Laravel : les mêmes concepts, le même vocabulaire et la même expérience de développement que le framework PHP, écrits en Go idiomatique sur la bibliothèque standard.

Projet non officiel, sans lien avec Symfony SAS.

## Principes

- **Bâti sur `net/http`**, sans framework web tiers. Le kernel est un `http.Handler`, une `Request` embarque le `*http.Request` standard.
- **Zéro dépendance** : le module du framework n'utilise que la bibliothèque standard. Seule l'application importe un pilote de base de données.
- **Les composants restent autonomes**, comme chez Symfony : `routing`, `di`, `event`, `console`, `validator`, `messenger`, `database`… s'utilisent sans le framework.
- **Un bundle par fonctionnalité** : le framework ne garde que le cœur HTTP. Templates, validation, sécurité, messagerie et base de données sont des bundles qu'on active dans `config/bundles.go`.
- **Go idiomatique plutôt que portage ligne à ligne** : une erreur retournée remplace une exception, un type Go remplace un nom d'événement, les génériques remplacent les chaînes magiques.
- **Câblage explicite** : Go ne scanne pas les dossiers. Un service est une ligne dans `config/services.go` ; l'autowiring et l'autoconfiguration font le reste.
- **Échec au démarrage** : service manquant, dépendance circulaire, route invalide, bundle requis absent, secret faible en production — tout est signalé au boot, pas à la première requête.

## Démarrage

Installer la commande `symfony-go`, l'équivalent de la commande `symfony` :

```sh
curl -fsSL https://raw.githubusercontent.com/MakFly/symfony-go/main/install.sh | sh
# ou, avec Go :
go install github.com/MakFly/symfony-go/cmd/symfony-go@latest
```

Le script télécharge le binaire de la dernière version publiée (macOS et Linux, amd64 et arm64), vérifie sa somme de contrôle SHA-256 et l'installe dans `~/.local/bin`. Sous Windows, prendre le `.zip` des [Releases](https://github.com/MakFly/symfony-go/releases) ou passer par `go install`. `SYMFONY_GO_VERSION=v0.1.0` installe une version précise, `SYMFONY_GO_INSTALL_DIR` change le dossier.

Créer une application (Go 1.26 ou plus récent ; le réseau est requis pour télécharger le framework et le pilote SQLite) :

```sh
symfony-go new mon-projet
cd mon-projet
bin/console migrations:migrate                # crée var/data.db
bin/console server:start                      # http://127.0.0.1:8000
go test ./...
```

Le `go.mod` de l'application exige la version du framework qui correspond à celle de la commande : `symfony-go` v0.3.0 crée des applications en Symfony Go v0.3.0. `--framework-version=v0.2.0` en choisit une autre.

Pour travailler sur le framework lui-même, construire la commande depuis un clone : elle fait alors pointer les applications vers ce clone par une directive `replace`.

```sh
go build -o bin/symfony-go ./cmd/symfony-go
bin/symfony-go new ../mon-projet              # ou --framework=<dossier> avec n'importe quelle version de la commande
```

Une application a la structure MVC d'un projet Symfony :

```
mon-projet/
├── bin/console              raccourci de `go run .`
├── config/
│   ├── bundles.go           bundles activés, par environnement
│   ├── packages/            configuration de chaque bundle, et pilote de base de données
│   ├── routes.go            origine des routes
│   └── services.go          services de l'application
├── migrations/              migrations SQL versionnées
├── public/                  fichiers statiques
├── src/
│   ├── kernel.go
│   ├── controller/          C : reçoit la requête, renvoie la réponse
│   ├── entity/              M : les structs métier
│   ├── repository/          M : l'accès aux données
│   ├── service/             logique métier
│   └── command/  eventsubscriber/
├── templates/               V
├── tests/
├── .env  .env.test
└── main.go                  bin/console et public/index.php en un seul binaire
```

## À quoi ça ressemble

Le modèle : une entité est une struct, un dépôt la lit et l'écrit.

```go
// src/entity/post.go
type Post struct {
	ID        int64     // clé primaire générée par la base
	Title     string
	Slug      string
	Published bool
	CreatedAt time.Time // colonne created_at
}

// src/repository/post_repository.go
type PostRepository struct {
	*database.Repository[entity.Post] // Find, FindBy, FindOneBy, Count, Save, Delete…
}

func (r *PostRepository) FindPublished(ctx context.Context) ([]*entity.Post, error) {
	return r.FindBy(ctx, database.Criteria{"published": true}, database.OrderBy("created_at", database.Desc))
}
```

Le contrôleur déclare ses routes à côté de ses actions (l'équivalent des attributs `#[Route]`), interroge le modèle et passe le résultat à la vue :

```go
type BlogController struct {
	framework.AbstractController
	posts *repository.PostRepository
}

// Les arguments du constructeur sont autowirés d'après leur type.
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
		return nil, c.CreateNotFoundException("Article introuvable", err)
	}
	if err != nil {
		return nil, err
	}
	return c.Render(r, "blog/show.html.tmpl", framework.TemplateVars{"post": post})
}
```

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

Les dépendances ne vont que dans un sens. Les composants n'importent que la bibliothèque standard ; `framework` ne connaît aucun bundle ; chaque bundle relie un composant au framework.

```
  ┌───────────────────────────────────────────────────────────────────┐
  │                 application  (squelette généré)                   │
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
  │        framework         │   kernel, cœur HTTP,    │
  │                          │   contrats d'extension  │
  └────────────┬─────────────┘                         │
               │                                       │
               ▼                                       ▼
  ┌───────────────────────────────────────────────────────────────────┐
  │  httpkernel   httpfoundation   routing   di   event   console     │
  │  dotenv   security/csrf                                           │
  │  ───────────────────────────────────────────────────────────────  │
  │  templating   validator   security   messenger   database         │
  │                                                                   │
  │  composants : bibliothèque standard uniquement                    │
  └───────────────────────────────────────────────────────────────────┘
```

`framework` n'importe que la première ligne de composants. Ce qu'un autre bundle fournit, il le demande au conteneur à travers un contrat (`framework.Templates`, `framework.Security`, `framework.PayloadValidator`, `framework.ProblemDetailer`) et nomme le bundle à activer quand personne ne l'implémente.

Un bundle s'intègre par :

- `Build` et `Boot` pour enregistrer ses services, `Shutdown` pour libérer ses ressources ;
- `Requires` pour déclarer les bundles dont il a besoin avant lui ;
- des services autoconfigurés : contrôleurs, commandes, subscribers, voters, handlers de messages ;
- `templatingbundle.Extension` pour ajouter fonctions, variables globales et dossiers de templates (`@Bundle/…`) ;
- une fonction de routes que l'application monte sous le préfixe de son choix avec `routes.Import("/admin", "admin_", bundle.Routes)`.

## Cycle de vie d'une requête

Le même que celui de HttpKernel, avec des événements typés :

```
  http.Request
       │
       ▼
  ┌──────────────────┐   SessionListener (128)   session paresseuse
  │   RequestEvent   │   FirewallListener (64)   logout
  │  kernel.request  │   RouterListener (32)     route -> attributs
  └────────┬─────────┘   FirewallListener (8)    authentification, access_control
           │
           ▼
  ┌──────────────────┐
  │ ControllerEvent  │   le contrôleur peut être remplacé ou enveloppé
  └────────┬─────────┘
           │
           ▼
     contrôleur(r) ──── erreur ou panic ────┐
           │                                ▼
           │                      ┌──────────────────┐   FirewallListener (1)   401 / 403 / login
           │                      │  ExceptionEvent  │   ErrorListener (-128)   page HTML ou problem+json
           │                      └────────┬─────────┘
           ▼                               │
  ┌──────────────────┐                     │
  │  ResponseEvent   │ ◄───────────────────┘
  └────────┬─────────┘   SessionListener (-1000)  sauvegarde, cookie
           │
           ▼
   réponse envoyée  ──►  TerminateEvent
```

## Correspondance Symfony → Symfony Go

| Symfony | Symfony Go |
|---|---|
| `src/Kernel.php`, `bin/console`, `public/index.php` | `src/kernel.go`, `main.go` (`framework.Run`) |
| `config/bundles.php` | `config/bundles.go` |
| `config/packages/*.yaml` | `config/packages/*.go` (fonctions recevant une config typée) |
| `services.yaml`, autowiring | `services.Register(constructeur)`, autowiring par type |
| `autoconfigure`, tags | autoconfiguration par interface implémentée |
| `'@service'`, `'%param%'`, `bind` | `di.Ref`, `di.Param`, `di.Arg` |
| `#[Route('/blog/{slug}', name: 'blog_show')]` | `r.Get("blog_show", "/blog/{slug}", c.Show)` dans `Routes()` |
| `{page<\d+>?1}` | identique (expressions régulières RE2) |
| routes d'un bundle : `resource`, `prefix` | `routes.Import("/admin", "admin_", bundle.Routes)` |
| `throw $this->createNotFoundException()` | `return nil, c.CreateNotFoundException("…")` |
| `EventSubscriberInterface` | `event.Subscriber` + `event.Listen(d, func(e *Evt) error)` |
| `kernel.request`, `kernel.exception`… | `*httpkernel.RequestEvent`, `*httpkernel.ExceptionEvent`… |
| `#[AsCommand]`, `execute()` | `console.Command` : `Configure` + `Execute(ctx, in, out) error` |
| `SymfonyStyle` | `console.NewStyle(in, out)` |
| Twig `{% extends %}` / `{% block %}` | `{{ extends "base.html.tmpl" }}` / `{{ block }}` / `{{ define }}` |
| extension Twig | service implémentant `templatingbundle.Extension` |
| `path('route', {slug: x})` | `{{ path "route" "slug" .x }}` |
| `app.user`, `app.flashes('ok')`, `csrf_token('id')` | `{{ .app.User }}`, `{{ .app.Flashes "ok" }}`, `{{ $.app.CSRFToken "id" }}` |
| `#[Assert\NotBlank]`, `loadValidatorMetadata()` | `Constraints(m)` : `m.Property(&p.Title, validator.NotBlank{})` |
| `#[MapRequestPayload]` | `c.MapRequestPayload(r, &input)` (400 / 415 / 422) |
| `#[ORM\Entity]`, `#[ORM\Column]` | struct, colonnes en snake_case ou tag `db:"…"` |
| `ServiceEntityRepository`, `findBy()`, `findOneBy()` | `database.Repository[T]`, `FindBy`, `FindOneBy` |
| `persist()` + `flush()`, `remove()` | `repo.Save(ctx, e)`, `repo.Delete(ctx, e)` |
| `wrapInTransaction()` | `db.Transaction(ctx, func(ctx) error)` |
| `DATABASE_URL`, `doctrine:migrations:migrate` | identique, `migrations:migrate` (alias `doctrine:migrations:migrate`) |
| `security.yaml` : firewalls, `access_control` | `securitybundle.Config` : `sec.Firewall(…)`, `sec.AccessControl(…)` |
| `Voter`, `isGranted()`, `denyAccessUnlessGranted()` | `security.NewVoter[T]`, `c.IsGranted`, `c.DenyAccessUnlessGranted` |
| `#[AsMessageHandler]`, `MessageBusInterface` | `messengerbundle.Handler`, `messenger.Bus` |
| `MESSENGER_TRANSPORT_DSN`, `messenger:consume` | `cfg.Transport("async", dsn)`, `messenger:consume` |
| `WebTestCase`, `KernelBrowser`, `loginUser()` | `framework.BootTest`, `browserkit.Client`, `securitybundle.LoginUser` |
| `.env`, `.env.local`, `.env.$APP_ENV` | identique, même ordre de priorité |
| `symfony new` | `symfony-go new` |

## Ce qui est livré

| Paquet | Rôle | Équivalent Symfony |
|---|---|---|
| `httpfoundation` | Request, Response, sessions, flash, cache HTTP, proxys de confiance | HttpFoundation |
| `httpkernel` | cycle de vie, événements, erreurs HTTP | HttpKernel |
| `routing` | correspondance et génération d'URL | Routing |
| `di` | conteneur, autowiring, autoconfiguration, alias, tags, paramètres | DependencyInjection |
| `event` | dispatcher typé, priorités, subscribers | EventDispatcher |
| `console` | application, commandes, entrées, style, testeurs | Console |
| `dotenv` | fichiers `.env` et leur priorité | Dotenv |
| `templating` | héritage, inclusions, espaces de noms, échappement contextuel (sur `html/template`) | Twig |
| `validator` | une quarantaine de contraintes, messages et codes de Symfony | Validator |
| `security` (+ `passwordhasher`, `csrf`) | utilisateurs, rôles, voters, hachage PBKDF2, jetons CSRF | Security Core, PasswordHasher, Security CSRF |
| `messenger` | bus, handlers, middleware, transports `sync`, `in-memory`, `file`, worker, retries | Messenger |
| `database` | connexion par `DATABASE_URL`, transactions, dépôts génériques, migrations (SQLite, PostgreSQL, MySQL) | Doctrine DBAL, Migrations, et une part de l'ORM |
| `framework` | Kernel, FrameworkBundle (cœur HTTP), `AbstractController`, pages d'erreur, commandes | FrameworkBundle |
| `templatingbundle` | `Render`, fonctions `path`/`url`/`asset`, variable `app`, extensions | TwigBundle |
| `validatorbundle` | validation des payloads, réponse 422 | `framework.validation` |
| `securitybundle` | firewalls, `form_login`, `json_login`, `http_basic`, `access_token`, logout, `access_control` | SecurityBundle |
| `messengerbundle` | bus, transports par DSN, commandes du worker | `framework.messenger` |
| `databasebundle` | connexion en service, commandes de migration | DoctrineBundle, DoctrineMigrationsBundle |
| `browserkit` | client de test avec cookies et assertions | BrowserKit, WebTestCase |
| `skeleton`, `cmd/symfony-go` | squelette d'application et installateur | symfony/skeleton, Symfony CLI |

Commandes du FrameworkBundle : `about`, `debug:router`, `router:match`, `debug:container`, `debug:event-dispatcher`, `lint:container`, `server:start`, `secret:generate`. Les bundles ajoutent `lint:templates`, `migrations:migrate`, `migrations:status`, `migrations:rollback`, `messenger:consume`, `messenger:stats`, `messenger:failed:retry`.

## Performances

Un benchmark compare Symfony Go à Symfony 8.1 sur FrankenPHP, avec deux applications jumelles ; la méthode, les chiffres et leurs limites sont dans [`benchmarks/`](benchmarks/README.md). En résumé, à 64 connexions sur 4 cœurs : 2,3 à 4,3 fois plus de requêtes que PHP en mode worker sur les routes sans base de données, jeu égal sur la route qui lit SQLite, et 3 Mo de mémoire au repos contre 68.

## Limites

- **`database` est un mapper, pas un ORM** : pas d'unité de travail, pas d'identity map, pas de chargement paresseux, pas de gestion des relations ni de clés composites. Lire une entité liée est une seconde requête explicite.
- **Seul SQLite est testé contre une vraie base.** Le SQL généré pour PostgreSQL et MySQL est vérifié par des tests unitaires, pas exécuté sur un serveur. Sous MySQL, une migration qui échoue en cours de route reste partiellement appliquée (le DDL n'y est pas transactionnel).
- **Les tests du squelette ne s'exécutent que dans une application générée**, car le module du framework n'embarque aucun pilote : dans ce dépôt ils sont ignorés, et c'est le test de `skeleton` qui génère une application et les lance.
- **Composants absents** : Form, Translation, Mailer, Cache, Serializer, HttpClient, Scheduler, Workflow, profiler et barre de débogage, commandes `make:*`.
- **Sécurité** : pas de « remember me », pas de limitation des tentatives de connexion, pas d'usurpation d'identité (`switch_user`). Placez un limiteur de débit devant le point de connexion.
- **Sessions** : pas de verrou ; deux requêtes simultanées du même visiteur s'écrasent, la dernière sauvegardée gagne.
- **Messenger** : le seul transport durable est un répertoire local (`file://`) ; pas d'AMQP, Redis ni base de données.
- **Templates** : la syntaxe est celle de `html/template`, pas celle de Twig (pas de filtres en `|`, pas de `parent()`).
- **Hachage** : PBKDF2-SHA256 uniquement, car bcrypt et argon2 ne sont pas dans la bibliothèque standard.
- **Conteneur** : il repose sur la réflexion ; une erreur de câblage apparaît au démarrage, pas à la compilation.

## Vérification

```sh
gofmt -l .                                      # aucune sortie attendue
go vet ./...
go test -race ./...                             # télécharge le pilote SQLite au premier passage
go test -short ./...                            # sans réseau : saute l'application générée
(cd database/sqlitetest && go test -race ./...) # la couche données contre un vrai SQLite
```

Le test de `skeleton` installe une application dans un dossier temporaire, puis y exécute `go mod tidy`, `go vet`, `go test` et les commandes de migration : une application générée est donc vérifiée à chaque passage.

`database/sqlitetest` est un module Go séparé : il a besoin d'un pilote, que le module du framework ne doit pas embarquer.

Deux scripts vérifient la distribution sans rien publier :

```sh
scripts/test-install.sh     # install.sh contre une fausse release servie sur localhost, refus compris
scripts/e2e-published.sh    # répétition d'une publication : tag dans un dépôt jetable, go install, symfony-go new, tests
```

La procédure de publication est décrite dans [`RELEASING.md`](RELEASING.md).

## Licence

[MIT](LICENSE).
