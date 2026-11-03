# Optimisation de la consommation énergétique des accès à une API distante

*Étude de cas : un afficheur de passages de bus sur Raspberry Pi 5, alimenté par l'API
temps réel d'Île-de-France Mobilités*

**Auteur :** Clément · **Date :** novembre 2026

---

## 1. Introduction

### 1.1 Contexte

Les objets connectés interrogent souvent des services distants à intervalle régulier
pour afficher une information à jour : météo, cours, horaires de transport. Chaque
interrogation mobilise la radio, la pile réseau et le processeur. Multipliée par des
milliers de requêtes par jour et par des milliers d'appareils, elle représente un coût
énergétique que l'on peut chercher à réduire.

Cette étude part d'un cas réel : un afficheur, construit autour d'un Raspberry Pi 5 et
d'un petit écran, qui montre les deux prochains passages de bus à l'arrêt *Anquetil*.
Il interroge l'API temps réel d'Île-de-France Mobilités (plateforme PRIM) toutes les
80 secondes.

### 1.2 Objectifs

L'étude cherche à répondre à deux questions :

1. **Combien consomme réellement l'accès à l'API**, comparé au reste de l'appareil ?
2. **Quelles stratégies d'accès réduisent ce coût**, et de combien ? Les stratégies
   évaluées portent sur la fréquence de polling, la mise en cache, le filtrage des
   données demandées, la réutilisation des connexions et la compression.

### 1.3 Démarche

Un court état de l'art (partie 2) recense les facteurs de consommation liés au réseau
et les moyens de les mesurer. La partie 3 décrit le système étudié et le prototype
instrumenté développé pour la mesure. Les résultats sont présentés en partie 4, puis
comparés en partie 5. On en tire des recommandations (partie 6), avant de discuter les
limites de l'étude (partie 7) et de conclure.

---

## 2. État de l'art

### 2.1 Facteurs de consommation liés aux accès réseau

**L'état de la radio.** Une interface radio ne s'éteint pas dès la fin d'un échange :
elle reste un moment dans un état actif coûteux avant de se rendormir. Sur les réseaux
cellulaires, cette « énergie de queue » peut dépasser le coût du transfert lui-même
pour de petits échanges. En Wi-Fi, le mode économie d'énergie de la norme 802.11 (PSM)
endort la radio entre deux balises du point d'accès, et chaque échange la réveille. Il
vaut donc mieux regrouper les requêtes que les étaler, et en faire moins.

**L'établissement de la connexion.** Avant d'envoyer la moindre donnée, le client
résout le nom du serveur (DNS), ouvre une connexion TCP, puis négocie une session TLS.
Cette négociation fait intervenir de la cryptographie asymétrique, coûteuse en calcul,
et le transfert de la chaîne de certificats du serveur, qui pèse plusieurs
kilo-octets. Réutiliser une connexion déjà ouverte (*keep-alive*, HTTP/2) ou reprendre
une session TLS précédente évite tout ou partie de ce coût.

**Le volume de données.** Chaque octet supplémentaire prolonge l'activité de la radio.
Cela vaut pour le corps des réponses, que l'on peut compresser (gzip, brotli) ou
réduire en filtrant côté serveur, mais aussi pour les en-têtes HTTP, souvent négligés.
HTTP/2 les compresse grâce à HPACK.

**La fréquence des requêtes.** Le coût total croît avec le nombre de requêtes.
Interroger un service plus souvent que ses données ne changent n'apporte rien. Un
polling adapté au besoin réel, ou un cache local, réduit ce nombre.

**Les requêtes conditionnelles.** Avec les en-têtes `ETag` / `If-None-Match` ou
`Last-Modified` / `If-Modified-Since`, le serveur peut répondre `304 Not Modified`
sans renvoyer le corps lorsque rien n'a changé. Le mécanisme suppose que le serveur le
prenne en charge.

**Les coûts indirects côté client.** Les réveils fréquents du processeur (minuteries,
threads) et les montées en fréquence qu'ils provoquent empêchent le système d'atteindre
ses états de veille profonde. Ils peuvent coûter plus cher que le travail utile.

### 2.2 Méthodes et outils de mesure

