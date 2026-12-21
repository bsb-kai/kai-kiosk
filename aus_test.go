package main

// Herunterfahren an der Anmeldemaske und Neustart/Herunterfahren aus KAI (ab 0.1.43): nur vom Gerät, nur von der KAI-Seite,
// nur mit dem Geräteschlüssel; Befehle aus KAI erst nach angenommener Quittung, je Nummer nur einmal.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// ausMerken ersetzt systemAus und liefert, was ausgelöst wurde.
func ausMerken(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var aufrufe []string
	alt := systemAus
	systemAus = func(wie string) { mu.Lock(); aufrufe = append(aufrufe, wie); mu.Unlock() }
	t.Cleanup(func() { systemAus = alt })
	return func() []string {
		time.Sleep(50 * time.Millisecond) // systemAus läuft als Goroutine
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), aufrufe...)
	}
}

func TestHerunterfahrenNurVonKaiMitSchluessel(t *testing.T) {
	mitPruefConfig(t)
	aus := ausMerken(t)
	a := &App{cfg: defaultConfig()}
	a.cfg.KaiURL = "https://kai.beispiel.de/test/"
	a.cfg.DeviceToken = "geraet-geheim"
	mux := http.NewServeMux()
	a.ausRoutes(mux)

	anfrage := func(methode, remote, origin, schluessel string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(methode, "/api/kai/herunterfahren", strings.NewReader("{}"))
		r.RemoteAddr = remote
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if schluessel != "" {
			r.Header.Set("X-KAI-Device", schluessel)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}

	faelle := []struct{ name, remote, origin, schluessel string }{
		{"aus dem Netz", "198.51.100.7:5000", "https://kai.beispiel.de", "geraet-geheim"},
		{"fremde Seite", "127.0.0.1:5000", "https://boese.example", "geraet-geheim"},
		{"ohne Origin", "127.0.0.1:5000", "", "geraet-geheim"},
		{"ohne Schlüssel", "127.0.0.1:5000", "https://kai.beispiel.de", ""},
		{"falscher Schlüssel", "127.0.0.1:5000", "https://kai.beispiel.de", "falsch"},
	}
	for _, f := range faelle {
		if rec := anfrage("POST", f.remote, f.origin, f.schluessel); rec.Code != http.StatusForbidden {
			t.Fatalf("%s: erwartet 403, bekam %d", f.name, rec.Code)
		}
	}
	if rec := anfrage("GET", "127.0.0.1:5000", "https://kai.beispiel.de", "geraet-geheim"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: erwartet 405, bekam %d", rec.Code)
	}
	if len(aus()) != 0 {
		t.Fatal("abgelehnte Anfragen dürfen nichts ausschalten")
	}

	// Vorabfrage des Browsers (CORS + lokales Netz)
	vor := anfrage("OPTIONS", "127.0.0.1:5000", "https://kai.beispiel.de", "")
	if vor.Code != http.StatusNoContent || vor.Header().Get("Access-Control-Allow-Origin") != "https://kai.beispiel.de" ||
		vor.Header().Get("Access-Control-Allow-Private-Network") != "true" ||
		!strings.Contains(vor.Header().Get("Access-Control-Allow-Headers"), "X-KAI-Device") {
		t.Fatalf("Vorabfrage: %d %v", vor.Code, vor.Header())
	}
	if fremd := anfrage("OPTIONS", "127.0.0.1:5000", "https://boese.example", ""); fremd.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("fremde Seite darf keine CORS-Freigabe bekommen")
	}

	ok := anfrage("POST", "[::1]:5000", "https://kai.beispiel.de", "geraet-geheim")
	if ok.Code != 200 || !strings.Contains(ok.Body.String(), `"ok":true`) {
		t.Fatalf("erlaubt: %d %s", ok.Code, ok.Body.String())
	}
	if got := aus(); len(got) != 1 || got[0] != "poweroff" {
		t.Fatalf("erwartet poweroff, bekam %v", got)
	}
}

func TestHerunterfahrenOhneKopplungGesperrt(t *testing.T) {
	mitPruefConfig(t)
	aus := ausMerken(t)
	a := &App{cfg: defaultConfig()}
	a.cfg.KaiURL = "https://kai.beispiel.de/"
	mux := http.NewServeMux()
	a.ausRoutes(mux)
	r := httptest.NewRequest("POST", "/api/kai/herunterfahren", strings.NewReader("{}"))
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("Origin", "https://kai.beispiel.de")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden || len(aus()) != 0 {
		t.Fatalf("ohne Geräteschlüssel kein Herunterfahren: %d", rec.Code)
	}
}

func TestBefehlAusKaiErstNachQuittung(t *testing.T) {
	mitPruefConfig(t)
	aus := ausMerken(t)
	letzterBefehl = 0
	t.Cleanup(func() { letzterBefehl = 0 })
	var mu sync.Mutex
	annehmen := false
	var quittungen []map[string]any
	kai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/test/api/edge/befehl-erledigt" || r.Header.Get("X-Edge-Token") != "edge-123" {
			w.WriteHeader(404)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		quittungen = append(quittungen, m)
		an := annehmen
		mu.Unlock()
		if !an {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer kai.Close()
	a := &App{cfg: defaultConfig()}
	a.cfg.KaiURL = kai.URL + "/test/"
	a.cfg.DeviceToken = "edge-123"

	// Quittung abgelehnt → nichts ausführen, beim nächsten Abruf erneut versuchen
	a.befehlAusfuehren(&kaiBefehl{N: 7, Cmd: "reboot"})
	if len(aus()) != 0 {
		t.Fatal("ohne angenommene Quittung darf nichts passieren")
	}
	mu.Lock()
	annehmen = true
	mu.Unlock()
	a.befehlAusfuehren(&kaiBefehl{N: 7, Cmd: "reboot"})
	if got := aus(); len(got) != 1 || got[0] != "reboot" {
		t.Fatalf("Neustart erwartet: %v", got)
	}
	// dieselbe Nummer nur einmal
	a.befehlAusfuehren(&kaiBefehl{N: 7, Cmd: "reboot"})
	if got := aus(); len(got) != 1 {
		t.Fatalf("Befehl doppelt ausgeführt: %v", got)
	}
	// Herunterfahren
	a.befehlAusfuehren(&kaiBefehl{N: 8, Cmd: "shutdown"})
	if got := aus(); len(got) != 2 || got[1] != "poweroff" {
		t.Fatalf("Herunterfahren erwartet: %v", got)
	}
	// Unbekannte Befehle und leere bleiben liegen (keine Quittung)
	mu.Lock()
	vorher := len(quittungen)
	mu.Unlock()
	a.befehlAusfuehren(&kaiBefehl{N: 9, Cmd: "horn"})
	a.befehlAusfuehren(nil)
	mu.Lock()
	nachher := len(quittungen)
	mu.Unlock()
	if nachher != vorher || len(aus()) != 2 {
		t.Fatal("unbekannter Befehl darf weder quittiert noch ausgeführt werden")
	}
	mu.Lock()
	defer mu.Unlock()
	if quittungen[len(quittungen)-1]["n"] != float64(8) || quittungen[len(quittungen)-1]["ok"] != true {
		t.Fatalf("Quittung: %v", quittungen[len(quittungen)-1])
	}
}
