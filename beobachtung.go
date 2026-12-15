package main

// Beobachtung + Messpunkte (KAI-Kiosk 0.1.51, Peter + Chef 2026-12-15: „die Ursache finden, nicht nur vorbeugen“ und
// „Wenn wir die Testgeräte immer wieder starten, sehen wir gar nichts mehr.“).
//
// Beobachtung: steht das Gerät in KAI in der Einstellung kiosk_beobachtung, meldet der Herzschlag `beobachtung: true`. Dann
// startet der Browser-Wächter weder den Browser noch das Gerät neu — ein Hänger bleibt stehen. Die Hänger-Diagnose läuft nach
// 3 Min. Stille und danach alle 15 Min. erneut, solange die Seite still ist. Der Stand liegt in <config-dir>/beobachtung, damit
// er nach einem Neustart des Dienstes auch ohne Netz gilt. Ein Neustart, den jemand in KAI ausdrücklich auslöst, bleibt möglich.
//
// Messpunkte: das Lebenszeichen der Seite trägt ab KAI 15.12. in `m` den Zustand der Seite (Speicher, DOM-Knoten, offene
// Abrufe, letzte erfolgreiche Antwort je Abruf, Zeitgeber, IndexedDB-Öffnungen, Seitenalter). Der Dienst hält die letzten
// 60 Minuten und hängt sie an die Hänger-Diagnose. Dazu fragt er beim Hänger die Seite über das Chrome DevTools Protocol
// (Chromium mit --remote-debugging-port=9223, nur 127.0.0.1): antwortet die Seite noch? wo steht ihr Hauptthread (Stapel
// über Debugger.pause)? und — nur an der Anmeldemaske — wie sieht sie aus (Page.captureScreenshot)?

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------------------------
// Beobachtung
// ---------------------------------------------------------------------------------------------

var (
	beobMu      sync.Mutex
	beobGeladen bool
	beobAn      bool
)

func beobachtungPfad() string { return filepath.Join(filepath.Dir(configPath()), "beobachtung") }

// inBeobachtung: steht das Gerät unter Beobachtung (nichts neu starten)? In Prüfungen über beobachtungSetzenIntern.
func inBeobachtung() bool {
	beobMu.Lock()
	defer beobMu.Unlock()
	if !beobGeladen {
		beobGeladen = true
		if b, err := os.ReadFile(beobachtungPfad()); err == nil && strings.TrimSpace(string(b)) == "1" {
			beobAn = true
		}
	}
	return beobAn
}

// beobachtungAusHerzschlag: Vorgabe aus KAI (nil = KAI sagt nichts → Stand bleibt). Wechsel ins Protokoll + Datei.
func beobachtungAusHerzschlag(soll *bool) {
	if soll == nil {
		return
	}
	if inBeobachtung() == *soll {
		return
	}
	beobMu.Lock()
	beobAn = *soll
	beobMu.Unlock()
	inhalt := "0"
	if *soll {
		inhalt = "1"
	}
	_ = os.WriteFile(beobachtungPfad(), []byte(inhalt+"\n"), 0o600)
	if *soll {
		logEvent("warn", "Beobachtung an (Vorgabe aus KAI): der Browser-Wächter startet weder Browser noch Gerät neu; "+
			"Hänger-Diagnose nach 3 Min. Stille und danach alle 15 Min.")
	} else {
		logEvent("info", "Beobachtung aus (Vorgabe aus KAI): der Browser-Wächter startet bei einem Hänger wieder neu")
	}
}

// ---------------------------------------------------------------------------------------------
// Ohne Grafikbeschleunigung (Peter + Chef 15.12.: „1 Kiosk ohne, 2 mit laufen lassen“) — Gegenprobe zur Vermutung, dass
// die ANZEIGE (GPU-Prozess/Compositor/Treiber) stehen bleibt und nicht die Seite. KAI: Einstellung kiosk_ohne_gpu
// (Geräte-IDs) → Herzschlag ohne_gpu → <config-dir>/ohne-gpu; kiosk-browser.sh fragt vor jedem Start /api/target
// (ohne_gpu) und startet Chromium dann mit --disable-gpu --disable-gpu-compositing --disable-gpu-rasterization.
// Ändert sich die Vorgabe, startet der Dienst den Browser EINMAL neu (sonst wirkte sie erst beim nächsten Gerätestart).
// ---------------------------------------------------------------------------------------------

