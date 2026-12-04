# 002 — Transport Redis : prise en charge de Redis Cluster

- **État** : À faire
- **Taille** : grande
- **Paquet** : `messenger/redistransport`
- **Dépend de** : [001](001-redis-sentinel.md) pour la résolution d'adresse dans le client et le traitement de `READONLY`

## Objectif

Qu'une application Symfony Go puisse utiliser le transport `redis://` sur un Redis Cluster, avec le même DSN qu'une application Symfony PHP, et qu'elle suive les déplacements de slots et les bascules de nœuds sans redémarrage.

## Pourquoi

Le transport refuse aujourd'hui tout DSN à plusieurs hôtes et l'option `cluster=true`. Les offres Redis gérées des hébergeurs sont souvent en mode cluster : le transport y est inutilisable, alors que celui de Symfony PHP fonctionne.

## État actuel du code

- `messenger/redistransport/dsn.go` : plusieurs hôtes ou `cluster=true` donnent une erreur.
- `messenger/redistransport/resp.go` : un client à connexion unique, sans notion de slot ni de redirection.
- `messenger/redistransport/transport.go` : le transport n'utilise que deux clés, le flux (`<stream>`) et la file des messages différés (`<stream>__queue`). Ses trois scripts Lua (`claimDelayedScript`, `ackScript`, `keepaliveScript`) déclarent chacun une seule clé.

## Ce que fait Symfony

Lu dans `src/Symfony/Component/Messenger/Bridge/Redis/Transport/Connection.php`, branches 7.4 et 8.1 : la partie cluster est identique dans les deux.

**Quand le mode cluster est choisi** : si plusieurs hôtes sont donnés sans option `sentinel`, ou si `cluster` est vrai. Il n'existe pas d'option `redis_cluster`.

**Comment donner les hôtes**

- Plusieurs DSN complets séparés par des virgules. Toute virgule dans le DSN déclenche cette lecture, y compris dans un mot de passe.

  ```
  redis://node1:6379,redis://node2:6379,redis://node3:6379/messages/symfony/consumer
  ```

- Un seul hôte avec `cluster=true` : il sert de point d'entrée unique.
- La forme `host[…]` sans `sentinel`.

**Le client** : `new \RedisCluster(null, $hosts, timeout, read_timeout, persistent, auth, ssl)`, puis seulement le réglage du sérialiseur. Aucune lecture sur les répliques, aucune option de bascule.

**Les clés** : aucune accolade de hachage (`{…}`) dans le code. Le flux et la file des différés sont deux clés distinctes, qui peuvent se trouver sur deux nœuds. Cela fonctionne parce que chaque commande ne touche qu'une clé :

- le script des messages différés ne reçoit que la file (`EVAL <script> 1 <file> <maintenant> <échéance>`) ;
- le passage d'un message différé vers le flux se fait en deux commandes séparées, pas en une transaction.

**`dbindex`** : ignoré en silence en mode cluster. `SELECT` n'y existe pas.

**Seule commande à deux clés** : `cleanup()`, qui supprime le flux et la file d'un coup. Le transport Go n'a pas d'équivalent.

## Conception proposée

Le transport n'utilisant que des commandes à une clé, il n'a besoin que d'une chose du cluster : envoyer chaque commande au nœud qui détient sa clé. Pas de pipeline, pas de transaction, pas de commande multi-clés à découper.

1. **DSN** : accepter les trois formes ci-dessus. Refuser `dbindex` différent de 0 avec une erreur, plutôt que l'ignorer comme Symfony : un réglage sans effet est un piège. Écart à documenter.
2. **Audit des commandes** : vérifier une à une que chaque commande du transport porte exactement une clé, et que chaque `EVAL` déclare la sienne. Le faire respecter par un test, pour qu'une future commande à deux clés échoue à la revue et non en production.
3. **Calcul du slot** : CRC16 de la clé modulo 16384, en tenant compte des accolades de hachage, selon la spécification de Redis Cluster. Tester contre les vecteurs de la spécification et contre `CLUSTER KEYSLOT` sur un vrai serveur.
4. **Carte des slots** : chargée depuis un des points d'entrée (`CLUSTER SHARDS`, ou `CLUSTER SLOTS` sur un serveur plus ancien), rechargée quand une redirection montre qu'elle est périmée.
5. **Une connexion par nœud**, ouverte à la demande, avec la même authentification, le même TLS et les mêmes délais que le client actuel.
6. **Redirections**
   - `MOVED` : mettre la carte à jour et rejouer la commande sur le bon nœud.
   - `ASK` : envoyer `ASKING` puis la commande au nœud indiqué, une fois, sans toucher à la carte.
   - `TRYAGAIN`, `CLUSTERDOWN`, `LOADING` : erreurs passagères, à absorber comme le fait déjà `Get`.
   - Borner le nombre de redirections par commande, pour ne pas tourner en rond sur une carte incohérente.
