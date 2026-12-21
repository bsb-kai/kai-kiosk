package main

// Momentaufnahme des Kiosks für das Geräte-Protokoll (ab 0.1.47, 10.12.: weiße Seite „in der Nacht oder am Tag nach ein
// paar Stunden“ — bis dahin sah man nur, DASS die Seite stand, nicht WARUM). Eine Zeile, z. B.
//   Gerät: Speicher frei 1,2 von 3,8 GB, Swap frei 0,9 von 1,0 GB · Chromium 14 Prozesse 1.630 MB · KAI-Seite 210 MB ·
//   Gerät läuft seit 2 T 5 Std. · Last 0,41 · Kernel: „Out of memory: Killed process 1234 (chromium)“
// Speichermangel (OOM) und Abstürze (segfault/trap) holt sie aus dem Kernel-Protokoll der letzten 60 Min. — damit lässt sich
// unterscheiden: Speicher voll · Chromium/Grafik abgestürzt · nichts davon (dann eher Netz/Server/KAI-Seite).
// Alles mit kurzer Zeitgrenze; fehlt eine Angabe (Rechte, kein journalctl), fehlt nur dieser Teil.

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// diagnose liefert die Zeile; heapMB = Speicher der KAI-Seite aus dem letzten Lebenszeichen (0 = unbekannt). In Prüfungen ersetzbar.
var diagnose = func(heapMB int) string {
	proz, mb := chromiumSpeicher("/proc")
	return diagnoseText(leseMeminfo("/proc/meminfo"), proz, mb, heapMB, leseZahl("/proc/uptime"), leseZahl("/proc/loadavg"), kernelHinweise())
}

// diagnoseText setzt die Zeile zusammen (rein, ohne System).
func diagnoseText(mem map[string]int64, chromProz int, chromMB int64, heapMB int, uptimeS, last float64, kernel []string) string {
	teile := []string{}
	if mem["MemTotal"] > 0 {
		t := fmt.Sprintf("Speicher frei %s von %s GB", gb(mem["MemAvailable"]), gb(mem["MemTotal"]))
		if mem["SwapTotal"] > 0 {
			t += fmt.Sprintf(", Swap frei %s von %s GB", gb(mem["SwapFree"]), gb(mem["SwapTotal"]))
		}
		teile = append(teile, t)
	}
	if chromProz > 0 {
		teile = append(teile, fmt.Sprintf("Chromium %d Prozesse %s MB", chromProz, tausender(chromMB)))
	} else {
		teile = append(teile, "Chromium läuft nicht")
	}
	if heapMB > 0 {
		teile = append(teile, fmt.Sprintf("KAI-Seite %d MB", heapMB))
	}
	if uptimeS > 0 {
		teile = append(teile, "Gerät läuft seit "+dauerText(time.Duration(uptimeS)*time.Second))
	}
	if last > 0 {
		teile = append(teile, "Last "+strings.Replace(strconv.FormatFloat(last, 'f', 2, 64), ".", ",", 1))
	}
	if len(kernel) > 0 {
		teile = append(teile, "Kernel: „"+strings.Join(kernel, "“ · „")+"“")
	} else {
		teile = append(teile, "Kernel: kein Speichermangel, kein Absturz (60 Min.)")
	}
	return "Gerät: " + strings.Join(teile, " · ")
}

// gb: Kilobyte (wie in /proc/meminfo) → „1,2“
func gb(kb int64) string {
	return strings.Replace(strconv.FormatFloat(float64(kb)/1024/1024, 'f', 1, 64), ".", ",", 1)
}

func tausender(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "." + s[i:]
	}
	return s
}

func dauerText(d time.Duration) string {
	tage := int(d.Hours()) / 24
	std := int(d.Hours()) % 24
	minu := int(d.Minutes()) % 60
	if tage > 0 {
		return fmt.Sprintf("%d T %d Std.", tage, std)
	}
	if std > 0 {
		return fmt.Sprintf("%d Std. %d Min.", std, minu)
	}
	return fmt.Sprintf("%d Min.", minu)
}

// leseMeminfo: „MemTotal:  3884512 kB“ → map[MemTotal]=3884512
func leseMeminfo(pfad string) map[string]int64 {
	m := map[string]int64{}
	f, err := os.Open(pfad)
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		feld := strings.Fields(sc.Text())
		if len(feld) >= 2 {
			if n, err := strconv.ParseInt(feld[1], 10, 64); err == nil {
				m[strings.TrimSuffix(feld[0], ":")] = n
			}
		}
	}
	return m
}

// leseZahl: erste Zahl einer Datei (/proc/uptime, /proc/loadavg).
func leseZahl(pfad string) float64 {
	b, err := os.ReadFile(pfad)
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	n, _ := strconv.ParseFloat(f[0], 64)
	return n
}

// chromiumSpeicher: Zahl der Chromium-Prozesse und Summe ihres Arbeitsspeichers (VmRSS) in MB.
func chromiumSpeicher(proc string) (int, int64) {
	eintraege, _ := filepath.Glob(filepath.Join(proc, "[0-9]*", "comm"))
	anzahl, kb := 0, int64(0)
	for _, c := range eintraege {
		b, err := os.ReadFile(c)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(string(b))
		if !strings.HasPrefix(name, "chrom") {
			continue
		}
		anzahl++
		kb += leseMeminfo(filepath.Join(filepath.Dir(c), "status"))["VmRSS"]
	}
	return anzahl, kb / 1024
}

// kernelHinweise: Speichermangel und Abstürze der letzten 60 Min. aus dem Kernel-Protokoll (höchstens 3, die jüngsten).
var kernelHinweise = func() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "journalctl", "-k", "--since", "-60min", "--no-pager", "-q", "-o", "cat").Output()
	if err != nil && len(out) == 0 {
		return nil
	}
	return kernelZeilen(string(out))
}

// kernelZeilen filtert die Zeilen, die etwas über weiße Seiten sagen (rein, testbar).
func kernelZeilen(text string) []string {
	var treffer []string
	for _, z := range strings.Split(text, "\n") {
		l := strings.ToLower(z)
		if strings.Contains(l, "out of memory") || strings.Contains(l, "oom-kill") || strings.Contains(l, "killed process") ||
			(strings.Contains(l, "chrom") && (strings.Contains(l, "segfault") || strings.Contains(l, "trap") || strings.Contains(l, "general protection"))) ||
			strings.Contains(l, "gpu hang") || strings.Contains(l, "ring timeout") {
			z = strings.TrimSpace(z)
			if len(z) > 160 {
				z = z[:160] + "…"
			}
			treffer = append(treffer, z)
		}
	}
	if len(treffer) > 3 {
		treffer = treffer[len(treffer)-3:]
	}
	return treffer
}
