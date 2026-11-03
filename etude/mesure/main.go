// Programme de mesure de la consommation du Raspberry Pi 5.
//
// Toutes les secondes, il relève :
//   - la puissance totale et celle du cœur CPU, lues sur les capteurs du PMIC ;
//   - le CPU utilisé par l'application suivie et par tout le système ;
//   - le nombre de réveils de l'application (changements de contexte) ;
//   - le trafic Wi-Fi, la fréquence et la température du processeur.
//
// À la fin, il affiche un tableau de synthèse (moyenne, écart-type, min, max).
//
// Utilisation :
//
//	go run ./etude/mesure -pid 1234 -duree 120 -csv etude/resultats/go.csv -nom go
//	go run ./etude/mesure -pmic    # affiche seulement la lecture brute du PMIC
package main

import (
	"bytes"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// ---------------------------------------------------------------------------
// Lecture de la puissance (PMIC)
// ---------------------------------------------------------------------------

// lirePMIC envoie la commande firmware "pmic_read_adc" (la même que
// "vcgencmd pmic_read_adc") par la mailbox /dev/vcio et renvoie la réponse.
func lirePMIC() (string, error) {
	f, err := os.OpenFile("/dev/vcio", os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()

	// Message envoyé au firmware, sous forme d'entiers de 32 bits :
	// [0] taille totale du message en octets
	// [1] code de requête (0)
	// [2] tag "get_generic_command"
	// [3] taille de la zone de texte
	// [4], [5] codes de réponse remplis par le firmware
	// [6...] texte de la commande, remplacé par la réponse
	const tailleTexte = 1024
	var message [6 + tailleTexte/4 + 1]uint32
	message[0] = uint32(len(message) * 4)
	message[2] = 0x00030080
	message[3] = tailleTexte

	texte := (*[tailleTexte]byte)(unsafe.Pointer(&message[6]))
	copy(texte[:], "pmic_read_adc")

	const ioctlMailbox = 0xC0086400
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), ioctlMailbox, uintptr(unsafe.Pointer(&message[0])))
	if errno != 0 {
		return "", errno
	}

	fin := bytes.IndexByte(texte[:], 0)
	if fin < 0 {
		fin = tailleTexte
	}
	return string(texte[:fin]), nil
}

// lirePuissance renvoie la puissance totale (somme tension × courant de tous
// les rails) et celle du cœur CPU (rail VDD_CORE), en watts.
//
// Le PMIC répond avec des lignes de la forme :
//
//	VDD_CORE_A current(7)=2.31000000A
//	VDD_CORE_V volt(15)=0.82000000V
func lirePuissance() (total, coeur float64, err error) {
	reponse, err := lirePMIC()
	if err != nil {
		return 0, 0, err
	}

	courants := map[string]float64{}
	tensions := map[string]float64{}
	for _, ligne := range strings.Split(reponse, "\n") {
		champs := strings.Fields(ligne)
		if len(champs) != 2 {
			continue
		}
		egal := strings.Index(champs[1], "=")
		if egal < 0 {
			continue
		}
		valeur, err := strconv.ParseFloat(strings.TrimRight(champs[1][egal+1:], "AV"), 64)
		if err != nil {
			continue
		}
		nom := champs[0]
		if strings.HasSuffix(nom, "_A") {
			courants[strings.TrimSuffix(nom, "_A")] = valeur
		} else if strings.HasSuffix(nom, "_V") {
			tensions[strings.TrimSuffix(nom, "_V")] = valeur
		}
	}

	for rail, courant := range courants {
		total += courant * tensions[rail]
	}
	coeur = courants["VDD_CORE"] * tensions["VDD_CORE"]
	return total, coeur, nil
}

// ---------------------------------------------------------------------------
// Lecture des compteurs du système (/proc et /sys)
// ---------------------------------------------------------------------------

// versEntier convertit un texte en entier (0 en cas d'erreur).
func versEntier(s string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n
}

