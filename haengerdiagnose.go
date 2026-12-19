package main

// Diagnose beim Hänger der KAI-Seite (KAI-Kiosk 0.1.48, Peter 2026-12-12: „Es nützt ja nichts, dass wir einfach neu starten.
// Die Frage ist, warum kommt es überhaupt dazu?“). Befund vorher: bei den Hängern 11.12. 00:04 und 12.12. 14:48 standen alle
// drei Büro-Kiosks Friedrichshafen gleichzeitig, der Server lief normal, und statt 11 liefen nur 10 Chromium-Prozesse.
// Jetzt hält der Dienst fest, WELCHE Art Prozess fehlt, ob Netz und KAI in dem Moment erreichbar sind, was Chromium selbst
// protokolliert hat, und — nur an der Anmeldemaske — ein Bildschirmfoto. Nichts davon verzögert den Browser-Neustart.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// prozessArt ordnet eine Chromium-Befehlszeile (Teile wie in /proc/<pid>/cmdline) einer kurzen Art zu.
func prozessArt(teile []string) string {
	typ, sub := "", ""
	for _, t := range teile {
		if strings.HasPrefix(t, "--type=") {
			typ = strings.TrimPrefix(t, "--type=")
		} else if strings.HasPrefix(t, "--utility-sub-type=") {
			sub = strings.TrimPrefix(t, "--utility-sub-type=")
		}
	}
	switch typ {
	case "":
		return "browser"
	case "renderer":
		for _, t := range teile {
			if t == "--extension-process" {
				return "erweiterung"
			}
		}
		return "seite"
	case "gpu-process":
		return "grafik"
	case "zygote":
		return "zygote"
	case "crashpad-handler":
		return "crashpad"
	case "utility":
		switch {
		case strings.Contains(sub, "NetworkService"):
			return "netz"
		case strings.Contains(sub, "StorageService"):
			return "speicher"
		case strings.Contains(sub, "Audio"):
			return "audio"
		case sub != "":
			return "hilfe:" + sub
		}
		return "hilfe"
	}
	return typ
}

// befehlsTeile: /proc/<pid>/cmdline in Teile. Chromium überschreibt bei seinen Hilfsprozessen die Befehlszeile (setproctitle):
// dann steht alles in EINEM, mit Leerzeichen getrennten Teil — deshalb zusätzlich an Leerzeichen trennen.
func befehlsTeile(b []byte) []string {
	var teile []string
	for _, t := range strings.Split(strings.TrimRight(string(b), "\x00"), "\x00") {
		teile = append(teile, strings.Fields(t)...)
	}
	return teile
}

// prozessArten zählt die Chromium-Prozesse (Programmname beginnt mit „chrom“, wie chromiumSpeicher) je Art — nur die des
// Kiosk-Profils, sofern das Profil in der Befehlszeile steht (Hilfsprozesse tragen es nicht immer). In Prüfungen mit eigenem /proc.
func prozessArten(proc string) map[string]int {
	arten := map[string]int{}
	eintraege, _ := filepath.Glob(filepath.Join(proc, "[0-9]*", "comm"))
	for _, c := range eintraege {
		name, err := os.ReadFile(c)
		if err != nil || !strings.HasPrefix(strings.TrimSpace(string(name)), "chrom") {
			continue
		}
		b, _ := os.ReadFile(filepath.Join(filepath.Dir(c), "cmdline"))
		teile := befehlsTeile(b)
		if len(teile) == 0 {
			continue
		}
		profil := ""
		for _, t := range teile {
			if strings.HasPrefix(t, "--user-data-dir=") {
				profil = t
			}
		}
		if profil != "" && !strings.Contains(profil, "kai-kiosk-chromium") {
			continue // anderer Chromium (nicht der Kiosk)
		}
		arten[prozessArt(teile)]++
	}
	return arten
}