var (
	gpuMu      sync.Mutex
	gpuGeladen bool
	gpuAus     bool
)

func ohneGpuPfad() string { return filepath.Join(filepath.Dir(configPath()), "ohne-gpu") }

func ohneGpu() bool {
	gpuMu.Lock()
	defer gpuMu.Unlock()
	if !gpuGeladen {
		gpuGeladen = true
		if b, err := os.ReadFile(ohneGpuPfad()); err == nil && strings.TrimSpace(string(b)) == "1" {
			gpuAus = true
		}
	}
	return gpuAus
}

// browserNeuFuerGpu: in Prüfungen ersetzt.
var browserNeuFuerGpu = func() {
	if browserLaeuftJetzt() {
		pidMu.Lock()
		selbstBeendet = true
		pidMu.Unlock()
		browserBeenden()
	}
}

func ohneGpuAusHerzschlag(soll *bool) {
	if soll == nil || ohneGpu() == *soll {
		return
	}
	gpuMu.Lock()
	gpuAus = *soll
	gpuMu.Unlock()
	inhalt := "0"
	if *soll {
		inhalt = "1"
	}
	_ = os.WriteFile(ohneGpuPfad(), []byte(inhalt+"\n"), 0o644)
	if *soll {
		logEvent("warn", "Grafikbeschleunigung AUS (Vorgabe aus KAI): Browser wird einmal neu gestartet (--disable-gpu)")
	} else {
		logEvent("info", "Grafikbeschleunigung wieder an (Vorgabe aus KAI): Browser wird einmal neu gestartet")
	}
	go browserNeuFuerGpu()
}

// ---------------------------------------------------------------------------------------------
// Verlauf der Messwerte (letzte 60 Minuten)
// ---------------------------------------------------------------------------------------------

type messPunkt struct {
	T time.Time
	M json.RawMessage
}

const messFenster = 60 * time.Minute

var (
	messMu      sync.Mutex
	messVerlauf []messPunkt
)

func messMerken(jetzt time.Time, m json.RawMessage) {
	if len(m) == 0 || string(m) == "null" {
		return
	}
	messMu.Lock()
	defer messMu.Unlock()
	messVerlauf = append(messVerlauf, messPunkt{T: jetzt, M: append(json.RawMessage(nil), m...)})
	for len(messVerlauf) > 0 && jetzt.Sub(messVerlauf[0].T) > messFenster {
		messVerlauf = messVerlauf[1:]
	}
	if len(messVerlauf) > 90 {
		messVerlauf = messVerlauf[len(messVerlauf)-90:]
	}
}

// messZeile: eine Messung kurz als Text (für die Tabelle im Protokoll).
type messWerte struct {
	Alter    int     `json:"alter"`
	Mem      []int   `json:"mem"`
	Dom      int     `json:"dom"`
	LsKB     int     `json:"ls_kb"`
	Offen    int     `json:"offen"`
	Abrufe   int     `json:"abrufe"`
	AbrufF   int     `json:"abruf_f"`
	Int      int     `json:"int"`
	To       int     `json:"to"`
	Verzug   int     `json:"verzug"`
	VerzugMx int     `json:"verzug_max"`
	Idb      []int   `json:"idb"`
	Lebt     []any   `json:"lebt"`
	Sw       bool    `json:"sw"`
	Vis      string  `json:"vis"`
	Ab       [][]any `json:"ab"`
}

func messZeile(p messPunkt) string {
	var m messWerte
	if json.Unmarshal(p.M, &m) != nil {
		return p.T.Local().Format("15:04") + " (unlesbar)"
	}
	heap := "-"
	if len(m.Mem) >= 1 {
		heap = fmt.Sprintf("%d", m.Mem[0])
	}
	idb := "-"
	if len(m.Idb) >= 3 {
		idb = fmt.Sprintf("%d/%d/%d", m.Idb[0], m.Idb[1], m.Idb[2])
	}
	lebtF := "0"
	if len(m.Lebt) >= 2 {
		lebtF = fmt.Sprint(m.Lebt[1])
	}
	return fmt.Sprintf("%s alt %dm heap %s dom %d offen %d abr %d/%d int %d to %d verz %d idb %s ls %dk lebtF %s",
		p.T.Local().Format("15:04"), m.Alter/60, heap, m.Dom, m.Offen, m.Abrufe, m.AbrufF, m.Int, m.To, m.Verzug, idb, m.LsKB, lebtF)
}

