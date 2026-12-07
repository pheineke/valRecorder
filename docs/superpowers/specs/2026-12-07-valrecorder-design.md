# ValRecorder – Design

## Intent
Valorant-Matches auf dem Windows-PC automatisch aufnehmen und auf dem Raspberry Pi als
VODs im Browser anschauen/herunterladen. Mikrofon auf separater Tonspur, damit Videos
ohne eigene Stimme (z.B. für YouTube) exportiert werden können.

## Goals
- Windows-Client (eine .exe), Autostart, unsichtbar mit Tray-Icon.
- Nimmt **nur Valorant** auf: Bild = Valorant-Fenster, Ton Spur 1 = nur Valorant-Prozess,
  Spur 2 = Mikrofon.
- Aufnahme **nur während Matches** (Agentenauswahl → zurück im Menü), erkannt über die
  lokale Riot-Client-API (Presence: sessionLoopState). Runden-Marker über Spielstand-Wechsel.
- Segmente (~10 s, MPEG-TS) werden während des Spiels hochgeladen; Retry bei Netzproblemen.
- Pi: Docker-Container, Port **8742**, LAN, kein Passwort.
  - VOD-Liste, neueste zuerst (Datum/Uhrzeit), Map/Modus/Endstand, LIVE-Badge.
  - Player mit Mikro-an/aus, Rundenkapitel zum Springen.
  - Downloads: komplett (2 Spuren), ohne Mikro (YouTube), Mikro einzeln.
  - Löschen-Button; Auto-Löschen ältester VODs bei < 10 GB frei.
  - Einstellungsseite: Auflösung/FPS/Bitrate (Default 1080p60, 8 Mbit/s); Client holt
    die Werte vor jeder Aufnahme.
  - Separate Seite `/download` für die .exe.

## Non-goals / Anti-goals
- Kein Transcoding auf dem Pi (RAM knapp) – nur Remux (`-c copy`).
- Keine Bilderkennung von "Match found"/"Victory".
- Kein Eingriff in Valorant (nur Lesen der lokalen Riot-Client-API) → kein Vanguard-Risiko.
- Kein Login, kein Internet-Zugriff.

## Approaches (gewählt: A)
- **A: Go-Client + ffmpeg** – eine .exe, auf dem Pi cross-kompiliert, ffmpeg übernimmt
  Capture (gfxcapture/ddagrab) + HW-Encoding (NVENC/AMF/QSV, Fallback x264).
- B: OBS + obs-websocket – robust, aber OBS-Installation/Setup nötig.
- C: C#/.NET – auf dem Pi nicht sinnvoll baubar.

## Architektur
### Client (`client/`, GOOS=windows)
- Installiert sich nach `%LOCALAPPDATA%\ValRecorder`, HKCU-Run-Key, Log `valrecorder.log`.
- Lädt ffmpeg (BtbN-Build) beim ersten Start herunter.
- Pollt Riot-Presence (lockfile) jede Sekunde → Zustandsautomat MENUS/PREGAME/INGAME.
- Aufnahme-Session: ffmpeg mit Video (gfxcapture auf VALORANT-Fenster, Fallback ddagrab)
  + 2 Audio-Eingängen per lokalem TCP (s16le 48k stereo), gespeist vom Go-Code:
  - Process-Loopback-WASAPI (ActivateAudioInterfaceAsync, PID von Valorant)
  - Mikrofon über WASAPI-Capture (Default-Kommunikationsgerät)
  - Lücken (Stille) werden anhand der Uhr mit Nullen aufgefüllt → A/V-Sync.
- Segment-Muxer → lokale .ts-Dateien → Upload-Queue (HTTP PUT) → lokal löschen nach 200 OK.
- Events (Rundenwechsel mit Zeitstempel, Map, Modus, Endstand) per POST an Server.

### Server (`server/`, Go, Docker)
- Daten in `/data/vods/<id>/` (Segmente, meta.json), nach Finish Remux zu `video.mp4`
  (faststart) + `mic.m4a`; "ohne Mikro"-Variante wird bei Bedarf erzeugt und gecacht.
- Während der Aufnahme: HLS-Playlist aus Segmenten für LIVE-Ansicht.
- Kaputte/abgebrochene Sessions: nach Timeout (z.B. 5 min ohne Segment) automatisch finalisieren.

## Getroffene Builder-Entscheidungen (meine Calls)
- Port 8742, Go für Server und Client, Segmentlänge 10 s, MPEG-TS.
- Kein Upload-Token (LAN, kein Passwort gewünscht).
- Server-URL wird beim Bau in die .exe eingebettet (Default `http://192.168.1.50:8742`),
  im Client per `config.json` überschreibbar.

## Nachtrag: OBS als Alternative (vom User gewünscht)
- Pi nimmt zusätzlich SRT-Streams an (Port **8743/udp**, Listener). OBS-Stream an → neue
  Session (Modus "OBS"), Stream aus → Finalisieren. Kein Transcoding: `-c copy` in HLS-Segmente
  der Session, also gleiche LIVE-/VOD-/Download-Pipeline.
- Mehrere Tonspuren via OBS "Benutzerdefinierte Ausgabe (FFmpeg)" (mpegts, Spur 1+2).
  RTMP wird nicht angeboten (nur 1 Tonspur).
- Keine Match-Erkennung im OBS-Weg. Anleitung auf der Download-Seite.
