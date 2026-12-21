package main

// Bordwerte ohne Netz (2026-12-08, Klick-Dummy „Bordwerte am Schiffsterminal“ Fassung 1): wie beim Bordlicht darf die
// KAI-Seite (https) nichts per http ins Bord-Netz schicken. Ohne Verbindung zu KAI fragt „Bordwerte“ deshalb diesen Dienst
// (localhost), und der holt die letzten Werte bei den Bordwächtern des Schiffs (GET /api/bord/werte, KAI-Bordgerät ab 0.1.168).
// Adresse + Lese-Schlüssel meldet KAI mit dem Herzschlag; das Terminal merkt sie sich in einer eigenen Datei (nicht in config.json).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type bordWerteZiel struct {
	ShipID int    `json:"ship_id"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	Token  string `json:"token"`
}

var (
	bwMu      sync.Mutex
	bwListe   []bordWerteZiel
	bwGeladen bool
)

func bordwertePfad() string { return filepath.Join(filepath.Dir(configPath()), "bordwerte.json") }

func bordwerteListe() []bordWerteZiel {
	bwMu.Lock()
	defer bwMu.Unlock()
	if !bwGeladen {
		if b, err := os.ReadFile(bordwertePfad()); err == nil {
			_ = json.Unmarshal(b, &bwListe)
		}
		bwGeladen = true
	}
	return bwListe
}

// bordwerteAusHerzschlag übernimmt die Bordwächter-Liste (nur bei Änderung; fehlt sie, bleibt die alte).
func bordwerteAusHerzschlag(liste []bordWerteZiel) {
	if liste == nil {
		return
	}
	alt, _ := json.Marshal(bordwerteListe())
	neu, _ := json.Marshal(liste)
	if bytes.Equal(alt, neu) {
		return
	}
	bwMu.Lock()
	bwListe = liste
	bwMu.Unlock()
	if err := os.WriteFile(bordwertePfad(), neu, 0o600); err != nil {
		log.Printf("bordwerte: Ziele nicht gespeichert: %v", err)
	}
}

func bordwerteZiele(ship int) []bordWerteZiel {
	var out []bordWerteZiel
	for _, z := range bordwerteListe() {
		if z.ShipID == ship && ship != 0 {
			out = append(out, z)
		}
	}
	return out
}

func (a *App) bordwerteRoutes(mux *http.ServeMux) {
	// GET /api/bordwerte?ship_id= → {ok, quellen: [Antwort je Bordwächter], fehler: [...]}
	mux.HandleFunc("/api/bordwerte", func(w http.ResponseWriter, r *http.Request) {
		if !nurVomGeraet(w, r) {
			return
		}
		var ship int
		_, _ = fmt.Sscanf(r.URL.Query().Get("ship_id"), "%d", &ship)
		ziele := bordwerteZiele(ship)
		if len(ziele) == 0 {
			http.Error(w, "kein Bordwächter an Bord bekannt", http.StatusNotFound)
			return
		}
		quellen := []json.RawMessage{}
		fehler := []string{}
		for _, z := range ziele {
			resp, err := bordHTTP.Get(strings.TrimRight(z.URL, "/") + "/api/bord/werte?token=" + url.QueryEscape(z.Token))
			if err != nil {
				fehler = append(fehler, z.Name+": nicht erreichbar")
				continue
			}
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			if resp.StatusCode != 200 || !json.Valid(b) {
				fehler = append(fehler, fmt.Sprintf("%s: HTTP %d", z.Name, resp.StatusCode))
				continue
			}
			quellen = append(quellen, b)
		}
		w.Header().Set("Content-Type", "application/json")
		if len(quellen) == 0 {
			w.WriteHeader(http.StatusBadGateway)
		}
		writeJSON(w, map[string]any{"ok": len(quellen) > 0, "quellen": quellen, "fehler": fehler})
	})
}