// verlaufTexte: Verlauf der letzten 60 Min. in Stücken ≤ 900 Zeichen (KAI kürzt Protokollzeilen auf 1000 Zeichen).
// Die erste und die letzte Messung vollständig, dazwischen jede 5. Minute — die letzten 10 Minuten jede.
func verlaufTexte() []string {
	messMu.Lock()
	v := append([]messPunkt(nil), messVerlauf...)
	messMu.Unlock()
	if len(v) == 0 {
		return []string{"keine Messwerte (KAI-Seite älter als 15.12. oder kein Lebenszeichen)"}
	}
	var zeilen []string
	for i, p := range v {
		if i == 0 || i >= len(v)-10 || i%5 == 0 {
			zeilen = append(zeilen, messZeile(p))
		}
	}
	var stuecke []string
	akt := ""
	for _, z := range zeilen {
		if len(akt)+len(z)+3 > 900 {
			stuecke = append(stuecke, akt)
			akt = ""
		}
		if akt != "" {
			akt += " | "
		}
		akt += z
	}
	if akt != "" {
		stuecke = append(stuecke, akt)
	}
	// letzte Messung vollständig (Abrufe mit Sekunden seit letzter Antwort)
	letzte := string(v[len(v)-1].M)
	for len(letzte) > 0 {
		n := len(letzte)
		if n > 900 {
			n = 900
		}
		stuecke = append(stuecke, "letzte Messung "+v[len(v)-1].T.Local().Format("15:04:05")+": "+letzte[:n])
		letzte = letzte[n:]
	}
	return stuecke
}

// ---------------------------------------------------------------------------------------------
// Chrome DevTools Protocol (nur 127.0.0.1) — minimaler WebSocket-Client ohne Zusatzpaket
// ---------------------------------------------------------------------------------------------

var cdpAdresse = "127.0.0.1:9223"

type cdpZiel struct {
	Type string `json:"type"`
	URL  string `json:"url"`
	WS   string `json:"webSocketDebuggerUrl"`
}

// cdpSeite: das Ziel der KAI-Seite (erste „page“, deren Adresse nicht chrome-extension:// ist).
func cdpSeite(adresse string) (cdpZiel, error) {
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://" + adresse + "/json/list")
	if err != nil {
		return cdpZiel{}, err
	}
	defer resp.Body.Close()
	var ziele []cdpZiel
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ziele); err != nil {
		return cdpZiel{}, err
	}
	for _, z := range ziele {
		if z.Type == "page" && z.WS != "" && !strings.HasPrefix(z.URL, "chrome") && !strings.HasPrefix(z.URL, "devtools") {
			return z, nil
		}
	}
	return cdpZiel{}, errors.New("keine Seite")
}

type cdpVerbindung struct {
	c  net.Conn
	r  *bufio.Reader
	id int
}

func cdpVerbinden(wsURL string, frist time.Duration) (*cdpVerbindung, error) {
	u, err := url.Parse(wsURL)
	if err != nil {
		return nil, err
	}
	c, err := net.DialTimeout("tcp", u.Host, frist)
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(frist))
	k := make([]byte, 16)
	_, _ = rand.Read(k)
	key := base64.StdEncoding.EncodeToString(k)
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", u.RequestURI(), u.Host, key)
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		c.Close()
		return nil, err
	}
	resp.Body.Close()
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if resp.StatusCode != 101 || resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(h[:]) {
		c.Close()
		return nil, fmt.Errorf("Handshake %d", resp.StatusCode)
	}
	return &cdpVerbindung{c: c, r: r}, nil
}

func (v *cdpVerbindung) close() { v.c.Close() }

