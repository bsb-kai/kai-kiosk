package main

// Browser-Wächter (ab 0.1.46, Peter 2026-12-09): in der Nacht 08./09.12. fror um 01:27 an allen drei Büro-Kiosks
// Friedrichshafen gleichzeitig Chromium ein — weißer Bildschirm, F5 ging nicht, dieser Dienst lief weiter (Herzschlag an KAI kam),
// aber die KAI-Seite schickte keine Zustandsberichte mehr. Erst ein Neustart des Geräts aus KAI half.
//
// Jetzt meldet die KAI-Seite jede Minute ein Lebenszeichen an POST /api/kai/seite-lebt (gleiche Prüfung wie das Herunterfahren:
// nur vom Gerät, nur von der KAI-Seite, nur mit dem Geräteschlüssel). Kommt seit 15 Min. keines mehr, ABER früher schon eines
// (ein älteres KAI schickt keine — sonst startete der Browser ständig neu), und der Browser läuft, startet der Dienst den Browser
// neu: er beendet Chromium, kiosk-browser.sh startet ihn nach 2 s wieder auf den Ladebildschirm (/boot → KAI). Höchstens ein
// Neustart je 30 Min.; meldet sich die Seite nach 3 Browser-Neustarts in Folge immer noch nicht, startet er einmal das Gerät neu.
// Öffnet die KAI-Seite ein Portal (fremde Seite, dort läuft KAI nicht), meldet sie das mit — dann gilt eine Frist von 60 Min.
// Jede Aktion steht im Geräte-Protokoll (logEvent) und geht damit an KAI (Monitoring → Kiosks → Protokoll).
//
// Ab 0.1.47 (Peter 10.12.: „sodass wir es wirklich erkennen können“): zu jedem Ereignis eine Momentaufnahme des Geräts
// (diagnose.go — Speicher, Chromium-Speicher, Speicher der KAI-Seite, Laufzeit, Last, Speichermangel-Abbrüche und Abstürze
// aus dem Kernel-Protokoll). Gemeldet wird zusätzlich: „Seite meldet sich seit 3 Min. nicht“ (der Moment des Einfrierens,
// noch vor dem Neustart), „Seite meldet sich wieder“, ein Browser, der sich OHNE den Wächter beendet hat (Absturz oder
// geschlossen — danach verwirft KAI die Anmeldung, weil der Browser neu auf /boot startet) und alle 4 Std. der Zustand.

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	waechterFrist       = 15 * time.Minute // ohne Lebenszeichen → Browser neu starten
	waechterPortalFrist = 60 * time.Minute // KAI-Seite hat ein Portal geöffnet
	waechterSperre      = 30 * time.Minute // höchstens ein Neustart je 30 Min.
	waechterMaxVersuche = 3                // danach einmal das Gerät neu starten
	waechterTakt        = time.Minute
	waechterStilleMeld  = 3 * time.Minute  // ab hier „Seite meldet sich nicht“ ins Protokoll (einmal je Stille)
	waechterZustand     = 4 * time.Hour    // so oft eine Momentaufnahme ohne Anlass (Verlauf, z. B. wachsender Speicher)
	waechterDiagnoseNeu = 15 * time.Minute // Beobachtung: Hänger-Diagnose so oft wiederholen, solange die Seite still ist
)

type browserWaechter struct {
	mu              sync.Mutex
	gesehen         bool // seit dem Start schon ein Lebenszeichen?
	letztesLeben    time.Time
	frist           time.Duration
	letzterNeustart time.Time
	versuche        int       // Browser-Neustarts in Folge ohne Lebenszeichen danach
	geraetNeu       bool      // Gerät schon neu gestartet (in diesem Lauf nur einmal)
	stilleGemeldet  bool      // „Seite meldet sich nicht“ für diese Stille schon im Protokoll
	heapMB          int       // Speicher der KAI-Seite (JS) aus dem letzten Lebenszeichen, 0 = unbekannt
	angemeldet      bool      // laut letztem Lebenszeichen ist jemand angemeldet (ab KAI 12.12.; dann kein Bildschirmfoto)
	letzteDiagnose  time.Time // Beobachtung (0.1.51): Diagnose alle 15 Min. wiederholen, solange die Seite still ist
	ersatzGemeldet  bool      // „Ersatz-Lebenszeichen“ für diese Stille schon im Protokoll
	lebtSeit        time.Time // erstes Lebenszeichen nach dem letzten Browser-Start (für das Kontrollfoto)
}

