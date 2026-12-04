## 1 connexion simultanée

| Scénario | Cible | Requêtes/s | Écart entre passes | p50 (ms) | p99 (ms) | Par rapport à Go |
|---|---|---:|---:|---:|---:|---:|
| Texte brut (`GET /plaintext`) | Symfony Go | 22 935 | 4 % | 0.04 | 0.06 | référence |
| Texte brut (`GET /plaintext`) | Symfony PHP (worker) | 7 213 | 1 % | 0.13 | 0.21 | 3.2× moins |
| Texte brut (`GET /plaintext`) | Symfony PHP (classique) | 3 889 | 2 % | 0.25 | 0.35 | 5.9× moins |
| JSON (`GET /json`) | Symfony Go | 22 371 | 1 % | 0.04 | 0.05 | référence |
| JSON (`GET /json`) | Symfony PHP (worker) | 7 178 | 1 % | 0.13 | 0.21 | 3.1× moins |
| JSON (`GET /json`) | Symfony PHP (classique) | 3 871 | 1 % | 0.25 | 0.36 | 5.8× moins |
| Template (`GET /hello/{name}`) | Symfony Go | 17 276 | 3 % | 0.05 | 0.08 | référence |
| Template (`GET /hello/{name}`) | Symfony PHP (worker) | 6 014 | 9 % | 0.16 | 0.28 | 2.9× moins |
| Template (`GET /hello/{name}`) | Symfony PHP (classique) | 3 216 | 6 % | 0.30 | 0.43 | 5.4× moins |
| Base + template (`GET /posts`) | Symfony Go | 2 887 | 10 % | 0.19 | 3.87 | référence |
| Base + template (`GET /posts`) | Symfony PHP (worker) | 2 540 | 7 % | 0.38 | 0.59 | 1.1× moins |
| Base + template (`GET /posts`) | Symfony PHP (classique) | 1 402 | 8 % | 0.68 | 1.09 | 2.1× moins |
| Validation JSON (`POST /api/validate`) | Symfony Go | 18 978 | 5 % | 0.04 | 0.07 | référence |
| Validation JSON (`POST /api/validate`) | Symfony PHP (worker) | 5 336 | 8 % | 0.18 | 0.27 | 3.6× moins |
| Validation JSON (`POST /api/validate`) | Symfony PHP (classique) | 2 326 | 3 % | 0.42 | 0.60 | 8.2× moins |

## 64 connexions simultanées

| Scénario | Cible | Requêtes/s | Écart entre passes | p50 (ms) | p99 (ms) | Par rapport à Go |
|---|---|---:|---:|---:|---:|---:|
| Texte brut (`GET /plaintext`) | Symfony Go | 137 031 | 4 % | 0.16 | 5.30 | référence |
| Texte brut (`GET /plaintext`) | Symfony PHP (worker) | 31 555 | 24 % | 1.97 | 5.00 | 4.3× moins |
| Texte brut (`GET /plaintext`) | Symfony PHP (classique) | 13 369 | 3 % | 4.61 | 12 | 10.3× moins |
| JSON (`GET /json`) | Symfony Go | 115 313 | 4 % | 0.17 | 6.00 | référence |
| JSON (`GET /json`) | Symfony PHP (worker) | 31 417 | 7 % | 1.99 | 4.91 | 3.7× moins |
| JSON (`GET /json`) | Symfony PHP (classique) | 13 614 | 2 % | 4.54 | 11 | 8.5× moins |
| Template (`GET /hello/{name}`) | Symfony Go | 56 176 | 1 % | 0.27 | 9.06 | référence |
| Template (`GET /hello/{name}`) | Symfony PHP (worker) | 24 331 | 4 % | 2.54 | 6.47 | 2.3× moins |
| Template (`GET /hello/{name}`) | Symfony PHP (classique) | 11 195 | 9 % | 5.36 | 15 | 5.0× moins |
| Base + template (`GET /posts`) | Symfony Go | 7 580 | 9 % | 3.87 | 44 | référence |
| Base + template (`GET /posts`) | Symfony PHP (worker) | 8 634 | 5 % | 7.11 | 18 | 1.1× plus |
| Base + template (`GET /posts`) | Symfony PHP (classique) | 5 756 | 5 % | 11 | 22 | 1.3× moins |
| Validation JSON (`POST /api/validate`) | Symfony Go | 67 748 | 9 % | 0.24 | 7.96 | référence |
| Validation JSON (`POST /api/validate`) | Symfony PHP (worker) | 18 466 | 8 % | 2.92 | 12 | 3.7× moins |
| Validation JSON (`POST /api/validate`) | Symfony PHP (classique) | 8 358 | 10 % | 7.15 | 20 | 8.1× moins |

## 256 connexions simultanées

| Scénario | Cible | Requêtes/s | Écart entre passes | p50 (ms) | p99 (ms) | Par rapport à Go |
|---|---|---:|---:|---:|---:|---:|
| Texte brut (`GET /plaintext`) | Symfony Go | 209 722 | 5 % | 0.48 | 9.10 | référence |
| Texte brut (`GET /plaintext`) | Symfony PHP (worker) | 30 747 | 10 % | 7.97 | 19 | 6.8× moins |
| Texte brut (`GET /plaintext`) | Symfony PHP (classique) | 14 691 | 1 % | 17 | 40 | 14.3× moins |
| JSON (`GET /json`) | Symfony Go | 195 234 | 6 % | 0.53 | 9.13 | référence |
| JSON (`GET /json`) | Symfony PHP (worker) | 30 634 | 4 % | 8.03 | 18 | 6.4× moins |
| JSON (`GET /json`) | Symfony PHP (classique) | 14 630 | 7 % | 17 | 42 | 13.3× moins |
| Template (`GET /hello/{name}`) | Symfony Go | 102 737 | 4 % | 0.66 | 18 | référence |
| Template (`GET /hello/{name}`) | Symfony PHP (worker) | 23 875 | 6 % | 10 | 24 | 4.3× moins |
| Template (`GET /hello/{name}`) | Symfony PHP (classique) | 12 885 | 8 % | 19 | 45 | 8.0× moins |
| Base + template (`GET /posts`) | Symfony Go | 12 248 | 2 % | 14 | 95 | référence |
| Base + template (`GET /posts`) | Symfony PHP (worker) | 10 529 | 3 % | 23 | 51 | 1.2× moins |
| Base + template (`GET /posts`) | Symfony PHP (classique) | 5 822 | 3 % | 44 | 57 | 2.1× moins |
| Validation JSON (`POST /api/validate`) | Symfony Go | 140 105 | 3 % | 0.63 | 13 | référence |
| Validation JSON (`POST /api/validate`) | Symfony PHP (worker) | 19 189 | 8 % | 12 | 36 | 7.3× moins |
| Validation JSON (`POST /api/validate`) | Symfony PHP (classique) | 9 915 | 9 % | 25 | 47 | 14.1× moins |

## Mémoire, démarrage, taille

| Cible | Mémoire au repos (Mo) | Mémoire après charge (Mo) | Démarrage jusqu'à la 1re réponse (ms) | Image (Mo) |
|---|---:|---:|---:|---:|
| Symfony Go | 3.0 | 42.4 | 128 (119–136) | 20 |
| Symfony PHP (worker) | 67.8 | 138.3 | 286 (274–364) | 977 |
| Symfony PHP (classique) | 64.7 | 139.3 | 278 (269–317) | 977 |

