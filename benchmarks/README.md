# Benchmark : Symfony Go face à Symfony PHP

Deux applications jumelles — mêmes routes, mêmes templates, mêmes règles de validation, même requête sur le même fichier SQLite — servies l'une par Symfony Go, l'autre par Symfony 8.1 sur FrankenPHP, en mode classique et en mode worker.

```sh
./run.sh                             # construit les images, mesure, écrit results/
ROUNDS=1 DURATION=3s ./run.sh        # passe rapide
```

Il faut Docker et Python 3. Une mesure complète dure environ un quart d'heure.

## Résultat en une phrase

Sur ce qui relève du framework (routage, contrôleur, JSON, templates, validation), Symfony Go traite 2 à 7 fois plus de requêtes que Symfony PHP en mode worker avec 20 fois moins de mémoire au repos ; sur la route qui lit SQLite, les deux font jeu égal en débit et PHP a la meilleure latence de queue.

## Résultats

Mesure du 4 décembre 2026, médiane de 3 passes de 6 secondes, serveur limité à 4 cœurs. La colonne « Écart entre passes » donne l'écart entre la meilleure et la moins bonne passe.

### 64 connexions simultanées

| Scénario | Symfony Go | PHP worker | PHP classique | Go / worker |
|---|---:|---:|---:|---:|
| Texte brut `GET /plaintext` | 137 031 req/s | 31 555 | 13 369 | 4,3× |
| JSON `GET /json` | 115 313 | 31 417 | 13 614 | 3,7× |
| Template `GET /hello/{name}` | 56 176 | 24 331 | 11 195 | 2,3× |
| Validation `POST /api/validate` | 67 748 | 18 466 | 8 358 | 3,7× |
| Base + template `GET /posts` | 7 580 | 8 634 | 5 756 | 0,9× |

### Latence à 64 connexions (p50 / p99, en ms)

| Scénario | Symfony Go | PHP worker | PHP classique |
|---|---:|---:|---:|
| Texte brut | 0,16 / 5,3 | 1,97 / 5,0 | 4,61 / 12 |
| JSON | 0,17 / 6,0 | 1,99 / 4,9 | 4,54 / 11 |
| Template | 0,27 / 9,1 | 2,54 / 6,5 | 5,36 / 15 |
| Validation | 0,24 / 8,0 | 2,92 / 12 | 7,15 / 20 |
| Base + template | 3,87 / 44 | 7,11 / 18 | 11 / 22 |

### La route avec base de données, aux trois niveaux de charge

| Connexions | Symfony Go | PHP worker | p99 Go | p99 PHP worker |
|---:|---:|---:|---:|---:|
| 1 | 2 887 req/s | 2 540 | 3,9 ms | 0,6 ms |
| 64 | 7 580 | 8 634 | 44 ms | 18 ms |
| 256 | 12 248 | 10 529 | 95 ms | 51 ms |

### Mémoire, démarrage, taille

| Cible | Mémoire au repos | Mémoire après charge | Démarrage jusqu'à la 1re réponse | Image |
|---|---:|---:|---:|---:|
| Symfony Go | 3 Mo | 42 Mo | 128 ms | 20 Mo |
| Symfony PHP (worker) | 68 Mo | 138 Mo | 286 ms | 977 Mo |
| Symfony PHP (classique) | 65 Mo | 139 Mo | 278 ms | 977 Mo |

Les tableaux complets (1, 64 et 256 connexions, écart entre passes) sont dans `results/summary.md`, les sorties brutes de l'injecteur dans `results/raw/`, les versions dans `results/environment.txt`.

## Lecture

- **Le framework lui-même est nettement plus rapide en Go.** Sans base de données, l'écart avec le mode worker va de 2,3× (template) à 4,3× (texte brut) à 64 connexions, et se creuse à 256 connexions (4,3× à 7,3×) : PHP plafonne vers 31 000 requêtes par seconde quand Go continue de monter.
- **Le mode worker compte énormément pour PHP.** Il double à peu près le débit du mode classique. Comparer Go au seul mode classique donnerait un écart de 5× à 14× qui ne serait pas honnête.
- **Avec SQLite, l'écart disparaît.** Le débit est du même ordre des deux côtés (Go devant à 1 et 256 connexions, PHP devant à 64), et la latence de queue de Go est 2 à 7 fois moins bonne. Le profil CPU de la route montre que la moitié du temps part en appels système du pilote SQLite pur Go (`modernc.org/sqlite`), dans le verrouillage du mode WAL ; la taille du pool de connexions n'y change rien. PHP utilise la bibliothèque SQLite en C et n'est pas sensible au mode de journal.
- **Les chiffres de Go sont un plancher sur les routes rapides.** Son débit passe de 137 000 à 210 000 requêtes par seconde entre 64 et 256 connexions : à 64, c'est l'injecteur qui limite, pas le serveur.
- **La latence de queue de Go n'est pas meilleure que celle de PHP worker** sur les routes sans base (p99 de 5 à 9 ms contre 5 à 12 ms), alors que sa médiane est dix fois plus basse : les mesures se font à saturation, où l'ordonnanceur et le ramasse-miettes de Go se voient.

