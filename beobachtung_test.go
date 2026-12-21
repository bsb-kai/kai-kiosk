package main

// Beobachtung + Messpunkte (0.1.51): kein Neustart unter Beobachtung, Diagnose alle 15 Min., Ersatz-Lebenszeichen zählt
// nicht, Verlauf der Messwerte, DevTools-Protokoll gegen einen Prüf-Gegenüber (eigener kleiner WebSocket-Server).

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func beobachtungZuruecksetzen(t *testing.T, an bool) {
	t.Helper()
	beobMu.Lock()
	beobGeladen, beobAn = true, an
	beobMu.Unlock()
	t.Cleanup(func() {
		beobMu.Lock()
		beobGeladen, beobAn = false, false
		beobMu.Unlock()
	})
}

func TestBeobachtungStartetNichtsNeu(t *testing.T) {
	mitPruefConfig(t)
	beobachtungZuruecksetzen(t, true)
	aus := ausMerken(t)
	alt, altB, altL, altD, altH, altA := waechter, browserBeenden, browserLaeuftJetzt, diagnose, haengerDiagnoseStarten, leseArten
	t.Cleanup(func() {
		waechter, browserBeenden, browserLaeuftJetzt, diagnose, haengerDiagnoseStarten, leseArten = alt, altB, altL, altD, altH, altA
	})
	waechter = &browserWaechter{}
	beendet := 0
	browserBeenden = func() { beendet++ }
	browserLaeuftJetzt = func() bool { return true }
	diagnose = func(int) string { return "Gerät: Prüfung" }
	leseArten = func() map[string]int { return map[string]int{"seite": 1} }
	var diagnosen []time.Duration
	t0 := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	haengerDiagnoseStarten = func(bool) {}
	waechter.lebt(t0, false)
	waechter.angemeldet = true // kein Kontrollfoto in der Prüfung
	for m := 1; m <= 200; m++ {
		jetzt := t0.Add(time.Duration(m) * time.Minute)
		haengerDiagnoseStarten = func(bool) { diagnosen = append(diagnosen, jetzt.Sub(t0)) }
		if a := browserWaechterSchritt(jetzt); a != "" {
			t.Fatalf("Beobachtung: Minute %d Aktion %q", m, a)
		}
	}
	if beendet != 0 || len(aus()) != 0 {
		t.Fatalf("beendet %d, systemAus %v", beendet, aus())
	}
	// Diagnose nach 3 Min., dann alle 15 Min.
	if len(diagnosen) < 13 || diagnosen[0] != 3*time.Minute || diagnosen[1] != 18*time.Minute || diagnosen[2] != 33*time.Minute {
		t.Fatalf("Diagnosen: %v", diagnosen)
	}
	// Seite kommt zurück → keine Wiederholung mehr
	waechter.lebt(t0.Add(201*time.Minute), false)
	n := len(diagnosen)
	browserWaechterSchritt(t0.Add(202 * time.Minute))
	if len(diagnosen) != n {
		t.Fatal("nach dem Lebenszeichen keine weitere Diagnose")
	}
}

func TestOhneBeobachtungWeiterNeustart(t *testing.T) {
	beobachtungZuruecksetzen(t, false)
	w := &browserWaechter{}
	t0 := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	w.lebt(t0, false)
	if a, _ := w.pruefen(t0.Add(15*time.Minute), true); a != "browser" {
		t.Fatalf("ohne Beobachtung: %q", a)
	}
	if ja, _ := w.diagnoseWiederholen(t0.Add(40*time.Minute), false); ja {
		t.Fatal("Wiederholung nur in der Beobachtung")
	}
}

