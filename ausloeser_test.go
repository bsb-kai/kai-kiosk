package main

// Auslöser am Schiffsterminal ohne Netz (ab 0.1.54): nur vom Gerät, nur von der KAI-Seite, nur mit Geräteschlüssel; Weiterleitung an
// den Bordwächter, der die Auslöser hat; älterer Bordwächter (404) → „neuere Gerätesoftware“. Nur Platzhalter, nie ein echter Token.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func ausloeserAnfrage(mux *http.ServeMux, method, url, origin, key, remote string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, url, nil)
	req.RemoteAddr = remote
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if key != "" {
		req.Header.Set("X-KAI-Device", key)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestAusloeserWeiterleitung(t *testing.T) {
	mitPruefConfig(t)
	var gepostet []string
	// Bordwächter 1 ohne Auslöser (nicht zuständig), Bordwächter 2 mit
	leer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"kann":true,"ausloeser":[],"heute":[]}`))
	}))
	defer leer.Close()
	mit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "t2" {
			http.Error(w, "forbidden", 403)
			return
		}
		if r.Method == http.MethodPost {
			gepostet = append(gepostet, r.URL.Query().Get("id")+"|"+r.URL.Query().Get("von"))
			w.Write([]byte(`{"ok":true,"ergebnis":{"ergebnis":"ok","art":"hand","dauer_ms":241}}`))
			return
		}
		w.Write([]byte(`{"kann":true,"ausloeser":[{"id":1,"name":"Hafen verlassen Konstanz","ausloesen":"hinaus"}],"heute":[]}`))
	}))
	defer mit.Close()
	bwGeladen, bwListe = true, nil
	bordwerteAusHerzschlag([]bordWerteZiel{{ShipID: 14, Name: "BW 1", URL: leer.URL, Token: "t1"}, {ShipID: 14, Name: "BW 2", URL: mit.URL, Token: "t2"}})

	a := &App{cfg: defaultConfig()}
	a.cfg.KaiURL = "https://kai.beispiel.de/test/"
	a.cfg.DeviceToken = "geraet-geheim"
	mux := http.NewServeMux()
	a.ausloeserRoutes(mux)
	const kai, lo = "https://kai.beispiel.de", "127.0.0.1:5555"

	rec := ausloeserAnfrage(mux, "GET", "/api/ausloeser?ship_id=14", kai, "geraet-geheim", lo)
	var st struct {
		Ziel      string           `json:"ziel"`
		Kann      bool             `json:"kann"`
		Ausloeser []map[string]any `json:"ausloeser"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &st) != nil || st.Ziel != "BW 2" || !st.Kann || len(st.Ausloeser) != 1 {
		t.Fatalf("Liste: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"t2"`) {
		t.Fatal("Lese-Schlüssel des Bordwächters in der Antwort")
	}
	rec = ausloeserAnfrage(mux, "POST", "/api/ausloeser?ship_id=14&id=1&von=Muster%2C%20Max", kai, "geraet-geheim", lo)
	if rec.Code != 200 || len(gepostet) != 1 || gepostet[0] != "1|Muster, Max" {
		t.Fatalf("Auslösen: %d %s %v", rec.Code, rec.Body.String(), gepostet)
	}
	// ohne Geräteschlüssel, fremde Herkunft, nicht vom Gerät → abgelehnt
	if ausloeserAnfrage(mux, "POST", "/api/ausloeser?ship_id=14&id=1", kai, "", lo).Code == 200 {
		t.Fatal("ohne Geräteschlüssel erlaubt")
	}
	if ausloeserAnfrage(mux, "POST", "/api/ausloeser?ship_id=14&id=1", "https://fremd.example", "geraet-geheim", lo).Code == 200 {
		t.Fatal("fremde Herkunft erlaubt")
	}
	if ausloeserAnfrage(mux, "POST", "/api/ausloeser?ship_id=14&id=1", kai, "geraet-geheim", "10.0.0.5:5555").Code == 200 {
		t.Fatal("von außen erlaubt")
	}
	if len(gepostet) != 1 {
		t.Fatal("abgelehnte Anfrage trotzdem weitergereicht")
	}
	if ausloeserAnfrage(mux, "GET", "/api/ausloeser?ship_id=99", kai, "geraet-geheim", lo).Code != 404 {
		t.Fatal("unbekanntes Schiff")
	}
}

func TestAusloeserAelteresBordgeraet(t *testing.T) {
	mitPruefConfig(t)
	alt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	defer alt.Close()
	bwGeladen, bwListe = true, nil
	bordwerteAusHerzschlag([]bordWerteZiel{{ShipID: 14, Name: "BW alt", URL: alt.URL, Token: "t"}})
	a := &App{cfg: defaultConfig()}
	a.cfg.KaiURL = "https://kai.beispiel.de/"
	a.cfg.DeviceToken = "g"
	mux := http.NewServeMux()
	a.ausloeserRoutes(mux)
	rec := ausloeserAnfrage(mux, "GET", "/api/ausloeser?ship_id=14", "https://kai.beispiel.de", "g", "127.0.0.1:1")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"zu_alt":true`) {
		t.Fatalf("älteres Bordgerät nicht erkannt: %d %s", rec.Code, rec.Body.String())
	}
	rec = ausloeserAnfrage(mux, "POST", "/api/ausloeser?ship_id=14&id=1", "https://kai.beispiel.de", "g", "127.0.0.1:1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("Auslösen an älterem Bordgerät: %d", rec.Code)
	}
}