| Méthode | Exemples | Avantages | Limites |
|---|---|---|---|
| Wattmètre USB en série | FNIRSI FNB58, UM25C | consommation réelle à la prise | résolution ~10 mA, échantillonnage lent |
| Capteur de courant | INA219, INA226 (I²C) | précis, rapide, scriptable | montage électronique |
| Capteurs internes | PMIC du Raspberry Pi 5 | aucun matériel, détail par rail d'alimentation | hors pertes de conversion et périphériques USB |
| Modèles logiciels | `powertop`, `perf`, Eprof | attribution par processus | estimation indirecte, à calibrer |
| Mesure réseau | `tcpdump`, `/proc/net/dev`, `ss`, `curl -w` | octets et durées exacts | ne donne pas d'énergie |

Faute de wattmètre USB ou de capteur externe, cette étude s'appuie sur les capteurs
internes du Raspberry Pi 5, complétés par des indicateurs logiciels (CPU, trafic
réseau, réveils).

---

## 3. Système étudié et méthodologie

### 3.1 Plateforme matérielle

| Élément | Détail |
|---|---|
| Carte | Raspberry Pi 5 Model B, 4 cœurs, 8 Go de RAM, Ubuntu (noyau 7.0) |
| Processeur | fréquence d'origine, gouverneur `ondemand` (1,5 à 2,4 GHz) |
| Réseau | Wi-Fi, mode économie d'énergie activé |
| Écran | ST7789 240×280 en SPI à 40 MHz, rétroéclairage à 80 % |
| Autres charges | interface graphique, Docker, un processus Java |

### 3.2 L'application et ses deux versions

L'application affiche les deux prochains passages à l'arrêt avec un bus animé, à
12 images par seconde. Elle interroge l'API toutes les 80 secondes et à chaque appui
sur un bouton ; un appui long éteint l'écran et suspend les requêtes.

Deux versions au comportement identique ont été comparées. La première, écrite en
Python, était en service jusqu'au 28/10/2026. La seconde est une réécriture en Go.
Elles diffèrent à la fois par le coût de l'affichage et par leur manière d'accéder à
l'API :

| Version | Affichage | Accès à l'API |
|---|---|---|
| Python (commit `20f914e`) | conversion d'image écrite en Python pur | `requests.get` sans session : **une nouvelle connexion TLS à chaque requête** |
| Go (actuelle) | conversion compilée | un seul client HTTP : **connexion conservée, HTTP/2, gzip** |

Cette différence permet de mesurer, sur le matériel réel, l'effet de deux stratégies
d'accès opposées.

### 3.3 L'API interrogée

L'application appelle le service `stop-monitoring` de PRIM, qui renvoie les prochains
passages à un arrêt au format SIRI (JSON). Les caractéristiques observées ci-dessous
déterminent les stratégies applicables :

| Propriété | Valeur observée |
|---|---|
| Transport | HTTPS via Cloudflare, TLS 1.3, HTTP/2 proposé |
| Corps de réponse | 2 392 o en JSON, 695 o compressé en gzip |
| En-têtes de réponse | ~2,8 ko : plus lourds que les données elles-mêmes |
| Cache | données mises en cache ~10 s côté serveur ; cache client interdit (`Cache-Control: no-store`) |
| Validation | ni `ETag` ni `Last-Modified` |
| Quotas | 100 requêtes/s, 1 000 000 par jour |

### 3.4 Prototype

Le Raspberry Pi 5 intègre un circuit de gestion de l'alimentation (PMIC) qui mesure la
tension et le courant de chacun de ses rails : cœur du processeur, mémoire, 3,3 V,
Wi-Fi, etc. La puissance retenue dans l'étude est la somme des produits tension ×
courant de tous les rails. Elle ne comprend ni les pertes du convertisseur 5 V ni les
périphériques USB : elle sert à **comparer** des scénarios entre eux, pas à donner la
consommation à la prise.

Trois outils ont été développés pour l'étude :

- **`etude/mesure`** relève chaque seconde la puissance (totale et du cœur CPU), le CPU
  de l'application et du système, les réveils de l'application, le trafic Wi-Fi, la
  fréquence et la température du processeur. Il produit un fichier CSV et un tableau
  de synthèse.
- **`etude/mesurer.sh`** enchaîne automatiquement les scénarios sur le matériel :
  Raspberry Pi sans application, version Go, version Python.
