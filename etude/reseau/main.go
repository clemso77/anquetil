// Banc d'essai des accès à l'API PRIM.
//
// Pour chaque stratégie d'accès (connexion neuve ou réutilisée, gzip, reprise
// de session TLS, HTTP/2), il envoie 30 requêtes et affiche par requête :
// le temps CPU consommé, la durée, et les octets réellement reçus et envoyés.
//
// Il vérifie aussi si le serveur accepte les requêtes conditionnelles (R5) et
// le filtrage par ligne (R6). Avec -pause, il vérifie seulement si une
// connexion inactive reste ouverte (R2).
//
// Utilisation :
//
//	PRIM_API_KEY=... go run ./etude/reseau
//	PRIM_API_KEY=... go run ./etude/reseau -pause 80s
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync/atomic"
	"syscall"
	"time"
)

const adresseAPI = "https://prim.iledefrance-mobilites.fr/marketplace/stop-monitoring?MonitoringRef=STIF%3AStopPoint%3AQ%3A7800%3A"

const requetesParStrategie = 30

// Compteurs mis à jour à chaque lecture/écriture sur le réseau et à chaque
// nouvelle connexion. Ils sont atomiques car HTTP/2 lit dans un autre thread.
var octetsRecus, octetsEnvoyes, connexionsOuvertes atomic.Int64

// connexionComptee enveloppe une connexion réseau pour compter les octets.
type connexionComptee struct {
	net.Conn
}

func (c connexionComptee) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	octetsRecus.Add(int64(n))
	return n, err
}

func (c connexionComptee) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	octetsEnvoyes.Add(int64(n))
	return n, err
}

// ouvrirConnexion est appelée par le client HTTP pour chaque nouvelle connexion TCP.
func ouvrirConnexion(ctx context.Context, reseau, adresse string) (net.Conn, error) {
	connexionsOuvertes.Add(1)
	conn, err := (&net.Dialer{}).DialContext(ctx, reseau, adresse)
	if err != nil {
		return nil, err
	}
	return connexionComptee{conn}, nil
}

// Strategie décrit une manière d'interroger l'API.
type Strategie struct {
	Nom          string
	Reutiliser   bool // garder la connexion ouverte entre deux requêtes
	Gzip         bool // demander une réponse compressée
	ReprendreTLS bool // reprendre la session TLS précédente sur une nouvelle connexion
	HTTP2        bool // autoriser HTTP/2
}