7. **Nœud tombé** : en cas d'échec de connexion, recharger la carte depuis un autre nœud connu, puis rejouer. Réutiliser le traitement de `READONLY` de la tâche 001.
8. **Secrets** : aucun mot de passe dans les erreurs, y compris celles qui citent l'adresse d'un nœud.

## Critères d'acceptation

**Tests unitaires, sans serveur**

- Lecture du DSN : les trois formes, `dbindex` refusé, mélange avec `sentinel` refusé.
- Calcul du slot sur les vecteurs de la spécification, accolades comprises.
- Contre un faux cluster en processus : `MOVED`, `ASK`, `TRYAGAIN`, boucle de redirections bornée, carte rechargée.
- Le test d'audit : aucune commande du transport ne porte deux clés.

**Suite contre un vrai cluster** (trois maîtres et trois répliques, dans Docker)

- La suite existante `TestRedis` passe, avec un flux et sa file des différés placés sur deux nœuds différents. Choisir des noms dont les slots le garantissent, et le vérifier dans le test.
- Déplacement d'un slot pendant l'envoi et la réception (`redis-cli --cluster reshard`) : aucune erreur visible, aucun message perdu ni doublé au-delà de ce que « au moins une fois » permet.
- Bascule d'un maître (`CLUSTER FAILOVER`, puis arrêt brutal) : le transport reprend sans redémarrage, dans le délai de tolérance.
- Plusieurs workers sur le même groupe : chaque message une seule fois, comme sur un serveur unique.

**Avec le vrai Symfony** (`messenger/redistransport/interop`, Symfony 7.4 et dernière version stable)

- Le même DSN cluster des deux côtés : PHP envoie, Go consomme, et l'inverse, messages différés compris.
- Un worker PHP et un worker Go sur le même groupe ne reçoivent pas le même message.

**Reste du dépôt**

- Un job CI pour la suite cluster.
- `README.md` : la limite « serveur unique » disparaît, l'historique des versions est mis à jour.
- `doc.go` du paquet : ce qui est pris en charge, les écarts avec Symfony.

## Hors périmètre

- La lecture sur les répliques.
- Les commandes multi-clés et les transactions : le transport n'en a pas besoin.
- Un client Redis général : le client reste interne au paquet et limité à ce que le transport utilise.

## Risques et points à trancher

- **Réseau du montage de test.** Les nœuds d'un cluster annoncent leur propre adresse. Sous Docker sur macOS, ces adresses ne sont pas joignables depuis la machine hôte : la suite doit tourner dans un conteneur du même réseau que le cluster. C'est le premier obstacle pratique, à régler avant d'écrire le client.
- **Taille du travail.** Suivre correctement les redirections et les bascules est la partie difficile, et celle où un client maison se trompe le plus facilement. Si le coût dépasse ce qui est raisonnable pour un client interne, l'alternative est de sortir le transport Redis dans un module séparé avec une bibliothèque cliente, comme `messenger/amqptransport`. Ce serait un changement visible pour les utilisateurs : à décider avant de commencer, pas en cours de route.
- **Perte et doublons à la bascule.** Comme pour Sentinel, la réplication est asynchrone : un message accepté juste avant la chute d'un maître peut être perdu, et un message acquitté peut réapparaître. À mesurer dans le test de bascule et à écrire dans le `README.md`.
- **Compatibilité de `CLUSTER SHARDS`.** La commande n'existe qu'à partir de Redis 7.0. Décider de la version minimale prise en charge, ou garder `CLUSTER SLOTS` en repli.
