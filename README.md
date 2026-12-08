# ValRecorder

Nimmt Valorant-Matches auf dem Windows-PC automatisch auf und stellt sie auf dem Pi als VODs bereit.

- Website: **die Adresse aus `SERVER_URL` in `.env`** (Aufnahmen, Einstellungen, Download des Windows-Programms)
- OBS-Alternative: SRT auf **udp/8743** (Anleitung auf der Download-Seite)

## Betrieb

```sh
cp .env.example .env            # einmalig: SERVER_URL = Adresse des Pi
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

## Update

Im Fenster unter Programm → Update: IP und Port des Pi eintragen, „Nach Update suchen“,
„Update installieren“. Das Programm vergleicht seine exe per SHA-256 mit dem Build, den
der Pi ausliefert (`GET /api/client`). Es lädt `/download/ValRecorder.exe`, prüft die
Prüfsumme, benennt die laufende exe in `.old` um, setzt die neue ein und startet neu.
Während einer Aufnahme wird nicht aktualisiert. Zusätzlich prüft das Programm alle 3 Stunden
selbst und zeigt im Tray-Menü und in der Seitenleiste an, wenn ein Update bereitliegt.

## Matchdaten

Das Windows-Programm holt nach jedem Match über den eingeloggten Riot-Client die Matchdaten
(Agent, K/D/A, ACS, HS%, Scoreboard) und hängt sie an das Video (`PUT /api/vods/{id}/match`).
Zugeordnet wird über die Startzeit (Matchbeginn −3 bis +10 Minuten nach Aufnahmestart).
Es läuft minütlich, solange der Riot-Client offen ist, und holt auch ältere Aufnahmen
(bis 14 Tage) nach. Genutzt werden die inoffiziellen Riot-Endpunkte (`match-history`,
`match-details`), wie sie auch Tracker-Seiten verwenden. Der Pi speichert die Rohdaten
(`match.json`) und baut die Zusammenfassung beim Start neu. Agent-Bilder kommen von
valorant-api.com, verkleinert auf 128 px und gecacht unter `DATA_DIR/agents`.

## Entwicklung

```sh
scripts/go.sh server test ./...                       # Server-Tests (inkl. ffmpeg/SRT)
scripts/go.sh client test ./...                       # Client-Logik + ffmpeg-Pipeline
GOOS=windows GOARCH=amd64 scripts/go.sh client vet ./...
scripts/simulate.sh http://localhost:8742 finish       # simuliert einen Client-Upload
```