func (v *cdpVerbindung) schreiben(daten []byte) error {
	var kopf bytes.Buffer
	kopf.WriteByte(0x81) // FIN + Text
	n := len(daten)
	switch {
	case n < 126:
		kopf.WriteByte(0x80 | byte(n))
	case n < 65536:
		kopf.WriteByte(0x80 | 126)
		_ = binary.Write(&kopf, binary.BigEndian, uint16(n))
	default:
		kopf.WriteByte(0x80 | 127)
		_ = binary.Write(&kopf, binary.BigEndian, uint64(n))
	}
	maske := make([]byte, 4)
	_, _ = rand.Read(maske)
	kopf.Write(maske)
	m := make([]byte, n)
	for i := range daten {
		m[i] = daten[i] ^ maske[i%4]
	}
	_, err := v.c.Write(append(kopf.Bytes(), m...))
	return err
}

// lesen: nächste Text-Nachricht (Fortsetzungsrahmen werden zusammengesetzt, Steuerrahmen übergangen).
func (v *cdpVerbindung) lesen() ([]byte, error) {
	var nachricht []byte
	for {
		var k [2]byte
		if _, err := io.ReadFull(v.r, k[:]); err != nil {
			return nil, err
		}
		fin, op := k[0]&0x80 != 0, k[0]&0x0f
		n := uint64(k[1] & 0x7f)
		if n == 126 {
			var l uint16
			if err := binary.Read(v.r, binary.BigEndian, &l); err != nil {
				return nil, err
			}
			n = uint64(l)
		} else if n == 127 {
			if err := binary.Read(v.r, binary.BigEndian, &n); err != nil {
				return nil, err
			}
		}
		var maske []byte
		if k[1]&0x80 != 0 {
			maske = make([]byte, 4)
			if _, err := io.ReadFull(v.r, maske); err != nil {
				return nil, err
			}
		}
		if n > 64<<20 {
			return nil, errors.New("Nachricht zu groß")
		}
		teil := make([]byte, n)
		if _, err := io.ReadFull(v.r, teil); err != nil {
			return nil, err
		}
		if maske != nil {
			for i := range teil {
				teil[i] ^= maske[i%4]
			}
		}
		if op >= 0x8 { // Steuerrahmen (close/ping/pong)
			if op == 0x8 {
				return nil, io.EOF
			}
			continue
		}
		nachricht = append(nachricht, teil...)
		if fin {
			return nachricht, nil
		}
	}
}

