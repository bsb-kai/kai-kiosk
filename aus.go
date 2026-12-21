package main

// Herunterfahren und Neustart (ab 0.1.43, 2026-12-07: „sollten wir auch ein Herunterfahren anbieten“ — vor allem die
// Büro-Kiosks zum Feierabend):
//   - an der Anmeldemaske: KAI zeigt am Kiosk den Knopf „Herunterfahren“ und ruft POST /api/kai/herunterfahren dieses Dienstes.
//     Erlaubt nur vom Gerät selbst (Loopback), nur von der konfigurierten KAI-Seite (Origin) und nur mit dem Geräteschlüssel
//     (X-KAI-Device, derselbe, den boot.html als ?device= an KAI gibt). Erst antworten, dann ausschalten.
//   - aus KAI (Administration → Monitoring → Schiffe & Landestellen → Kiosk): Befehl reboot/shutdown, abgeholt über
//     GET /api/edge/auftrag (alle 15 s). Ausgeführt erst, NACHDEM KAI die Quittung angenommen hat — sonst holte der Kiosk den
//     Befehl nach dem Hochfahren erneut ab und startete in einer Schleife neu (gleiche Regel wie beim KAI-Bordgerät).

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// kaiHerkunft: scheme://host[:port] der KAI-Adresse (die einzige Seite, die den Kiosk herunterfahren darf).
func kaiHerkunft(kaiURL string) string {
	u, err := url.Parse(strings.TrimSpace(kaiURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

func vomGeraet(r *http.Request) bool {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// herunterfahrenPruefen: 0 = erlaubt, sonst HTTP-Code + Grund.
func herunterfahrenPruefen(r *http.Request, cfg *Config) (int, string) {
	if !vomGeraet(r) {
		return http.StatusForbidden, "nur vom Gerät selbst"
	}
	her := kaiHerkunft(cfg.KaiURL)
	if her == "" || strings.ToLower(r.Header.Get("Origin")) != her {
		return http.StatusForbidden, "nur von der KAI-Seite"
	}
	tok := strings.TrimSpace(cfg.DeviceToken)
	if tok == "" || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(r.Header.Get("X-KAI-Device"))), []byte(tok)) != 1 {
		return http.StatusForbidden, "Geräteschlüssel fehlt oder stimmt nicht"
	}
	return 0, ""
}

// systemAus schaltet aus bzw. startet neu (wie: "poweroff" | "reboot") — sauber über systemd, dann Rückfälle. In Prüfungen ersetzt.
var systemAus = func(wie string) {
	time.Sleep(800 * time.Millisecond) // Antwort bzw. Quittung rausgehen lassen
	syscall.Sync()
	if err := exec.Command("systemctl", wie).Run(); err != nil {
		log.Printf("%s: 'systemctl %s' fehlgeschlagen: %v — versuche '%s'", wie, wie, err, wie)
		if err2 := exec.Command(wie).Run(); err2 != nil {
			ziel := syscall.LINUX_REBOOT_CMD_POWER_OFF
			if wie == "reboot" {
				ziel = syscall.LINUX_REBOOT_CMD_RESTART
			}
			if err3 := syscall.Reboot(ziel); err3 != nil {
				log.Printf("%s: syscall fehlgeschlagen: %v", wie, err3)
			}
		}
	}
}

func (a *App) ausRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/kai/herunterfahren", func(w http.ResponseWriter, r *http.Request) {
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
			logEvent("warn", "Herunterfahren abgelehnt: "+grund)
			http.Error(w, grund, code)
			return
		}
		logEvent("info", "Herunterfahren an der Anmeldemaske (KAI)")
		writeJSON(w, map[string]any{"ok": true})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		go systemAus("poweroff")
	})
}

// kaiBefehl: Befehl aus KAI (reboot | shutdown), abgeholt mit dem Auftrag.
type kaiBefehl struct {
	N   int64  `json:"n"`
	Cmd string `json:"cmd"`
}

var letzterBefehl int64

// befehlQuittieren meldet KAI „ausgeführt“ — nur bei angenommener Quittung (HTTP 200) wird ausgeschaltet bzw. neu gestartet.
func (a *App) befehlQuittieren(n int64) error {
	cfg := a.getCfg()
	base := strings.TrimRight(strings.TrimSpace(cfg.KaiURL), "/")
	token := strings.TrimSpace(cfg.DeviceToken)
	if base == "" || token == "" {
		return fmt.Errorf("nicht gekoppelt")
	}
	body, _ := json.Marshal(map[string]any{"n": n, "ok": true})
	req, err := http.NewRequest("POST", base+"/api/edge/befehl-erledigt", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Edge-Token", token)
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// befehlAusfuehren: je Nummer nur einmal; unbekannte Befehle bleiben liegen (ein älterer Kiosk kennt nur diese beiden).
func (a *App) befehlAusfuehren(b *kaiBefehl) {
	if b == nil || b.N == 0 || b.N == letzterBefehl {
		return
	}
	wie, text := "", ""
	switch b.Cmd {
	case "reboot":
		wie, text = "reboot", "Neustart"
	case "shutdown":
		wie, text = "poweroff", "Herunterfahren"
	default:
		return
	}
	letzterBefehl = b.N
	if err := a.befehlQuittieren(b.N); err != nil {
		logEvent("warn", text+" aus KAI nicht ausgeführt: Quittung an KAI fehlgeschlagen ("+err.Error()+")")
		letzterBefehl = 0 // beim nächsten Abruf erneut versuchen
		return
	}
	logEvent("info", text+" aus KAI")
	go systemAus(wie)
}
