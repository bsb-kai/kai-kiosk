#!/bin/bash
# Startet das NUC-Abbild in QEMU wie auf einem NUC (UEFI/OVMF, NVMe-SSD, ohne NVRAM-Eintrag) und prüft:
# Start bis KAI-Kiosk, Konfig-Seite :8091, LightDM-Autologin + Chromium, deutsche Locale, SSD vergrößert,
# eigene machine-id/SSH-Schlüssel. Bildschirmfoto nach <ausgabe>/bildschirm.png.
# Aufruf (root): nuc/disk/qemu-test.sh <abbild.img> <ausgabe-ordner>
# Der Zugang für die Prüfung (ein Wegwerf-Schlüssel für root) kommt NUR in eine Kopie des Abbilds — das
# veröffentlichte Abbild bleibt unverändert.
set -euo pipefail
IMG=$(readlink -f "$1"); OUT=$(readlink -f "$2"); mkdir -p "$OUT"
T=$(mktemp -d)
cp --sparse=always "$IMG" "$T/test.img"
qemu-img resize -f raw "$T/test.img" 16G           # größer als das Abbild → prüft das Vergrößern
ssh-keygen -q -t ed25519 -N '' -f "$T/schluessel"
L=$(losetup -Pf --show "$T/test.img"); mkdir -p "$T/m"; mount "${L}p2" "$T/m"
install -d -m700 "$T/m/root/.ssh"; install -m600 "$T/schluessel.pub" "$T/m/root/.ssh/authorized_keys"
umount "$T/m"; losetup -d "$L"

erste() { for f in "$@"; do [ -f "$f" ] && { echo "$f"; return 0; }; done; return 1; }
OVMF=$(erste /usr/share/OVMF/OVMF_CODE_4M.fd /usr/share/OVMF/OVMF_CODE.fd)
VARS=$(erste /usr/share/OVMF/OVMF_VARS_4M.fd /usr/share/OVMF/OVMF_VARS.fd)
cp "$VARS" "$T/vars.fd"                                   # leere NVRAM → nur der Rückfallpfad BOOTX64.EFI
BESCHL=""; [ -w /dev/kvm ] && BESCHL="-enable-kvm -cpu host"
qemu-system-x86_64 $BESCHL -m 4096 -smp 2 -machine q35 \
  -drive if=pflash,format=raw,readonly=on,file="$OVMF" -drive if=pflash,format=raw,file="$T/vars.fd" \
  -drive if=none,id=ssd,format=raw,file="$T/test.img" -device nvme,drive=ssd,serial=KAINUC \
  -netdev user,id=n,hostfwd=tcp:127.0.0.1:18091-:8091,hostfwd=tcp:127.0.0.1:12222-:22 -device e1000e,netdev=n \
  -vga std -display none -serial file:"$OUT/seriell.log" \
  -monitor unix:"$T/monitor",server,nowait -daemonize -pidfile "$T/qemu.pid"

S() { ssh -i "$T/schluessel" -p 12222 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 -o LogLevel=ERROR root@127.0.0.1 "$@"; }
ende() { kill "$(cat "$T/qemu.pid" 2>/dev/null)" 2>/dev/null || true; }
trap ende EXIT
echo "QEMU läuft (KVM: ${BESCHL:-nein})"
FEHLER=0; pruefe() { if eval "$2"; then echo "OK   $1"; else echo "FEHL $1"; FEHLER=1; fi; }

for i in $(seq 1 120); do curl -fsS -m 3 http://127.0.0.1:18091/ >/dev/null 2>&1 && break; sleep 5; done
SEITE=$(curl -fsS -m 5 http://127.0.0.1:18091/ 2>&1 || true)   # nicht in eine Pipe mit grep -q (pipefail + SIGPIPE)
pruefe "Konfig-Seite :8091 antwortet (von außen)" "grep -qi kai <<<\"\$SEITE\""
for i in $(seq 1 60); do S true 2>/dev/null && break; sleep 5; done
pruefe "SSH erreichbar"                         "S true"
pruefe "kai-kiosk.service läuft"                "S systemctl is-active -q kai-kiosk"
pruefe "Erst-Start gelaufen"                    "S test -f /var/lib/kai-kiosk/erststart-fertig"
for i in $(seq 1 60); do S pgrep -f chromium >/dev/null 2>&1 && break; sleep 5; done
pruefe "LightDM aktiv"                          "S systemctl is-active -q lightdm"
pruefe "Autologin pi (Sitzung läuft)"           "S 'loginctl list-sessions --no-legend | grep -q pi'"
pruefe "Chromium läuft"                         "S pgrep -f chromium >/dev/null"
pruefe "Locale de_DE"                           "S 'grep -q de_DE /etc/default/locale'"
pruefe "deutsches Chromium-Sprachpaket"         "S test -f /usr/lib/chromium/locales/de.pak"
pruefe "Zeitzone Berlin"                        "S 'readlink /etc/localtime | grep -q Berlin'"
pruefe "Root auf ganze SSD vergrößert (>14 GB)" "[ \$(S df -B1G --output=size / | tail -1 | tr -d ' ') -ge 14 ]"
pruefe "eigene machine-id"                      "S test -s /etc/machine-id"
pruefe "eigene SSH-Hostschlüssel"               "S 'ls /etc/ssh/ssh_host_ed25519_key'"
pruefe "Start über NVMe + UUID"                 "S 'findmnt -no SOURCE / | grep -q nvme'"
S 'journalctl -b --no-pager | grep kai-kiosk-erststart' >"$OUT/erststart.log" 2>&1 || true
S 'systemctl --failed --no-legend' >"$OUT/fehlgeschlagene-dienste.txt" 2>&1 || true
sleep 20
echo "screendump $T/bild.ppm" | socat - UNIX-CONNECT:"$T/monitor" >/dev/null || true
sleep 2
[ -f "$T/bild.ppm" ] && convert "$T/bild.ppm" "$OUT/bildschirm.png" && echo "Bildschirmfoto: $OUT/bildschirm.png"
chmod -R a+rX "$OUT"   # sonst kann der Runner die (root-)Dateien nicht als Artefakt packen
exit $FEHLER
