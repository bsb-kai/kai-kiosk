#!/bin/bash
# Baut ein fertiges Festplatten-Abbild für Intel-NUCs (amd64, UEFI): am Rechner per USB-Adapter direkt auf die
# SSD schreiben (balenaEtcher/dd), SSD in den NUC, einschalten → KAI-Kiosk. Kein Installer, keine zweite Platte.
# Inhalt wie nach dem Autoinstall-ISO (nuc/preseed.cfg + nuc/kiosk-setup.sh): Debian 12, Openbox + LightDM-
# Autologin (Benutzer pi), Chromium (deutsch, chromium-l10n), x11vnc, SSH, KAI-Kiosk-Dienst.
# Aufruf (als root, aus edge/kai-kiosk/): nuc/disk/bauen.sh <kai-kiosk-amd64-Programm> <ausgabe.img>
# GPT: 1 = EFI-Systempartition (FAT32, 512 MB, Bezeichnung KAIBOOT — hier kann kai-kiosk.json liegen),
#      2 = Root (ext4, wächst beim ersten Start auf die ganze SSD).
# Root/ESP per UUID (nicht /dev/sda — NUCs haben meist NVMe). GRUB im Rückfallpfad EFI/BOOT/BOOTX64.EFI (über shim,
# also auch mit Secure Boot), damit die SSD ohne NVRAM-Eintrag in jedem NUC startet.
set -euxo pipefail
BIN=$(readlink -f "$1"); OUT=$(readlink -f "$2")
SUITE=${SUITE:-bookworm}
SIZE=${SIZE:-6G}
HIER=$(cd "$(dirname "$0")" && pwd); KIOSK=$(cd "$HIER/../.." && pwd)
MNT=$(mktemp -d)

rm -f "$OUT"; truncate -s "$SIZE" "$OUT"
sgdisk -Z "$OUT" || true
sgdisk -n1:1MiB:+512MiB -t1:ef00 -c1:KAIBOOT -n2:0:0 -t2:8304 -c2:kai-root "$OUT"
LOOP=$(losetup -Pf --show "$OUT")
aushaengen() { set +e; for m in dev/pts dev proc sys run boot/efi; do umount -l "$MNT/$m" 2>/dev/null; done; umount -l "$MNT" 2>/dev/null; set -e; }
trap 'aushaengen; losetup -d "$LOOP" 2>/dev/null || true' EXIT
udevadm settle || true
mkfs.vfat -F 32 -n KAIBOOT "${LOOP}p1"
mkfs.ext4 -F -L kai-root "${LOOP}p2"
mount "${LOOP}p2" "$MNT"
mkdir -p "$MNT/boot/efi"; mount "${LOOP}p1" "$MNT/boot/efi"

debootstrap --arch=amd64 --components=main,contrib,non-free,non-free-firmware \
  --include=locales,ca-certificates,curl,sudo,dbus,systemd-timesyncd,initramfs-tools "$SUITE" "$MNT" http://deb.debian.org/debian

for m in dev dev/pts proc sys run; do mount --bind "/$m" "$MNT/$m"; done
cat >"$MNT/etc/apt/sources.list" <<SRC
deb http://deb.debian.org/debian $SUITE main contrib non-free non-free-firmware
deb http://deb.debian.org/debian $SUITE-updates main contrib non-free non-free-firmware
deb http://security.debian.org/debian-security $SUITE-security main contrib non-free non-free-firmware
SRC
ROOT_UUID=$(blkid -s UUID -o value "${LOOP}p2"); EFI_UUID=$(blkid -s UUID -o value "${LOOP}p1")
cat >"$MNT/etc/fstab" <<FS
UUID=$ROOT_UUID /         ext4 errors=remount-ro 0 1
UUID=$EFI_UUID  /boot/efi vfat umask=0077         0 1
FS
echo kai-kiosk >"$MNT/etc/hostname"
printf '127.0.0.1\tlocalhost\n127.0.1.1\tkai-kiosk\n::1\tlocalhost ip6-localhost ip6-loopback\n' >"$MNT/etc/hosts"
echo 'de_DE.UTF-8 UTF-8' >"$MNT/etc/locale.gen"
# Kein policy-rc.d-Ärger: Dienste im chroot nicht starten
printf '#!/bin/sh\nexit 101\n' >"$MNT/usr/sbin/policy-rc.d"; chmod +x "$MNT/usr/sbin/policy-rc.d"