type cdpAntwort struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Params json.RawMessage `json:"params"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// rufen: Befehl senden und auf seine Antwort warten (Ereignisse dazwischen gehen an ereignis, falls gesetzt).
func (v *cdpVerbindung) rufen(methode string, params any, frist time.Duration, ereignis func(cdpAntwort)) (json.RawMessage, error) {
	v.id++
	id := v.id
	b, _ := json.Marshal(map[string]any{"id": id, "method": methode, "params": params})
	_ = v.c.SetDeadline(time.Now().Add(frist))
	if err := v.schreiben(b); err != nil {
		return nil, err
	}
	for {
		roh, err := v.lesen()
		if err != nil {
			return nil, err
		}
		var a cdpAntwort
		if json.Unmarshal(roh, &a) != nil {
			continue
		}
		if a.ID == id {
			if a.Error != nil {
				return nil, errors.New(a.Error.Message)
			}
			return a.Result, nil
		}
		if a.Method != "" && ereignis != nil {
			ereignis(a)
		}
	}
}

// warten: auf ein bestimmtes Ereignis warten.
func (v *cdpVerbindung) warten(methode string, frist time.Duration) (json.RawMessage, error) {
	_ = v.c.SetDeadline(time.Now().Add(frist))
	for {
		roh, err := v.lesen()
		if err != nil {
			return nil, err
		}
		var a cdpAntwort
		if json.Unmarshal(roh, &a) == nil && a.Method == methode {
			return a.Params, nil
		}
	}
}

// seitenZustandJS: was die Seite über sich sagt (läuft im Hauptthread der Seite — antwortet er nicht, kommt nichts).
const seitenZustandJS = `JSON.stringify({t: Date.now(), url: location.pathname + location.hash, rs: document.readyState,
 vis: document.visibilityState, dom: document.getElementsByTagName('*').length,
 heap: (performance.memory ? Math.round(performance.memory.usedJSHeapSize / 1048576) : null),
 login: !!document.querySelector('input[type=password]'), body: (document.body ? document.body.innerText.length : -1)})`

// rafJS: kommt innerhalb von 2 s ein Bild (requestAnimationFrame)? Ergebnis „Bild nach N ms“ bzw. „KEIN Bild in 2 s“.
const rafJS = `new Promise(function (ok) { var t0 = performance.now(); var fertig = false;
 requestAnimationFrame(function () { if (!fertig) { fertig = true; ok('Bild nach ' + Math.round(performance.now() - t0) + ' ms') } });
 setTimeout(function () { if (!fertig) { fertig = true; ok('KEIN Bild in 2 s (Anzeige/Compositor steht oder Seite verdeckt)') } }, 2000) })`

// cdpSystemInfo: GPU (Gerät, Treiber, Zustand der Funktionen) und Prozesse mit CPU-Zeit — über den Browser-Endpunkt.
func cdpSystemInfo(adresse string) []string {
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://" + adresse + "/json/version")
	if err != nil {
		return []string{"CDP SystemInfo: " + err.Error()}
	}
	var ver struct {
		Browser string `json:"Browser"`
		WS      string `json:"webSocketDebuggerUrl"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&ver)
	resp.Body.Close()
	if ver.WS == "" {
		return []string{"CDP SystemInfo: kein Browser-Endpunkt"}
	}
	v, err := cdpVerbinden(ver.WS, 5*time.Second)
	if err != nil {
		return []string{"CDP SystemInfo: " + err.Error()}
	}
	defer v.close()
	out := []string{}
	if res, err := v.rufen("SystemInfo.getInfo", map[string]any{}, 8*time.Second, nil); err != nil {
		out = append(out, "CDP GPU: keine Antwort ("+err.Error()+") — GPU-Prozess antwortet nicht?")
	} else {
		out = append(out, "CDP GPU ("+ver.Browser+"): "+gpuText(res))
	}
	if res, err := v.rufen("SystemInfo.getProcessInfo", map[string]any{}, 8*time.Second, nil); err != nil {
		out = append(out, "CDP Prozesse: keine Antwort ("+err.Error()+")")
	} else {
		out = append(out, "CDP Prozesse (CPU-Sekunden): "+prozessText(res))
	}
	return out
}

// gpuText: Gerät, Treiber und Funktionszustand aus SystemInfo.getInfo. (rein, testbar)
func gpuText(res json.RawMessage) string {
	var d struct {
		Gpu struct {
			Devices []struct {
				Vendor  string `json:"vendorString"`
				Device  string `json:"deviceString"`
				Driver  string `json:"driverVendor"`
				Version string `json:"driverVersion"`
			} `json:"devices"`
			Feature map[string]string `json:"featureStatus"`
		} `json:"gpu"`
	}
	if json.Unmarshal(res, &d) != nil {
		return "unlesbar"
	}
	var t []string
	for _, g := range d.Gpu.Devices {
		t = append(t, strings.TrimSpace(fmt.Sprintf("%s %s · Treiber %s %s", g.Vendor, g.Device, g.Driver, g.Version)))
	}
	var f []string
	for _, k := range []string{"gpu_compositing", "rasterization", "webgl", "video_decode", "vulkan"} {
		if v, ok := d.Gpu.Feature[k]; ok {
			f = append(f, k+"="+v)
		}
	}
	return kuerzen(strings.Join(t, " | ")+" · "+strings.Join(f, ", "), 900)
}

// prozessText: Art:CPU-Sekunden je Chromium-Prozess. (rein, testbar)
func prozessText(res json.RawMessage) string {
	var d struct {
		ProcessInfo []struct {
			Type    string  `json:"type"`
			ID      int     `json:"id"`
			CPUTime float64 `json:"cpuTime"`
		} `json:"processInfo"`
	}
	if json.Unmarshal(res, &d) != nil {
		return "unlesbar"
	}
	var t []string
	for _, p := range d.ProcessInfo {
		t = append(t, fmt.Sprintf("%s:%.0f", p.Type, p.CPUTime))
	}
	return kuerzen(strings.Join(t, " "), 900)
}

