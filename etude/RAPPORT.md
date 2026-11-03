# Optimisation de la consommation énergétique des accès à une API distante

*Étude de cas : un afficheur de passages de bus sur Raspberry Pi 5, alimenté par l'API
temps réel d'Île-de-France Mobilités*

**Auteur :** Clément · **Date :** novembre 2026

---

## 1. Introduction

### 1.1 Contexte

L'afficheur étudié est un Raspberry Pi 5 équipé d'un petit écran. Il montre les deux
prochains passages du bus 113 à l'arrêt *Anquetil* (Nogent-sur-Marne) et interroge
pour cela l'API temps réel d'Île-de-France Mobilités (plateforme PRIM) toutes les
80 secondes.

### 1.2 Objectifs

L'étude répond à deux questions :

1. **Combien consomme l'accès à l'API**, comparé au reste de l'appareil ?
2. **Quelles stratégies réduisent ce coût**, et de combien ? On évalue la fréquence de
   polling, le cache, le filtrage des données, la réutilisation des connexions et la
   compression.

## 2. État de l'art

### 2.1 Facteurs de consommation liés aux accès réseau

**L'état de la radio.** Après un échange, la radio reste active un moment avant de se
rendormir. Sur les réseaux cellulaires, ce temps d'attente peut coûter plus que le
transfert lui-même. En Wi-Fi, le mode économie d'énergie endort la radio entre deux
échanges, et chaque requête la réveille. Mieux vaut donc faire moins de requêtes, et
les regrouper.

**L'établissement de la connexion.** Avant d'envoyer des données, le client résout le
nom du serveur (DNS), ouvre une connexion TCP et négocie une session TLS. Cette
négociation demande des calculs cryptographiques coûteux et l'envoi des certificats du
serveur (plusieurs kilo-octets). Réutiliser une connexion ouverte (*keep-alive*,
HTTP/2) ou reprendre une session TLS évite tout ou partie de ce coût.

**Le volume de données.** Chaque octet prolonge l'activité de la radio. On peut
réduire le corps des réponses en le compressant (gzip) ou en filtrant côté serveur.
Les en-têtes HTTP comptent aussi : HTTP/2 les compresse.

**La fréquence des requêtes.** Le coût total croît avec le nombre de requêtes.
Interroger un service plus souvent que ses données ne changent ne sert à rien.

**Les requêtes conditionnelles.** Avec les en-têtes `ETag` ou `Last-Modified`, le
serveur peut répondre `304 Not Modified` sans renvoyer les données si rien n'a changé.
Encore faut-il qu'il le prenne en charge.

**Les coûts côté client.** Les réveils fréquents du processeur l'empêchent d'entrer
en veille profonde, et peuvent coûter plus cher que le travail utile.

### 2.2 Méthodes et outils de mesure

| Méthode | Exemples | Avantages | Limites |
|---|---|---|---|
| Wattmètre USB en série | FNIRSI FNB58, UM25C | consommation réelle à la prise | résolution ~10 mA, échantillonnage lent |
| Capteur de courant | INA219, INA226 (I²C) | précis, rapide, scriptable | montage électronique |
| Capteurs internes | PMIC du Raspberry Pi 5 | aucun matériel, détail par rail d'alimentation | hors pertes de conversion et périphériques USB |
| Modèles logiciels | `powertop`, `perf`, Eprof | attribution par processus | estimation indirecte, à calibrer |
| Mesure réseau | `tcpdump`, `/proc/net/dev`, `ss`, `curl -w` | octets et durées exacts | ne donne pas d'énergie |

Sans wattmètre ni capteur externe, l'étude utilise les capteurs internes du
Raspberry Pi 5, complétés par des indicateurs logiciels (CPU, trafic réseau, réveils).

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

L'application affiche les deux prochains passages avec un bus animé (12 images par
seconde). Elle interroge l'API toutes les 80 secondes et à chaque appui sur un bouton ;
un appui long éteint l'écran et suspend les requêtes.

Deux versions au comportement identique ont été comparées : la version Python, en
service jusqu'au 28/10/2026, et sa réécriture en Go. Elles diffèrent par l'affichage
et par l'accès à l'API :