# Pakete wie preseed pkgsel/include + Kernel, Firmware (Intel-Grafik/Netz/WLAN), GRUB mit shim (Secure Boot).
chroot "$MNT" /bin/bash -euxo pipefail <<'CH'
export DEBIAN_FRONTEND=noninteractive LC_ALL=C
locale-gen
apt-get update
echo 'keyboard-configuration keyboard-configuration/xkb-keymap select de' | debconf-set-selections
echo 'keyboard-configuration keyboard-configuration/layoutcode string de' | debconf-set-selections
apt-get -y install --no-install-recommends linux-image-amd64 grub-efi-amd64 grub-efi-amd64-signed shim-signed efibootmgr \
  firmware-linux-free firmware-misc-nonfree firmware-realtek firmware-iwlwifi intel-microcode \
  keyboard-configuration console-setup
apt-get -y install openssh-server xserver-xorg xinit openbox lightdm chromium chromium-l10n x11vnc unclutter \
  network-manager python3 plymouth plymouth-themes feh cloud-guest-utils gdisk fdisk e2fsprogs dosfstools
update-locale LANG=de_DE.UTF-8 LANGUAGE=de_DE:de
# Benutzer pi (sudo). Passwort: im Abbild gesperrt — beim ersten Start ein Zufallswert je Gerät, das echte
# SSH-Passwort kommt nach der Kopplung aus KAI (wie beim Raspberry-Image und beim ISO).
id pi >/dev/null 2>&1 || useradd -m -s /bin/bash -c "KAI Kiosk" -G audio,cdrom,video,sudo,netdev,plugdev pi
passwd -l pi
passwd -l root
CH

# KAI-Kiosk-Dateien wie beim ISO (nuc/kiosk-setup.sh liest sie aus /opt/kai-kiosk-setup).
S="$MNT/opt/kai-kiosk-setup"; mkdir -p "$S"
install -m0755 "$BIN" "$S/kai-kiosk"
install -m0755 "$KIOSK/kiosk-browser.sh" "$S/kiosk-browser.sh"
install -m0644 "$KIOSK/systemd/kai-kiosk.service" "$S/kai-kiosk.service"
install -m0644 "$KIOSK/config.example.json" "$S/config.json"
cp -r "$KIOSK/plymouth" "$S/plymouth"
install -m0755 "$KIOSK/nuc/kiosk-setup.sh" "$S/kiosk-setup.sh"

# Erster Start: SSD-Größe, eigene SSH-Schlüssel/machine-id, Zufallspasswort, kai-kiosk.json von der Boot-Partition.
install -Dm0755 "$HIER/erststart.sh" "$MNT/usr/local/sbin/kai-kiosk-erststart"
install -Dm0644 "$HIER/kai-kiosk-erststart.service" "$MNT/etc/systemd/system/kai-kiosk-erststart.service"

chroot "$MNT" /bin/bash -euxo pipefail <<'CH'
export DEBIAN_FRONTEND=noninteractive
bash /opt/kai-kiosk-setup/kiosk-setup.sh
rm -rf /opt/kai-kiosk-setup
systemctl enable kai-kiosk-erststart.service NetworkManager.service systemd-timesyncd.service
# GRUB: Rückfallpfad (EFI/BOOT/BOOTX64.EFI = shim) — startet ohne NVRAM-Eintrag in jedem UEFI-Rechner.
grub-install --target=x86_64-efi --efi-directory=/boot/efi --removable --no-nvram --uefi-secure-boot
update-grub
update-initramfs -u -k all
test -f /boot/efi/EFI/BOOT/BOOTX64.EFI
grep -q "root=UUID=" /boot/grub/grub.cfg
# eindeutig je Gerät: SSH-Hostschlüssel + machine-id erst beim ersten Start
rm -f /etc/ssh/ssh_host_*
: >/etc/machine-id; rm -f /var/lib/dbus/machine-id; ln -sf /etc/machine-id /var/lib/dbus/machine-id
apt-get clean; rm -rf /var/lib/apt/lists/* /tmp/* /root/.bash_history
CH
rm -f "$MNT/usr/sbin/policy-rc.d"

# Hinweis + Muster auf der Boot-Partition (am Windows-/Mac-Rechner sichtbar)
cat >"$MNT/boot/efi/LIESMICH.txt" <<'TXT'
KAI-Kiosk (Intel-NUC)
Optional: eine Datei kai-kiosk.json hierher legen (Muster: kai-kiosk.beispiel.json).
Sie wird beim ERSTEN Start übernommen (KAI-Adresse, feste IP ...).
Danach: Konfiguration im Browser unter http://<Adresse des NUC>:8091 ,
Kopplung mit dem Code aus KAI (Administration -> Monitoring -> Schiffe & Landestellen).
TXT
sed 's#"kai_url": ""#"kai_url": "https://kai.beispiel.de"#' "$KIOSK/config.example.json" >"$MNT/boot/efi/kai-kiosk.beispiel.json"

sync
aushaengen
e2fsck -fy "${LOOP}p2" || true
losetup -d "$LOOP"; trap - EXIT
ls -lh "$OUT"