func TestBeobachtungAusHerzschlagMitDatei(t *testing.T) {
	mitPruefConfig(t)
	beobMu.Lock()
	beobGeladen, beobAn = false, false
	beobMu.Unlock()
	t.Cleanup(func() { beobMu.Lock(); beobGeladen, beobAn = false, false; beobMu.Unlock() })
	beobachtungAusHerzschlag(nil)
	if inBeobachtung() {
		t.Fatal("ohne Angabe aus")
	}
	ja := true
	beobachtungAusHerzschlag(&ja)
	if b, _ := os.ReadFile(beobachtungPfad()); strings.TrimSpace(string(b)) != "1" || !inBeobachtung() {
		t.Fatalf("Datei: %q", b)
	}
	// nach Neustart des Dienstes (Zustand weg) aus der Datei
	beobMu.Lock()
	beobGeladen, beobAn = false, false
	beobMu.Unlock()
	if !inBeobachtung() {
		t.Fatal("nach Neustart aus der Datei")
	}
	beobachtungAusHerzschlag(nil) // KAI sagt nichts (älteres KAI / kein Netz): bleibt
	if !inBeobachtung() {
		t.Fatal("ohne Angabe bleibt der Stand")
	}
	nein := false
	beobachtungAusHerzschlag(&nein)
	if inBeobachtung() {
		t.Fatal("aus")
	}
}

