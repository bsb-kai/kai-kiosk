package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Nachgebautes /proc: Renderer (pid 200) mit Hauptthread im futex, zwei gleichen Arbeits-Threads und einem in D;
// GPU-Prozess (300); Browser (100). Fremder Chromium (400) zählt nicht.
func TestThreadBefund(t *testing.T) {
	proc := t.TempDir()
	prozess := func(pid, cmd string) {
		os.MkdirAll(filepath.Join(proc, pid), 0o755)
		os.WriteFile(filepath.Join(proc, pid, "comm"), []byte("chromium\n"), 0o644)
		os.WriteFile(filepath.Join(proc, pid, "cmdline"), []byte(strings.ReplaceAll(cmd, " ", "\x00")+"\x00"), 0o644)
	}
	thread := func(pid, tid, name, zustand, wchan, syscall, stack string) {
		d := filepath.Join(proc, pid, "task", tid)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "comm"), []byte(name+"\n"), 0o644)
		os.WriteFile(filepath.Join(d, "stat"), []byte(tid+" ("+name+" (x)) "+zustand+" 1 2 3\n"), 0o644)
		os.WriteFile(filepath.Join(d, "wchan"), []byte(wchan), 0o644)
		os.WriteFile(filepath.Join(d, "syscall"), []byte(syscall+"\n"), 0o644)
		if stack != "" {
			os.WriteFile(filepath.Join(d, "stack"), []byte(stack), 0o644)
		}
	}
	prozess("100", "/usr/lib/chromium/chromium --kiosk --user-data-dir=/home/kiosk/.config/kai-kiosk-chromium")
	prozess("200", "/usr/lib/chromium/chromium --type=renderer --lang=de-DE")
	prozess("300", "/usr/lib/chromium/chromium --type=gpu-process")
	prozess("400", "/usr/lib/chromium/chromium --user-data-dir=/home/x/.config/anderer")
	thread("100", "100", "chromium", "S", "do_epoll_wait", "232 0x5 0x0", "")
	thread("200", "200", "chromium", "S", "futex_wait_queue", "202 0x7f 0x80",
		"[<0>] futex_wait_queue+0x60/0x90\n[<0>] __futex_wait+0x8c/0x110\n[<0>] futex_wait+0x6b/0xf0\n[<0>] do_futex+0xc5/0x190\n[<0>] __x64_sys_futex+0x10/0x20\n")
	thread("200", "201", "ThreadPoolForeg", "S", "futex_wait_queue", "202 0x1", "")
	thread("200", "202", "ThreadPoolForeg", "S", "futex_wait_queue", "202 0x1", "")
	thread("200", "203", "Compositor", "D", "io_schedule", "0 0x1", "")
	thread("300", "300", "chromium", "R", "0", "running", "")

	pids := chromiumPids(proc)
	if len(pids["seite"]) != 1 || pids["seite"][0] != 200 || len(pids["grafik"]) != 1 || len(pids["browser"]) != 1 {
		t.Fatalf("PIDs je Art falsch: %v", pids)
	}
	s := threadsZusammenfassen("seite", 200, threadsLesen(proc, 200))
	for _, soll := range []string{
		"seite 200 (4 Threads)",
		"Hauptthread chromium: S futex_wait_queue (sc 202) · Stapel futex_wait_queue ← __futex_wait ← futex_wait ← do_futex",
		"ThreadPoolForeg: S futex_wait_queue (sc 202) ×2",
		"Compositor: D io_schedule (sc 0)",
		"Zustände D 1, S 3",
	} {
		if !strings.Contains(s, soll) {
			t.Errorf("fehlt %q in\n%s", soll, s)
		}
	}
	// auffällige (nicht schlafende) Threads stehen vor den schlafenden
	if strings.Index(s, "Compositor") > strings.Index(s, "ThreadPoolForeg") {
		t.Errorf("D-Thread soll vor den schlafenden stehen: %s", s)
	}
	g := threadsZusammenfassen("grafik", 300, threadsLesen(proc, 300))
	if !strings.Contains(g, "Hauptthread chromium: R (läuft)") {
		t.Errorf("GPU: %s", g)
	}
	zeilen := threadBefund(proc)
	if len(zeilen) != 3 || !strings.HasPrefix(zeilen[0], "seite 200") || !strings.HasPrefix(zeilen[1], "grafik 300") || !strings.HasPrefix(zeilen[2], "browser 100") {
		t.Fatalf("Befund: %q", zeilen)
	}
}

func TestStueckelnUndStapel(t *testing.T) {
	var teile []string
	for i := 0; i < 80; i++ {
		teile = append(teile, "ThreadPoolForeg: S futex_wait_queue (sc 202)")
	}
	st := stueckeln(strings.Join(teile, " | "), 900)
	if len(st) < 4 {
		t.Fatalf("zu wenige Stücke: %d", len(st))
	}
	for _, s := range st {
		if len(s) > 900 {
			t.Fatalf("Stück zu lang: %d", len(s))
		}
	}
	if got := stueckeln(strings.Repeat("x", 2000), 900); len(got) != 3 || len(got[0]) != 900 {
		t.Fatalf("langes Einzelstück: %d", len(got))
	}
	gdb := "[New LWP 201]\nThread 1 (Thread 0x7f (LWP 200) \"chromium\"):\n#0  0x00007f in syscall () from /lib/libc.so.6\n#1  0x0000aa in base::WaitableEvent::Wait() ()\n#2  0x0000bb in blink::Foo::Bar() ()\n[Inferior 1 detached]\n"
	if s := stapelKuerzen(gdb, 25); s != "#0 0x00007f in syscall () | #1 0x0000aa in base::WaitableEvent::Wait() () | #2 0x0000bb in blink::Foo::Bar() ()" {
		t.Fatalf("gdb gekürzt: %q", s)
	}
	if statZustand("123 (Chrome (x) y) D 1 2") != "D" {
		t.Fatal("Zustand aus stat")
	}
}
