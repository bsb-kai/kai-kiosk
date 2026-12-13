package main

import (
	"bytes"
	"fmt"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProzessArt(t *testing.T) {
	faelle := map[string][]string{
		"browser":     {"/usr/lib/chromium/chromium", "--kiosk", "--user-data-dir=/home/kiosk/.config/kai-kiosk-chromium"},
		"seite":       {"/usr/lib/chromium/chromium", "--type=renderer", "--lang=de-DE"},
		"erweiterung": {"/usr/lib/chromium/chromium", "--type=renderer", "--extension-process"},
		"grafik":      {"/usr/lib/chromium/chromium", "--type=gpu-process"},
		"netz":        {"/usr/lib/chromium/chromium", "--type=utility", "--utility-sub-type=network.mojom.NetworkService"},
		"speicher":    {"/usr/lib/chromium/chromium", "--type=utility", "--utility-sub-type=storage.mojom.StorageService"},
		"zygote":      {"/usr/lib/chromium/chromium", "--type=zygote"},
		"crashpad":    {"/usr/lib/chromium/chrome_crashpad_handler", "--type=crashpad-handler"},
	}
	for want, teile := range faelle {
		if got := prozessArt(teile); got != want {
			t.Errorf("%v: %q, erwartet %q", teile, got, want)
		}
	}
}

func TestProzessArtenAusProc(t *testing.T) {
	proc := t.TempDir()
	schreib := func(pid string, teile ...string) {
		os.MkdirAll(filepath.Join(proc, pid), 0o755)
		os.WriteFile(filepath.Join(proc, pid, "cmdline"), []byte(strings.Join(teile, "\x00")+"\x00"), 0o644)
		os.WriteFile(filepath.Join(proc, pid, "comm"), []byte(filepath.Base(teile[0])+"\n"), 0o644)
	}
	// wie Chromium nach setproctitle: alles in einem Teil, mit Leerzeichen getrennt, ohne Profil
	schreibSpace := func(pid, zeile string) {
		os.MkdirAll(filepath.Join(proc, pid), 0o755)
		os.WriteFile(filepath.Join(proc, pid, "cmdline"), []byte(zeile+"\x00"), 0o644)
		os.WriteFile(filepath.Join(proc, pid, "comm"), []byte("chromium\n"), 0o644)
	}
	p := "--user-data-dir=/home/kiosk/.config/kai-kiosk-chromium"
	schreib("10", "/usr/lib/chromium/chromium", p, "--kiosk")
	schreib("11", "/usr/lib/chromium/chromium", "--type=gpu-process", p)
	schreib("12", "/usr/lib/chromium/chromium", "--type=utility", "--utility-sub-type=network.mojom.NetworkService", p)
	schreib("13", "/usr/lib/chromium/chromium", "--type=renderer", p)
	schreibSpace("14", "/usr/lib/chromium/chromium --type=renderer --lang=de-DE --enable-crash-reporter")
	schreib("20", "/usr/bin/bash", "kiosk-browser.sh", p)                                          // kein Chromium
	schreib("21", "/usr/lib/chromium/chromium", "--type=renderer", "--user-data-dir=/tmp/anderes") // anderes Profil
	got := artenText(prozessArten(proc))
	if got != "browser 1, grafik 1, netz 1, seite 2" {
		t.Fatalf("Arten: %q", got)
	}
	if p := chromiumLogPfad(proc); p != "/home/kiosk/.config/kai-kiosk-chromium.log" {
		t.Fatalf("Log-Pfad: %q", p)
	}
}

func TestArtenUnterschied(t *testing.T) {
	vorher := map[string]int{"browser": 1, "grafik": 1, "netz": 1, "seite": 3}
	if got := artenUnterschied(vorher, map[string]int{"browser": 1, "netz": 1, "seite": 3}); got != "fehlt: grafik 1" {
		t.Fatalf("%q", got)
	}
	if got := artenUnterschied(vorher, vorher); got != "gleich wie vorher" {
		t.Fatalf("%q", got)
	}
}

func TestStandardGateway(t *testing.T) {
	route := "Iface\tDestination\tGateway \tFlags\n" +
		"eno1\t0000A8C0\t00000000\t0001\n" +
		"eno1\t00000000\t0101A8C0\t0003\n"
	if gw := standardGateway(route); gw != "192.168.1.1" {
		t.Fatalf("Gateway: %q", gw)
	}
	if gw := standardGateway("Iface\tDestination\tGateway\n"); gw != "" {
		t.Fatalf("leer erwartet: %q", gw)
	}
}

func TestLogAuszug(t *testing.T) {
	log := "[1:2:1212/134801.1:INFO:foo.cc(1)] alles gut\n" +
		"[1:2:1212/134802.1:ERROR:gpu_process_host.cc(9)] GPU process exited unexpectedly: exit_code=139\n" +
		"[1:2:1212/134803.1:WARNING:network_service.cc(3)] Network service crashed, restarting service.\n"
	a := logAuszug(log, 30, 2000)
	if strings.Contains(a, "alles gut") || !strings.Contains(a, "GPU process exited") || !strings.Contains(a, "Network service crashed") {
		t.Fatalf("Auszug: %q", a)
	}
	if lang := logAuszug(strings.Repeat("x:ERROR: y\n", 500), 30, 100); len(lang) > 104 {
		t.Fatalf("zu lang: %d", len(lang))
	}
}

// Der Wächter merkt sich den Stand, solange die Seite lebt, und startet die Diagnose genau einmal je Hänger —
// mit dem Anmeldestand aus dem letzten Lebenszeichen; der gemerkte Stand bleibt im Hänger der von vorher.
func TestWaechterStartetHaengerDiagnose(t *testing.T) {
	mitPruefConfig(t)
	alt, altB, altL, altD, altA, altH := waechter, browserBeenden, browserLaeuftJetzt, diagnose, leseArten, haengerDiagnoseStarten
	t.Cleanup(func() {
		waechter, browserBeenden, browserLaeuftJetzt, diagnose, leseArten, haengerDiagnoseStarten = alt, altB, altL, altD, altA, altH
	})
	waechter = &browserWaechter{}
	browserBeenden = func() {}
	browserLaeuftJetzt = func() bool { return true }
	diagnose = func(int) string { return "Gerät: Prüfung" }
	stand := map[string]int{"browser": 1, "grafik": 1, "netz": 1, "seite": 2}
	leseArten = func() map[string]int {
		c := map[string]int{}
		for k, v := range stand {
			c[k] = v
		}
		return c
	}
	var aufrufe []bool
	haengerDiagnoseStarten = func(angemeldet bool) { aufrufe = append(aufrufe, angemeldet) }

	t0 := time.Date(2026, 12, 12, 13, 46, 0, 0, time.UTC)
	waechter.lebt(t0, false)
	waechter.angemeldet = false
	browserWaechterSchritt(t0.Add(30 * time.Second)) // lebt → Stand merken
	delete(stand, "grafik")                          // Hänger: Grafikprozess weg
	browserWaechterSchritt(t0.Add(2 * time.Minute))  // noch keine Meldung, Stand NICHT überschreiben
	browserWaechterSchritt(t0.Add(3 * time.Minute))  // Stille gemeldet → Diagnose
	browserWaechterSchritt(t0.Add(4 * time.Minute))  // nicht noch einmal
	if len(aufrufe) != 1 || aufrufe[0] != false {
		t.Fatalf("Diagnose-Aufrufe: %v", aufrufe)
	}
	if b := artenBefund(); !strings.Contains(b, "fehlt: grafik 1") {
		t.Fatalf("Befund: %q", b)
	}
}

func TestRohZuJpeg(t *testing.T) {
	w, h := 1920, 1080
	raw := []byte(fmt.Sprintf("%d %d\n", w, h))
	px := make([]byte, w*h*4)
	for i := 0; i < len(px); i += 4 {
		px[i], px[i+1], px[i+2] = 0xEA, 0xF1, 0xF3 // BGR des KAI-Papiers
	}
	jpg, err := rohZuJpeg(append(raw, px...), 960)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(jpg))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 960 || b.Dy() != 540 {
		t.Fatalf("Größe %v", b)
	}
	r, g, bl, _ := img.At(10, 10).RGBA()
	if r>>8 < 0xE8 || g>>8 < 0xEC || bl>>8 < 0xE0 {
		t.Fatalf("Farbe %x %x %x", r>>8, g>>8, bl>>8)
	}
	if _, err := rohZuJpeg([]byte("10 10\nzu kurz"), 960); err == nil {
		t.Fatal("zu kurze Daten müssten scheitern")
	}
}
