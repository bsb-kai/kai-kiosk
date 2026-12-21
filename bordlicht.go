package main

// Bordlicht ohne Netz (2026-11-07): wie bei den Bordmedien darf die KAI-Seite (https) nichts per http ins
// Bord-Netz schicken. Deshalb geht ein Knopfdruck unter „Bordlicht“ an diesen Dienst (localhost), und der reicht
// ihn an den Bordwächter des Schiffs weiter (der spricht mit dem DALI-Gateway). Adresse + Bedien-Schlüssel meldet
// KAI mit dem Herzschlag; das Terminal merkt sie sich in einer eigenen Datei (nicht in config.json).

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

type bordLichtZiel struct {
	ShipID int    `json:"ship_id"`
	URL    string `json:"url"`
	Token  string `json:"token"`
}

var (
	blMu      sync.Mutex
	blListe   []bordLichtZiel
	blGeladen bool
)

func bordlichtPfad() string { return filepath.Join(filepath.Dir(configPath()), "bordlicht.json") }

func bordlichtListe() []bordLichtZiel {
	blMu.Lock()
	defer blMu.Unlock()
	if !blGeladen {
		if b, err := os.ReadFile(bordlichtPfad()); err == nil {
			_ = json.Unmarshal(b, &blListe)
		}
		blGeladen = true
	}
	return blListe
}

func bordlichtAusHerzschlag(liste []bordLichtZiel) {
	if liste == nil {
		return
	}
	alt, _ := json.Marshal(bordlichtListe())
	neu, _ := json.Marshal(liste)
	if bytes.Equal(alt, neu) {
		return
	}
	blMu.Lock()
	blListe = liste
	blMu.Unlock()
	if err := os.WriteFile(bordlichtPfad(), neu, 0o600); err != nil {
		log.Printf("bordlicht: Ziel nicht gespeichert: %v", err)
	}
}

func bordlichtZiel(ship int) *bordLichtZiel {
	for _, z := range bordlichtListe() {
		if z.ShipID == ship {
			c := z
			return &c
		}
	}
	return nil
}

func (a *App) bordlichtRoutes(mux *http.ServeMux) {
	weiter := func(w http.ResponseWriter, r *http.Request, methode, pfad string) {
		if !nurVomGeraet(w, r) {
			return
		}
		var ship int
		_, _ = fmt.Sscanf(r.URL.Query().Get("ship_id"), "%d", &ship)
		z := bordlichtZiel(ship)
		if z == nil {
			http.Error(w, "kein Licht an Bord bekannt", http.StatusNotFound)
			return
		}
		var body io.Reader
		if methode == http.MethodPost {
			b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
			if err != nil {
				http.Error(w, "ungültig", 400)
				return
			}
			body = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(methode, strings.TrimRight(z.URL, "/")+pfad+"?token="+url.QueryEscape(z.Token), body)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := bordHTTP.Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			writeJSON(w, map[string]any{"ok": false, "error": "Bordwächter nicht erreichbar"})
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, 1<<20))
	}
	mux.HandleFunc("/api/bordlicht/stand", func(w http.ResponseWriter, r *http.Request) { weiter(w, r, http.MethodGet, "/api/licht/stand") })
	mux.HandleFunc("/api/bordlicht/befehl", func(w http.ResponseWriter, r *http.Request) { weiter(w, r, http.MethodPost, "/api/licht/befehl") })
}
