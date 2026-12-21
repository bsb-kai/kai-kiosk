## KAI-Kiosk für Intel-NUC — Festplatten-Abbild

Fertiges System zum **direkten Schreiben auf die SSD** des NUC. Kein Installer, kein zweiter Rechner im NUC nötig.

### So geht's
1. Die SSD des NUC mit einem **USB-Adapter** (M.2/NVMe bzw. SATA) an einen Rechner anschließen.
2. **balenaEtcher** öffnen (https://etcher.balena.io).
3. „Flash from file“ → die Datei `kai-kiosk-nuc-disk-….img.xz` wählen (nicht entpacken, Etcher kann das selbst).
4. „Select target“ → **die SSD am Adapter** wählen. ⚠️ Genau hinsehen: alles auf dem gewählten Laufwerk wird gelöscht.
5. „Flash!“ → warten, bis Etcher fertig ist und geprüft hat.
6. Optional: Auf dem Laufwerk **KAIBOOT** eine Datei `kai-kiosk.json` ablegen (Muster `kai-kiosk.beispiel.json` liegt dort) — z. B. KAI-Adresse oder feste IP. Sie wird beim ersten Start übernommen.
7. SSD in den NUC einbauen, **LAN-Kabel** anschließen, einschalten.

Beim **ersten Start** vergrößert sich das System auf die ganze SSD und erzeugt eigene Schlüssel — das dauert etwas länger, danach startet der NUC direkt in den Kiosk.

### Danach
- Ohne vorab eingetragene KAI-Adresse zeigt der Bildschirm die **Konfigurationsseite**; sie ist auch von einem anderen Rechner erreichbar: `http://<Adresse des NUC>:8091`.
- **KAI-Adresse eintragen** und mit dem **Code aus KAI koppeln** (KAI → Administration → Monitoring → Schiffe & Landestellen → Gerät anlegen, Rolle Kiosk → Code).
- **Anmeldung am Gerät (SSH):** Benutzer `pi`. Das Passwort ist anfangs ein Zufallswert; nach der Kopplung setzt KAI das gemeinsame Passwort der Bordgeräte (Karte „Zugang Bordgeräte“).
- Updates holt sich der Kiosk selbst (bzw. „Aktualisieren“ in KAI).

Enthält: Debian 12, Chromium (deutsch), Openbox, LightDM-Autologin, x11vnc, SSH, KAI-Kiosk.
Vor dem Veröffentlichen in QEMU gestartet und geprüft (UEFI, NVMe, ohne Boot-Eintrag). Auf echter NUC-Hardware beim ersten Gerät bitte kurz hinsehen.
