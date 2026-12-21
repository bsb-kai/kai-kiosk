#!/bin/bash
# Erster Start eines NUC aus dem Festplatten-Abbild (läuft EINMAL, vor SSH und KAI-Kiosk):
#  1. Root-Partition auf die ganze SSD vergrößern (das Abbild ist nur ~6 GB groß).
#  2. Eigene SSH-Hostschlüssel und machine-id (sonst hätten alle NUCs aus demselben Abbild dieselben).
#  3. Zufälliges Passwort für pi (das echte kommt nach der Kopplung aus KAI).
#  4. kai-kiosk.json von der Boot-Partition übernehmen, falls dort abgelegt (KAI-Adresse, feste IP …).
set +e
FERTIG=/var/lib/kai-kiosk/erststart-fertig
[ -f "$FERTIG" ] && exit 0
log() { echo "kai-kiosk-erststart: $*"; }

# 1. Platte vergrößern
ROOT=$(findmnt -no SOURCE /)
PART=$(basename "$(readlink -f "$ROOT")")
DISK=$(lsblk -no PKNAME "/dev/$PART" | head -n1)
NR=$(cat "/sys/class/block/$PART/partition" 2>/dev/null)
if [ -n "$DISK" ] && [ -n "$NR" ]; then
  sgdisk -e "/dev/$DISK" >/dev/null 2>&1          # GPT-Sicherungskopf ans Ende der (größeren) SSD
  partprobe "/dev/$DISK" 2>/dev/null
  growpart "/dev/$DISK" "$NR" && log "Partition $NR auf /dev/$DISK vergrößert"
  resize2fs "/dev/$PART" && log "Dateisystem vergrößert"
fi

# 2. Eindeutige Kennungen
if [ ! -s /etc/machine-id ]; then
  rm -f /etc/machine-id; systemd-machine-id-setup && log "machine-id neu"
fi
ls /etc/ssh/ssh_host_*_key >/dev/null 2>&1 || { ssh-keygen -A && log "SSH-Hostschlüssel neu"; }

# 3. Zufallspasswort (niemand kennt es; KAI setzt nach der Kopplung das gemeinsame SSH-Passwort)
echo "pi:$(head -c 24 /dev/urandom | base64)" | chpasswd && passwd -u pi >/dev/null 2>&1

# 4. Vorab abgelegte Konfiguration
for f in /boot/efi/kai-kiosk.json /boot/efi/KAI-KIOSK.JSON; do
  if [ -f "$f" ]; then install -Dm600 "$f" /etc/kai-kiosk/config.json && log "Konfiguration aus $f übernommen"; break; fi
done

mkdir -p "$(dirname "$FERTIG")"; date -Is >"$FERTIG"
exit 0