func TestErsatzLebenszeichenZaehltNichtUndMesswerte(t *testing.T) {
	mitPruefConfig(t)
	alt := waechter
	t.Cleanup(func() { waechter = alt; messMu.Lock(); messVerlauf = nil; messMu.Unlock() })
	waechter = &browserWaechter{}
	a := &App{cfg: defaultConfig()}
	a.cfg.KaiURL = "https://kai.beispiel.de/test/"
	a.cfg.DeviceToken = "geraet-geheim"
	mux := http.NewServeMux()
	a.seiteLebtRoutes(mux)
	senden := func(body string) int {
		r := httptest.NewRequest("POST", "/api/kai/seite-lebt", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:5000"
		r.Header.Set("Origin", "https://kai.beispiel.de")
		r.Header.Set("X-KAI-Device", "geraet-geheim")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec.Code
	}
	if c := senden(`{"ersatz":true,"angemeldet":false}`); c != 200 || waechter.gesehen {
		t.Fatalf("Ersatz darf nicht als Lebenszeichen zählen: %d %v", c, waechter.gesehen)
	}
	m := `{"alter":29340,"mem":[20,30,4096],"dom":312,"ls_kb":180,"offen":2,"abrufe":4100,"abruf_f":3,"int":9,"to":51000,` +
		`"verzug":12,"verzug_max":80,"idb":[8800,8800,0,0],"lebt":[60,0,0],"ab":[["/api/ping",489,0,0,40,200]]}`
	body := `{"angemeldet":false,"heap_mb":20,"m":` + m + strings.Repeat(" ", 5000) + `}` // > 4 KB: neuer Dienst liest bis 16 KB
	if c := senden(body); c != 200 || !waechter.gesehen {
		t.Fatalf("Lebenszeichen mit Messwerten: %d", c)
	}
	txt := verlaufTexte()
	if len(txt) < 2 || !strings.Contains(txt[0], "alt 489m heap 20 dom 312 offen 2") || !strings.Contains(txt[0], "idb 8800/8800/0") {
		t.Fatalf("Verlauf: %q", txt)
	}
	for _, s := range txt {
		if len(s) > 950 {
			t.Fatalf("Stück zu lang (KAI kürzt auf 1000): %d", len(s))
		}
	}
}

func TestVerlaufNurLetzte60Minuten(t *testing.T) {
	t.Cleanup(func() { messMu.Lock(); messVerlauf = nil; messMu.Unlock() })
	t0 := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	for i := 0; i < 180; i++ {
		messMerken(t0.Add(time.Duration(i)*time.Minute), json.RawMessage(fmt.Sprintf(`{"alter":%d}`, i*60)))
	}
	messMu.Lock()
	n, erst := len(messVerlauf), messVerlauf[0].T
	messMu.Unlock()
	if n > 61 || t0.Add(179*time.Minute).Sub(erst) > time.Hour {
		t.Fatalf("Fenster: %d ab %v", n, erst)
	}
}

func TestLogAuszugNurSeitLetztemStart(t *testing.T) {
	log := "=== Chromium-Start 2026-12-13T06:42 ===\n[1:1:1213/064251:WARNING:alt.cc(1)] vom Morgen\n" +
		"=== Chromium-Start 2026-12-13T17:16 ===\n[1:1:1214/002500:ERROR:neu.cc(1)] kurz vor dem Hänger\n"
	a := logAuszug(log, 30, 900)
	if strings.Contains(a, "vom Morgen") || !strings.Contains(a, "kurz vor dem Hänger") || !strings.Contains(a, "17:16") {
		t.Fatalf("Auszug: %q", a)
	}
}

func TestStapelText(t *testing.T) {
	p := json.RawMessage(`{"reason":"other","callFrames":[{"functionName":"openOfflineDb","url":"https://kai.beispiel.de/test/assets/index-abc.js","location":{"lineNumber":9,"columnNumber":4}},{"functionName":"","url":"https://kai.beispiel.de/test/assets/x.js","location":{"lineNumber":0,"columnNumber":0}}]}`)
	if s := stapelText(p); s != "openOfflineDb index-abc.js:10:5 ← (anonym) x.js:1:1" {
		t.Fatalf("Stapel: %q", s)
	}
}

// ---- Prüf-Gegenüber für das DevTools-Protokoll ----

func wsRahmenLesen(r *bufio.Reader) ([]byte, error) {
	k := make([]byte, 2)
	if _, err := r.Read(k[:1]); err != nil {
		return nil, err
	}
	if _, err := r.Read(k[1:2]); err != nil {
		return nil, err
	}
	n := int(k[1] & 0x7f)
	if n == 126 {
		b := make([]byte, 2)
		_, _ = r.Read(b[:1])
		_, _ = r.Read(b[1:])
		n = int(b[0])<<8 | int(b[1])
	}
	maske := make([]byte, 4)
	for i := range maske {
		maske[i], _ = r.ReadByte()
	}
	d := make([]byte, n)
	for i := range d {
		b, _ := r.ReadByte()
		d[i] = b ^ maske[i%4]
	}
	return d, nil
}

func wsRahmenSchreiben(c net.Conn, d []byte) {
	h := []byte{0x81}
	if len(d) < 126 {
		h = append(h, byte(len(d)))
	} else {
		h = append(h, 126, byte(len(d)>>8), byte(len(d)))
	}
	_, _ = c.Write(append(h, d...))
}

// cdpPruefServer: antwortet wie Chromium; blockiert = Runtime.evaluate bekommt keine Antwort.
func cdpPruefServer(t *testing.T, blockiert bool) string {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/json/version" {
			fmt.Fprintf(w, `{"Browser":"Chrome/156.0","webSocketDebuggerUrl":%q}`, "ws://"+strings.TrimPrefix(srv.URL, "http://")+"/devtools/browser/X")
			return
		}
		if r.URL.Path == "/json/list" {
			ws := "ws://" + strings.TrimPrefix(srv.URL, "http://") + "/devtools/page/ABC"
			fmt.Fprintf(w, `[{"type":"service_worker","url":"https://kai.beispiel.de/sw.js","webSocketDebuggerUrl":"x"},{"type":"page","url":"https://kai.beispiel.de/test/#home","webSocketDebuggerUrl":%q}]`, ws)
			return
		}
		h := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		c, rw, _ := w.(http.Hijacker).Hijack()
		defer c.Close()
		fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(h[:]))
		rw.Flush()
		for {
			d, err := wsRahmenLesen(rw.Reader)
			if err != nil {
				return
			}
			var m struct {
				ID     int    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(d, &m)
			antwort := func(res string) { wsRahmenSchreiben(c, []byte(fmt.Sprintf(`{"id":%d,"result":%s}`, m.ID, res))) }
			switch m.Method {
			case "Runtime.evaluate":
				if blockiert {
					continue // keine Antwort
				}
				if strings.Contains(string(d), "requestAnimationFrame") {
					antwort(`{"result":{"type":"string","value":"KEIN Bild in 2 s (Anzeige/Compositor steht oder Seite verdeckt)"}}`)
					continue
				}
				antwort(`{"result":{"type":"string","value":"{\"dom\":312,\"login\":true}"}}`)
			case "SystemInfo.getInfo":
				antwort(`{"gpu":{"devices":[{"vendorString":"Intel","deviceString":"UHD 620","driverVendor":"Mesa","driverVersion":"24.2.8"}],"featureStatus":{"gpu_compositing":"enabled","rasterization":"enabled","webgl":"enabled"}}}`)
			case "SystemInfo.getProcessInfo":
				antwort(`{"processInfo":[{"type":"browser","id":1,"cpuTime":120.4},{"type":"GPU","id":2,"cpuTime":3000}]}`)
			case "Debugger.pause":
				// Chromium schickt das Ereignis oft VOR der Antwort
				wsRahmenSchreiben(c, []byte(`{"method":"Debugger.paused","params":{"reason":"other","callFrames":[{"functionName":"leseQueue","url":"https://kai.beispiel.de/a.js","location":{"lineNumber":41,"columnNumber":2}}]}}`))
				antwort(`{}`)
			case "Page.captureScreenshot":
				antwort(`{"data":"` + base64.StdEncoding.EncodeToString(weissesJpeg(t)) + `"}`)
			case "Debugger.enable":
				wsRahmenSchreiben(c, []byte(`{"method":"Debugger.scriptParsed","params":{"scriptId":"1"}}`))
				antwort(`{"debuggerId":"x"}`)
			default:
				antwort(`{}`)
			}
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func weissesJpeg(t *testing.T) []byte {
	t.Helper()
	raw := []byte("8 8\n" + strings.Repeat("\xff\xff\xff\x00", 64))
	j, err := rohZuJpeg(raw, 960)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestCdpBefundSeiteAntwortet(t *testing.T) {
	alt := cdpAdresse
	t.Cleanup(func() { cdpAdresse = alt })
	cdpAdresse = cdpPruefServer(t, false)
	texte, bild := cdpBefund(true)
	alle := strings.Join(texte, "\n")
	if !strings.Contains(alle, `Antwort in`) || !strings.Contains(alle, `"dom":312`) || !strings.Contains(alle, "leseQueue a.js:42:3") {
		t.Fatalf("Befund: %s", alle)
	}
	if !strings.Contains(alle, "KEIN Bild in 2 s") || !strings.Contains(alle, "Intel UHD 620 · Treiber Mesa 24.2.8 · gpu_compositing=enabled") ||
		!strings.Contains(alle, "GPU:3000") {
		t.Fatalf("GPU/Bild: %s", alle)
	}
	if bild == nil || weissAnteil(bild) < 99 || !strings.Contains(alle, "100 % weiß") {
		t.Fatalf("Bild: %v %s", bild == nil, alle)
	}
}

func TestCdpBefundSeiteBlockiert(t *testing.T) {
	alt := cdpAdresse
	t.Cleanup(func() { cdpAdresse = alt })
	cdpAdresse = cdpPruefServer(t, true)
	texte, _ := cdpBefund(false)
	alle := strings.Join(texte, "\n")
	if !strings.Contains(alle, "KEINE Antwort") || !strings.Contains(alle, "leseQueue") {
		t.Fatalf("Befund: %s", alle)
	}
}

func TestCdpNichtErreichbar(t *testing.T) {
	alt := cdpAdresse
	t.Cleanup(func() { cdpAdresse = alt })
	cdpAdresse = "127.0.0.1:1"
	texte, bild := cdpBefund(true)
	if bild != nil || len(texte) != 1 || !strings.Contains(texte[0], "nicht erreichbar") {
		t.Fatalf("%v", texte)
	}
}

func TestOhneGpuAusHerzschlag(t *testing.T) {
	mitPruefConfig(t)
	gpuMu.Lock()
	gpuGeladen, gpuAus = false, false
	gpuMu.Unlock()
	alt := browserNeuFuerGpu
	neu := make(chan bool, 4)
	browserNeuFuerGpu = func() { neu <- true }
	t.Cleanup(func() { browserNeuFuerGpu = alt; gpuMu.Lock(); gpuGeladen, gpuAus = false, false; gpuMu.Unlock() })
	ja, nein := true, false
	ohneGpuAusHerzschlag(&ja)
	ohneGpuAusHerzschlag(&ja) // gleiche Vorgabe: kein zweiter Neustart
	ohneGpuAusHerzschlag(nil)
	if !ohneGpu() {
		t.Fatal("ohne GPU")
	}
	select {
	case <-neu:
	case <-time.After(2 * time.Second):
		t.Fatal("Browser nicht neu gestartet")
	}
	ohneGpuAusHerzschlag(&nein)
	<-neu
	select {
	case <-neu:
		t.Fatal("zu viele Neustarts")
	case <-time.After(100 * time.Millisecond):
	}
	if ohneGpu() {
		t.Fatal("wieder mit GPU")
	}
}