// cdpBefund: Seite über das DevTools-Protokoll befragen. foto = Bildschirmfoto der Seite holen (nur an der Anmeldemaske).
var cdpBefund = func(foto bool) (texte []string, bild []byte) {
	ziel, err := cdpSeite(cdpAdresse)
	if err != nil {
		return []string{"CDP: nicht erreichbar (" + err.Error() + ") — Chromium ohne --remote-debugging-port=9223?"}, nil
	}
	v, err := cdpVerbinden(ziel.WS, 5*time.Second)
	if err != nil {
		return []string{"CDP: Verbindung zur Seite scheitert (" + err.Error() + ")"}, nil
	}
	defer v.close()
	texte = append(texte, "CDP: Seite "+kuerzen(ziel.URL, 120))
	t0 := time.Now()
	res, err := v.rufen("Runtime.evaluate", map[string]any{"expression": seitenZustandJS, "returnByValue": true, "timeout": 4000}, 6*time.Second, nil)
	if err != nil {
		texte = append(texte, fmt.Sprintf("CDP Runtime.evaluate: KEINE Antwort nach %d ms (%v) — Hauptthread der Seite blockiert", time.Since(t0).Milliseconds(), err))
		// Verbindung ist nach Zeitüberschreitung unbrauchbar: neu verbinden für den Stapel
		v.close()
		if v, err = cdpVerbinden(ziel.WS, 5*time.Second); err != nil {
			return texte, nil
		}
	} else {
		var r struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		_ = json.Unmarshal(res, &r)
		texte = append(texte, fmt.Sprintf("CDP Runtime.evaluate: Antwort in %d ms: %s", time.Since(t0).Milliseconds(), kuerzen(r.Result.Value, 600)))
	}
	// Malt die Seite noch? requestAnimationFrame kommt nur, wenn Bilder erzeugt werden (Anzeige/Compositor lebt)
	if res, err := v.rufen("Runtime.evaluate", map[string]any{"expression": rafJS, "awaitPromise": true, "returnByValue": true, "timeout": 4000}, 6*time.Second, nil); err != nil {
		texte = append(texte, "CDP requestAnimationFrame: keine Antwort ("+err.Error()+")")
		v.close()
		if v, err = cdpVerbinden(ziel.WS, 5*time.Second); err != nil {
			return texte, nil
		}
	} else {
		var r struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		_ = json.Unmarshal(res, &r)
		texte = append(texte, "CDP requestAnimationFrame: "+r.Result.Value)
	}
	texte = append(texte, cdpStapel(v))
	texte = append(texte, cdpSystemInfo(cdpAdresse)...)
	if foto {
		if res, err := v.rufen("Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 60}, 10*time.Second, nil); err != nil {
			texte = append(texte, "CDP Bildschirmfoto: "+err.Error())
		} else {
			var r struct {
				Data string `json:"data"`
			}
			if json.Unmarshal(res, &r) == nil {
				bild, _ = base64.StdEncoding.DecodeString(r.Data)
			}
			if bild != nil {
				texte = append(texte, fmt.Sprintf("CDP Bildschirmfoto der Seite: %d KB, %d %% weiß", len(bild)/1024, weissAnteil(bild)))
			}
		}
	}
	return texte, bild
}

// cdpStapel: Hauptthread anhalten (Debugger.pause) und den Stapel lesen, danach weiterlaufen lassen.
func cdpStapel(v *cdpVerbindung) string {
	if _, err := v.rufen("Debugger.enable", map[string]any{}, 8*time.Second, nil); err != nil {
		return "CDP Stapel: Debugger.enable ohne Antwort (" + err.Error() + ")"
	}
	defer v.rufen("Debugger.disable", map[string]any{}, 3*time.Second, nil)
	var p json.RawMessage
	if _, err := v.rufen("Debugger.pause", map[string]any{}, 5*time.Second, func(a cdpAntwort) {
		if a.Method == "Debugger.paused" {
			p = a.Params
		}
	}); err != nil {
		return "CDP Stapel: Debugger.pause ohne Antwort (" + err.Error() + ")"
	}
	if p == nil {
		var err error
		if p, err = v.warten("Debugger.paused", 6*time.Second); err != nil {
			return "CDP Stapel: Seite hält nicht an (" + err.Error() + ") — Hauptthread steckt außerhalb von JavaScript?"
		}
	}
	defer v.rufen("Debugger.resume", map[string]any{}, 3*time.Second, nil)
	return "CDP Stapel: " + stapelText(p)
}

