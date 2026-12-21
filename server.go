package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed kiosk.html
var kioskHTML []byte

//go:embed kiosk-browser.sh
var kioskBrowserSH []byte

//go:embed boot.html
var bootHTML []byte

//go:embed plymouth/logo.png
var bootLogoPNG []byte

// Chromium-Erweiterung „Zurück zu KAI" (Rückkehr-Knopf auf Portal-Seiten + Löschen der Portal-
// Anmeldungen bei der Abmeldung). Wird beim Dienststart nach /usr/local/share/kai-kiosk/portal-ext
// geschrieben (s. refreshPortalExt) und von kiosk-browser.sh per --load-extension geladen.
//
//go:embed portal-ext/manifest.json portal-ext/content.js portal-ext/background.js
var portalExtFS embed.FS

// Quelle für den Self-Update ("Aktualisieren"-Knopf): die neueste Release-Binärdatei des Kiosk-Repos.
const updateBase = "https://github.com/surfer2005/kai-kiosk/releases/latest/download"
const ghLatestAPI = "https://api.github.com/repos/surfer2005/kai-kiosk/releases/latest"

// reexecSoon startet den Dienst neu, damit nach einem Selbst-Update das NEUE Binary läuft.
// ZUVERLÄSSIGSTER Weg unter systemd: sich einfach beenden — `Restart=always` (RestartSec=3) startet den
// Dienst automatisch mit dem neuen Binary neu. Der frühere Weg über `systemctl … restart` aus dem
// eigenen Prozess griff NICHT zuverlässig (Job eingereiht, alter Prozess lief weiter → „Aktualisieren"
// blieb hängen, Live-Fall NUC). Reines Beenden hat diese Eigenheit nicht.
func reexecSoon() {
	go func() {
		time.Sleep(600 * time.Millisecond) // HTTP-Antwort rausflushen lassen
		os.Exit(0)                         // systemd (Restart=always) startet mit dem neuen Binary neu
	}()
}

// selfUpdate lädt die passende Release-Binärdatei und schiebt sie per Rename über die eigene Datei.
func selfUpdate() error {
	arch := runtime.GOARCH
	if arch == "arm" {
		arch = "armv7"
	}
	url := updateBase + "/kai-kiosk-" + arch
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cl := &http.Client{Timeout: 120 * time.Second}
	resp, err := cl.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("Download fehlgeschlagen (HTTP %d) von %s", resp.StatusCode, url)
	}
	tmp := exe + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	f.Close()
	if err := os.Rename(tmp, exe); err != nil {
		os.Remove(tmp)
		return err
	}
	// Best-effort: auch das Start-Skript mitziehen, damit "Aktualisieren" das Gerät VOLLSTÄNDIG aktuell
	// hält (das Skript liegt auf der Platte, nicht in der Binärdatei). Fehler hier brechen das Update nicht.
	updateHelperFiles(exe)
	return nil
}

