package main

// Browser-Wächter (ab 0.1.46): Zeitpunkte als Parameter, kein echter Prozess, keine echte Uhr.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWaechterOhneLebenszeichenNieAktiv(t *testing.T) {
	w := &browserWaechter{}
	t0 := time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)
	for i := 0; i < 300; i++ {
		if a, _ := w.pruefen(t0.Add(time.Duration(i)*time.Minute), true); a != "" {
			t.Fatalf("ein Kiosk mit altem KAI (nie ein Lebenszeichen) darf nichts neu starten, bekam %q", a)
		}
	}
}

func TestWaechterAblauf(t *testing.T) {
	w := &browserWaechter{}
	t0 := time.Date(2026, 12, 9, 1, 12, 0, 0, time.UTC)
	w.lebt(t0, false)
	if a, _ := w.pruefen(t0.Add(14*time.Minute), true); a != "" {
		t.Fatalf("vor 15 Min.: %q", a)
	}
	if a, _ := w.pruefen(t0.Add(15*time.Minute), false); a != "" {
		t.Fatalf("Browser läuft nicht: %q", a)
	}
	if a, still := w.pruefen(t0.Add(15*time.Minute), true); a != "browser" || still != 15*time.Minute {
		t.Fatalf("nach 15 Min.: %q %v", a, still)
	}
	// Sperre 30 Min.
	if a, _ := w.pruefen(t0.Add(44*time.Minute), true); a != "" {
		t.Fatalf("Sperre: %q", a)
	}
	if a, _ := w.pruefen(t0.Add(45*time.Minute), true); a != "browser" {
		t.Fatalf("2. Neustart: %q", a)
	}
	if a, _ := w.pruefen(t0.Add(75*time.Minute), true); a != "browser" {
		t.Fatalf("3. Neustart: %q", a)
	}
	if a, _ := w.pruefen(t0.Add(105*time.Minute), true); a != "geraet" {
		t.Fatalf("nach 3 erfolglosen Neustarts Gerät: %q", a)
	}
	for i := 106; i < 400; i++ {
		if a, _ := w.pruefen(t0.Add(time.Duration(i)*time.Minute), true); a != "" {
			t.Fatalf("Gerät nur einmal: %q bei %d", a, i)
		}
	}
}

func TestWaechterSeiteKommtZurueck(t *testing.T) {
	w := &browserWaechter{}
	t0 := time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)
	w.lebt(t0, false)
	w.pruefen(t0.Add(15*time.Minute), true) // 1. Neustart
	w.pruefen(t0.Add(45*time.Minute), true) // 2.
	w.lebt(t0.Add(46*time.Minute), false)   // Seite meldet sich wieder → Zähler zurück
	if w.versuche != 0 {
		t.Fatalf("versuche = %d", w.versuche)
	}
	if a, _ := w.pruefen(t0.Add(61*time.Minute), true); a != "" {
		t.Fatalf("Sperre 30 Min. gilt weiter: %q", a)
	}
	if a, _ := w.pruefen(t0.Add(76*time.Minute), true); a != "browser" {
		t.Fatalf("neuer Hänger: %q", a)
	}
}

func TestWaechterPortalFrist(t *testing.T) {
	w := &browserWaechter{}
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	w.lebt(t0, true)
	if a, _ := w.pruefen(t0.Add(59*time.Minute), true); a != "" {
		t.Fatalf("Portal offen, vor 60 Min.: %q", a)
	}
	if a, _ := w.pruefen(t0.Add(60*time.Minute), true); a != "browser" {
		t.Fatalf("Portal 60 Min.: %q", a)
	}
}

func TestWaechterSchrittStartetBrowserUndMeldet(t *testing.T) {
	mitPruefConfig(t)
	aus := ausMerken(t)
	alt, altB, altL := waechter, browserBeenden, browserLaeuftJetzt
	t.Cleanup(func() { waechter, browserBeenden, browserLaeuftJetzt = alt, altB, altL })
	waechter = &browserWaechter{}
	altD := diagnose
	t.Cleanup(func() { diagnose = altD })
	diagnose = func(int) string { return "Gerät: Prüfung" }
	beendet := 0
	browserBeenden = func() { beendet++ }
	browserLaeuftJetzt = func() bool { return true }
	t0 := time.Date(2026, 12, 9, 1, 12, 0, 0, time.UTC)
	waechter.lebt(t0, false)
	if a := browserWaechterSchritt(t0.Add(16 * time.Minute)); a != "browser" || beendet != 1 {
		t.Fatalf("Schritt: %q, beendet %d", a, beendet)
	}
	logMu.Lock()
	letzte := logBuf[len(logBuf)-1].Message
	logMu.Unlock()
	if !strings.Contains(letzte, "Browser neu gestartet (Seite meldete sich 16 Min. nicht)") {
		t.Fatalf("Protokoll: %q", letzte)
	}
	for _, m := range []int{46, 76} {
		browserWaechterSchritt(t0.Add(time.Duration(m) * time.Minute))
	}
	if a := browserWaechterSchritt(t0.Add(106 * time.Minute)); a != "geraet" {
		t.Fatalf("Gerät: %q", a)
	}
	if got := aus(); len(got) != 1 || got[0] != "reboot" {
		t.Fatalf("systemAus: %v", got)
	}
}

func TestSeiteLebtNurVonKaiMitSchluessel(t *testing.T) {
	mitPruefConfig(t)
	alt := waechter
	t.Cleanup(func() { waechter = alt })
	waechter = &browserWaechter{}
	a := &App{cfg: defaultConfig()}
	a.cfg.KaiURL = "https://kai.beispiel.de/test/"
	a.cfg.DeviceToken = "geraet-geheim"
	mux := http.NewServeMux()
	a.seiteLebtRoutes(mux)
	anfrage := func(remote, origin, schluessel, body string) int {
		r := httptest.NewRequest("POST", "/api/kai/seite-lebt", strings.NewReader(body))
		r.RemoteAddr = remote
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if schluessel != "" {
			r.Header.Set("X-KAI-Device", schluessel)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec.Code
	}
	for _, f := range [][3]string{
		{"198.51.100.7:5000", "https://kai.beispiel.de", "geraet-geheim"},
		{"127.0.0.1:5000", "https://boese.example", "geraet-geheim"},
		{"127.0.0.1:5000", "https://kai.beispiel.de", "falsch"},
	} {
		if c := anfrage(f[0], f[1], f[2], "{}"); c != http.StatusForbidden {
			t.Fatalf("%v: %d", f, c)
		}
	}
	if waechter.gesehen {
		t.Fatal("abgelehnte Lebenszeichen dürfen nicht zählen")
	}
	if c := anfrage("127.0.0.1:5000", "https://kai.beispiel.de", "geraet-geheim", `{"portal":true}`); c != 200 {
		t.Fatalf("erlaubt: %d", c)
	}
	if !waechter.gesehen || waechter.frist != waechterPortalFrist {
		t.Fatalf("Zustand: %+v", waechter)
	}
}
