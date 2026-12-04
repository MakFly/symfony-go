# Publier une version

Une version est un tag git `vX.Y.Z` sur `main`. Pousser le tag suffit : le framework est servi par Go directement depuis le tag, et le workflow `.github/workflows/release.yml` construit les binaires de la commande `symfony-go`.

```
  git tag v0.1.0  +  git push origin v0.1.0
          │
          ▼
  ┌──────────────────────────────┐
  │  release.yml : job release   │   go vet, go test -race, puis GoReleaser
  └──────────────┬───────────────┘
                 │
                 ▼
  ┌──────────────────────────────┐
  │  GitHub Release              │   symfony-go_<os>_<arch>.tar.gz / .zip
  │                              │   checksums.txt
  └──────────────┬───────────────┘
                 │
                 ▼
  ┌──────────────────────────────┐
  │  release.yml : job smoke     │   install.sh, symfony-go new, go test
  └──────────────────────────────┘   sur Linux et macOS, depuis la vraie release
```

Si les tests échouent, rien n'est publié. Si le job `smoke` échoue, la release existe déjà : la corriger par une nouvelle version.

## Avant de taguer

```sh
gofmt -l . && go vet ./... && go test -race ./...
(cd database/sqlitetest && go test -race ./...)
scripts/test-install.sh
scripts/e2e-published.sh
```

`scripts/e2e-published.sh` est la vérification qui compte : elle committe dans un dépôt jetable les fichiers que git publierait, le tague, et fait créer puis tester une application qui dépend de ce tag. Elle attrape ce que les tests du dépôt ne voient pas, par exemple un fichier du squelette ignoré par git.

Pour vérifier la configuration de GoReleaser et produire les archives dans `dist/` sans publier :

```sh
goreleaser check
goreleaser release --snapshot --clean --skip=publish
```

## Le module `messenger/amqptransport`

Ce transport est un module Go à part (il dépend d'une bibliothèque cliente), publié depuis le même dépôt. Deux conséquences :

- **Son tag porte son chemin** : `messenger/amqptransport/vX.Y.Z`, en plus du tag `vX.Y.Z` du framework.
- **Sa ligne `require` compte, pas son `replace`** : les utilisateurs obtiennent la version du framework écrite dans `messenger/amqptransport/go.mod` ; le `replace => ../..` ne sert qu'au travail local. Avant de taguer, y mettre la version du framework qu'on publie, puis `go mod tidy`.

Ordre : pousser `main` avec le `require` à jour, taguer `vX.Y.Z`, puis `messenger/amqptransport/vX.Y.Z` sur le même commit. `go test ./...` à la racine ne couvre pas ce module : la CI le teste dans son propre job.

## Tenir le README à jour

Le README suit les releases. Avant de taguer :

- dans la section « Release history », renommer « Unreleased » en `vX.Y.Z — date` et rouvrir une section « Unreleased » vide ;
- y signaler tout changement de comportement qui demande une action à la mise à jour ;
- mettre à jour les numéros de version cités en exemple (`SYMFONY_GO_VERSION=…`) et les limites que la version lève.

## Taguer

```sh
git switch main && git pull
git tag v0.1.0
git push origin v0.1.0
```

- **Numérotation** : [semver](https://semver.org/lang/fr/). Tant que la version est en `v0.x`, une version mineure peut casser la compatibilité.
- **Pré-version** : un tag comme `v0.2.0-rc.1` est publié en pré-release. `install.sh` et `go install …@latest` continuent de servir la dernière version stable.
- **Un tag publié ne se déplace pas.** Le proxy des modules Go garde la première version qu'il a vue : corriger une version, c'est en publier une autre. Une version à ne plus utiliser se signale par une directive `retract` dans `go.mod`.
- **Passage en v2** : le chemin du module devient `github.com/MakFly/symfony-go/v2`, et `FrameworkModule` (dans `skeleton/skeleton.go`), `Module` (dans `framework/version.go`) et les imports suivent.

## Ce qui porte la version

Rien n'est à modifier à la main dans le code :

- **Binaires des releases** : GoReleaser injecte le tag dans `framework.version` à la compilation.
- **`go install …@v0.1.0`** : la version vient des informations de build que Go enregistre.
- **Application générée** : `symfony-go new` écrit dans son `go.mod` la version de la commande ; `bin/console about` affiche celle du framework réellement compilé.
- **Build depuis un clone** : la version est `dev`, et les applications créées pointent vers le clone.

## Première mise en ligne

1. Créer le dépôt `MakFly/symfony-go` sur GitHub, **public** : `go install` et `install.sh` ne s'authentifient pas.
2. Pousser `main`, attendre que le workflow CI soit vert.
3. Taguer `v0.1.0`.

Le chemin du module (`github.com/MakFly/symfony-go`) est écrit dans `go.mod`, dans tous les imports, dans `install.sh`, `.goreleaser.yaml` et les workflows : renommer le projet ou changer de compte se fait avant ce premier tag, pas après.