var waechter = &browserWaechter{}

// lebt: Lebenszeichen der KAI-Seite. portal = die Seite verlässt KAI gleich für ein Portal.
// Rückgabe: Dauer der vorigen Stille, wenn sie als „Seite meldet sich nicht“ gemeldet war (sonst 0).
func (w *browserWaechter) lebt(jetzt time.Time, portal bool) (warStill time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stilleGemeldet && w.gesehen {
		warStill = jetzt.Sub(w.letztesLeben)
	}
	w.stilleGemeldet = false
	w.ersatzGemeldet = false
	if !w.gesehen || w.lebtSeit.IsZero() {
		w.lebtSeit = jetzt
	}
	w.gesehen = true
	w.letztesLeben = jetzt
	w.frist = waechterFrist
	if portal {
		w.frist = waechterPortalFrist
	}
	w.versuche = 0
	return warStill
}

// stilleMelden: true genau einmal je Stille, sobald die Seite sich seit waechterStilleMeld nicht gemeldet hat.
func (w *browserWaechter) stilleMelden(jetzt time.Time) (bool, time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.gesehen || w.stilleGemeldet || w.geraetNeu {
		return false, 0
	}
	still := jetzt.Sub(w.letztesLeben)
	if still < waechterStilleMeld {
		return false, still
	}
	w.stilleGemeldet = true
	w.letzteDiagnose = jetzt
	return true, still
}

// diagnoseWiederholen: in der Beobachtung alle 15 Min. erneut messen, solange die Seite still ist (der Hänger bleibt stehen).
func (w *browserWaechter) diagnoseWiederholen(jetzt time.Time, beob bool) (bool, time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !beob || !w.gesehen || !w.stilleGemeldet || jetzt.Sub(w.letzteDiagnose) < waechterDiagnoseNeu {
		return false, 0
	}
	w.letzteDiagnose = jetzt
	return true, jetzt.Sub(w.letztesLeben)
}

// kontrolleJetzt: die Seite lebt seit mind. 2 Min. an der Anmeldemaske (dann einmal je Browser das Kontrollfoto).
func (w *browserWaechter) kontrolleJetzt(jetzt time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.gesehen && !w.stilleGemeldet && !w.angemeldet && !w.lebtSeit.IsZero() && jetzt.Sub(w.lebtSeit) >= 2*time.Minute &&
		jetzt.Sub(w.letztesLeben) < 2*time.Minute
}

// ersatzMelden: true einmal je Stille, wenn ein „Ersatz-Lebenszeichen“ (ohne keepalive) kommt.
func (w *browserWaechter) ersatzMelden() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ersatzGemeldet {
		return false
	}
	w.ersatzGemeldet = true
	return true
}

// lebtGerade: Lebenszeichen in den letzten 2 Min. und keine gemeldete Stille.
func (w *browserWaechter) lebtGerade(jetzt time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.gesehen && !w.stilleGemeldet && jetzt.Sub(w.letztesLeben) < 2*time.Minute
}

func (w *browserWaechter) istAngemeldet() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.angemeldet
}

// waechterApp: der laufende Dienst (für die Hänger-Diagnose: KAI-Adresse, Geräteschlüssel); nil in Prüfungen.
var waechterApp *App

// haengerDiagnoseStarten: in Prüfungen ersetzt.
var haengerDiagnoseStarten = func(angemeldet bool) {
	if waechterApp != nil {
		go waechterApp.haengerDiagnose(angemeldet)
	}
}

func (w *browserWaechter) heap() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.heapMB
}

// pruefen entscheidet: "" (nichts) | "browser" (Browser neu starten) | "geraet" (Gerät neu starten). Ändert den Zustand.
func (w *browserWaechter) pruefen(jetzt time.Time, browserLaeuft bool) (aktion string, still time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.gesehen || w.geraetNeu {
		return "", 0
	}
	still = jetzt.Sub(w.letztesLeben)
	frist := w.frist
	if frist == 0 {
		frist = waechterFrist
	}
	if still < frist || !browserLaeuft || inBeobachtung() {
		return "", still // Beobachtung (0.1.51): nichts neu starten, der Hänger bleibt stehen
	}
	if !w.letzterNeustart.IsZero() && jetzt.Sub(w.letzterNeustart) < waechterSperre {
		return "", still
	}
	w.letzterNeustart = jetzt
	w.lebtSeit = time.Time{}
	if w.versuche >= waechterMaxVersuche {
		w.geraetNeu = true
		return "geraet", still
	}
	w.versuche++
	return "browser", still
}