// lireFichier renvoie le contenu d'un fichier ("" en cas d'erreur).
func lireFichier(chemin string) string {
	contenu, _ := os.ReadFile(chemin)
	return string(contenu)
}

// tempsCPUProcessus renvoie le temps CPU (utilisateur + système) consommé par
// un processus depuis son lancement, en "ticks" (1/100 s).
func tempsCPUProcessus(pid int) int64 {
	stat := lireFichier(fmt.Sprintf("/proc/%d/stat", pid))
	// Le nom du processus est entre parenthèses et peut contenir des espaces :
	// on ne découpe qu'après la dernière parenthèse.
	parenthese := strings.LastIndex(stat, ")")
	if parenthese < 0 {
		return 0
	}
	champs := strings.Fields(stat[parenthese+1:])
	if len(champs) < 13 {
		return 0
	}
	return versEntier(champs[11]) + versEntier(champs[12]) // utime + stime
}

// reveilsProcessus renvoie le nombre total de changements de contexte
// (volontaires et non volontaires) de tous les threads d'un processus.
func reveilsProcessus(pid int) int64 {
	var total int64
	fichiers, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/status", pid))
	for _, fichier := range fichiers {
		for _, ligne := range strings.Split(lireFichier(fichier), "\n") {
			if strings.Contains(ligne, "ctxt_switches:") {
				total += versEntier(strings.Fields(ligne)[1])
			}
		}
	}
	return total
}

// tempsCPUSysteme renvoie le temps CPU total et le temps d'inactivité de la
// machine (première ligne de /proc/stat), en ticks.
func tempsCPUSysteme() (total, inactif int64) {
	premiereLigne := strings.Split(lireFichier("/proc/stat"), "\n")[0]
	champs := strings.Fields(premiereLigne) // cpu user nice system idle iowait irq softirq ...
	if len(champs) < 8 {
		return 0, 0
	}
	for _, valeur := range champs[1:8] {
		total += versEntier(valeur)
	}
	inactif = versEntier(champs[4]) + versEntier(champs[5]) // idle + iowait
	return total, inactif
}

// octetsWifi renvoie le nombre d'octets reçus + envoyés par l'interface wlan0.
func octetsWifi() int64 {
	for _, ligne := range strings.Split(lireFichier("/proc/net/dev"), "\n") {
		ligne = strings.TrimSpace(ligne)
		if strings.HasPrefix(ligne, "wlan0:") {
			champs := strings.Fields(strings.TrimPrefix(ligne, "wlan0:"))
			return versEntier(champs[0]) + versEntier(champs[8]) // reçus + envoyés
		}
	}
	return 0
}

// ---------------------------------------------------------------------------
// Statistiques
// ---------------------------------------------------------------------------

// resumer renvoie la moyenne, l'écart-type, le minimum et le maximum d'une série.
func resumer(valeurs []float64) (moyenne, ecartType, minimum, maximum float64) {
	if len(valeurs) == 0 {
		return 0, 0, 0, 0
	}
	minimum, maximum = valeurs[0], valeurs[0]
	somme := 0.0
	for _, v := range valeurs {
		somme += v
		minimum = math.Min(minimum, v)
		maximum = math.Max(maximum, v)
	}
	moyenne = somme / float64(len(valeurs))

	sommeCarres := 0.0
	for _, v := range valeurs {
		sommeCarres += (v - moyenne) * (v - moyenne)
	}
	ecartType = math.Sqrt(sommeCarres / float64(len(valeurs)))
	return moyenne, ecartType, minimum, maximum
}

// ---------------------------------------------------------------------------
// Programme principal
// ---------------------------------------------------------------------------

const ticksParSeconde = 100 // unité des temps CPU de /proc sous Linux

// Indicateurs relevés à chaque seconde, dans l'ordre des colonnes du CSV.
var indicateurs = []string{
	"P totale PMIC (W)",
	"P cœur CPU (W)",
	"CPU app (% cœur)",
	"CPU système (% cœur)",
	"Réveils app (/s)",
	"Trafic Wi-Fi (o/s)",
	"Fréquence (MHz)",
	"Température (°C)",
}

