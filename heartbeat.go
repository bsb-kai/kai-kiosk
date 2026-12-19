package main

// Herzschlag an KAI: meldet minütlich Version + Geräte-Zustand (system-Block), damit das Kiosk-
// Terminal im Geräte-Monitoring von KAI auftaucht (online/offline, Temperatur, Platte, Version) —
// genau wie der Bordwächter. Nur ausgehend, best effort. Braucht ein in KAI registriertes Gerät:
// cfg.DeviceToken muss der Edge-Token eines edge_devices-Eintrags sein; sonst wird nichts gesendet.

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Aktualisierung aus KAI (Nutzervorgabe 2026-10-22: alle Geräte direkt aus KAI aktualisieren, am Gerät
// bleibt der Knopf „Aktualisieren“ daneben bestehen). KAI kann das Gerät nicht ansprechen — das Gerät fragt
// alle 15 s nach (GET /api/edge/auftrag) und bekommt die Anforderung zusätzlich mit dem Herzschlag.
var updateLaeuft sync.Mutex

func (a *App) kaiRequest(method, path string) (*http.Response, error) {
	cfg := a.getCfg()
	base := strings.TrimRight(strings.TrimSpace(cfg.KaiURL), "/")
	token := strings.TrimSpace(cfg.DeviceToken)
	if base == "" || token == "" {
		return nil, io.EOF
	}
	req, err := http.NewRequest(method, base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Edge-Token", token)
	return (&http.Client{Timeout: 15 * time.Second}).Do(req)
}

func (a *App) updateAusKai() {
	if !updateLaeuft.TryLock() {
		return
	}
	defer updateLaeuft.Unlock()
	if resp, err := a.kaiRequest("POST", "/api/edge/update-gestartet"); err == nil {
		resp.Body.Close()
	}
	if err := selfUpdate(); err != nil {
		logEvent("error", "Aktualisierung (aus KAI) fehlgeschlagen: "+err.Error())
		return
	}
	logEvent("info", "Aktualisierung aus KAI geladen, Neustart (bisher Version "+version+")")
	reexecSoon()
}

func (a *App) auftragLoop() {
	time.Sleep(30 * time.Second)
	for {
		if resp, err := a.kaiRequest("GET", "/api/edge/auftrag"); err == nil {
			var au struct {
				Update bool       `json:"update"`
				Befehl *kaiBefehl `json:"befehl"` // Neustart/Herunterfahren aus KAI (ab 0.1.43, aus.go)
			}
			_ = json.NewDecoder(resp.Body).Decode(&au)
			resp.Body.Close()
			if au.Update {
				go a.updateAusKai()
			}
			a.befehlAusfuehren(au.Befehl)
		}
		time.Sleep(15 * time.Second)
	}
}

func (a *App) heartbeatLoop() {
	time.Sleep(20 * time.Second) // Netz/Zeit erst hochkommen lassen
	for {
		a.sendHeartbeat()
		time.Sleep(60 * time.Second)
	}
}

// herzschlagDaten: Inhalt des Herzschlags. lan_ip (ab 0.1.42; Peter 2026-12-04 „ja bitte nachrüsten“): die Adresse im Netz, damit KAI
// sie beim Kiosk zeigt (Einstellungsseite http://<IP>:8091) — vorher stand dort nichts, die IP musste man im Router suchen.
func herzschlagDaten(cfg *Config, ips []string) map[string]any {
	m := map[string]any{
		"version": version,
		"kind":    "kiosk",                           // Gerätetyp fürs Monitoring (Kiosk vs. Bordwächter)
		"name":    strings.TrimSpace(cfg.DeviceName), // Anzeigename im KAI-Monitoring (aus der Config)
		"system":  collectSystem(),
		"status":  "Kiosk aktiv",
	}
	if len(ips) > 0 {
		m["lan_ip"] = ips[0] // erste IPv4-Adresse einer aktiven Schnittstelle (wie beim Bordwächter)
	}
	return m
}

func (a *App) sendHeartbeat() {
	cfg := a.getCfg()
	base := strings.TrimRight(strings.TrimSpace(cfg.KaiURL), "/")
	token := strings.TrimSpace(cfg.DeviceToken)
	if base == "" || token == "" {
		return // ohne Ziel/Token kein Herzschlag
	}
	daten := herzschlagDaten(cfg, localIPv4s())
	st := adresseLesen()
	daten["kai_adresse"] = adresseMeldung(&st, base) // eigene Adresse: daran erkennt KAI eine gelungene Umstellung (ab 0.1.52)
	body, err := json.Marshal(daten)
	if err != nil {
		return
	}
	req, err := http.NewRequest("POST", base+"/api/edge/hello", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Edge-Token", token)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		kaiReachable = false
		log.Printf("heartbeat: %v", err)
		a.kaiAdresseErgebnis(0, err.Error()) // KAI-Adresse umgestellt: in der Probezeit ggf. zurück (kaiadresse.go)
		return
	}
	defer resp.Body.Close()
	a.kaiAdresseErgebnis(resp.StatusCode, "")
	if resp.StatusCode != 200 {
		kaiReachable = false
		log.Printf("heartbeat: http %d", resp.StatusCode)
		return
	}
	kaiReachable = true
	var hr struct {
		UpdateRequested bool            `json:"update_requested"`
		Bordmedien      []bordGeraet    `json:"bordmedien"`         // Bildschirme/Bordmusik an Bord (Bedienung ohne Netz)
		Bordlicht       []bordLichtZiel `json:"bordlicht"`          // Bordwächter mit Licht (Bedienung ohne Netz)
		Bordwerte       []bordWerteZiel `json:"bordwerte"`          // Bordwächter je Schiff (Bordwerte ohne Netz, ab 0.1.45)
		SSHPassword     string          `json:"ssh_password"`       // ein SSH-Passwort für alle Bordgeräte, zentral aus KAI
		Device          string          `json:"device"`             // Name in KAI (führt, wenn mit Code gekoppelt — ab 0.1.41)
		Beobachtung     *bool           `json:"beobachtung"`        // nichts neu starten (ab 0.1.51, beobachtung.go)
		OhneGpu         *bool           `json:"ohne_gpu"`           // Chromium ohne Grafikbeschleunigung (ab 0.1.51, beobachtung.go)
		KaiAdresseNeu   string          `json:"kai_adresse_neu"`    // neue KAI-Adresse aus KAI (ab 0.1.52, kaiadresse.go)
		KaiAdresseNeuAt string          `json:"kai_adresse_neu_at"` // Stempel dazu: derselbe Stempel wird nicht erneut versucht
	}
	if json.NewDecoder(resp.Body).Decode(&hr) == nil {
		if hr.UpdateRequested {
			go a.updateAusKai()
		}
		bordmedienAusHerzschlag(hr.Bordmedien)
		bordlichtAusHerzschlag(hr.Bordlicht)
		bordwerteAusHerzschlag(hr.Bordwerte)
		a.sshAusKai(hr.SSHPassword)
		beobachtungAusHerzschlag(hr.Beobachtung)
		ohneGpuAusHerzschlag(hr.OhneGpu)
		go a.kaiAdresseVorgabe(hr.KaiAdresseNeu, hr.KaiAdresseNeuAt)
		if c := *a.getCfg(); nameAusKai(&c, hr.Device) {
			if saveConfig(&c) == nil {
				a.mu.Lock()
				a.cfg.DeviceName = c.DeviceName
				a.mu.Unlock()
			}
		}
	}
}