- **`etude/reseau`** est un banc d'essai de l'API. Pour chaque stratégie d'accès, il
  mesure le temps CPU, les octets réellement échangés (comptés sur la connexion) et la
  durée d'une requête. Il vérifie aussi la prise en charge des requêtes
  conditionnelles et du filtrage, et si une connexion inactive reste ouverte.

### 3.5 Protocole

Chaque scénario commence par 20 secondes de stabilisation, suivies de 120 mesures à
une seconde d'intervalle. Le Raspberry Pi n'est pas utilisé pendant la mesure : une
mesure préliminaire faite avec une session interactive ouverte surestimait la
puissance de 0,35 W et a été écartée. Les moyennes sont données avec leur intervalle
de confiance à 95 %. Le banc réseau envoie 30 requêtes par stratégie.

Les résultats présentés proviennent de la série du 03/11/2026, processeur à sa
fréquence d'origine. Une première série, réalisée le 29/10/2026 avec le processeur
overclocké à 2,9 GHz, sert de point de comparaison pour juger de la reproductibilité
(§ 4.1).

---

## 4. Résultats

### 4.1 Consommation globale de l'afficheur

Le tableau suivant compare le Raspberry Pi sans application aux deux versions de
l'afficheur (mesures du 03/11/2026).

| Scénario | Puissance moyenne (W) | dont cœur CPU (W) | CPU de l'application (% d'un cœur) | Réveils de l'application (/s) |
|---|---|---|---|---|
| Raspberry Pi sans application | **2,24** ± 0,04 | 0,71 | — | — |
| Version Go | **2,66** ± 0,06 | 0,93 | 9,5 | ~4 000 |
| Version Python | **3,28** ± 0,15 | 1,57 | 43,0 | ~2 500 |

Le surcoût de l'application est la différence avec le Raspberry Pi sans application :

| Version | Surcoût (W) | Par jour | Par an |
|---|---|---|---|
| Python | 1,04 | 25 Wh | 9,1 kWh |
| Go | **0,42** | 10 Wh | 3,7 kWh |