| Version | Affichage | Accès à l'API |
|---|---|---|
| Python (commit `20f914e`) | conversion d'image écrite en Python pur | `requests.get` sans session : **une nouvelle connexion TLS à chaque requête** |
| Go (actuelle) | conversion compilée | un seul client HTTP : **connexion conservée, HTTP/2, gzip** |

On peut ainsi comparer deux stratégies d'accès opposées sur le matériel réel.

### 3.3 L'API interrogée

L'application appelle le service `stop-monitoring` de PRIM, qui renvoie les prochains
passages à un arrêt au format SIRI (JSON). Les caractéristiques relevées par le banc
d'essai (§ 3.4, fichier `reseau_avec_cle.txt`) déterminent les stratégies
applicables :

| Propriété | Valeur relevée |
|---|---|
| Transport | HTTPS, HTTP/1.1 ou HTTP/2 au choix du client |
| Corps de réponse | 2 392 o en JSON non compressé |
| En-têtes et enveloppe TLS | ~3,2 ko par réponse en HTTP/1.1 (5 631 o reçus pour un corps de 2 392 o) : plus lourds que les données elles-mêmes |
| Cache | cache client interdit (`Cache-Control: no-store`) |
| Validation | ni `ETag` ni `Last-Modified` |

### 3.4 Prototype

Le Raspberry Pi 5 intègre un circuit de gestion de l'alimentation (PMIC) qui mesure
tension et courant sur chacun de ses rails (processeur, mémoire, Wi-Fi…). La puissance
retenue est la somme de ces rails. Elle ne compte ni les pertes du convertisseur 5 V
ni les périphériques USB : elle sert à **comparer** des scénarios, pas à donner la
consommation à la prise.

Trois outils ont été développés :

- **`etude/mesure`** relève chaque seconde la puissance, le CPU, les réveils de
  l'application, le trafic Wi-Fi, la fréquence et la température du processeur.
- **`etude/mesurer.sh`** enchaîne les scénarios : sans application, version Go,
  version Python.
- **`etude/reseau`** compare les stratégies d'accès à l'API : temps CPU, octets
  échangés et durée par requête. Il teste aussi les requêtes conditionnelles, le
  filtrage et la tenue d'une connexion inactive.

### 3.5 Protocole

Chaque scénario comprend 20 secondes de stabilisation puis 120 mesures, une par
seconde, sans utilisation interactive du Raspberry Pi. Les moyennes sont données avec
leur intervalle de confiance à 95 %. Le banc réseau envoie 30 requêtes par stratégie.

---

## 4. Résultats

### 4.1 Consommation globale de l'afficheur

| Scénario | Puissance moyenne (W) | dont cœur CPU (W) | CPU de l'application (% d'un cœur) | Réveils de l'application (/s) |
|---|---|---|---|---|
| Raspberry Pi sans application | **2,24** ± 0,04 | 0,71 | — | — |
| Version Go | **2,66** ± 0,06 | 0,93 | 9,5 | ~4 000 |
| Version Python | **3,28** ± 0,15 | 1,57 | 43,0 | ~2 500 |

Le surcoût de l'application est l'écart avec le Raspberry Pi sans application :

| Version | Surcoût (W) | Par jour | Par an |
|---|---|---|---|
| Python | 1,04 | 25 Wh | 9,1 kWh |
| Go | **0,42** | 10 Wh | 3,7 kWh |

La version Go réduit le surcoût de 59 % (−0,62 W). La série du 29/10/2026 donne des
surcoûts proches (0,50 W pour Go, 1,26 W pour Python). Le CPU mesuré pour Python
(43 %) est proche de sa moyenne en service (38,4 % sur 38 jours) : le scénario est
représentatif.

Ce gain vient de l'affichage, pas du réseau. En Python, une image coûte 29 ms de
calcul, dont 22 ms pour convertir les pixels au format de l'écran ; en Go, le rendu
coûte 3,5 ms. À 12 images par seconde, ce travail occupe le processeur en continu.

Enfin, le Raspberry Pi consomme déjà 2,24 W sans application, soit 84 % du total
avec la version Go.

### 4.2 Coût d'une requête selon la stratégie d'accès

Le banc d'essai a comparé six manières d'interroger l'API (03/11/2026) :

