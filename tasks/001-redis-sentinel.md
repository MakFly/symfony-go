# 001 — Transport Redis : prise en charge de Redis Sentinel

- **État** : À faire
- **Taille** : moyenne
- **Paquet** : `messenger/redistransport`
- **Dépend de** : rien
- **À faire avant** : [002](002-redis-cluster.md), qui réutilise une partie du travail sur le client

## Objectif

Qu'une application Symfony Go puisse utiliser le transport `redis://` sur un Redis en haute disponibilité géré par Sentinel, avec le même DSN qu'une application Symfony PHP, et qu'elle continue de fonctionner après une bascule du maître sans redémarrage.

## Pourquoi

Aujourd'hui le transport ne parle qu'à un serveur unique et refuse explicitement Sentinel. C'est écrit dans les limites du `README.md`. Un Redis de production est rarement un serveur unique : sans Sentinel, le transport n'est pas utilisable là où Symfony PHP l'est.

## État actuel du code

- `messenger/redistransport/dsn.go` : les options `sentinel`, `redis_sentinel` et `sentinel_master` sont reconnues puis refusées avec une erreur ; plusieurs hôtes dans le DSN sont refusés aussi.
- `messenger/redistransport/resp.go` : un client RESP sur la bibliothèque standard, une seule connexion protégée par un mutex, reconnexion transparente. L'adresse du serveur est fixée à la construction (`connConfig`).
- `messenger/redistransport/doc.go` : documente le refus.

## Ce que fait Symfony

Lu dans `src/Symfony/Component/Messenger/Bridge/Redis/Transport/Connection.php`, branches 7.4 et 8.1. Le comportement Sentinel est identique dans les deux, à un détail d'extension PHP près.

**Options**

- `sentinel` : le nom du maître à chercher. Absent ou nul : Sentinel désactivé.
- `redis_sentinel` et `sentinel_master` : alias de `sentinel`. En donner deux à la fois est une erreur (« Cannot use both "sentinel" and "redis_sentinel" at the same time. », etc.).
- `sentinel_auth` n'est pas accepté dans un DSN : seulement par le constructeur PHP.

**Hôtes** : les Sentinels sont listés dans la requête du DSN.

```
redis:?host[sentinel1:26379]&host[sentinel2:26379]&host[sentinel3:26379]&sentinel=mymaster
```

Un hôte sans port prend 6379. Un DSN à hôte unique avec `sentinel=…` est valide aussi : la liste ne contient alors qu'un Sentinel.

**Authentification** : particularité à reproduire telle quelle. Quand `sentinel` est défini, les identifiants de l'URL vont au maître, et l'option `auth` va aux Sentinels :

```php
$options['sentinel_auth'] = $options['auth'] ?? null;
$options['auth'] = $auth ?? $options['auth'];
```

**Résolution du maître** : les Sentinels sont interrogés dans l'ordre avec `getMasterAddrByName(<nom>)`, c'est-à-dire la commande `SENTINEL get-master-addr-by-name`. Un Sentinel injoignable ou qui ne répond rien fait passer au suivant. Si aucun ne répond : « Failed to retrieve master information from sentinel "%s". ».

**Moment de la résolution** : à la première utilisation (ou à la construction si `lazy` est faux), puis à nouveau après chaque erreur de connexion, parce que le client est jeté et reconstruit. Il n'y a ni vérification périodique ni vérification du rôle du serveur obtenu.

**Ce qui s'applique où**

| Réglage | Sentinels | Maître |
|---|---|---|
| `timeout`, `read_timeout` | oui | oui |
| TLS (`rediss://`, `ssl[…]`) | oui | oui |
| `auth` (option) | oui | non |
| identifiants de l'URL | non | oui |
| `dbindex`, `serializer` | non | oui |

## Conception proposée

```
  Send / Get
      │
      ▼
  ┌──────────────────┐   connexion perdue,   ┌──────────────────────────────┐
  │  client RESP     │   READONLY, ou        │  résolution du maître        │
  │  (une connexion) │ ────────────────────► │  SENTINEL get-master-addr-   │
  └────────┬─────────┘   première fois       │  by-name, Sentinel par       │
           │                                 │  Sentinel, dans l'ordre      │
           │ ◄───────────────────────────────┴──────────────────────────────┘
           ▼                 adresse du maître
     maître courant
```