La réécriture en Go réduit le surcoût de l'application de 59 % (−0,62 W). Le CPU
mesuré pour la version Python (43 % d'un cœur) est proche de son historique en service
(38,4 % en moyenne sur 38 jours), ce qui confirme que le scénario est représentatif.

**Reproductibilité.** La série du 29/10/2026, processeur overclocké à 2,9 GHz, donnait
2,36 W sans application, 2,86 W avec Go et 3,62 W avec Python, soit des surcoûts de
0,50 W et 1,26 W. Les valeurs absolues baissent de 0,1 à 0,35 W sans overclocking
(le noyau a aussi été mis à jour entre les deux séries),
mais la hiérarchie et le gain relatif de la version Go (60 % puis 59 %) sont
identiques d'une série à l'autre.

Ce gain ne vient pas du réseau mais de l'affichage. Une image coûte 29 ms de calcul en
Python, dont 22 ms pour convertir les pixels au format de l'écran, contre 4 à 5 ms en
Go. À 12 images par seconde, c'est ce travail continu qui occupe le processeur. On
note enfin que le Raspberry Pi sans application consomme déjà 2,24 W, soit 84 % de la
consommation totale avec la version Go.

### 4.2 Coût d'une requête selon la stratégie d'accès

Le banc d'essai a mesuré six manières d'interroger l'API, avec de vraies réponses
(03/11/2026) :

| Stratégie | CPU par requête | Octets reçus | Octets envoyés | Total échangé |
|---|---|---|---|---|
| Nouvelle connexion + gzip (*version Python*) | 9,1 ms | 7 719 | 1 874 | 9 593 o |
| Nouvelle connexion, sans gzip | 9,0 ms | 9 434 | 1 851 | 11 285 o |
| Nouvelle connexion + reprise de session TLS | 3,1 ms | 5 687 | 2 115 | 7 802 o |
| Connexion réutilisée + gzip, HTTP/1.1 | 0,7 ms | 3 925 | 298 | 4 223 o |
| Connexion réutilisée, sans gzip, HTTP/1.1 | 0,7 ms | 5 631 | 275 | 5 906 o |
| Connexion réutilisée + gzip, HTTP/2 (*version Go*) | 0,7 ms | 2 166 | 104 | **2 270 o** |

L'établissement de la connexion domine le coût d'une requête isolée : la négociation
TLS représente environ 90 % du temps CPU et plus de la moitié des octets échangés.
Trois mécanismes permettent de l'éviter ou de l'alléger :

- **réutiliser la connexion** divise le CPU par plus de 10 (9,1 → 0,7 ms) ;
- à défaut, **reprendre la session TLS** évite l'échange de clés et l'envoi des
  certificats, soit 66 % de CPU en moins même quand la connexion a été fermée ;
- **HTTP/2** compresse les en-têtes de réponse (~2,8 ko), qui sont le poste le plus
  lourd : 45 % d'octets reçus en moins par rapport à HTTP/1.1.

La compression gzip économise environ 1,7 ko par réponse pour un surcoût de calcul
inférieur à la résolution de la mesure (0,1 ms au plus). Les durées de requête (48 à
92 ms) dépendent surtout de l'état du réseau et ne permettent pas de départager les
stratégies.

Au total, la stratégie de la version Go divise par 13 le CPU et par 4 les octets
échangés à chaque requête, par rapport à celle de la version Python. Ces valeurs sont
très proches de celles du banc du 30/10/2026 (écarts ≤ 0,3 ms et ≤ 35 o par requête),
ce qui confirme leur stabilité.

Restait à vérifier que la connexion est bien conservée en conditions réelles. Le banc
montre que le serveur garde ouverte une connexion inactive pendant au moins
80 secondes. Sur l'afficheur en service, la commande `ss` montre une seule et même
connexion pendant plusieurs rafraîchissements : la première requête échange 6 868 o
(négociation TLS comprise), les suivantes 1 253 à 2 873 o seulement. L'étude a
toutefois révélé un défaut : en cas de réponse en erreur, le corps n'était pas lu et la
connexion était fermée, ce qui imposait une nouvelle négociation complète. Il a été
corrigé dans `api.go`.

### 4.3 Évaluation des stratégies

**Fréquence de polling (R1).** Pour traduire le temps CPU en énergie, on utilise le
rapport mesuré sur la version Go : 0,42 W pour 9,5 % d'un cœur, soit environ 4,5 mJ
par milliseconde de CPU. C'est une borne haute, car ce rapport inclut le travail de
l'affichage.

| Intervalle | Requêtes par jour | Connexion neuve à chaque requête | Connexion conservée (HTTP/2) |
|---|---|---|---|
| 30 s | 2 880 | 117 J · 27,6 Mo | 9 J · 6,5 Mo |
| **80 s (actuel)** | **1 080** | 44 J · 10,4 Mo | **3,4 J · 2,5 Mo** |
| 2 min | 720 | 29 J · 6,9 Mo | 2,3 J · 1,6 Mo |
| 5 min | 288 | 12 J · 2,8 Mo | 0,9 J · 0,7 Mo |

Le surcoût quotidien de la version Go est d'environ 36 600 J (10 Wh). Même avec une
connexion neuve toutes les 30 secondes, les requêtes n'en représentent que 0,3 % ; au
rythme actuel avec une connexion conservée, 0,01 %. La fréquence de polling influe donc sur
le volume de données et la charge du serveur, mais pas sur la consommation de
l'afficheur.

**Réutilisation des connexions (R2).** C'est le levier le plus efficace à l'échelle
de la requête (§ 4.2). Il est en place dans la version Go et fiabilisé par le
correctif d'`api.go`.

**Compression (R3).** gzip, activé par défaut dans le client HTTP de Go, économise
1,7 ko par réponse. Brotli n'a pas été testé : la bibliothèque standard de Go ne le
prend pas en charge, et il resterait au mieux quelques centaines d'octets à gagner sur
une réponse de 695 o.

**Cache local (R4).** Le serveur interdit le cache côté client et rafraîchit ses
données toutes les 10 secondes environ. Côté application, un cache reviendrait à
espacer les requêtes quand le prochain bus est encore loin, c'est-à-dire à un polling
adaptatif. Son gain est donc borné par celui de R1, et cette stratégie n'a pas été
implémentée.

**Requêtes conditionnelles (R5).** Le serveur ne fournit ni `ETag` ni `Last-Modified` :
aucune réponse `304` n'est possible. Stratégie abandonnée.

**Filtrage des données (R6).** Le paramètre `LineRef` est accepté par l'API, mais une
seule ligne dessert l'arrêt : la réponse filtrée a exactement la même taille
(2 392 o). Le filtrage ne serait utile qu'à un arrêt desservi par plusieurs lignes.

**Regroupement des requêtes (R7).** L'échantillonnage à une seconde ne permet pas
d'isoler le réveil de la radio provoqué par une requête. On peut toutefois compter les
secondes pendant lesquelles du trafic Wi-Fi est observé : 13 sur 120 sans application,
16 sur 120 avec la version Go, qui envoie 1,5 requête en moyenne sur cette durée. En
volume, l'application génère environ 16 o/s (1 253 o toutes les 80 s), ce que
retrouve l'écart entre les deux séries (46 contre 32 o/s). Les requêtes ajoutent
donc environ une période d'activité radio toutes les 80 s à un trafic de fond qui en
compte déjà une toutes les 9 s environ. Les regrouper ne modifierait pas sensiblement
l'activité de la radio.

---

## 5. Analyse comparative

| Stratégie | Effet mesuré | Effet sur la consommation de l'afficheur | Statut |
|---|---|---|---|
| Réécriture Python → Go (affichage) | CPU de l'application : 43 % → 9,5 % d'un cœur | **−0,62 W** | réalisé |
| R2 – Connexion conservée, reprise TLS, HTTP/2 | CPU par requête ÷ 13, octets ÷ 4 | ~0,1 % du surcoût | réalisé (Go) |
| R3 – Compression gzip | −1,7 ko par réponse | négligeable | réalisé (Go) |
| R1 – Polling de 80 s à 5 min | requêtes ÷ 3,75 | ≤ 0,01 % du surcoût | non retenu |
| R4 – Cache local, polling adaptatif | — | borné par R1 | non implémenté |
| R5 – Requêtes conditionnelles | non prises en charge par le serveur | — | abandonné |
| R6 – Filtrage par ligne | réponse identique | — | sans objet ici |
| R7 – Regroupement des requêtes | trafic de l'application faible devant le trafic de fond | négligeable (estimé) | non retenu |

Deux ordres de grandeur séparent les leviers. Les optimisations réseau réduisent
fortement le coût **unitaire** d'une requête, mais une requête toutes les 80 secondes
représente si peu de travail que leur effet disparaît dans la consommation globale.
Celle-ci est dominée par ce qui tourne **en continu**, ici l'animation de l'écran. La
réécriture de l'affichage ramène la consommation totale de 3,28 W à 2,66 W (−19 %).

Cette hiérarchie dépend du type d'appareil. Pour un appareil sans affichage permanent,
comme un capteur sur batterie qui ne se réveille que pour interroger l'API, le coût de
la requête et les réveils de la radio deviendraient l'essentiel de la consommation.
Les stratégies R1, R2 et R7 seraient alors les premiers leviers.

---

## 6. Recommandations

### 6.1 Bonnes pratiques pour des accès API sobres

1. **Mesurer avant d'optimiser**, en isolant la part du réseau : sur un appareil qui
   fait autre chose, elle est souvent marginale.
2. **Réutiliser un seul client HTTP** pour garder la connexion ouverte, et **lire
   entièrement chaque réponse**, y compris en erreur, pour que la connexion puisse
   resservir.
3. **Activer la reprise de session TLS** pour les cas où la connexion est fermée (en
   Go : `tls.Config{ClientSessionCache: tls.NewLRUClientSessionCache(n)}`).
4. **Préférer HTTP/2** lorsque le serveur le propose : les en-têtes, souvent plus
   lourds que les données, y sont compressés.
5. **Demander des réponses compressées** (`Accept-Encoding: gzip`).
6. **Adapter la fréquence de polling** à la fraîcheur réelle des données et au besoin
   (prochain passage lointain, écran éteint).
7. **Exploiter les mécanismes du serveur lorsqu'ils existent** (`ETag`, filtres de
   requête), après avoir vérifié qu'ils sont pris en charge.