## Méthode

- **Tout tourne dans Docker**, sur un réseau privé : le serveur sur les cœurs 0 à 3, l'injecteur (`oha` 1.17) sur les cœurs 8 à 15. Une seule cible tourne à la fois.
- **Trois passes indépendantes**, chacune redémarrant le conteneur. Chaque scénario est précédé de 3 secondes de charge non mesurée.
- **Les deux côtés sont en production.** PHP : `APP_ENV=prod`, OPcache sans revalidation, préchargement, autoloader `--classmap-authoritative`, `composer dump-env prod`, cache préchauffé. Go : `APP_ENV=prod`, binaire statique.
- **Pas de journal par requête**, d'un côté comme de l'autre (Symfony sans Monolog n'en écrit pas).
- **Réglages par défaut pour le reste** : nombre de threads de FrankenPHP (2 par cœur), JIT de PHP désactivé, ramasse-miettes et pool de connexions de Go.
- **Même base** : un fichier SQLite de 200 articles, en mode WAL, copié à l'identique dans les deux images.
- **Équivalence vérifiée** avant de mesurer : mêmes statuts, mêmes 20 articles, corps identiques à l'écriture près des guillemets (`&#34;` contre `&quot;`) et de quelques espaces.
- **Mode worker vérifié** : une route de contrôle renvoie un compteur en mémoire, qui s'incrémente en mode worker et reste à 1 en mode classique.
- **Toute réponse autre que 200 invalide la mesure** : le résumé le signalerait dans une section « Mesures invalides ». Il n'y en a eu aucune.

Versions : Go 1.27.4 ; PHP 8.5.13 (ZTS), FrankenPHP 1.14.1, Symfony 8.1.13.

## Limites

- **Une seule machine**, un portable Apple Silicon avec Docker dans la machine virtuelle d'OrbStack. Serveur et injecteur se partagent la machine ; il n'y a pas de vrai réseau.
- **SQLite uniquement.** C'est le cas le moins favorable à Go (pilote pur Go contre bibliothèque C). PostgreSQL ou MySQL n'ont pas été mesurés, et rien ici ne permet de prédire leur résultat.
- **Des requêtes minuscules** : petites réponses, aucune session, aucune authentification. Une application réelle passe l'essentiel de son temps dans ses entrées-sorties, où l'écart entre frameworks pèse moins.
- **Les tailles d'image ne sont pas comparables telles quelles** : l'image PHP est construite en une seule étape et garde Composer et les outils de compilation des extensions. L'image de base FrankenPHP pèse à elle seule 853 Mo.
- **Le temps de démarrage inclut celui de Docker**, identique pour toutes les cibles : il sert à comparer, pas à lire une valeur absolue.
- **Trois passes de six secondes** suffisent à voir des écarts de 2× ; elles ne permettent pas de trancher un écart de 10 à 15 %, comme sur la route avec base de données.

## Contenu

```
benchmarks/
├── run.sh            orchestration
├── coldstart.py      démarrage jusqu'à la première réponse
├── summarize.py      tableaux à partir des sorties brutes
├── seed.sql          schéma et données communes
├── goapp/            application Symfony Go (module séparé : elle importe un pilote SQLite)
├── symfony/          Dockerfile, php.ini et fichiers ajoutés au squelette Symfony
└── results/          dernière mesure
```

L'application Symfony est créée dans l'image à partir du squelette officiel (`composer create-project symfony/skeleton`), complétée par `twig-bundle`, `orm-pack`, `validator` et `serializer-pack`, puis par les fichiers de `symfony/overlay/`.

Pour libérer l'espace disque pris par les images :

```sh
docker rmi sfgo-bench-go sfgo-bench-php && docker network rm sfgo-bench
```
