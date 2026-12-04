# Tâches

Le travail prévu mais pas encore fait, une tâche par fichier. Ce dossier est versionné avec le code : une tâche se lit, se discute et se modifie comme le reste du dépôt.

| N° | Tâche | État | Taille |
|---|---|---|---|
| [001](001-redis-sentinel.md) | Transport Redis : prise en charge de Redis Sentinel | À faire | Moyenne |
| [002](002-redis-cluster.md) | Transport Redis : prise en charge de Redis Cluster | À faire | Grande |

## Règles

- **Un fichier par tâche**, nommé `NNN-sujet.md`, numéroté dans l'ordre de création. Un numéro n'est jamais réutilisé.
- **Une tâche est autonome** : quelqu'un qui n'a pas suivi les échanges doit pouvoir la réaliser avec ce fichier et le dépôt.
- **Les faits sont sourcés.** Ce qui vient des sources de Symfony cite le fichier et la branche lus ; ce qui est une hypothèse est marqué comme tel.
- **États** : À faire, En cours, Fait (avec la version qui la livre), Abandonnée (avec la raison). Une tâche faite reste dans le dossier.
- **Quand une tâche est livrée** : mettre à jour son état ici et dans son fichier, et l'historique des versions du `README.md` à la racine.

## Ce que « fait » veut dire ici

Les mêmes exigences que pour le reste du dépôt :

- chaque comportement a un test, vu en échec avant le code qui le fait passer ;
- les tests tournent contre de vrais serveurs, pas seulement contre des simulacres ;
- la compatibilité avec Symfony est prouvée contre une vraie application Symfony 7.4 et la dernière version stable, par un script qui échoue bruyamment ;
- `gofmt`, `go vet` et `go test -race` passent, y compris avec Go 1.25 ;
- le module principal reste sans dépendance tierce ;
- la CI couvre ce qui a été ajouté, et le `README.md` dit ce qui est pris en charge et ce qui ne l'est pas.