// stapelText: die obersten Rahmen aus Debugger.paused. (rein, testbar)
func stapelText(p json.RawMessage) string {
	var d struct {
		Reason     string `json:"reason"`
		CallFrames []struct {
			FunctionName string `json:"functionName"`
			URL          string `json:"url"`
			Location     struct {
				Line int `json:"lineNumber"`
				Col  int `json:"columnNumber"`
			} `json:"location"`
		} `json:"callFrames"`
	}
	if json.Unmarshal(p, &d) != nil {
		return "unlesbar"
	}
	if len(d.CallFrames) == 0 {
		return "angehalten ohne Rahmen (" + d.Reason + ")"
	}
	var t []string
	for i, f := range d.CallFrames {
		if i >= 12 {
			t = append(t, fmt.Sprintf("… +%d", len(d.CallFrames)-i))
			break
		}
		name := f.FunctionName
		if name == "" {
			name = "(anonym)"
		}
		datei := f.URL
		if i := strings.LastIndex(datei, "/"); i >= 0 {
			datei = datei[i+1:]
		}
		t = append(t, fmt.Sprintf("%s %s:%d:%d", name, datei, f.Location.Line+1, f.Location.Col+1))
	}
	return strings.Join(t, " ← ")
}

func kuerzen(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// weissAnteil: Anteil fast weißer Pixel (Stichprobe jedes 4. Pixel) in Prozent; -1 = unlesbar.
func weissAnteil(bild []byte) int {
	img, _, err := image.Decode(bytes.NewReader(bild))
	if err != nil {
		return -1
	}
	b := img.Bounds()
	weiss, alle := 0, 0
	for y := b.Min.Y; y < b.Max.Y; y += 4 {
		for x := b.Min.X; x < b.Max.X; x += 4 {
			r, g, bl, _ := img.At(x, y).RGBA()
			alle++
			if r > 0xf800 && g > 0xf800 && bl > 0xf800 {
				weiss++
			}
		}
	}
	if alle == 0 {
		return -1
	}
	return weiss * 100 / alle
}

// ---------------------------------------------------------------------------------------------
// Kontrollfoto bei lebender Seite: taugt der X-Bildschirmabgriff überhaupt? (Die Fotos der Hänger 13./14.12. waren
// vollständig weiß — ohne Vergleich mit einer lebenden Seite ist das kein Befund.) Einmal je Browser-Start, nur an der
// Anmeldemaske, nur als Zahl im Protokoll (kein Bild an KAI).
// ---------------------------------------------------------------------------------------------

var (
	kontrolleMu  sync.Mutex
	kontrollePid int
)

func kontrollfotoFaellig(pid int) bool {
	kontrolleMu.Lock()
	defer kontrolleMu.Unlock()
	if pid == 0 || pid == kontrollePid {
		return false
	}
	kontrollePid = pid
	return true
}

var kontrollfotoStarten = func() {
	go func() {
		x := "X-Abgriff: "
		if jpg, grund := bildschirmfoto(); jpg == nil {
			x += "nicht möglich (" + grund + ")"
		} else {
			x += fmt.Sprintf("%d %% weiß", weissAnteil(jpg))
		}
		c := "CDP: "
		if t, bild := cdpBefund(true); bild != nil {
			c += fmt.Sprintf("%d %% weiß", weissAnteil(bild))
		} else if len(t) > 0 {
			c += t[len(t)-1]
		}
		logEvent("info", "Kontrollfoto bei lebender Seite (Anmeldemaske): "+x+" · "+c)
		for _, t := range cdpSystemInfo(cdpAdresse) { // GPU und Treiber, solange alles läuft (Vergleich zum Hänger)
			logEvent("info", "Bei lebender Seite: "+t)
		}
	}()
}
