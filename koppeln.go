package main

// Kopplung mit KAI per Code (ab 0.1.41; Peter 2026-12-04: „können wir das nicht verbessern gleich wie bei den Bordwächtern“ —
// „ja bitte bauen“). In KAI unter Administration → Monitoring → Schiffe & Landestellen ein Gerät mit Rolle „Kiosk“ anlegen
// (an einem Schiff = Schiffsterminal, an einer Landestelle = Rechner im Hafenbüro/Büro) → Code XXXX-XXXX (30 Min., einmal).
// Hier auf der Einstellungsseite Code eingeben → der Kiosk holt sich seinen Geräteschlüssel selbst (POST /api/edge/koppeln
// mit rolle „kiosk“), übernimmt den Namen aus KAI und meldet sich danach jede Minute (Herzschlag) — mit Fassung und Zustand,
// „Aktualisieren“ geht dann aus KAI. Vorher musste man das Token aus Einstellungen → Schnittstellen abtippen.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type koppelAntwort struct {
	OK     bool   `json:"ok"`
	Rolle  string `json:"rolle"`
	Token  string `json:"token"`
	Device string `json:"device"`
	ShipID int    `json:"ship_id"`
	Error  string `json:"error"`
}

// kaiBasis: KAI-Adresse ohne Schrägstrich am Ende (die Pfade /api/… werden angehängt). Rein, testbar.
func kaiBasis(u string) string { return strings.TrimRight(strings.TrimSpace(u), "/") }

// koppelnMitKai löst den Code bei KAI ein. Rolle „kiosk“ wird mitgeschickt — KAI lehnt einen Code für eine andere Rolle ab
// („Dieser Code ist für einen Bordwächter“).
func koppelnMitKai(base, code string) (*koppelAntwort, error) {
	body, _ := json.Marshal(map[string]any{"code": strings.TrimSpace(code), "rolle": "kiosk", "version": version, "serial": geraeteSerial()})
	req, err := http.NewRequest("POST", kaiBasis(base)+"/api/edge/koppeln", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("KAI nicht erreichbar: %v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var a koppelAntwort
	_ = json.Unmarshal(data, &a)
	if resp.StatusCode != 200 || a.Token == "" {
		if a.Error == "" {
			a.Error = fmt.Sprintf("KAI antwortet %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("%s", a.Error)
	}
	return &a, nil
}

// geraeteSerial: Seriennummer des Raspberry, sonst die machine-id (NUC) — für KAI zur Wiedererkennung, sonst leer.
func geraeteSerial() string {
	if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, l := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(l, "Serial") {
				if i := strings.Index(l, ":"); i > 0 {
					if s := strings.TrimSpace(l[i+1:]); s != "" {
						return s
					}
				}
			}
		}
	}
	if raw, err := os.ReadFile("/etc/machine-id"); err == nil {
		return strings.TrimSpace(string(raw))
	}
	return ""
}

// handleKoppeln: POST /api/koppeln {kai_url, code} (Anmeldung der Einstellungsseite nötig). Speichert Adresse, Schlüssel und
// Namen aus KAI und stößt sofort einen Herzschlag an. neustart = die Adresse hat sich geändert (der Browser öffnet sie erst
// nach einem Neustart).
func (a *App) handleKoppeln(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST", http.StatusMethodNotAllowed)
		return
	}
	var in struct {
		KaiURL string `json:"kai_url"`
		Code   string `json:"code"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&in); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "Ungültige Anfrage"})
		return
	}
	url := strings.TrimSpace(in.KaiURL)
	if url == "" {
		url = a.getCfg().KaiURL
	}
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		writeJSON(w, map[string]any{"ok": false, "error": "Bitte zuerst die KAI-Adresse eintragen (https://…)"})
		return
	}
	if strings.TrimSpace(in.Code) == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "Bitte den Code aus KAI eingeben"})
		return
	}
	ant, err := koppelnMitKai(url, in.Code)
	if err != nil {
		logEvent("warn", "Kopplung mit KAI fehlgeschlagen: "+err.Error())
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	alt := a.getCfg()
	neu := *alt
	neu.KaiURL = url
	neu.DeviceToken = ant.Token
	neu.Gekoppelt = true
	if strings.TrimSpace(ant.Device) != "" {
		neu.DeviceName = strings.TrimSpace(ant.Device)
	}
	if err := saveConfig(&neu); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "Gekoppelt, aber nicht gespeichert: " + err.Error()})
		return
	}
	if adresseNorm(alt.KaiURL) != adresseNorm(url) {
		adresseVonHand()
	}
	a.mu.Lock()
	a.cfg = &neu
	a.mu.Unlock()
	logEvent("info", fmt.Sprintf("Mit KAI gekoppelt als „%s“", neu.DeviceName))
	go a.sendHeartbeat()
	writeJSON(w, map[string]any{"ok": true, "device": neu.DeviceName, "neustart": kaiBasis(alt.KaiURL) != kaiBasis(url)})
}

// nameAusKai: mit Code gekoppelt → der Name in KAI führt (Gerät unter Schiffe & Landestellen); der Herzschlag liefert ihn
// zurück. Liefert true, wenn sich der Name geändert hat. Rein, testbar.
func nameAusKai(c *Config, kaiName string) bool {
	kaiName = strings.TrimSpace(kaiName)
	if !c.Gekoppelt || kaiName == "" || kaiName == c.DeviceName {
		return false
	}
	c.DeviceName = kaiName
	return true
}

// bewahreKopplung: Speichern der Einstellungsseite. Der Geräteschlüssel steht nicht mehr auf der Seite (ab 0.1.41) — leer =
// unverändert, die Kopplung bleibt; mit Code gekoppelt kommt der Name aus KAI (die Seite zeigt ihn nur an). Rein, testbar.
func bewahreKopplung(n, alt *Config) {
	if strings.TrimSpace(n.DeviceToken) == "" {
		n.DeviceToken = alt.DeviceToken
		n.Gekoppelt = alt.Gekoppelt
	}
	if alt.Gekoppelt && n.Gekoppelt {
		n.DeviceName = alt.DeviceName
	}
}