### 6.2 Pour l'afficheur étudié

1. **Réduire le coût de l'affichage**, qui domine le surcoût de l'application : moins
   d'images par seconde, rétroéclairage plus faible, extinction automatique la nuit ou
   quand aucun bus n'approche. L'extinction manuelle par appui long existe déjà.
2. **Conserver la configuration actuelle d'accès à l'API** : connexion HTTP/2
   conservée et gzip. Un polling à 80 secondes reste raisonnable au regard de la
   fraîcheur des données.

---

## 7. Limites et perspectives

**Mesure de puissance.** Les capteurs internes du Raspberry Pi 5 ne voient ni les
pertes du convertisseur 5 V ni les périphériques USB. Un wattmètre USB permettrait de
confirmer les écarts à la prise.

**Résolution temporelle.** Une mesure par seconde est trop lente pour isoler le pic
d'énergie d'une requête, qui dure moins de 150 ms. Le coût énergétique du réseau a
donc été estimé à partir du temps CPU, et l'effet des réveils de la radio n'a pas été
mesuré directement. Un capteur de courant rapide (INA226) permettrait de le faire.

**Pistes non explorées.** Liaison Ethernet plutôt que Wi-Fi, désactivation de
l'interface graphique, luminosité de l'écran, extinction automatique, et cas d'un
appareil sans écran, pour lequel le réseau pèserait davantage.