const browserMuster = "user-data-dir=.*kai-kiosk-chromium"

// browserLaeuftJetzt: läuft das Kiosk-Chromium (Profil aus kiosk-browser.sh)? In Prüfungen ersetzt.
var browserLaeuftJetzt = func() bool {
	return exec.Command("pgrep", "-f", browserMuster).Run() == nil
}

// browserHauptPid: Prozessnummer des Chromium-Hauptprozesses (der älteste mit dem Kiosk-Profil), 0 = keiner. In Prüfungen ersetzt.
var browserHauptPid = func() int {
	out, err := exec.Command("pgrep", "-o", "-f", browserMuster).Output()
	if err != nil {
		return 0
	}
	n := 0
	fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &n)
	return n
}

// Browser-Wechsel ohne den Wächter erkennen: Hauptprozess hat eine andere Nummer, und WIR haben ihn nicht beendet.
var (
	pidMu          sync.Mutex
	letztePid      int
	selbstBeendet  bool
	letzterZustand time.Time
)

// browserWechsel: true, wenn seit dem letzten Durchgang ein neuer Browser läuft, den nicht der Wächter neu gestartet hat.
func browserWechsel(pid int) bool {
	pidMu.Lock()
	defer pidMu.Unlock()
	if pid == 0 {
		return false // gerade keiner (kiosk-browser.sh startet ihn in 2 s neu) — erst den neuen vergleichen
	}
	alt := letztePid
	letztePid = pid
	if alt == 0 || alt == pid {
		return false
	}
	if selbstBeendet {
		selbstBeendet = false
		return false
	}
	return true
}

func zustandFaellig(jetzt time.Time) bool {
	pidMu.Lock()
	defer pidMu.Unlock()
	if !letzterZustand.IsZero() && jetzt.Sub(letzterZustand) < waechterZustand {
		return false
	}
	letzterZustand = jetzt
	return true
}

// browserBeenden beendet Chromium; kiosk-browser.sh (Schleife) startet ihn nach 2 s neu. Hängt er, nach 5 s hart. In Prüfungen ersetzt.
var browserBeenden = func() {
	if err := exec.Command("pkill", "-TERM", "-f", browserMuster).Run(); err != nil {
		log.Printf("browser-wächter: pkill -TERM: %v", err)
	}
	time.Sleep(5 * time.Second)
	if browserLaeuftJetzt() {
		_ = exec.Command("pkill", "-KILL", "-f", browserMuster).Run()
	}
}

func minuten(d time.Duration) int { return int(d / time.Minute) }

// browserWaechterSchritt: ein Durchgang (aus der Schleife; in Prüfungen direkt mit fester Zeit).
func browserWaechterSchritt(jetzt time.Time) string {
	laeuft := browserLaeuftJetzt()
	if browserWechsel(browserHauptPid()) {
		logEvent("warn", "Browser hat sich beendet und wurde neu gestartet — nicht durch den Wächter (Absturz oder geschlossen; "+
			"KAI zeigt danach die Anmeldemaske). "+diagnose(waechter.heap()))
	}
	if ja, still := waechter.stilleMelden(jetzt); ja {
		logEvent("warn", fmt.Sprintf("Seite meldet sich seit %d Min. nicht (Browser läuft: %s). %s", minuten(still), jaNein(laeuft), diagnose(waechter.heap())))
		haengerDiagnoseStarten(waechter.istAngemeldet()) // 0.1.48: welche Prozessart fehlt, Netz, Chromium-Protokoll, Bild
	} else if ja, still := waechter.diagnoseWiederholen(jetzt, inBeobachtung()); ja {
		logEvent("warn", fmt.Sprintf("Beobachtung: Seite weiter still seit %d Min. (Browser läuft: %s) — Diagnose erneut. %s", minuten(still), jaNein(laeuft), diagnose(waechter.heap())))
		haengerDiagnoseStarten(waechter.istAngemeldet())
	} else if laeuft && waechter.lebtGerade(jetzt) {
		artenMerken(jetzt) // Stand, solange die Seite lebt — zum Vergleich im Hänger
		if waechter.kontrolleJetzt(jetzt) && kontrollfotoFaellig(browserHauptPid()) {
			kontrollfotoStarten()
		}
	}
	aktion, still := waechter.pruefen(jetzt, laeuft)
	switch aktion {
	case "browser":
		logEvent("warn", fmt.Sprintf("Browser neu gestartet (Seite meldete sich %d Min. nicht). %s", minuten(still), diagnose(waechter.heap())))
		pidMu.Lock()
		selbstBeendet = true
		pidMu.Unlock()
		browserBeenden()
	case "geraet":
		logEvent("error", fmt.Sprintf("Gerät neu gestartet: Seite meldete sich nach %d Browser-Neustarts nicht (seit %d Min. still). %s", waechterMaxVersuche, minuten(still), diagnose(waechter.heap())))
		go systemAus("reboot")
	default:
		if zustandFaellig(jetzt) {
			logEvent("info", "Zustand: "+diagnose(waechter.heap())+" · Prozessarten: "+artenText(leseArten()))
		}
	}
	return aktion
}

