package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAdresseGueltig(t *testing.T) {
	for s, soll := range map[string]bool{
		"https://kai-test.beispiel.de": true, "https://kai.beispiel.de/test/": true, "http://127.0.0.1:8099": true,
		"http://kai-test.beispiel.de": false, "https://a:b@kai-test.beispiel.de": false, "https://kai-test.beispiel.de/?x=1": false, "": false, "kai-test.beispiel.de": false,
	} {
		if adresseGueltig(s) != soll {
			t.Errorf("adresseGueltig(%q) = %v, soll %v", s, !soll, soll)
		}
	}
}

func TestAdresseRegel(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	st := &kaiAdresseStand{}
	alt, neu := "https://kai.beispiel.de/test", "https://kai-test.beispiel.de"
	if !adresseSollVersuchen(st, alt, neu+"/", "s1", t0) {
		t.Fatal("neue Adresse sollte versucht werden")
	}
	if adresseSollVersuchen(st, neu, neu, "s1", t0) {
		t.Fatal("gleiche Adresse darf nicht versucht werden")
	}
	// Ping fehlgeschlagen: 10 Min. Ruhe, dann erneut
	adressePingFehler(st, neu, t0)
	if adresseSollVersuchen(st, alt, neu, "s1", t0.Add(5*time.Minute)) {
		t.Fatal("nach Ping-Fehler nicht sofort erneut")
	}
	if !adresseSollVersuchen(st, alt, neu, "s1", t0.Add(11*time.Minute)) {
		t.Fatal("nach 10 Min. erneut versuchen")
	}
	// Ping ok → umgestellt, Probezeit; 401 über 10 Min. → Rückfall
	adresseUmgestellt(st, alt, neu, "s1", t0)
	if st.Alt != alt || st.Neu != neu || st.Bestaetigt {
		t.Fatalf("Stand nach Umstellung falsch: %+v", st)
	}
	if adresseNachHerzschlag(st, 401, "", t0.Add(time.Minute)) {
		t.Fatal("noch kein Rückfall nach 1 Min.")
	}
	if !strings.Contains(st.LetzterFehler, "401") {
		t.Fatalf("Grund fehlt: %q", st.LetzterFehler)
	}
	if !adresseNachHerzschlag(st, 401, "", t0.Add(11*time.Minute)) {
		t.Fatal("Rückfall nach 10 Min. mit 401 erwartet")
	}
	if got := adresseZurueck(st, t0.Add(11*time.Minute)); got != alt {
		t.Fatalf("zurück auf %q, soll %q", got, alt)
	}
	if st.Zurueckgefallen == nil || st.Zurueckgefallen.URL != neu || st.Zurueckgefallen.KaiAt != "s1" {
		t.Fatalf("Rückfall-Vermerk fehlt: %+v", st.Zurueckgefallen)
	}
	// kein Endlosversuch: dieselbe Vorgabe (gleicher Stempel) nicht erneut, ein neuer Stempel schon
	if adresseSollVersuchen(st, alt, neu, "s1", t0.Add(30*time.Minute)) {
		t.Fatal("dieselbe Vorgabe darf nach dem Rückfall nicht erneut versucht werden")
	}
	if !adresseSollVersuchen(st, alt, neu, "s2", t0.Add(30*time.Minute)) {
		t.Fatal("neu gesetzte Vorgabe (neuer Stempel) soll versucht werden")
	}
	m := adresseMeldung(st, alt)
	if m["aktuell"] != alt || m["zurueckgefallen"] == nil {
		t.Fatalf("Meldung: %v", m)
	}
	// Erfolg: 200 in der Probezeit → bestätigt, danach kein Rückfall mehr
	st2 := &kaiAdresseStand{}
	adresseUmgestellt(st2, alt, neu, "s3", t0)
	adresseNachHerzschlag(st2, 0, "kein Netz", t0.Add(time.Minute))
	if adresseNachHerzschlag(st2, 200, "", t0.Add(2*time.Minute)) || !st2.Bestaetigt {
		t.Fatal("200 bestätigt die Umstellung")
	}
	if adresseNachHerzschlag(st2, 401, "", t0.Add(30*time.Minute)) {
		t.Fatal("nach Bestätigung kein Rückfall")
	}
	if m := adresseMeldung(st2, neu); m["vorher"] != alt {
		t.Fatalf("vorher fehlt: %v", m)
	}
}

// Ablauf am Gerät: Vorgabe aus dem Herzschlag → Ping → Konfiguration umgestellt; Ping fehlt → nichts.
func TestAdresseVorgabeAblauf(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KAI_KIOSK_CONFIG", filepath.Join(dir, "config.json"))
	adrMu.Lock()
	adrStand, adrGeladen = kaiAdresseStand{}, false
	adrMu.Unlock()
	altPing, altBrowser := adressePing, browserNeuFuerAdresse
	var neustarts int32
	browserNeuFuerAdresse = func() { atomic.AddInt32(&neustarts, 1) }
	t.Cleanup(func() { adressePing, browserNeuFuerAdresse = altPing, altBrowser })

	var herzschlaege int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			w.Write([]byte(`{"ok":true}`))
		case "/api/edge/hello":
			atomic.AddInt32(&herzschlaege, 1)
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()

	a := &App{cfg: &Config{KaiURL: "https://kai.beispiel.de/test", DeviceToken: "x", Listen: ":0"}}
	adressePing = func(string) error { return errors.New("zeitüberschreitung") }
	a.kaiAdresseVorgabe(srv.URL, "s1")
	if a.getCfg().KaiURL != "https://kai.beispiel.de/test" {
		t.Fatal("Ping fehlgeschlagen: Adresse darf nicht wechseln")
	}
	adressePing = altPing
	// Ping-Fehler-Sperre für diese Prüfung zurücksetzen
	st := adresseLesen()
	st.PingFehlerURL = ""
	adresseSchreiben(st)
	a.kaiAdresseVorgabe(srv.URL, "s1")
	if a.getCfg().KaiURL != srv.URL {
		t.Fatalf("Adresse nicht umgestellt: %s", a.getCfg().KaiURL)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	if !strings.Contains(string(b), srv.URL) {
		t.Fatal("neue Adresse nicht gespeichert")
	}
	if s := adresseLesen(); s.Alt != "https://kai.beispiel.de/test" || s.Neu != srv.URL {
		t.Fatalf("Rückfall nicht gemerkt: %+v", s)
	}
	for i := 0; i < 50 && atomic.LoadInt32(&herzschlaege) < 1; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if atomic.LoadInt32(&neustarts) != 1 {
		t.Fatal("Browser nicht neu gestartet")
	}
	if atomic.LoadInt32(&herzschlaege) < 1 {
		t.Fatal("kein sofortiger Herzschlag über die neue Adresse")
	}
	// Von Hand geändert → offene Umstellung verworfen
	adresseVonHand()
	if s := adresseLesen(); s.Neu != "" || s.Alt != "" {
		t.Fatalf("Umstellung nach Handänderung nicht verworfen: %+v", s)
	}
}