func artenText(a map[string]int) string {
	if len(a) == 0 {
		return "keine"
	}
	keys := make([]string, 0, len(a))
	for k := range a {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	teile := make([]string, 0, len(keys))
	for _, k := range keys {
		teile = append(teile, fmt.Sprintf("%s %d", k, a[k]))
	}
	return strings.Join(teile, ", ")
}

// artenUnterschied: was im Hänger fehlt bzw. dazugekommen ist, gegenüber dem letzten Stand, als die Seite noch lebte.
func artenUnterschied(vorher, jetzt map[string]int) string {
	var weg, neu []string
	keys := map[string]bool{}
	for k := range vorher {
		keys[k] = true
	}
	for k := range jetzt {
		keys[k] = true
	}
	ks := make([]string, 0, len(keys))
	for k := range keys {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	for _, k := range ks {
		d := jetzt[k] - vorher[k]
		if d < 0 {
			weg = append(weg, fmt.Sprintf("%s %d", k, -d))
		} else if d > 0 {
			neu = append(neu, fmt.Sprintf("%s %d", k, d))
		}
	}
	if len(weg) == 0 && len(neu) == 0 {
		return "gleich wie vorher"
	}
	s := ""
	if len(weg) > 0 {
		s = "fehlt: " + strings.Join(weg, ", ")
	}
	if len(neu) > 0 {
		if s != "" {
			s += "; "
		}
		s += "neu: " + strings.Join(neu, ", ")
	}
	return s
}

// Letzter Stand der Prozessarten, solange die Seite lebte (jede Minute fortgeschrieben).
var (
	artenMu      sync.Mutex
	artenLebend  map[string]int
	artenLebendT time.Time
)

var leseArten = func() map[string]int { return prozessArten("/proc") }

func artenMerken(jetzt time.Time) {
	a := leseArten()
	artenMu.Lock()
	artenLebend, artenLebendT = a, jetzt
	artenMu.Unlock()
}

// artenBefund: Zeile für das Protokoll beim Hänger.
func artenBefund() string {
	jetzt := leseArten()
	artenMu.Lock()
	vorher, t := artenLebend, artenLebendT
	artenMu.Unlock()
	s := "Chromium-Prozesse jetzt: " + artenText(jetzt)
	if vorher != nil {
		s += fmt.Sprintf(" · zuletzt lebend (%s): %s · %s", t.Local().Format("15:04"), artenText(vorher), artenUnterschied(vorher, jetzt))
	}
	return s
}

// ---------------------------------------------------------------------------------------------
// Netz in dem Moment
// ---------------------------------------------------------------------------------------------

// standardGateway aus /proc/net/route (Zieladresse 00000000), "" = keins.
func standardGateway(inhalt string) string {
	for _, z := range strings.Split(inhalt, "\n")[1:] {
		f := strings.Fields(z)
		if len(f) < 3 || f[1] != "00000000" {
			continue
		}
		var g uint32
		if _, err := fmt.Sscanf(f[2], "%X", &g); err != nil || g == 0 {
			continue
		}
		return fmt.Sprintf("%d.%d.%d.%d", byte(g), byte(g>>8), byte(g>>16), byte(g>>24))
	}
	return ""
}

func dauerMs(t0 time.Time) string { return fmt.Sprintf("%d ms", time.Since(t0).Milliseconds()) }

// netzBefund prüft Gateway, Namensauflösung und KAI (/api/ping), je mit kurzer Frist.
var netzBefund = func(kaiURL string) string {
	var teile []string
	b, _ := os.ReadFile("/proc/net/route")
	if gw := standardGateway(string(b)); gw == "" {
		teile = append(teile, "Router: kein Standard-Gateway")
	} else {
		t0 := time.Now()
		ok := false
		for _, port := range []string{"80", "443", "53"} {
			c, err := net.DialTimeout("tcp", net.JoinHostPort(gw, port), 2*time.Second)
			if err == nil {
				c.Close()
				ok = true
				break
			}
			if strings.Contains(err.Error(), "refused") { // abgewiesen = erreichbar
				ok = true
				break
			}
		}
		teile = append(teile, fmt.Sprintf("Router %s: %s (%s)", gw, map[bool]string{true: "erreichbar", false: "NICHT erreichbar"}[ok], dauerMs(t0)))
	}
	u, err := url.Parse(strings.TrimSpace(kaiURL))
	if err != nil || u.Host == "" {
		return strings.Join(append(teile, "KAI-Adresse unbekannt"), " · ")
	}
	t0 := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	addrs, err := net.DefaultResolver.LookupHost(ctx, u.Hostname())
	cancel()
	if err != nil {
		teile = append(teile, fmt.Sprintf("DNS %s: FEHLER %v (%s)", u.Hostname(), err, dauerMs(t0)))
	} else {
		teile = append(teile, fmt.Sprintf("DNS %s: %s (%s)", u.Hostname(), strings.Join(addrs, ", "), dauerMs(t0)))
	}
	t0 = time.Now()
	ping := strings.TrimRight(u.Scheme+"://"+u.Host+strings.TrimSuffix(u.Path, "/"), "/") + "/api/ping"
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(ping)
	if err != nil {
		teile = append(teile, fmt.Sprintf("KAI /api/ping: FEHLER %v (%s)", err, dauerMs(t0)))
	} else {
		resp.Body.Close()
		teile = append(teile, fmt.Sprintf("KAI /api/ping: %d (%s)", resp.StatusCode, dauerMs(t0)))
	}
	return strings.Join(teile, " · ")
}

// ---------------------------------------------------------------------------------------------
// Chromium-Protokoll (kiosk-browser.sh leitet ab 0.1.48 stderr nach <home>/.config/kai-kiosk-chromium.log)
// ---------------------------------------------------------------------------------------------

// chromiumLogPfad: neben dem Profil des laufenden Browsers (user-data-dir aus dessen Befehlszeile), sonst übliche Orte.
func chromiumLogPfad(proc string) string {
	eintraege, _ := filepath.Glob(filepath.Join(proc, "[0-9]*", "cmdline"))
	for _, c := range eintraege {
		b, err := os.ReadFile(c)
		if err != nil {
			continue
		}
		for _, t := range befehlsTeile(b) {
			if strings.HasPrefix(t, "--user-data-dir=") && strings.Contains(t, "kai-kiosk-chromium") {
				return strings.TrimPrefix(t, "--user-data-dir=") + ".log"
			}
		}
	}
	for _, p := range []string{"/home/kiosk/.config/kai-kiosk-chromium.log", "/home/pi/.config/kai-kiosk-chromium.log"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// logAuszug: die letzten Warn-/Fehlerzeilen (höchstens n Zeilen, höchstens max Zeichen).
// Ab 0.1.51 nur die Zeilen seit dem letzten Start des Browsers (Marke „=== Chromium-Start“ aus kiosk-browser.sh): vorher
// stand im Auszug jedes Mal der Anfang des Tages, und KAI kürzt Protokollzeilen auf 1000 Zeichen — die Zeilen kurz vor dem
// Hänger kamen nie an (Diagnosen 13./14.12. enden mitten in einer Zeile vom Nachmittag).
func logAuszug(inhalt string, n, max int) string {
	if i := strings.LastIndex(inhalt, "=== Chromium-Start"); i >= 0 {
		inhalt = inhalt[i:]
	}
	var treffer []string
	for _, z := range strings.Split(inhalt, "\n") {
		l := strings.ToLower(z)
		if strings.HasPrefix(z, "=== Chromium-Start") || strings.Contains(z, ":ERROR:") || strings.Contains(z, ":FATAL:") || strings.Contains(z, ":WARNING:") ||
			strings.Contains(l, "crash") || strings.Contains(l, "gpu") || strings.Contains(l, "network service") || strings.Contains(l, "killed") {
			treffer = append(treffer, strings.TrimSpace(z))
		}
	}
	if len(treffer) > n {
		treffer = treffer[len(treffer)-n:]
	}
	s := strings.Join(treffer, "\n")
	if len(s) > max {
		s = "…" + s[len(s)-max:]
	}
	return s
}

func chromiumLogBefund() string {
	p := chromiumLogPfad("/proc")
	if p == "" {
		return "Chromium-Protokoll: keines gefunden"
	}
	f, err := os.Open(p)
	if err != nil {
		return "Chromium-Protokoll: " + err.Error()
	}
	defer f.Close()
	st, _ := f.Stat()
	ab := int64(0)
	if st != nil && st.Size() > 256*1024 {
		ab = st.Size() - 256*1024
	}
	buf := make([]byte, 256*1024)
	n, _ := f.ReadAt(buf, ab)
	a := logAuszug(string(buf[:n]), 30, 900)
	if a == "" {
		return "Chromium-Protokoll: keine Warnungen oder Fehler"
	}
	return "Chromium-Protokoll (Auszug):\n" + a
}

// ---------------------------------------------------------------------------------------------
// Bildschirmfoto — NUR an der Anmeldemaske (letztes Lebenszeichen: niemand angemeldet), sonst nie
// ---------------------------------------------------------------------------------------------

// xUmgebung: DISPLAY und XAUTHORITY aus der Umgebung des laufenden Chromium (der läuft in der Desktop-Sitzung), sonst :0.
func xUmgebung(proc string) []string {
	env := []string{"DISPLAY=:0"}
	eintraege, _ := filepath.Glob(filepath.Join(proc, "[0-9]*", "cmdline"))
	for _, c := range eintraege {
		b, _ := os.ReadFile(c)
		if !bytes.Contains(b, []byte("kai-kiosk-chromium")) {
			continue
		}
		e, err := os.ReadFile(filepath.Join(filepath.Dir(c), "environ"))
		if err != nil {
			continue
		}
		var gefunden []string
		for _, v := range strings.Split(string(e), "\x00") {
			if strings.HasPrefix(v, "DISPLAY=") || strings.HasPrefix(v, "XAUTHORITY=") {
				gefunden = append(gefunden, v)
			}
		}
		if len(gefunden) > 0 {
			return gefunden
		}
	}
	for _, xa := range []string{"/var/run/lightdm/root/:0", "/home/kiosk/.Xauthority", "/home/pi/.Xauthority"} {
		if _, err := os.Stat(xa); err == nil {
			return append(env, "XAUTHORITY="+xa)
		}
	}
	return env
}

// xGrab liest den Bildschirm über libX11 (XGetImage) mit python3/ctypes — beides ist am Kiosk vorhanden (Chromium braucht
// libX11, kiosk-browser.sh nutzt python3), kein Zusatzprogramm nötig. Ausgabe: "B H\n" und danach B*H*4 Bytes (BGRX).
const xGrab = `
import ctypes, ctypes.util, sys
x = ctypes.cdll.LoadLibrary(ctypes.util.find_library("X11") or "libX11.so.6")
x.XOpenDisplay.restype = ctypes.c_void_p
x.XDefaultRootWindow.restype = ctypes.c_ulong
x.XDefaultRootWindow.argtypes = [ctypes.c_void_p]
x.XGetImage.restype = ctypes.c_void_p
x.XGetImage.argtypes = [ctypes.c_void_p, ctypes.c_ulong, ctypes.c_int, ctypes.c_int, ctypes.c_uint, ctypes.c_uint, ctypes.c_ulong, ctypes.c_int]
class A(ctypes.Structure):
    _fields_ = [("x", ctypes.c_int), ("y", ctypes.c_int), ("width", ctypes.c_int), ("height", ctypes.c_int)] + [("r%d" % i, ctypes.c_long) for i in range(30)]
d = x.XOpenDisplay(None)
if not d:
    sys.exit(3)
root = x.XDefaultRootWindow(d)
a = A()
x.XGetWindowAttributes(ctypes.c_void_p(d), ctypes.c_ulong(root), ctypes.byref(a))
w, h = a.width, a.height
img = x.XGetImage(d, root, 0, 0, w, h, 0xFFFFFFFF, 2)
if not img:
    sys.exit(4)
class XI(ctypes.Structure):
    _fields_ = [("width", ctypes.c_int), ("height", ctypes.c_int), ("xoffset", ctypes.c_int), ("format", ctypes.c_int),
                ("data", ctypes.c_void_p), ("byte_order", ctypes.c_int), ("bitmap_unit", ctypes.c_int), ("bitmap_bit_order", ctypes.c_int),
                ("bitmap_pad", ctypes.c_int), ("depth", ctypes.c_int), ("bytes_per_line", ctypes.c_int), ("bits_per_pixel", ctypes.c_int)]
xi = ctypes.cast(img, ctypes.POINTER(XI)).contents
if xi.bits_per_pixel != 32:
    sys.exit(5)
bpl = xi.bytes_per_line
raw = ctypes.string_at(xi.data, bpl * h)
out = sys.stdout.buffer
out.write(("%d %d\n" % (w, h)).encode())
for y in range(h):
    out.write(raw[y * bpl: y * bpl + w * 4])
out.flush()
`

// rohZuJpeg: BGRX-Zeilen (aus xGrab) → JPEG, verkleinert auf höchstens maxB Pixel Breite (jedes n-te Pixel).
func rohZuJpeg(raw []byte, maxB int) ([]byte, error) {
	nl := bytes.IndexByte(raw, '\n')
	if nl < 0 {
		return nil, fmt.Errorf("kein Kopf")
	}
	var w, h int
	if _, err := fmt.Sscanf(string(raw[:nl]), "%d %d", &w, &h); err != nil || w <= 0 || h <= 0 {
		return nil, fmt.Errorf("Kopf unlesbar")
	}
	px := raw[nl+1:]
	if len(px) < w*h*4 {
		return nil, fmt.Errorf("zu wenige Daten (%d von %d)", len(px), w*h*4)
	}
	schritt := 1
	for w/schritt > maxB {
		schritt++
	}
	bw, bh := w/schritt, h/schritt
	bild := image.NewRGBA(image.Rect(0, 0, bw, bh))
	for y := 0; y < bh; y++ {
		for x := 0; x < bw; x++ {
			o := ((y*schritt)*w + x*schritt) * 4
			i := (y*bw + x) * 4
			bild.Pix[i], bild.Pix[i+1], bild.Pix[i+2], bild.Pix[i+3] = px[o+2], px[o+1], px[o], 255
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, bild, &jpeg.Options{Quality: 70}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// bildschirmfoto: JPEG des Bildschirms, höchstens 960 px breit; nil + Grund, wenn es nicht geht.
var bildschirmfoto = func() ([]byte, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-c", xGrab)
	cmd.Env = append(os.Environ(), xUmgebung("/proc")...)
	var fehler bytes.Buffer
	cmd.Stderr = &fehler
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Sprintf("python3/libX11: %v %s", err, strings.TrimSpace(fehler.String()))
	}
	jpg, err := rohZuJpeg(out, 960)
	if err != nil {
		return nil, "Bild: " + err.Error()
	}
	return jpg, ""
}

func (a *App) bildschirmfotoSenden(jpg []byte, anlass string) error {
	cfg := a.getCfg()
	base := strings.TrimRight(strings.TrimSpace(cfg.KaiURL), "/")
	token := strings.TrimSpace(cfg.DeviceToken)
	if base == "" || token == "" {
		return fmt.Errorf("nicht gekoppelt")
	}
	body, _ := json.Marshal(map[string]string{"anlass": anlass, "bild": base64.StdEncoding.EncodeToString(jpg)})
	req, err := http.NewRequest("POST", base+"/api/edge/bildschirmfoto", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Edge-Token", token)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("KAI antwortet %d", resp.StatusCode)
	}
	return nil
}

// haengerDiagnose: alles zusammen, im Hintergrund (blockiert den Wächter nicht). angemeldet = laut letztem Lebenszeichen.
func (a *App) haengerDiagnose(angemeldet bool) {
	logEvent("warn", "Hänger-Diagnose: "+artenBefund())
	logEvent("warn", "Hänger-Diagnose Netz: "+netzBefund(a.getCfg().KaiURL))
	logEvent("warn", "Hänger-Diagnose "+chromiumLogBefund())
	// 0.1.52: Threads der Seite, des GPU- und des Browser-Hauptprozesses (Zustand, wchan, Systemaufruf, Kernel-Stapel)
	for i, t := range threadBefund("/proc") {
		logEvent("warn", fmt.Sprintf("Hänger-Diagnose Threads %d: %s", i+1, t))
	}
	if seiten := chromiumPids("/proc")["seite"]; len(seiten) > 0 {
		if st := rendererStapel(seiten[0]); st != "" {
			for i, t := range stueckeln(st, 900) {
				logEvent("warn", fmt.Sprintf("Hänger-Diagnose Stapel Seite %d: %s", i+1, t))
			}
		}
	}
	// 0.1.51: Verlauf der Seite (letzte 60 Min.) und die Seite selbst über das DevTools-Protokoll befragen
	for i, t := range verlaufTexte() {
		logEvent("warn", fmt.Sprintf("Hänger-Diagnose Verlauf %d: %s", i+1, t))
	}
	cdpTexte, cdpBild := cdpBefund(!angemeldet)
	for _, t := range cdpTexte {
		logEvent("warn", "Hänger-Diagnose "+kuerzen(t, 950))
	}
	if cdpBild != nil {
		if err := a.bildschirmfotoSenden(cdpBild, "Seite meldet sich nicht (Bild der Seite über CDP)"); err != nil {
			logEvent("info", "Hänger-Diagnose: CDP-Bild nicht gesendet ("+err.Error()+")")
		}
	}
	if angemeldet {
		logEvent("info", "Hänger-Diagnose: kein Bildschirmfoto — es war jemand angemeldet")
		return
	}
	jpg, grund := bildschirmfoto()
	if jpg == nil {
		logEvent("info", "Hänger-Diagnose: kein Bildschirmfoto ("+grund+")")
		return
	}
	if err := a.bildschirmfotoSenden(jpg, "Seite meldet sich nicht"); err != nil {
		logEvent("info", "Hänger-Diagnose: Bildschirmfoto nicht gesendet ("+err.Error()+")")
		return
	}
	logEvent("warn", "Hänger-Diagnose: Bildschirmfoto an KAI gesendet (Monitoring → Kiosk)")
}

// ---------------------------------------------------------------------------------------------
// Threads der Chromium-Prozesse (ab 0.1.52; Peter 2026-12-19): woran hängt die Seite? Je Thread Name, Zustand, Kernel-Wartestelle
// (wchan), Systemaufruf und — der Dienst läuft als root — der Kernel-Stapel. Für den Renderer der KAI-Seite („seite“), den
// GPU-Prozess und den Browser-Hauptprozess, kompakt nach Thread-Namen gruppiert. Optional der Stapel des Renderer-Hauptthreads
// über gdb bzw. eu-stack, wenn installiert (nichts wird nachinstalliert).
// ---------------------------------------------------------------------------------------------

type threadInfo struct {
	TID     int
	Name    string
	Zustand string // R, S, D, Z, T …
	Wchan   string
	Syscall string // Nummer des Systemaufrufs, „running“, leer = nicht lesbar
	Stapel  []string
}

// statZustand: Zustand aus /proc/…/stat (Feld nach dem Programmnamen in Klammern). Rein.
func statZustand(stat string) string {
	i := strings.LastIndex(stat, ")")
	if i < 0 {
		return ""
	}
	f := strings.Fields(stat[i+1:])
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// stapelFunktionen: Funktionsnamen aus /proc/…/stack („[<0>] futex_wait_queue+0x60/0x90“), höchstens n. Rein.
func stapelFunktionen(inhalt string, n int) []string {
	var out []string
	for _, z := range strings.Split(inhalt, "\n") {
		z = strings.TrimSpace(z)
		if z == "" {
			continue
		}
		if i := strings.Index(z, "] "); i >= 0 {
			z = z[i+2:]
		}
		if i := strings.Index(z, "+"); i > 0 {
			z = z[:i]
		}
		out = append(out, z)
		if len(out) >= n {
			break
		}
	}
	return out
}

// threadsLesen: alle Threads eines Prozesses aus <proc>/<pid>/task. In Prüfungen mit nachgebautem /proc.
func threadsLesen(proc string, pid int) []threadInfo {
	dirs, _ := filepath.Glob(filepath.Join(proc, fmt.Sprint(pid), "task", "[0-9]*"))
	var out []threadInfo
	for _, d := range dirs {
		var t threadInfo
		if _, err := fmt.Sscanf(filepath.Base(d), "%d", &t.TID); err != nil {
			continue
		}
		lies := func(n string) string { b, _ := os.ReadFile(filepath.Join(d, n)); return strings.TrimSpace(string(b)) }
		t.Name = lies("comm")
		t.Zustand = statZustand(lies("stat"))
		t.Wchan = lies("wchan")
		if t.Wchan == "0" {
			t.Wchan = ""
		}
		if sc := strings.Fields(lies("syscall")); len(sc) > 0 {
			t.Syscall = sc[0]
		}
		t.Stapel = stapelFunktionen(lies("stack"), 4)
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TID < out[j].TID })
	return out
}

func threadKurz(t threadInfo) string {
	s := t.Zustand
	if s == "" {
		s = "?"
	}
	if t.Wchan != "" {
		s += " " + t.Wchan
	}
	if t.Syscall != "" {
		if t.Syscall == "running" {
			s += " (läuft)"
		} else {
			s += " (sc " + t.Syscall + ")"
		}
	}
	return s
}

// threadsZusammenfassen: Hauptthread ausführlich (mit Kernel-Stapel), übrige nach Name + Zustand gruppiert. Rein, testbar.
func threadsZusammenfassen(art string, pid int, ts []threadInfo) string {
	if len(ts) == 0 {
		return fmt.Sprintf("%s %d: keine Threads lesbar", art, pid)
	}
	teile := []string{fmt.Sprintf("%s %d (%d Threads)", art, pid, len(ts))}
	type gruppe struct {
		schluessel string
		n          int
	}
	var gruppen []*gruppe
	idx := map[string]*gruppe{}
	zustaende := map[string]int{}
	for _, t := range ts {
		zustaende[t.Zustand]++
		if t.TID == pid {
			h := "Hauptthread " + t.Name + ": " + threadKurz(t)
			if len(t.Stapel) > 0 {
				h += " · Stapel " + strings.Join(t.Stapel, " ← ")
			}
			teile = append(teile, h)
			continue
		}
		k := t.Name + ": " + threadKurz(t)
		if g := idx[k]; g != nil {
			g.n++
			continue
		}
		g := &gruppe{schluessel: k, n: 1}
		idx[k] = g
		gruppen = append(gruppen, g)
	}
	zk := make([]string, 0, len(zustaende))
	for z, n := range zustaende {
		if z == "" {
			z = "?"
		}
		zk = append(zk, fmt.Sprintf("%s %d", z, n))
	}
	sort.Strings(zk)
	teile = append(teile, "Zustände "+strings.Join(zk, ", "))
	// zuerst die auffälligen (nicht schlafend) — D (wartet auf Gerät/Platte) und R (rechnet) sind beim Hänger interessant
	sort.SliceStable(gruppen, func(i, j int) bool {
		ri := !strings.Contains(gruppen[i].schluessel, ": S")
		rj := !strings.Contains(gruppen[j].schluessel, ": S")
		return ri && !rj
	})
	for _, g := range gruppen {
		if g.n > 1 {
			teile = append(teile, fmt.Sprintf("%s ×%d", g.schluessel, g.n))
		} else {
			teile = append(teile, g.schluessel)
		}
	}
	return strings.Join(teile, " | ")
}

// stueckeln: Text in Stücke ≤ max Zeichen, getrennt an „ | “ (KAI kürzt Protokollzeilen auf 1000 Zeichen). Rein.
func stueckeln(text string, max int) []string {
	var out []string
	akt := ""
	for _, t := range strings.Split(text, " | ") {
		for len(t) > max {
			if akt != "" {
				out = append(out, akt)
				akt = ""
			}
			out = append(out, t[:max])
			t = t[max:]
		}
		if akt != "" && len(akt)+3+len(t) > max {
			out = append(out, akt)
			akt = ""
		}
		if akt != "" {
			akt += " | "
		}
		akt += t
	}
	if akt != "" {
		out = append(out, akt)
	}
	return out
}

// chromiumPids: PIDs je Art (wie prozessArten, nur Kiosk-Profil). In Prüfungen mit eigenem /proc.
func chromiumPids(proc string) map[string][]int {
	out := map[string][]int{}
	eintraege, _ := filepath.Glob(filepath.Join(proc, "[0-9]*", "comm"))
	for _, c := range eintraege {
		name, err := os.ReadFile(c)
		if err != nil || !strings.HasPrefix(strings.TrimSpace(string(name)), "chrom") {
			continue
		}
		b, _ := os.ReadFile(filepath.Join(filepath.Dir(c), "cmdline"))
		teile := befehlsTeile(b)
		if len(teile) == 0 {
			continue
		}
		profil := ""
		for _, t := range teile {
			if strings.HasPrefix(t, "--user-data-dir=") {
				profil = t
			}
		}
		if profil != "" && !strings.Contains(profil, "kai-kiosk-chromium") {
			continue
		}
		var pid int
		if _, err := fmt.Sscanf(filepath.Base(filepath.Dir(c)), "%d", &pid); err != nil {
			continue
		}
		art := prozessArt(teile)
		out[art] = append(out[art], pid)
	}
	for k := range out {
		sort.Ints(out[k])
	}
	return out
}

// threadBefund: Zeilen für das Protokoll (je Prozess in Stücken ≤ 900 Zeichen).
func threadBefund(proc string) []string {
	pids := chromiumPids(proc)
	var zeilen []string
	for _, art := range []string{"seite", "grafik", "browser"} {
		liste := pids[art]
		if len(liste) > 3 {
			liste = liste[:3]
		}
		for _, pid := range liste {
			zeilen = append(zeilen, stueckeln(threadsZusammenfassen(art, pid, threadsLesen(proc, pid)), 900)...)
		}
	}
	if len(zeilen) == 0 {
		zeilen = append(zeilen, "keine Chromium-Prozesse des Kiosks gefunden")
	}
	return zeilen
}

// stapelKuerzen: Ausgabe von gdb/eu-stack auf die Bildzeilen („#0 …“) kürzen. Rein.
func stapelKuerzen(ausgabe string, n int) string {
	var z []string
	for _, l := range strings.Split(ausgabe, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "#") {
			continue
		}
		if i := strings.Index(l, " from "); i > 0 {
			l = l[:i]
		}
		z = append(z, strings.Join(strings.Fields(l), " "))
		if len(z) >= n {
			break
		}
	}
	return strings.Join(z, " | ")
}

// rendererStapel: Benutzer-Stapel des Renderer-Hauptthreads über gdb (sonst eu-stack), Zeitlimit 15 s; "" = kein Werkzeug.
var rendererStapel = func(pid int) string {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := exec.LookPath("gdb"); err == nil {
		out, _ := exec.CommandContext(ctx, "gdb", "-batch", "-p", fmt.Sprint(pid), "-ex", "thread apply 1 bt 25").CombinedOutput()
		if s := stapelKuerzen(string(out), 25); s != "" {
			return "gdb: " + s
		}
		return "gdb: kein Stapel (" + kuerzen(strings.TrimSpace(string(out)), 200) + ")"
	}
	if _, err := exec.LookPath("eu-stack"); err == nil {
		out, _ := exec.CommandContext(ctx, "eu-stack", "-1", "-n", "25", "-p", fmt.Sprint(pid)).CombinedOutput()
		if s := stapelKuerzen(string(out), 25); s != "" {
			return "eu-stack: " + s
		}
	}
	return ""
}