---

## 8. Conclusion

L'étude montre que la stratégie d'accès à une API a un effet important à l'échelle de
la requête. Conserver la connexion, utiliser HTTP/2 et compresser les réponses divise
par plus de 10 le temps de calcul et par 4 le volume échangé, par rapport à une connexion
neuve à chaque requête. Ces bonnes pratiques sont simples à mettre en œuvre et
réduisent aussi la charge du serveur et du réseau.

Sur l'afficheur étudié, leur effet sur la consommation reste pourtant imperceptible :
une requête toutes les 80 secondes pèse environ 0,1 % du surcoût de l'application. Le
poste dominant est le travail continu de l'affichage, dont la réécriture a réduit le
surcoût de 59 % (−0,62 W), un résultat retrouvé sur deux séries de mesures. La première étape d'une démarche de sobriété est donc de
mesurer où passe l'énergie : sur un appareil à écran permanent, il faut d'abord
optimiser l'affichage ; sur un capteur qui ne fait qu'interroger une API, il faut
d'abord optimiser la requête.

---

## Annexes

### A. Reproduire les mesures

```bash
go run ./etude/mesure -pmic                          # lecture brute du PMIC
sudo ./etude/mesurer.sh                              # sans application, Go, Python (~8 min)
sudo SUFFIXE=_serie2 ./etude/mesurer.sh              # nouvelle série, sans écraser les fichiers
PRIM_API_KEY=... go run ./etude/reseau               # banc réseau, R5 et R6
PRIM_API_KEY=... go run ./etude/reseau -pause 80s    # la connexion survit-elle à 80 s d'inactivité ?
```

### B. Fichiers de résultats

| Date | Mesure | Fichiers |
|---|---|---|
| 28/10/2026 | Coût de calcul d'une image, Python et Go | [`python_rendu.txt`](resultats/python_rendu.txt) |
| 28/10/2026 | Banc réseau, première version (4 stratégies) | [`reseau.txt`](resultats/reseau.txt) |
| 30/10/2026 | Banc réseau sans clé (coût de connexion seul) | [`reseau_sans_cle.txt`](resultats/reseau_sans_cle.txt) |
| 30/10/2026 | Connexion de l'afficheur en service, avant et après correctif | [`ss_service_go.txt`](resultats/ss_service_go.txt) |
| 03/11/2026 | Sans application, Go, Python (processeur non overclocké) | [`sans_app`](resultats/sans_app.md), [`go`](resultats/go.md), [`python_20f914e`](resultats/python_20f914e.md) (+ CSV) |
| 03/11/2026 | Banc réseau complet avec clé, R5, R6 | [`reseau_avec_cle.txt`](resultats/reseau_avec_cle.txt) |
| 03/11/2026 | Connexion inactive après 80 s | [`reseau_pause.txt`](resultats/reseau_pause.txt) |

La série de puissance du 29/10/2026 (processeur overclocké, citée au § 4.1) et le banc
réseau avec clé du 30/10/2026 sont conservés dans l'historique Git (commit `3424d2a`).
Dans les fichiers `reseau.txt` et `reseau_sans_cle.txt`, la stratégie notée « actuel »
correspond à la version Python (connexion neuve à chaque requête).
