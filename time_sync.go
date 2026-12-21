package main

import (
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// timeLoop hält die Systemuhr des Terminals an der KAI-Serveruhr — damit die ganze Flotte EINER Zeit
// folgt und nichts auseinanderläuft (Nutzerwunsch). Es wird KEINE eigene KAI-Schnittstelle gebraucht:
// jede HTTP-Antwort trägt einen `Date:`-Header mit der Serverzeit; den lesen wir von der konfigurierten
// KAI-Adresse und stellen die Uhr, wenn sie um mehr als die Schwelle abweicht.
//
// Bewusst nur bei GROSSER Abweichung (NTP läuft, dann ist die Uhr ohnehin richtig — nicht dagegen
// anregeln). Der Dienst läuft als root, kann die Uhr also stellen. Ist keine KAI-Adresse gesetzt oder
// die Synchronisation abgeschaltet, passiert nichts.
const (
	timeSyncInterval  = 15 * time.Minute
	timeSyncThreshold = 20 * time.Second
)

var hardwareUhrGeschrieben bool

func (a *App) timeLoop() {
	// Gleich beim Start fragen (ab 0.1.44; vorher erst nach 20 s — bis dahin lief der Kiosk mit der
	// falschen Hardware-Uhr, Anmeldemaske und Protokoll trugen 1–2 h falsche Zeiten, 07.12.).
	// Ist das Netz noch nicht da, alle 2 s erneut, höchstens 2 Minuten; danach im Intervall.
	for i := 0; i < 60; i++ {
		if a.syncTimeFromKai() {
			break
		}
		time.Sleep(2 * time.Second)
	}
	for {
		time.Sleep(timeSyncInterval)
		a.syncTimeFromKai()
	}
}

// syncTimeFromKai liefert true, wenn KAI geantwortet hat (Uhr stimmt oder wurde gestellt).
func (a *App) syncTimeFromKai() bool {
	cfg := a.getCfg()
	if !cfg.timeSyncOn() || cfg.KaiURL == "" {
		return true // nichts zu tun — nicht weiter versuchen
	}
	cl := &http.Client{Timeout: 8 * time.Second}
	// HEAD reicht — wir wollen nur den Date-Header, nicht den Seiteninhalt.
	req, err := http.NewRequest("HEAD", cfg.KaiURL, nil)
	if err != nil {
		return true
	}
	req.Header.Set("User-Agent", "kai-kiosk")
	resp, err := cl.Do(req)
	if err != nil {
		return false // offline: später erneut, kein Lärm
	}
	resp.Body.Close()
	d := resp.Header.Get("Date")
	if d == "" {
		return false
	}
	srv, err := http.ParseTime(d) // RFC1123 (UTC), Sekundenauflösung
	if err != nil {
		return false
	}
	drift := time.Since(srv)
	if drift < 0 {
		drift = -drift
	}
	if drift < timeSyncThreshold {
		// Uhr stimmt (±Schwelle). Einmal je Programmstart trotzdem die Hardware-Uhr festschreiben —
		// stimmt die Systemuhr schon (NTP), bliebe eine falsche Hardware-Uhr sonst für immer falsch.
		if !hardwareUhrGeschrieben {
			hardwareUhrGeschrieben = true
			hardwareUhrSchreiben()
		}
		return true
	}
	// Uhr auf die KAI-Zeit stellen. `date -s @<unix>` setzt die Epoch (zeitzonenunabhängig); die
	// Anzeige-Zeitzone bleibt die eingestellte (Europe/Berlin, s. ensureSystem).
	ts := strconv.FormatInt(srv.Unix(), 10)
	if out, err := exec.Command("date", "-s", "@"+ts).CombinedOutput(); err != nil {
		log.Printf("zeit: konnte Uhr nicht stellen: %v (%s)", err, out)
		return true
	}
	log.Printf("zeit: Systemuhr nach KAI gestellt (Abweichung war %s)", drift.Round(time.Second))
	hardwareUhrGeschrieben = true
	hardwareUhrSchreiben()
	return true
}

// hardwareUhrSchreiben schreibt die Systemzeit als WELTZEIT in die Hardware-Uhr (RTC), damit sie
// auch direkt nach dem nächsten Einschalten stimmt. Anlass (07.12., BEISPIEL-PC-2/168): die
// Hardware-Uhr stand auf Ortszeit (Windows-Erbe), Linux las sie als Weltzeit → 1–2 h vor nach jedem
// Start; `hwclock` fehlte und der Fehler wurde verschluckt. Steht in /etc/adjtime „LOCAL“, wird auf
// Weltzeit umgestellt. Erst `hwclock`, sonst direkt über /dev/rtc0.
func hardwareUhrSchreiben() {
	if b, err := os.ReadFile("/etc/adjtime"); err == nil && strings.Contains(string(b), "LOCAL") {
		if out, err := exec.Command("timedatectl", "set-local-rtc", "0").CombinedOutput(); err != nil {
			log.Printf("zeit: Hardware-Uhr auf Weltzeit umstellen fehlgeschlagen: %v (%s)", err, out)
		}
	}
	if err := exec.Command("hwclock", "--systohc", "--utc").Run(); err == nil {
		log.Printf("zeit: Hardware-Uhr gestellt (hwclock)")
		return
	}
	if err := rtcSchreiben("/dev/rtc0", time.Now().UTC()); err != nil {
		log.Printf("zeit: Hardware-Uhr nicht stellbar: %v", err)
		return
	}
	log.Printf("zeit: Hardware-Uhr gestellt (/dev/rtc0)")
}

// rtcZeit entspricht struct rtc_time aus <linux/rtc.h> (neun int).
type rtcZeit struct {
	Sec, Min, Hour, Mday, Mon, Year, Wday, Yday, Isdst int32
}

func rtcAus(t time.Time) rtcZeit {
	t = t.UTC()
	return rtcZeit{
		Sec: int32(t.Second()), Min: int32(t.Minute()), Hour: int32(t.Hour()),
		Mday: int32(t.Day()), Mon: int32(t.Month()) - 1, Year: int32(t.Year()) - 1900,
		Wday: int32(t.Weekday()), Yday: int32(t.YearDay()) - 1,
	}
}

// RTC_SET_TIME = _IOW('p', 0x0a, struct rtc_time)
const rtcSetTime = 0x4024700a

func rtcSchreiben(geraet string, t time.Time) error {
	f, err := os.OpenFile(geraet, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	z := rtcAus(t)
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(rtcSetTime), uintptr(unsafe.Pointer(&z))); e != 0 {
		return e
	}
	return nil
}
