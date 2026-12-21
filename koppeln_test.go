package main

// Kopplung mit KAI per Code (ab 0.1.41): Code einlösen, Schlüssel + Name aus KAI speichern, Schlüssel nie an die Seite,
// Speichern der Seite verliert ihn nicht, Name aus KAI führt nach der Kopplung.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func mitPruefConfig(t *testing.T) {
	t.Helper()
	d := t.TempDir()
	t.Setenv("KAI_KIOSK_CONFIG", filepath.Join(d, "config.json"))
	t.Setenv("KAI_KIOSK_DEVLOG", filepath.Join(d, "devlog.json"))
}

func TestKoppelnMitCode(t *testing.T) {
	mitPruefConfig(t)
	var bekam map[string]any
	kai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/test/api/edge/koppeln" {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &bekam)
			if bekam["code"] != "ABCD-EFGH" {
				w.WriteHeader(403)
				_, _ = w.Write([]byte(`{"error":"Code ungültig oder abgelaufen"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"rolle":"kiosk","token":"geheim-123","device":"BEISPIEL-PC-2","ship_id":null}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer kai.Close()
	a := &App{cfg: defaultConfig()}
	a.cfg.KaiURL = kai.URL + "/test/"
	post := func(body string) map[string]any {
		rec := httptest.NewRecorder()
		a.handleKoppeln(rec, httptest.NewRequest("POST", "/api/koppeln", strings.NewReader(body)))
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return m
	}
	if m := post(`{"kai_url":"","code":"FALSCH"}`); m["ok"] != false || !strings.Contains(m["error"].(string), "ungültig") {
		t.Fatalf("falscher Code: %v", m)
	}
	if bekam["rolle"] != "kiosk" {
		t.Fatalf("Rolle kiosk muss mitgehen: %v", bekam)
	}
	if a.getCfg().DeviceToken != "" {
		t.Fatal("ohne gültigen Code kein Schlüssel")
	}
	m := post(`{"kai_url":"` + kai.URL + `/test/","code":"ABCD-EFGH"}`)
	if m["ok"] != true || m["device"] != "BEISPIEL-PC-2" || m["neustart"] != false {
		t.Fatalf("Koppeln: %v", m)
	}
	c := a.getCfg()
	if c.DeviceToken != "geheim-123" || !c.Gekoppelt || c.DeviceName != "BEISPIEL-PC-2" {
		t.Fatalf("gespeichert: %+v", c)
	}
	if loadConfig().DeviceToken != "geheim-123" {
		t.Fatal("Schlüssel nicht in der Datei")
	}
	// andere Adresse → Neustart nötig
	if m := post(`{"kai_url":"` + kai.URL + `/test","code":"ABCD-EFGH"}`); m["neustart"] != false {
		t.Fatalf("nur Schrägstrich anders ist dieselbe Adresse: %v", m)
	}
}

func TestSchluesselNieAnDieSeite(t *testing.T) {
	mitPruefConfig(t)
	a := &App{cfg: defaultConfig()}
	a.cfg.DeviceToken, a.cfg.Gekoppelt, a.cfg.DeviceName = "geheim-123", true, "BEISPIEL-PC-2"
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	r, err := http.Get(srv.URL + "/api/config")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if bytes.Contains(b, []byte("geheim-123")) {
		t.Fatal("Schlüssel steht in /api/config")
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["hat_schluessel"] != true || m["gekoppelt"] != true {
		t.Fatalf("Zustand fehlt: %v", m)
	}
}

// Speichern der Seite (ohne Schlüssel, mit anderem Namen): Schlüssel und Name aus KAI bleiben, die Adresse wird übernommen.
// (Rein geprüft — applyConfig selbst fasst Netz/Hostname des Rechners an und läuft deshalb nicht im Test.)
func TestSpeichernBewahrtKopplung(t *testing.T) {
	alt := defaultConfig()
	alt.DeviceToken, alt.Gekoppelt, alt.DeviceName = "geheim-123", true, "BEISPIEL-PC-2"
	n := *alt
	n.DeviceToken, n.Gekoppelt, n.DeviceName, n.KaiURL = "", false, "von Hand", "https://kai.example/test/"
	bewahreKopplung(&n, alt)
	if n.DeviceToken != "geheim-123" || !n.Gekoppelt || n.DeviceName != "BEISPIEL-PC-2" || n.KaiURL != "https://kai.example/test/" {
		t.Fatalf("nach Speichern der Seite: %+v", n)
	}
	// ohne Kopplung per Code (alter, eingetragener Schlüssel): Name von Hand bleibt änderbar
	alt.Gekoppelt = false
	m := *alt
	m.DeviceToken, m.DeviceName = "", "von Hand"
	bewahreKopplung(&m, alt)
	if m.DeviceToken != "geheim-123" || m.DeviceName != "von Hand" {
		t.Fatalf("ohne Kopplung per Code: %+v", m)
	}
}

func TestNameAusKai(t *testing.T) {
	c := defaultConfig()
	c.DeviceName = "alt"
	if nameAusKai(c, "neu") || c.DeviceName != "alt" {
		t.Fatal("ohne Kopplung per Code führt der Name am Gerät")
	}
	c.Gekoppelt = true
	if !nameAusKai(c, " neu ") || c.DeviceName != "neu" {
		t.Fatalf("gekoppelt: Name aus KAI: %q", c.DeviceName)
	}
	if nameAusKai(c, "neu") || nameAusKai(c, "") {
		t.Fatal("gleich oder leer: keine Änderung")
	}
}

// Herzschlag meldet die IP im Netz (ab 0.1.42) — KAI zeigt sie beim Kiosk (Einstellungsseite :8091).
func TestHerzschlagMitIP(t *testing.T) {
	c := defaultConfig()
	c.DeviceName = "BEISPIEL-PC-2"
	m := herzschlagDaten(c, []string{"192.168.101.164", "10.0.0.5"})
	if m["lan_ip"] != "192.168.101.164" || m["kind"] != "kiosk" || m["name"] != "BEISPIEL-PC-2" {
		t.Fatalf("Herzschlag: %v", m)
	}
	if _, da := herzschlagDaten(c, nil)["lan_ip"]; da {
		t.Fatal("ohne Netzadresse kein lan_ip")
	}
}
