package main

// Aufnahme-Knopf der KAI-Seekarte am Schiffsterminal (ab 0.1.45, 2026-12-08: „es sollte nicht einer, der an Land das Ding
// bedient, einfach etwas aufzeichnen können“). Die Aufnahme wird NUR an Bord ausgelöst: die KAI-Seite auf diesem Terminal ruft
// diesen Dienst (localhost), und der reicht an den Bordwächter des Schiffs im Schiffsnetz weiter (GET/POST /api/bord/aufnahme,
// KAI-Bordgerät ab 0.1.168). KAI selbst hat KEINEN Weg, eine Aufnahme zu starten, zu verlängern, zu stoppen oder zu verwerfen.
//   GET  /api/aufnahme/stand?ship_id=                          → {ok, ziel, aufnahme} (aufnahme null = kein Knopf an Bord)
//   POST /api/aufnahme?aktion=start|plus|stopp|verwerfen&ship_id= → Antwort des Bordwächters ({ok, hinweis, aufnahme})
// Erlaubt nur vom Gerät selbst (Loopback), nur von der KAI-Seite (Origin) und nur mit dem Geräteschlüssel (X-KAI-Device) — wie das
// Herunterfahren an der Anmeldemaske. Ziele (Adresse + Lese-Schlüssel der Bordwächter) dieselben wie bei den Bordwerten (Herzschlag).

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// kaiSeiteCORS setzt CORS nur für die KAI-Seite. Liefert false, wenn die Anfrage damit erledigt ist (Vorabfrage/abgelehnt).
func kaiSeiteCORS(w http.ResponseWriter, r *http.Request, cfg *Config, methoden string) bool {
	if her := kaiHerkunft(cfg.KaiURL); her != "" && strings.ToLower(r.Header.Get("Origin")) == her {
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", methoden+", OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-KAI-Device")
		w.Header().Set("Access-Control-Allow-Private-Network", "true")
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodOptions {
		if !vomGeraet(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return false
		}
		w.WriteHeader(http.StatusNoContent)
		return false
	}
	if code, grund := herunterfahrenPruefen(r, cfg); code != 0 {
		http.Error(w, grund, code)
		return false
	}
	return true
}

// aufnahmeStandVon fragt den Stand bei einem Bordwächter (nil = nicht erreichbar oder kein Bordwächter mit Aufnahme).
func aufnahmeStandVon(z bordWerteZiel) (map[string]any, error) {
	resp, err := bordHTTP.Get(strings.TrimRight(z.URL, "/") + "/api/bord/aufnahme?token=" + url.QueryEscape(z.Token))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var out struct {
		Aufnahme map[string]any `json:"aufnahme"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out.Aufnahme, nil
}

// aufnahmeZiel: der Bordwächter des Schiffs, an dem die Aufnahme läuft oder der Knopf eingeschaltet ist (es gibt nur EINE Aufnahme).
func aufnahmeZiel(ship int) (*bordWerteZiel, map[string]any, []string) {
	var fehler []string
	var mitKnopf *bordWerteZiel
	var knopfStand map[string]any
	for _, z := range bordwerteZiele(ship) {
		st, err := aufnahmeStandVon(z)
		if err != nil {
			fehler = append(fehler, z.Name+": "+err.Error())
			continue
		}
		if st == nil {
			continue
		}
		if l, _ := st["laeuft"].(bool); l {
			zz := z
			return &zz, st, fehler
		}
		if k, _ := st["knopf"].(bool); k && mitKnopf == nil {
			zz := z
			mitKnopf, knopfStand = &zz, st
		}
	}
	return mitKnopf, knopfStand, fehler
}

func (a *App) aufnahmeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/aufnahme/stand", func(w http.ResponseWriter, r *http.Request) {
		if !kaiSeiteCORS(w, r, a.getCfg(), "GET") {
			return
		}
		var ship int
		_, _ = fmt.Sscanf(r.URL.Query().Get("ship_id"), "%d", &ship)
		if len(bordwerteZiele(ship)) == 0 {
			http.Error(w, "kein Bordwächter an Bord bekannt", http.StatusNotFound)
			return
		}
		z, st, fehler := aufnahmeZiel(ship)
		out := map[string]any{"ok": true, "aufnahme": nil, "fehler": fehler}
		if z != nil {
			out["ziel"], out["aufnahme"] = z.Name, st
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("/api/aufnahme", func(w http.ResponseWriter, r *http.Request) {
		if !kaiSeiteCORS(w, r, a.getCfg(), "POST") {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "nur POST", http.StatusMethodNotAllowed)
			return
		}
		aktion := r.URL.Query().Get("aktion")
		switch aktion {
		case "start", "plus", "stopp", "verwerfen":
		default:
			http.Error(w, "aktion: start, plus, stopp oder verwerfen", http.StatusBadRequest)
			return
		}
		var ship int
		_, _ = fmt.Sscanf(r.URL.Query().Get("ship_id"), "%d", &ship)
		if len(bordwerteZiele(ship)) == 0 {
			http.Error(w, "kein Bordwächter an Bord bekannt", http.StatusNotFound)
			return
		}
		z, _, _ := aufnahmeZiel(ship)
		if z == nil {
			http.Error(w, "Der Knopf ist an keinem Bordwächter dieses Schiffs eingeschaltet.", http.StatusForbidden)
			return
		}
		resp, err := bordHTTP.Post(strings.TrimRight(z.URL, "/")+"/api/bord/aufnahme?aktion="+url.QueryEscape(aktion)+"&token="+url.QueryEscape(z.Token), "application/json", nil)
		if err != nil {
			http.Error(w, z.Name+": nicht erreichbar", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		logEvent("info", fmt.Sprintf("Aufnahme %s am Schiffsterminal → %s (HTTP %d)", aktion, z.Name, resp.StatusCode))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(b)
	})
}