// nouveauClient crée un client HTTP configuré selon la stratégie.
func nouveauClient(s Strategie) *http.Client {
	transport := &http.Transport{
		DialContext:        ouvrirConnexion,
		DisableKeepAlives:  !s.Reutiliser,
		DisableCompression: !s.Gzip,
		ForceAttemptHTTP2:  s.HTTP2,
		TLSClientConfig:    &tls.Config{},
	}
	if s.ReprendreTLS {
		transport.TLSClientConfig.ClientSessionCache = tls.NewLRUClientSessionCache(8)
	}
	if !s.HTTP2 {
		// Une table vide désactive HTTP/2 : le client reste en HTTP/1.1.
		transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	return &http.Client{Transport: transport, Timeout: 15 * time.Second}
}

// requete envoie un GET à l'API et renvoie la réponse et son corps complet.
func requete(client *http.Client, adresse string, entetes map[string]string) (*http.Response, []byte, error) {
	req, err := http.NewRequest("GET", adresse, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("apikey", os.Getenv("PRIM_API_KEY"))
	for nom, valeur := range entetes {
		req.Header.Set(nom, valeur)
	}
	reponse, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer reponse.Body.Close()
	corps, err := io.ReadAll(reponse.Body)
	return reponse, corps, err
}

// tempsCPU renvoie le temps CPU consommé par ce programme depuis son lancement.
func tempsCPU() time.Duration {
	var usage syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

// mesurer envoie n requêtes avec la stratégie donnée et affiche les coûts moyens.
func mesurer(s Strategie, n int) {
	client := nouveauClient(s)
	octetsRecus.Store(0)
	octetsEnvoyes.Store(0)
	cpuDebut := tempsCPU()
	debut := time.Now()

	protocole := ""
	for i := 0; i < n; i++ {
		reponse, _, err := requete(client, adresseAPI, nil)
		if err != nil {
			fmt.Println(s.Nom, ":", err)
			return
		}
		protocole = reponse.Proto
		if reponse.TLS != nil && reponse.TLS.DidResume {
			protocole += " repris"
		}
	}

	cpu := float64(tempsCPU()-cpuDebut) / 1e6 / float64(n)
	duree := float64(time.Since(debut).Milliseconds()) / float64(n)
	fmt.Printf("%-34s CPU/req=%6.1f ms  durée/req=%5.0f ms  reçu/req=%6d o  envoyé/req=%5d o  (%s)\n",
		s.Nom, cpu, duree, octetsRecus.Load()/int64(n), octetsEnvoyes.Load()/int64(n), protocole)
}

// testerConditionnel (R5) : le serveur fournit-il ETag / Last-Modified et répond-il 304 ?
func testerConditionnel() {
	client := nouveauClient(Strategie{Reutiliser: true, Gzip: true})
	reponse, _, err := requete(client, adresseAPI, nil)
	if err != nil {
		fmt.Println("R5 :", err)
		return
	}
	etag := reponse.Header.Get("ETag")
	derniereModif := reponse.Header.Get("Last-Modified")
	fmt.Printf("R5 ETag=%q Last-Modified=%q Cache-Control=%q\n", etag, derniereModif, reponse.Header.Get("Cache-Control"))

	if etag != "" {
		r, corps, err := requete(client, adresseAPI, map[string]string{"If-None-Match": etag})
		if err == nil {
			fmt.Printf("R5 If-None-Match -> %s, corps %d o\n", r.Status, len(corps))
		}
	}
	if derniereModif != "" {
		r, corps, err := requete(client, adresseAPI, map[string]string{"If-Modified-Since": derniereModif})
		if err == nil {
			fmt.Printf("R5 If-Modified-Since -> %s, corps %d o\n", r.Status, len(corps))
		}
	}
}

// Partie de la réponse SIRI utile pour connaître les lignes présentes à l'arrêt.
type reponseSIRI struct {
	Siri struct {
		ServiceDelivery struct {
			StopMonitoringDelivery []struct {
				MonitoredStopVisit []struct {
					MonitoredVehicleJourney struct {
						LineRef struct{ Value string }
					}
				}
			}
		}
	}
}

// testerFiltrage (R6) : taille de la réponse filtrée avec LineRef, pour chaque ligne de l'arrêt.
func testerFiltrage() {
	client := nouveauClient(Strategie{Reutiliser: true})
	_, corps, err := requete(client, adresseAPI, nil)
	if err != nil {
		fmt.Println("R6 :", err)
		return
	}

	var siri reponseSIRI
	json.Unmarshal(corps, &siri)
	passagesParLigne := map[string]int{}
	for _, livraison := range siri.Siri.ServiceDelivery.StopMonitoringDelivery {
		for _, passage := range livraison.MonitoredStopVisit {
			passagesParLigne[passage.MonitoredVehicleJourney.LineRef.Value]++
		}
	}
	fmt.Printf("R6 sans filtre : %d o, passages par ligne %v\n", len(corps), passagesParLigne)

	for ligne := range passagesParLigne {
		r, corpsFiltre, err := requete(client, adresseAPI+"&LineRef="+url.QueryEscape(ligne), nil)
		if err == nil {
			fmt.Printf("R6 LineRef=%s -> %s, %d o\n", ligne, r.Status, len(corpsFiltre))
		}
	}
}

// testerPause (R2) : après une pause, la requête suivante réutilise-t-elle la connexion ?
func testerPause(pause time.Duration) {
	for _, http2 := range []bool{false, true} {
		client := nouveauClient(Strategie{Reutiliser: true, Gzip: true, HTTP2: http2})

		if _, _, err := requete(client, adresseAPI, nil); err != nil {
			fmt.Println("R2 :", err)
			return
		}
		avant := connexionsOuvertes.Load()
		time.Sleep(pause)
		reponse, _, err := requete(client, adresseAPI, nil)
		if err != nil {
			fmt.Println("R2 :", err)
			return
		}
		reutilisee := connexionsOuvertes.Load() == avant // aucune nouvelle connexion ouverte
		fmt.Printf("R2 %s, pause %v : connexion réutilisée = %v\n", reponse.Proto, pause, reutilisee)
	}
}

func main() {
	pause := flag.Duration("pause", 0, "si > 0 : teste seulement si la connexion survit à cette pause (ex. 80s)")
	flag.Parse()

	if *pause > 0 {
		testerPause(*pause)
		return
	}

	// Quelques requêtes pour « chauffer » le DNS et le réseau, non comptées.
	mesurer(Strategie{Nom: "échauffement", Reutiliser: true, Gzip: true}, 2)

	strategies := []Strategie{
		{Nom: "nouvelle conn + gzip (v. Python)", Gzip: true},
		{Nom: "nouvelle conn, sans gzip"},
		{Nom: "nouvelle conn + gzip + reprise TLS", Gzip: true, ReprendreTLS: true},
		{Nom: "conn réutilisée + gzip", Reutiliser: true, Gzip: true},
		{Nom: "conn réutilisée, sans gzip", Reutiliser: true},
		{Nom: "conn réutilisée + gzip, HTTP/2", Reutiliser: true, Gzip: true, HTTP2: true},
	}
	for _, s := range strategies {
		mesurer(s, requetesParStrategie)
	}

	testerConditionnel()
	testerFiltrage()
}