1. **DSN** : accepter `host[…]` et les trois noms d'option, avec les mêmes erreurs de conflit que Symfony. Reproduire la répartition des identifiants ci-dessus.
2. **Résolution dans le client** : remplacer l'adresse fixe de `connConfig` par une fonction de résolution appelée à chaque (re)connexion. Sans Sentinel, elle renvoie l'adresse du DSN. Avec Sentinel, elle interroge les Sentinels dans l'ordre, chacun sur une connexion courte avec son propre délai.
3. **Vérifier le rôle** : après connexion au serveur désigné, envoyer `ROLE` et refuser un serveur qui n'est pas maître, puis réessayer la résolution. Symfony ne le fait pas ; la documentation de Redis le recommande, parce qu'un Sentinel peut désigner un ancien maître pendant une bascule.
4. **Erreur `READONLY`** : un maître rétrogradé en réplique garde ses connexions ouvertes et répond `READONLY` aux écritures. La traiter comme une connexion perdue : fermer, résoudre à nouveau, réessayer. Sans cela, le transport reste collé à l'ancien maître tant que la connexion vit. C'est un écart volontaire avec Symfony, à documenter.
5. **Absorption des pannes** : une bascule dure quelques secondes. `Get` l'absorbe déjà via `OutageTolerance` (une minute par défaut) ; vérifier que la résolution impossible entre dans ce cas, et qu'un worker lancé alors qu'aucun Sentinel ne répond échoue clairement plutôt que de tourner à vide.
6. **Secrets** : ni le mot de passe du maître ni celui des Sentinels ne doivent apparaître dans une erreur ou un journal. Les tests existants le vérifient pour le serveur unique ; les étendre.

## Critères d'acceptation

**Tests unitaires, sans serveur**

- Lecture du DSN : la forme `host[…]`, les trois alias, les conflits, un hôte sans port, la répartition des identifiants entre Sentinels et maître.
- Résolution contre de faux Sentinels en processus : premier Sentinel muet, premier Sentinel qui ne connaît pas le maître, aucun Sentinel joignable, réponse mal formée.
- `ROLE` qui répond « slave » : le serveur est refusé.
- Aucun mot de passe dans les erreurs.

**Suite contre de vrais serveurs** (un maître, une réplique, trois Sentinels, dans Docker)

- La suite existante `TestRedis` passe à travers Sentinel.
- Bascule pendant l'envoi et la réception (`SENTINEL failover`, puis arrêt brutal du maître) : le transport reprend sur le nouveau maître sans redémarrage, dans le délai de tolérance.
- Après la bascule, une écriture sur l'ancien maître devenu réplique ne bloque pas le transport.
- Un Sentinel arrêté sur trois : aucun effet visible.
- Tous les Sentinels arrêtés au démarrage : erreur claire, qui nomme le maître cherché.

**Avec le vrai Symfony** (`messenger/redistransport/interop`, Symfony 7.4 et dernière version stable)

- Le même DSN Sentinel des deux côtés : PHP envoie, Go consomme, et l'inverse.
- Une bascule entre deux échanges : les deux côtés continuent.

**Reste du dépôt**

- Un job CI pour la suite Sentinel.
- `README.md` : la limite « serveur unique » est réécrite, l'historique des versions est mis à jour.
- `doc.go` du paquet : ce qui est pris en charge, les écarts avec Symfony.

## Hors périmètre

- Redis Cluster : [tâche 002](002-redis-cluster.md).
- La lecture sur les répliques. Symfony ne le fait pas.
- Les connexions persistantes (`persistent_id`) et `retry_interval` : toujours refusés.

## Risques et points à trancher

- **Perte de messages à la bascule.** La réplication de Redis est asynchrone : un message accepté par le maître juste avant sa chute peut ne jamais atteindre la réplique promue. `Send` a pourtant répondu sans erreur. Symfony a la même limite. À écrire dans le `README.md` ; proposer `WAIT` en option est une suite possible, pas cette tâche.
- **Adresses annoncées.** Le Sentinel renvoie l'adresse que le maître annonce. Derrière du NAT ou dans Docker, elle peut être injoignable depuis l'application. Le montage de test doit placer le programme de test dans le même réseau que les serveurs.
- **Livraison en double après bascule.** Les réservations en cours sont répliquées elles aussi de façon asynchrone : un message déjà acquitté peut réapparaître. C'est conforme à « au moins une fois », mais à vérifier dans le test de bascule plutôt qu'à supposer.