const enteteCSV = "t,p_total_w,p_core_w,app_cpu_pct,sys_cpu_pct,app_ctx_s,wifi_o_s,freq_mhz,temp_c"

func main() {
	pid := flag.Int("pid", 0, "processus à suivre (0 = aucun)")
	duree := flag.Int("duree", 120, "durée de la mesure en secondes")
	cheminCSV := flag.String("csv", "", "fichier CSV de sortie (optionnel)")
	nom := flag.String("nom", "mesure", "nom du scénario, affiché dans la synthèse")
	afficherPMIC := flag.Bool("pmic", false, "afficher la lecture brute du PMIC et quitter")
	flag.Parse()

	if *afficherPMIC {
		reponse, err := lirePMIC()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Lecture du PMIC impossible :", err)
			os.Exit(1)
		}
		fmt.Println(reponse)
		return
	}

	var csv *os.File
	if *cheminCSV != "" {
		var err error
		csv, err = os.Create(*cheminCSV)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer csv.Close()
		fmt.Fprintln(csv, enteteCSV)
	}

	// series[i] contient toutes les valeurs relevées pour indicateurs[i].
	series := make([][]float64, len(indicateurs))

	// Valeurs des compteurs à la mesure précédente.
	cpuApp, reveils, wifi := tempsCPUProcessus(*pid), reveilsProcessus(*pid), octetsWifi()
	cpuTotal, cpuInactif := tempsCPUSysteme()
	instant := time.Now()

	for i := 0; i < *duree; i++ {
		time.Sleep(time.Second)

		nouveauCpuApp, nouveauxReveils, nouveauWifi := tempsCPUProcessus(*pid), reveilsProcessus(*pid), octetsWifi()
		nouveauCpuTotal, nouveauCpuInactif := tempsCPUSysteme()
		maintenant := time.Now()
		secondes := maintenant.Sub(instant).Seconds()

		puissance, puissanceCoeur, err := lirePuissance()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Lecture du PMIC impossible :", err)
			os.Exit(1)
		}

		// CPU système : part non inactive des 4 cœurs, exprimée en % d'un cœur (max 400 %).
		partActive := 1 - float64(nouveauCpuInactif-cpuInactif)/float64(nouveauCpuTotal-cpuTotal)

		mesures := []float64{
			puissance,
			puissanceCoeur,
			100 * float64(nouveauCpuApp-cpuApp) / ticksParSeconde / secondes,
			400 * partActive,
			float64(nouveauxReveils-reveils) / secondes,
			float64(nouveauWifi-wifi) / secondes,
			float64(versEntier(lireFichier("/sys/devices/system/cpu/cpu0/cpufreq/scaling_cur_freq"))) / 1000,
			float64(versEntier(lireFichier("/sys/class/thermal/thermal_zone0/temp"))) / 1000,
		}

		for j, valeur := range mesures {
			series[j] = append(series[j], valeur)
		}
		if csv != nil {
			fmt.Fprintf(csv, "%d", maintenant.Unix())
			for _, valeur := range mesures {
				fmt.Fprintf(csv, ",%.3f", valeur)
			}
			fmt.Fprintln(csv)
		}

		cpuApp, reveils, wifi = nouveauCpuApp, nouveauxReveils, nouveauWifi
		cpuTotal, cpuInactif = nouveauCpuTotal, nouveauCpuInactif
		instant = maintenant
	}

	// Tableau de synthèse au format Markdown.
	fmt.Printf("Scénario : %s (%d s, pid %d)\n\n", *nom, *duree, *pid)
	fmt.Println("| Indicateur | Moyenne | Écart-type | Min | Max |")
	fmt.Println("|---|---|---|---|---|")
	for i, nomIndicateur := range indicateurs {
		moyenne, ecartType, minimum, maximum := resumer(series[i])
		fmt.Printf("| %s | %.3f | %.3f | %.3f | %.3f |\n", nomIndicateur, moyenne, ecartType, minimum, maximum)
	}
}