| Stratégie | CPU par requête | Octets reçus | Octets envoyés | Total échangé |
|---|---|---|---|---|
| Nouvelle connexion + gzip (*version Python*) | 9,1 ms | 7 719 | 1 874 | 9 593 o |
| Nouvelle connexion, sans gzip | 9,0 ms | 9 434 | 1 851 | 11 285 o |
| Nouvelle connexion + reprise de session TLS | 3,1 ms | 5 687 | 2 115 | 7 802 o |
| Connexion réutilisée + gzip, HTTP/1.1 | 0,7 ms | 3 925 | 298 | 4 223 o |
| Connexion réutilisée, sans gzip, HTTP/1.1 | 0,7 ms | 5 631 | 275 | 5 906 o |
| Connexion réutilisée + gzip, HTTP/2 (*version Go*) | 0,7 ms | 2 166 | 104 | **2 270 o** |

L'ouverture de la connexion domine : la négociation TLS représente environ 90 % du CPU
et plus de la moitié des octets.

- **Réutiliser la connexion** divise le CPU par plus de 10 (9,1 → 0,7 ms).
- **Reprendre la session TLS** réduit le CPU de 66 % quand la connexion a été fermée.
- **HTTP/2** compresse les en-têtes, le poste le plus lourd : 45 % d'octets reçus en
  moins qu'en HTTP/1.1.
- **gzip** économise environ 1,7 ko par réponse, pour un coût de calcul non mesurable.

Au total, la version Go divise par 13 le CPU et par 4 les octets de chaque requête par
rapport à la version Python. Les durées de requête (48 à 92 ms) dépendent surtout du
réseau et ne départagent pas les stratégies.

**En conditions réelles**, le serveur garde une connexion inactive ouverte au moins
80 secondes. Sur l'afficheur, `ss` montre une seule connexion sur plusieurs
rafraîchissements : la première requête échange 6 868 o (avec la négociation TLS),
les suivantes 1 253 à 2 873 o. L'étude a révélé un défaut : après une réponse en
erreur, la connexion était fermée et devait être renégociée. Il a été corrigé dans
`api.go`.

### 4.3 Évaluation des stratégies

**Fréquence de polling (R1).** Pour passer du temps CPU à l'énergie, on prend le
rapport mesuré sur la version Go : 0,42 W pour 9,5 % d'un cœur, soit environ 4,5 mJ
par milliseconde de CPU (borne haute, car l'affichage y est inclus).

| Intervalle | Requêtes par jour | Connexion neuve à chaque requête | Connexion conservée (HTTP/2) |
|---|---|---|---|
| 30 s | 2 880 | 117 J · 27,6 Mo | 9 J · 6,5 Mo |
| **80 s (actuel)** | **1 080** | 44 J · 10,4 Mo | **3,4 J · 2,5 Mo** |
| 2 min | 720 | 29 J · 6,9 Mo | 2,3 J · 1,6 Mo |
| 5 min | 288 | 12 J · 2,8 Mo | 0,9 J · 0,7 Mo |

Le surcoût quotidien de la version Go est d'environ 36 600 J (10 Wh). Même avec une
connexion neuve toutes les 30 secondes, les requêtes n'en représentent que 0,3 % ; au
rythme actuel, 0,01 %. La fréquence de polling change le volume de données et la
charge du serveur, pas la consommation de l'afficheur.

**Réutilisation des connexions (R2) et compression (R3).** Ce sont les leviers les
plus efficaces par requête (§ 4.2). Ils sont en place dans la version Go.

**Cache local (R4).** Le serveur interdit le cache client. Un cache applicatif
reviendrait à espacer les requêtes quand le prochain bus est loin : son gain est donc
borné par celui de R1. Non implémenté.

**Requêtes conditionnelles (R5).** Le serveur ne fournit ni `ETag` ni
`Last-Modified`. Abandonné.

**Filtrage des données (R6).** L'API accepte le filtre `LineRef`, mais une seule ligne
dessert l'arrêt : la réponse filtrée est identique (2 392 o).

**Regroupement des requêtes (R7).** Regrouper les requêtes n'a d'intérêt que si
chacune réveille la radio Wi-Fi. Or la radio est déjà active une seconde sur neuf
environ sans l'application (13 s sur 120), à cause du trafic de fond du système.
L'application n'ajoute qu'un réveil toutes les 80 s (16 s actives sur 120 avec
elle). Les regrouper ne changerait donc presque rien.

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