func jaNein(b bool) string {
	if b {
		return "ja"
	}
	return "nein"
}

func (a *App) browserWaechterLoop() {
	waechterApp = a
	t := time.NewTicker(waechterTakt)
	defer t.Stop()
	for range t.C {
		browserWaechterSchritt(time.Now())
	}
}

// kaiCors: CORS nur für die KAI-Seite (die läuft unter https://…, der Dienst unter http://127.0.0.1:8091).
func kaiCors(w http.ResponseWriter, r *http.Request, cfg *Config) {
	if her := kaiHerkunft(cfg.KaiURL); her != "" && strings.ToLower(r.Header.Get("Origin")) == her {
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-KAI-Device")
		w.Header().Set("Access-Control-Allow-Private-Network", "true")
	}
	w.Header().Set("Cache-Control", "no-store")
}

func (a *App) seiteLebtRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/kai/seite-lebt", func(w http.ResponseWriter, r *http.Request) {
		cfg := a.getCfg()
		kaiCors(w, r, cfg)
		if r.Method == http.MethodOptions {
			if !vomGeraet(r) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "nur POST", http.StatusMethodNotAllowed)
			return
		}
		if code, grund := herunterfahrenPruefen(r, cfg); code != 0 {
			http.Error(w, grund, code) // kein logEvent: käme jede Minute
			return
		}
		var b struct {
			Portal     bool            `json:"portal"`
			HeapMB     int             `json:"heap_mb"`    // Speicher der KAI-Seite (ab KAI 10.12.), fehlt bei älteren
			Angemeldet *bool           `json:"angemeldet"` // ab KAI 12.12.; fehlt = unbekannt → als angemeldet behandeln (kein Bild)
			M          json.RawMessage `json:"m"`          // Messwerte der Seite (ab KAI 15.12., beobachtung.go)
			Ersatz     bool            `json:"ersatz"`     // Lebenszeichen OHNE keepalive, weil das normale scheiterte (ab KAI 15.12.)
			Fehler     string          `json:"fehler"`     // woran das keepalive-Lebenszeichen scheiterte (Text des Browsers)
			N          int             `json:"n"`          // wie oft schon
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&b)
		if b.Ersatz {
			// NICHT als Lebenszeichen zählen (sonst verdeckte es den Hänger) — nur festhalten, dass die Seite noch lebt
			if waechter.ersatzMelden() {
				logEvent("warn", fmt.Sprintf("Ersatz-Lebenszeichen: die Seite lebt, aber ihr normales Lebenszeichen (keepalive) scheitert (%d×: %s)", b.N, kuerzen(b.Fehler, 200)))
			}
			writeJSON(w, map[string]any{"ok": true, "ersatz": true})
			return
		}
		messMerken(time.Now(), b.M)
		waechter.mu.Lock()
		if b.HeapMB > 0 {
			waechter.heapMB = b.HeapMB
		}
		waechter.angemeldet = b.Angemeldet == nil || *b.Angemeldet
		waechter.mu.Unlock()
		if still := waechter.lebt(time.Now(), b.Portal); still > 0 {
			logEvent("info", fmt.Sprintf("Seite meldet sich wieder (war %d Min. still)", minuten(still)))
		}
		writeJSON(w, map[string]any{"ok": true})
	})
}
