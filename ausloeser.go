package main

// Auslöser am Schiffsterminal ohne Netz (ab 0.1.54, Peter 2026-12-21, Klick-Dummy „Auslöser am Schiffsterminal“): die KAI-Seite
// (https) darf nichts per http ins Bord-Netz schicken. Ohne Verbindung zu KAI fragt „Auslöser“ deshalb diesen Dienst (localhost),
// und der reicht an den Bordwächter des Schiffs weiter, der die Auslöser hat (GET/POST /api/bord/ausloeser, KAI-Bordgerät ab 0.1.181):
//   GET  /api/ausloeser?ship_id=                 → {ok, ziel, kann, ausloeser: [{id, name, ausloesen, zuletzt}], heute: [...], fehler}
//   POST /api/ausloeser?ship_id=&id=&von=        → Antwort des Bordwächters ({ok, ergebnis} bzw. {ok, laeuft, hinweis})
// Erlaubt nur vom Gerät selbst (Loopback), nur von der KAI-Seite (Origin) und nur mit dem Geräteschlüssel (X-KAI-Device) — wie der
// Aufnahme-Knopf. Ziele (Adresse + Lese-Schlüssel der Bordwächter) dieselben wie bei den Bordwerten (Herzschlag). Die Adressen der
// Abspielsysteme (mit Token) kennt nur der Bordwächter — hier kommen sie nie vorbei.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Auslösen wartet am Bordwächter bis 15 s auf das Abspielsystem — länger als bordHTTP (3 s).
var ausloeserHTTP = &http.Client{Timeout: 20 * time.Second}

type bordAusloeserSicht struct {
	Kann      bool             `json:"kann"`
	Ausloeser []map[string]any `json:"ausloeser"`
	Heute     []map[string]any `json:"heute"`
}

func ausloeserVon(z bordWerteZiel) (*bordAusloeserSicht, int, error) {
	resp, err := bordHTTP.Get(strings.TrimRight(z.URL, "/") + "/api/bord/ausloeser?token=" + url.QueryEscape(z.Token))
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if resp.StatusCode != 200 {
		return nil, resp.StatusCode, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var s bordAusloeserSicht
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, 200, err
	}
	return &s, 200, nil
}

// ausloeserZiel: der Bordwächter des Schiffs, der die Auslöser hat (nur einer führt sie aus, die anderen haben eine leere Liste).
// zuAlt = ein Bordwächter antwortete 404 (Gerätesoftware vor 0.1.181).
func ausloeserZiel(ship int) (z *bordWerteZiel, s *bordAusloeserSicht, zuAlt bool, fehler []string) {
	for _, ziel := range bordwerteZiele(ship) {
		st, code, err := ausloeserVon(ziel)
		if err != nil {
			if code == http.StatusNotFound {
				zuAlt = true
			} else {
				fehler = append(fehler, ziel.Name+": "+err.Error())
			}
			continue
		}
		if len(st.Ausloeser) > 0 {
			zz := ziel
			return &zz, st, false, fehler
		}
	}
	return nil, nil, zuAlt, fehler
}

func (a *App) ausloeserRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/ausloeser", func(w http.ResponseWriter, r *http.Request) {
		if !kaiSeiteCORS(w, r, a.getCfg(), "GET, POST") {
			return
		}
		var ship int
		_, _ = fmt.Sscanf(r.URL.Query().Get("ship_id"), "%d", &ship)
		if len(bordwerteZiele(ship)) == 0 {
			http.Error(w, "kein Bordwächter an Bord bekannt", http.StatusNotFound)
			return
		}
		z, st, zuAlt, fehler := ausloeserZiel(ship)
		if r.Method != http.MethodPost {
			out := map[string]any{"ok": true, "kann": z != nil, "zu_alt": zuAlt && z == nil, "ausloeser": []any{}, "heute": []any{}, "fehler": fehler}
			if z != nil {
				out["ziel"], out["ausloeser"], out["heute"] = z.Name, st.Ausloeser, st.Heute
			}
			writeJSON(w, out)
			return
		}
		if z == nil {
			if zuAlt {
				http.Error(w, "Neuere Gerätesoftware am Bordwächter nötig (KAI-Bordgerät ab 0.1.181).", http.StatusConflict)
				return
			}
			http.Error(w, "Kein Bordwächter mit Auslösern erreichbar.", http.StatusBadGateway)
			return
		}
		id := r.URL.Query().Get("id")
		von := r.URL.Query().Get("von")
		resp, err := ausloeserHTTP.Post(strings.TrimRight(z.URL, "/")+"/api/bord/ausloeser?id="+url.QueryEscape(id)+"&von="+url.QueryEscape(von)+"&token="+url.QueryEscape(z.Token), "application/json", nil)
		if err != nil {
			http.Error(w, z.Name+": nicht erreichbar", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		logEvent("info", fmt.Sprintf("Auslöser %s von Hand am Schiffsterminal (ohne KAI) → %s (HTTP %d)", id, z.Name, resp.StatusCode))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(b)
	})
}