Les optimisations réseau réduisent fortement le coût **d'une** requête, mais une
requête toutes les 80 secondes pèse si peu que leur effet disparaît dans la
consommation globale. Ce qui compte, c'est ce qui tourne **en continu** : ici,
l'animation de l'écran. Sa réécriture fait passer la consommation totale de 3,28 W à
2,66 W (−19 %).

Ce constat vaut pour un appareil à écran permanent. Pour un appareil sans écran, comme
un capteur sur batterie qui ne se réveille que pour interroger l'API, le réseau
pèserait davantage ; ce cas n'a pas été mesuré.

---

## 6. Recommandations

### 6.1 Bonnes pratiques pour des accès API sobres

1. **Mesurer avant d'optimiser** : sur un appareil qui fait autre chose, la part du
   réseau est souvent marginale.
2. **Utiliser un seul client HTTP** pour garder la connexion ouverte, et **lire
   entièrement chaque réponse**, même en erreur, pour pouvoir la réutiliser.
3. **Activer la reprise de session TLS** pour les cas où la connexion est fermée (en
   Go : `tls.Config{ClientSessionCache: tls.NewLRUClientSessionCache(n)}`).
4. **Préférer HTTP/2**, qui compresse les en-têtes.
5. **Demander des réponses compressées** (`Accept-Encoding: gzip`).
6. **Adapter la fréquence de polling** au besoin réel (bus lointain, écran éteint).
7. **Utiliser `ETag` et les filtres** du serveur lorsqu'ils sont pris en charge.

### 6.2 Pour l'afficheur étudié

1. **Garder l'accès à l'API tel quel** : c'est la moins coûteuse des six stratégies
   mesurées (§ 4.2). Allonger le polling ne changerait rien de mesurable.
2. **Concentrer les efforts sur l'affichage**, qui fait l'essentiel du surcoût. Les
   pistes (fréquence d'images, rétroéclairage, extinction automatique) restent à
   mesurer.

---

## 7. Limites et perspectives

**Mesure de puissance.** Les capteurs internes ne voient ni les pertes du
convertisseur 5 V ni les périphériques USB. Un wattmètre USB permettrait de confirmer
les écarts à la prise.

**Résolution temporelle.** Une mesure par seconde ne permet pas d'isoler une requête,
qui dure moins de 150 ms. Le coût du réseau a donc été estimé à partir du temps CPU,
et les réveils de la radio n'ont pas été mesurés directement. Un capteur rapide
(INA226) le permettrait.

**Pistes non explorées.** Ethernet plutôt que Wi-Fi, désactivation de l'interface
graphique, luminosité de l'écran, extinction automatique, appareil sans écran.

---

## 8. Conclusion

Bien choisir sa stratégie d'accès à une API change beaucoup le coût d'une requête :
conserver la connexion, utiliser HTTP/2 et compresser divise par plus de 10 le temps
de calcul et par 4 le volume échangé. Ces pratiques sont simples et allègent aussi le
serveur et le réseau.

Sur l'afficheur étudié, leur effet sur la consommation est pourtant imperceptible :
les requêtes représentent environ 0,1 % du surcoût avec une connexion neuve à chaque
fois, et 0,01 % avec une connexion conservée. L'essentiel vient de l'affichage, dont
la réécriture a réduit le surcoût de 59 % (−0,62 W), un résultat confirmé par deux
séries de mesures.

Avant d'optimiser, il faut donc mesurer où passe l'énergie. Sur un appareil à écran
permanent, c'est l'affichage qu'il faut traiter en priorité. Sur un appareil qui ne
fait qu'interroger une API, la requête deviendrait le poste principal, mais ce cas
reste à mesurer.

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
| 03/11/2026 | Sans application, Go, Python| [`sans_app`](resultats/sans_app.md), [`go`](resultats/go.md), [`python_20f914e`](resultats/python_20f914e.md) (+ CSV) |
| 03/11/2026 | Banc réseau complet avec clé, R5, R6 | [`reseau_avec_cle.txt`](resultats/reseau_avec_cle.txt) |
| 03/11/2026 | Connexion inactive après 80 s | [`reseau_pause.txt`](resultats/reseau_pause.txt) |
