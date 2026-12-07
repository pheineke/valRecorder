# ValRecorder

Nimmt Valorant-Matches auf dem Windows-PC automatisch auf und stellt sie auf dem Pi als VODs bereit.

- Website: **http://192.168.1.50:8742** (Aufnahmen, Einstellungen, Download des Windows-Programms)
- OBS-Alternative: SRT auf **udp/8743** (Anleitung auf der Download-Seite)

## Betrieb

```sh
docker compose up -d --build     # bauen + starten (baut auch ValRecorder.exe)
docker logs -f valrecorder       # Server-Log
```

Daten liegen in `./data` (`vods/<id>/video.mp4`, `mic.m4a`, `meta.json`, `settings.json`).
Fällt der freie Platz unter 10 GB, löscht der Server die ältesten fertigen VODs.

Andere Server-Adresse für die .exe: `SERVER_URL` in `docker-compose.yml` ändern und neu bauen,
oder auf dem PC `%LOCALAPPDATA%\ValRecorder\config.json` bearbeiten.

## Aufbau

| Teil | Pfad | Aufgabe |
|---|---|---|
| Server | `server/` | Go, nimmt Segmente an, remuxt (`-c copy`) zu MP4, Website, SRT-Ingest |
| Client | `client/` | Go/Windows: Riot-Client-Presence → Match-Start/-Ende/Runden, ffmpeg (gfxcapture, Fallback ddagrab), WASAPI Prozess-Loopback (Spielton) + Mikro, Upload |

Windows-Client: Tray-Menü → „Fenster öffnen“ zeigt Status, Protokoll und alle Einstellungen
(lokale Web-Oberfläche auf 127.0.0.1 mit Zufalls-Token, angezeigt in einem eigenen Fenster mit eingebettetem WebView2 – es wird kein Browser gestartet).
Die folgenden `config.json`-Optionen sind dort ebenfalls einstellbar.

Ton und Bild versetzt? In `%LOCALAPPDATA%\ValRecorder\config.json` z.B. `"audio_offset_ms": -300`
eintragen (negativ = Ton früher), Programm über das Tray-Menü beenden und neu starten.

Übertragung (Einstellungsseite): „Zwischenspeichern“ (Standard) schreibt 10-s-Stücke auf die
PC-Platte und lädt sie hoch – übersteht lange Netzwerkausfälle. „Direkt streamen“ schickt die
Aufnahme live per HTTP (`POST /api/sessions/{id}/stream`, MPEG-TS) ohne Festplatte; der Pi
zerlegt sie selbst. Netzwerkausfälle bis ~1 min werden im RAM überbrückt, längere fehlen im Video.

Uploads werden gleichmäßig auf 1,5 × Bitrate gedrosselt (volle Geschwindigkeit verursachte
alle 10 s RTT-Spikes im Spiel). Anpassen per `"upload_limit_kbps"` in `config.json`
(z.B. `20000`; `-1` = ungedrosselt).

Ruckler im Spiel? `"capture": "dda"` erzwingt Monitor-Aufnahme statt Fensteraufnahme
(`"gfx"` = nur Fenster, leer = Fenster mit Monitor als Fallback). ffmpeg läuft mit
niedriger Priorität.

Windows-Client: Log unter `%LOCALAPPDATA%\ValRecorder\valrecorder.log` und `ffmpeg.log`.

## Entwicklung

```sh
scripts/go.sh server test ./...                       # Server-Tests (inkl. ffmpeg/SRT)
scripts/go.sh client test ./...                       # Client-Logik + ffmpeg-Pipeline
GOOS=windows GOARCH=amd64 scripts/go.sh client vet ./...
scripts/simulate.sh http://localhost:8742 finish       # simuliert einen Client-Upload
```
