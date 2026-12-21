package main

// Aufnahme-Knopf der KAI-Seekarte am Schiffsterminal (ab 0.1.45): nur vom Gerät, nur von der KAI-Seite, nur mit Geräteschlüssel;
// Weiterleitung an den Bordwächter mit Knopf bzw. laufender Aufnahme; unbekanntes Schiff 404.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAufnahmeWeiterleitung(t *testing.T) {
	mitPruefConfig(t)
	var gesehen []string
	// Bordwächter 1 ohne Knopf, Bordwächter 2 mit Knopf
	ohne := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"aufnahme":{"knopf":false,"laeuft":false}}`))
	}))
	defer ohne.Close()
	mit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gesehen = append(gesehen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		if r.Method == http.MethodPost {
			w.Write([]byte(`{"ok":true,"hinweis":"","aufnahme":{"knopf":true,"laeuft":true,"rest_s":120}}`))
			return
		}
		w.Write([]byte(`{"aufnahme":{"knopf":true,"laeuft":false,"bereit":true}}`))
	}))
	defer mit.Close()
	bwGeladen, bwListe = true, nil
	bordwerteAusHerzschlag([]bordWerteZiel{{ShipID: 11, Name: "BW Brücke", URL: ohne.URL, Token: "t1"}, {ShipID: 11, Name: "BW Kamera", URL: mit.URL, Token: "t2"}})

	a := &App{cfg: defaultConfig()}
	a.cfg.KaiURL = "https://kai.beispiel.de/test/"
	a.cfg.DeviceToken = "geraet-geheim"
	mux := http.NewServeMux()
	a.aufnahmeRoutes(mux)
	anfrage := func(method, url, origin, key, remote string) *httptest.ResponseRecorder {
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
	const kai, lo = "https://kai.beispiel.de", "127.0.0.1:5555"

	// Stand: Bordwächter mit Knopf
	rec := anfrage("GET", "/api/aufnahme/stand?ship_id=11", kai, "geraet-geheim", lo)
	var st struct {
		Ziel     string         `json:"ziel"`
		Aufnahme map[string]any `json:"aufnahme"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &st) != nil || st.Ziel != "BW Kamera" || st.Aufnahme["knopf"] != true {
		t.Fatalf("Stand: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != kai {
		t.Fatalf("CORS nur für die KAI-Seite: %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
	// Start wird an den Bordwächter mit Knopf weitergeleitet (mit dessen Schlüssel)
	rec = anfrage("POST", "/api/aufnahme?aktion=start&ship_id=11", kai, "geraet-geheim", lo)
	if rec.Code != 200 || gesehen[len(gesehen)-1] != "POST /api/bord/aufnahme?aktion=start&token=t2" {
		t.Fatalf("Start: %d %v", rec.Code, gesehen)
	}
	// nicht vom Gerät, falsche Herkunft, ohne/mit falschem Schlüssel: gesperrt (und nichts weitergeleitet)
	n := len(gesehen)
	for _, f := range []struct{ origin, key, remote string }{
		{kai, "geraet-geheim", "192.168.1.5:5555"},
		{"https://boese.example", "geraet-geheim", lo},
		{"", "geraet-geheim", lo},
		{kai, "", lo},
		{kai, "falsch", lo},
	} {
		if rec := anfrage("POST", "/api/aufnahme?aktion=start&ship_id=11", f.origin, f.key, f.remote); rec.Code != http.StatusForbidden {
			t.Fatalf("%+v: %d", f, rec.Code)
		}
	}
	if len(gesehen) != n {
		t.Fatal("abgelehnte Anfrage wurde weitergeleitet")
	}
	// unbekannte Aktion, unbekanntes Schiff
	if rec := anfrage("POST", "/api/aufnahme?aktion=loeschen&ship_id=11", kai, "geraet-geheim", lo); rec.Code != 400 {
		t.Fatalf("Aktion: %d", rec.Code)
	}
	if rec := anfrage("POST", "/api/aufnahme?aktion=start&ship_id=8", kai, "geraet-geheim", lo); rec.Code != 404 {
		t.Fatalf("Schiff 8: %d", rec.Code)
	}
	if rec := anfrage("GET", "/api/aufnahme/stand?ship_id=8", kai, "geraet-geheim", lo); rec.Code != 404 {
		t.Fatalf("Stand Schiff 8: %d", rec.Code)
	}
	// Kein Bordwächter mit Knopf → Stand ohne Aufnahme, Start 403
	bordwerteAusHerzschlag([]bordWerteZiel{{ShipID: 11, Name: "BW Brücke", URL: ohne.URL, Token: "t1"}})
	rec = anfrage("GET", "/api/aufnahme/stand?ship_id=11", kai, "geraet-geheim", lo)
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &st) != nil || st.Aufnahme != nil {
		t.Fatalf("ohne Knopf: %s", rec.Body.String())
	}
	if rec := anfrage("POST", "/api/aufnahme?aktion=start&ship_id=11", kai, "geraet-geheim", lo); rec.Code != http.StatusForbidden {
		t.Fatalf("Start ohne Knopf: %d", rec.Code)
	}
}
