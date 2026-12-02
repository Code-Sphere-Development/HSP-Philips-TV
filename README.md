# HSP-Philips-TV

Plugin für [HomeSphere](https://github.com/Code-Sphere-Development/HomeSphere): steuert Philips-Fernseher über die JointSpace-API (v6 per HTTPS mit Digest-Anmeldung nach der Kopplung, ältere Geräte per HTTP auf Port 1925 ohne Anmeldung). Plugin-ID `philipstv`.

## Was es kann

Pro Fernseher entsteht ein Gerät mit:

- **Fernseher** (Media-Player): Ein/Aus (Standby), Lautstärke 0–100 %, Stumm (`mute`), Play, Pause, Weiter, Zurück. Der Zustand meldet `muted`, `media_title` (Sender, App bzw. Quelle) und bei der älteren API `source`.
  - **Quelle** (`select_source`, `source_list`): nur ältere API mit `/sources`
  - **Sender und Apps** (`play_media`, `media_list`): erst die Sender (nach Preset), dann die Apps (nach Name), zusammen höchstens 200 Einträge; Sender schalten um, Apps werden gestartet
  - **Fernbedienung** (`send_key`, `keys`): home, back, select, up, down, left, right, menu, play_pause, volume_up, volume_down, channel_up, channel_down sowie die Zusatztasten info und source (Quellenmenü)
- **Ambilight** (Schalter) und **Ambilight-Stil** (Auswahl aus den vom Fernseher gemeldeten Stilen), sofern unterstützt
- **Erreichbar** (Konnektivität)
- Diagnose (standardmäßig deaktiviert): Modell, Softwareversion, API-Version

Mehrere Fernseher sind möglich (höchstens 20). Ist ein Fernseher nicht erreichbar (aus, im Tiefschlaf), sind seine Fähigkeiten „nicht verfügbar“ (Grund: keine Antwort); im Log steht eine Zeile je Zustandswechsel. Befehle lesen den Zustand sofort und nach 2 s noch einmal neu.

## Hinzufügen

„Gerät hinzufügen“ → „Philips-Fernseher“: Das Plugin sucht per SSDP in den privaten IPv4-Netzen des Hosts nach Philips-/TP-Vision-Geräten und prüft, ob die JointSpace-API antwortet. Bei „Koppeln“ zeigt der Fernseher einen PIN, den man eingibt. Ein falscher PIN gilt als verbraucht, der Fernseher zeigt beim nächsten „Koppeln“ einen neuen. Die Adresse von Hand einzugeben ist nur ein Ausweg unter „Weitere Angaben (optional)“. Die Seite „Philips TV“ unter Erweiterungen listet die gekoppelten Fernseher (nach Name sortiert) und entfernt sie.

Ältere Geräte (HTTP, Port 1925) brauchen keine Kopplung und werden sofort hinzugefügt.

## Sicherheit

- Der PIN wird nur für die Kopplung verwendet und nirgends gespeichert, geloggt oder zurückgegeben.
- Geräte-ID und Auth-Key der Kopplung liegen in `tvs.json` im Datenverzeichnis des Plugins (atomar geschrieben, Modus 0600), nie in Logs, Fähigkeiten oder Aktionsergebnissen.
- Der Fernseher nutzt ein selbstsigniertes Zertifikat. Es wird bei der Kopplung per SHA-256-Fingerabdruck festgehalten und danach bei jeder Verbindung geprüft; ändert es sich, meldet das Plugin „Zertifikat geändert“ und verlangt eine neue Kopplung. Beim Koppeln selbst gilt Trust-on-first-use, abgesichert durch den PIN am Bildschirm.
- Verbindungen gehen nur zu Adressen des lokalen Netzes (privat, Loopback, Link-Local; auch nach Namensauflösung), mit Zeitlimits und Größenbegrenzung; Weiterleitungen werden nicht verfolgt.
- Der gemeinsame Schlüssel der JointSpace-Kopplung (Signatur und Entschlüsselung der Felder in `/system`) ist bei allen Fernsehern gleich und öffentlich dokumentiert; er ist kein Geheimnis.

## Was geprüft ist und was nicht

Geprüft (Tests gegen Fakes, ohne echten Fernseher): Digest-Anmeldung (RFC-2617-Vektor und Retry), Kopplung samt falschem/abgelaufenem PIN, Speichern und Wiederherstellen, Zustände und Zuordnung (Lautstärke-Skalierung, Sender nach Preset, Apps/Stile sortiert), alle Befehle, Offline/Wiederkehr mit einer Logzeile, abgelehnte Anmeldung, geändertes Zertifikat, ältere API ohne Kopplung, SSDP-Suche, Geheimnisse nicht in Logs/Ergebnissen, Sandbox-Regeln der Seite, Texte de/en.

**Nicht gegen einen echten Fernseher getestet.** Die Endpunkte, Tastennamen (`Play`, `Pause`, `Next`, `CursorUp`, `ChannelStepUp` …) und Antwortformate stammen aus der öffentlichen Beschreibung der API und dem Open-Source-Projekt `ha-philipsjs` (MIT, nur zum Verständnis gelesen). Annahmen:

- Einschalten aus dem Standby klappt nur, wenn der Fernseher das Netzwerk im Standby offen hält („Über WLAN/LAN einschalten“). Im Tiefschlaf antwortet er nicht und lässt sich nicht einschalten.
- Android-TVs bieten keine Quellenliste über die API (HDMI läuft dort über Intents); dort gibt es keine Quellen-Auswahl, nur die Taste `source` („Quellenmenü“). Auch `media_title` zeigt bei HDMI-Eingängen den zuletzt gewählten Sender.
- Sendernamen/Apps werden alle 10 Minuten neu gelesen.
- Ältere API (v1): kein Powerstate – „Ein“ ist erreichbar, Ausschalten sendet die Standby-Taste, Einschalten ist nicht möglich; kein Ambilight, keine Apps.
- Benötigt HomeSphere ab v0.8.3 (Media-Player-Befehle `mute`, `select_source`, `play_media`, `send_key`); ältere Kerne bieten sie nicht an.
- Die Tasten play_pause, volume_up und volume_down (`PlayPause`, `VolumeUp`, `VolumeDown`) sind wie die übrigen Tastennamen aus der API-Beschreibung abgeleitet, nicht am Gerät geprüft.

## Docker

Die Suche per SSDP (Multicast) braucht Zugriff auf das Heimnetz: HomeSphere im Docker-Container mit Host-Netzwerk betreiben (`network_mode: host`). Ohne Host-Netzwerk bleibt die Suche leer; dann die Adresse unter „Weitere Angaben“ eintragen.

## Konfiguration

`poll_seconds` (3–300, Standard 10): Intervall der Statusabfrage.

## Installation

Verwaltung → Erweiterungen → Plugins → „Von GitHub installieren“ (Release-Pakete für linux/amd64, linux/arm64, darwin/arm64).

## Entwicklung

```sh
make build            # baut plugin/plugin-philipstv
make test
make check SMARTHOME=/pfad/zu/smarthome   # prüft das Paket mit `market pack`
make package SMARTHOME=/pfad/zu/smarthome
```

Das SDK kommt über `go.work` (`replace`, nicht `use`) aus dem lokalen HomeSphere-Checkout. Ein Release entsteht bei einem Tag `v<Version aus plugin/plugin.yaml>`.
