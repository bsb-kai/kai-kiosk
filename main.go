package main

import (
	"log"
	"net/http"
	"strings"
	"sync"
)

const version = "0.1.55"

type App struct {
	mu  sync.Mutex
	cfg *Config
}

func (a *App) getCfg() *Config { a.mu.Lock(); defer a.mu.Unlock(); return a.cfg }

// sshAusKai übernimmt das zentrale SSH-Passwort aus dem Herzschlag (nur bei Änderung: speichern + setzen).
func (a *App) sshAusKai(pw string) {
	pw = strings.TrimSpace(pw)
	if pw == "" || pw == a.getCfg().SSHPassword {
		return
	}
	a.mu.Lock()
	n := *a.cfg
	n.SSHPassword = pw
	a.cfg = &n
	a.mu.Unlock()
	if err := saveConfig(&n); err != nil {
		log.Printf("ssh: Passwort aus KAI nicht gespeichert: %v", err)
		return
	}
	applySSHPassword(&n)
}

// applyConfig speichert die neue Config und wendet Netzwerk + VNC an. Die Kiosk-Ziel-URL liest der
// Browser-Starter beim (nächsten) Start aus der config.json — eine URL-/IP-Änderung wird daher mit
// einem Geräte-Neustart wirksam (Knopf in der Konfig-Seite).
// applyConfig speichert, wendet Netzwerk an und setzt (best effort) das VNC-Passwort. Rückgabe: die
// VNC-Status-Notiz (für die Konfig-Seite) + ein Fehler, falls Speichern/Netzwerk scheitert.
func (a *App) applyConfig(n *Config) (string, error) {
	// SSH-Passwort wird in der Oberfläche nie zurückgespielt (leer = unverändert) → bewahren.
	if strings.TrimSpace(n.SSHPassword) == "" {
		n.SSHPassword = a.getCfg().SSHPassword
	}
	// VNC ebenso: leer = unverändert. Das gespeicherte Passwort bewahren und VNC NUR dann (neu)
	// anwenden, wenn der Nutzer wirklich ein neues eingetippt hat — sonst wurde VNC bei jedem
	// Speichern neu gesetzt und die Meldung "VNC gespeichert" erschien überall.
	bewahreKopplung(n, a.getCfg())
	vncNeu := strings.TrimSpace(n.VNCPassword) != ""
	if !vncNeu {
		n.VNCPassword = a.getCfg().VNCPassword
	}
	if adresseNorm(n.KaiURL) != adresseNorm(a.getCfg().KaiURL) {
		adresseVonHand() // Adresse von Hand geändert: eine offene Umstellung aus KAI gilt nicht mehr (kaiadresse.go)
	}
	if err := saveConfig(n); err != nil {
		return "", err
	}
	a.mu.Lock()
	a.cfg = n
	a.mu.Unlock()
	if err := applyNetwork(n); err != nil {
		return "", err
	}
	applyHostname(n)    // Gerätename (voll wirksam nach Neustart)
	applySSHPassword(n) // einheitliches SSH-Passwort (Benutzer pi)
	ensureLokalesNetz(n)
	if vncNeu {
		return applyVNC(n), nil // nur bei echter Änderung anwenden + melden
	}
	return "", nil
}

func main() {
	cfg := loadConfig()
	ensureSystem() // Zeitzone + deutsche Locale beim Start nachziehen (greift auch nach Selbst-Update)
	app := &App{cfg: cfg}

	// Feste IP + VNC schon beim Start anwenden — so greift eine vorab auf die Boot-Partition gelegte
	// kai-kiosk.json (Flotten-Rollout) sofort beim ersten Boot, ohne erst die Konfig-Seite zu öffnen.
	if err := applyNetwork(cfg); err != nil {
		log.Printf("netzwerk: %v", err)
	}
	applyVNC(cfg)
	applyHostname(cfg)     // Gerätename → erreichbar als <hostname>.local
	applySSHPassword(cfg)  // einheitliches SSH-Passwort für Benutzer pi
	ensureLokalesNetz(cfg) // Chromium-Freigabe „lokales Netz“ (Bordmedien ohne Netz über diesen Dienst)

	go app.timeLoop()            // Systemuhr an der KAI-Serveruhr halten (eine Zeit für die ganze Flotte)
	go app.heartbeatLoop()       // Herzschlag an KAI (Version + Geräte-Zustand fürs Monitoring)
	go app.auftragLoop()         // alle 15 s: Aktualisierung aus KAI angefordert?
	go app.devlogLoop()          // Geräte-Protokoll (Ereignisse/Fehler, offline gepuffert) → KAI
	go app.browserWaechterLoop() // hängender Browser: ohne Lebenszeichen der KAI-Seite neu starten (ab 0.1.46)

	log.Printf("KAI-Kiosk %s — Konfig-Oberfläche auf %s (Ziel: %s)", version, cfg.Listen, cfg.KaiURL)
	if err := http.ListenAndServe(cfg.Listen, app.routes()); err != nil {
		log.Fatal(err)
	}
}