// updateHelperFiles holt die Hilfsdateien (derzeit kiosk-browser.sh) frisch aus dem Repo und legt sie
// neben die Binärdatei. Best-effort: schlägt es fehl, bleibt die vorhandene Datei stehen.
func updateHelperFiles(exe string) {
	dir := filepath.Dir(exe)
	files := map[string]string{
		"kiosk-browser.sh": "https://raw.githubusercontent.com/surfer2005/kai-kiosk/main/kiosk-browser.sh",
	}
	cl := &http.Client{Timeout: 30 * time.Second}
	for name, url := range files {
		resp, err := cl.Get(url)
		if err != nil || resp.StatusCode != 200 {
			if resp != nil {
				resp.Body.Close()
			}
			continue
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
		resp.Body.Close()
		if err != nil || len(b) < 50 {
			continue
		}
		dst := filepath.Join(dir, name)
		tmp := dst + ".new"
		if os.WriteFile(tmp, b, 0o755) == nil {
			_ = os.Rename(tmp, dst)
		}
	}
}

// Versionsprüfung: liegt in GitHub eine neuere Version als die laufende vor? 1 h zwischengespeichert;
// bei Offline/Fehler bleibt der letzte bekannte Stand.
var (
	relMu  sync.Mutex
	relTag string
	relAt  time.Time
)

func latestReleaseTag() string {
	relMu.Lock()
	if relTag != "" && time.Since(relAt) < time.Hour {
		t := relTag
		relMu.Unlock()
		return t
	}
	relMu.Unlock()
	cl := &http.Client{Timeout: 8 * time.Second}
	req, _ := http.NewRequest("GET", ghLatestAPI, nil)
	req.Header.Set("User-Agent", "kai-kiosk")
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := cl.Do(req)
	if err != nil {
		relMu.Lock()
		t := relTag
		relMu.Unlock()
		return t
	}
	defer resp.Body.Close()
	if resp.StatusCode == 200 {
		var j struct {
			TagName string `json:"tag_name"`
		}
		if json.NewDecoder(resp.Body).Decode(&j) == nil && j.TagName != "" {
			relMu.Lock()
			relTag = j.TagName
			relAt = time.Now()
			relMu.Unlock()
			return j.TagName
		}
	}
	relMu.Lock()
	t := relTag
	relMu.Unlock()
	return t
}

// verNewer: ist latest (z. B. "v0.1.2") höher als current ("0.1.1")? Nur Zahlenteile, führendes v egal.
func verNewer(latest, current string) bool {
	norm := func(s string) []int {
		s = strings.TrimPrefix(strings.TrimSpace(s), "v")
		parts := strings.Split(s, ".")
		out := make([]int, len(parts))
		for i, p := range parts {
			out[i], _ = strconv.Atoi(p)
		}
		return out
	}
	a, b := norm(latest), norm(current)
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// authOK: gültige Cookie-Sitzung ODER Basic-Auth mit dem UI-Passwort. Kein WWW-Authenticate (kein
// Browser-Popup); die Seite zeigt ihre eigene Anmeldemaske. Leeres UI-Passwort = offen im LAN.
func (a *App) authOK(r *http.Request) bool {
	ui := a.getCfg().UIPassword
	if ui == "" {
		return true
	}
	if c, err := r.Cookie("kk_session"); err == nil && validSession(c.Value) {
		return true
	}
	if _, pass, ok := r.BasicAuth(); ok && pass == ui {
		return true
	}
	return false
}

func (a *App) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.authOK(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

func (a *App) routes() *http.ServeMux {
	mux := http.NewServeMux()

	// Die Konfig-Seite selbst ist nicht geschützt (nur HTML/JS); alle Daten/Aktionen dahinter sind es.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(kioskHTML)
	})

	// Markierter KAI-Ladebildschirm (Logo + Spinner): wird von kiosk-browser.sh SOFORT geöffnet und
	// leitet selbst zu KAI weiter, sobald es erreichbar ist. So ist die Wartezeit bis zur Anmeldemaske
	// nicht leeres Sandpapier, sondern KAI-Optik. Offen (nicht sensibel).
	mux.HandleFunc("/boot", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(bootHTML)
	})
	mux.HandleFunc("/boot-logo.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "max-age=86400")
		_, _ = w.Write(bootLogoPNG)
	})

	mux.HandleFunc("/api/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.Error(w, "POST", http.StatusMethodNotAllowed)
			return
		}
		var in struct{ Username, Password string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		ui := a.getCfg().UIPassword
		if ui == "" || in.Password == ui {
			http.SetCookie(w, &http.Cookie{
				Name: "kk_session", Value: newSession(), Path: "/",
				HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: int(sessionTTL / time.Second),
			})
			writeJSON(w, map[string]any{"ok": true})
			return
		}
		writeJSON(w, map[string]any{"ok": false, "error": "Passwort falsch"})
	})

	mux.HandleFunc("/api/logout", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("kk_session"); err == nil {
			dropSession(c.Value)
		}
		http.SetCookie(w, &http.Cookie{Name: "kk_session", Value: "", Path: "/", HttpOnly: true, MaxAge: -1})
		writeJSON(w, map[string]any{"ok": true})
	})

	// Ob ein UI-Passwort gesetzt ist (steuert, ob die Seite eine Anmeldemaske zeigt) — ohne Login lesbar.
	mux.HandleFunc("/api/needs-login", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"needsLogin": a.getCfg().UIPassword != "", "authed": a.authOK(r)})
	})

	mux.HandleFunc("/api/config", a.guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			var c Config
			if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			// Listen bleibt, was läuft (erst nach Neustart änderbar) — sonst sperrt man sich aus.
			c.Listen = a.getCfg().Listen
			note, err := a.applyConfig(&c)
			if err != nil {
				writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			// Wurde gerade ein Konfig-Passwort gesetzt, braucht JEDE folgende Anfrage Auth. Diese
			// Sitzung hatte aber evtl. kein Cookie (vorher offen). Darum hier eine Sitzung ausstellen,
			// damit das direkt danach laufende Nachladen nicht ins 401 läuft und „geht nicht" aussieht.
			if strings.TrimSpace(c.UIPassword) != "" {
				http.SetCookie(w, &http.Cookie{
					Name: "kk_session", Value: newSession(), Path: "/",
					HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: int(sessionTTL / time.Second),
				})
			}
			writeJSON(w, map[string]any{"ok": true, "vnc": note})
			return
		}
		// Geräteschlüssel nie an die Seite (ab 0.1.41): nur, ob einer da ist
		c := *a.getCfg()
		hatSchluessel := strings.TrimSpace(c.DeviceToken) != ""
		c.DeviceToken = ""
		b, _ := json.Marshal(c)
		m := map[string]any{}
		_ = json.Unmarshal(b, &m)
		m["hat_schluessel"] = hatSchluessel
		m["kai_adresse_stand"] = adresseFuerSeite() // aus KAI umgestellt am … (ab 0.1.52, kaiadresse.go)
		writeJSON(w, m)
	}))
	// Kopplung mit KAI per Code (koppeln.go)
	mux.HandleFunc("/api/koppeln", a.guard(a.handleKoppeln))

	// Nur Netzwerk setzen (feste IP/DHCP). Wirkt nach Geräte-Neustart.
	mux.HandleFunc("/api/network", a.guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.Error(w, "POST", http.StatusMethodNotAllowed)
			return
		}
		var in struct{ Mode, Interface, Address, Gateway, DNS string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		a.mu.Lock()
		a.cfg.Network.Mode = in.Mode
		a.cfg.Network.Interface = in.Interface
		a.cfg.Network.Address = in.Address
		a.cfg.Network.Gateway = in.Gateway
		a.cfg.Network.DNS = in.DNS
		cfg := a.cfg
		a.mu.Unlock()
		if err := applyNetwork(cfg); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := saveConfig(cfg); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	}))

	// Aktualisieren: neueste Release-Binärdatei holen, über die eigene schieben, neu starten.
	mux.HandleFunc("/api/update", a.guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.Error(w, "POST", http.StatusMethodNotAllowed)
			return
		}
		if err := selfUpdate(); err != nil {
			logEvent("error", "Aktualisierung fehlgeschlagen: "+err.Error())
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		logEvent("info", "Aktualisierung geladen, Neustart (bisher Version "+version+")")
		writeJSON(w, map[string]any{"ok": true})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		reexecSoon()
	}))

	mux.HandleFunc("/api/update-check", a.guard(func(w http.ResponseWriter, r *http.Request) {
		latest := latestReleaseTag()
		writeJSON(w, map[string]any{
			"current":         version,
			"latest":          latest,
			"updateAvailable": latest != "" && verNewer(latest, version),
		})
	}))

	// Konfig-Dienst neu starten (liest Config neu) — ohne Geräte-Neustart.
	mux.HandleFunc("/api/restart", a.guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		reexecSoon()
	}))

	// Gerät (Raspberry) komplett neu starten — nötig, damit eine geänderte URL/feste IP greift.
	mux.HandleFunc("/api/reboot", a.guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		go func() {
			time.Sleep(500 * time.Millisecond)
			syscall.Sync()
			// Sauberer Weg zuerst (systemd), dann Fallbacks — und Fehler LOGGEN (vorher still verschluckt).
			if err := exec.Command("systemctl", "reboot").Run(); err != nil {
				log.Printf("reboot: 'systemctl reboot' fehlgeschlagen: %v — versuche 'reboot'", err)
				if err2 := exec.Command("reboot").Run(); err2 != nil {
					log.Printf("reboot: 'reboot' fehlgeschlagen: %v — versuche syscall", err2)
					if err3 := syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART); err3 != nil {
						log.Printf("reboot: syscall.Reboot fehlgeschlagen: %v", err3)
					}
				}
			}
		}()
	}))

	// Aktuelle Netzwerk-Info (z. B. per DHCP bezogene IP) für die Anzeige in der Konfig-Seite.
	// Offen (ohne Login), damit man im LAN die IP ablesen kann; liefert nur IPv4-Adressen + Hostname.
	mux.HandleFunc("/api/netinfo", func(w http.ResponseWriter, r *http.Request) {
		host, _ := os.Hostname()
		m := map[string]any{"ips": localIPv4s(), "hostname": host}
		for k, v := range sshInfo(a.getCfg()) { // SSH-Benutzer/Passwort/Befehl für den Fernzugriff-Block
			m["ssh_"+k] = v
		}
		writeJSON(w, m)
	})

	// Ziel-Adresse (kai_url) für das Startskript — OFFEN (nicht sensibel). So muss kiosk-browser.sh
	// die geschützte config.json (root, 0600) nicht selbst lesen; der als root laufende Dienst liefert
	// nur diese eine, unkritische Angabe. Behebt den Fall "Benutzer kiosk darf config.json nicht lesen".
	a.bordmedienRoutes(mux) // Bordmedien ohne Netz: Knopfdruck ans Gerät im Bord-Netz weiterreichen
	a.bordlichtRoutes(mux)  // Bordlicht ohne Netz: Knopfdruck an den Bordwächter weiterreichen
	a.bordwerteRoutes(mux)  // Bordwerte ohne Netz: letzte Werte beim Bordwächter holen
	a.aufnahmeRoutes(mux)   // Aufnahme-Knopf der KAI-Seekarte → Bordwächter im Schiffsnetz (nur von der KAI-Seite mit Geräteschlüssel)
	a.ausloeserRoutes(mux)  // Auslöser von Hand am Schiffsterminal ohne Netz → Bordwächter im Schiffsnetz (nur von der KAI-Seite mit Geräteschlüssel)
	a.ausRoutes(mux)        // Herunterfahren an der KAI-Anmeldemaske (ab 0.1.43, aus.go)
	a.seiteLebtRoutes(mux)  // Lebenszeichen der KAI-Seite für den Browser-Wächter (ab 0.1.46, browserwaechter.go)

	mux.HandleFunc("/api/target", func(w http.ResponseWriter, r *http.Request) {
		c := a.getCfg()
		// device_name geht als ?terminal= an KAI (boot.html): dort steht es an jeder Protokollzeile der
		// Terminal-Diagnose, auch wenn am Gerät das Schiff gewechselt wird.
		out := map[string]any{"kai_url": c.KaiURL, "device_name": c.DeviceName, "ohne_gpu": ohneGpu()} // ohne_gpu: kiosk-browser.sh (ab 0.1.51)
		// Geräte-Token NUR an den Browser auf diesem Gerät selbst (Loopback) — boot.html hängt ihn als
		// ?device= an die KAI-Adresse: KAI erkennt damit das vertrauenswürdige Gerät (Anmeldung ohne
		// zweiten Faktor). Aus dem Netz abgefragt bleibt er geheim.
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() && strings.TrimSpace(c.DeviceToken) != "" {
				out["device_token"] = strings.TrimSpace(c.DeviceToken)
			}
		}
		writeJSON(w, out)
	})

	return mux
}

// localIPv4s liefert die nicht-loopback IPv4-Adressen aller aktiven Schnittstellen (meist eine, per DHCP).
func localIPv4s() []string {
	out := []string{}
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.To4() == nil {
				continue
			}
			out = append(out, ip.To4().String())
		}
	}
	return out
}
