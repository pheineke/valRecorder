# ValRecorder Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Windows-Client nimmt Valorant-Matches (Bild + Valorant-Ton + Mikro als 2. Spur) auf und lädt Segmente zum Pi; Pi-Server (Docker, :8742) bietet VODs, Live, Downloads, Einstellungen und die .exe an.

**Architecture:** Zwei Go-Programme in einem Repo. `server/` (linux/arm64, Docker, ffmpeg nur zum Remuxen). `client/` (windows/amd64, cross-kompiliert im Docker-Build, vom Server unter `/download/ValRecorder.exe` ausgeliefert). Gemeinsames Protokoll in `server/api.go` dokumentiert.

**Tech Stack:** Go 1.23 (golang:1.23-alpine), ffmpeg (alpine pkg) im Server, ffmpeg BtbN-Build auf Windows, getlantern/systray, golang.org/x/sys/windows, Vanilla HTML/JS + hls.js (vendored) im Frontend.

**Spec:** `docs/superpowers/specs/2026-12-07-valrecorder-design.md`

## Global Constraints
- Port 8742, Container `valrecorder`, restart unless-stopped, Volume `./data:/data`.
- Kein Transcoding auf dem Pi, nur `-c copy`. Container-Memory-Limit 256m.
- VOD-Sortierung: Startzeit absteigend.
- Auto-Löschen wenn freier Platz auf /data < 10 GB (ältestes fertiges VOD zuerst, nie LIVE).
- Defaults: 1920x1080, 60 fps, 8000 kbit/s; Segmentlänge 10 s; MPEG-TS; Audio AAC 48 kHz stereo, Spur 0 = Spiel, Spur 1 = Mikro.
- UI-Sprache Deutsch.

## Protokoll (Client → Server)
- `GET  /api/settings` → `{"width":1920,"height":1080,"fps":60,"bitrate_kbps":8000}`
- `POST /api/sessions` body `{"started_at":RFC3339,"map":"","mode":"","queue":""}` → `{"id":"20261207-213000-ab12"}`
- `PUT  /api/sessions/{id}/segments/{n}` body = rohe .ts-Bytes (n = 0-basiert, idempotent)
- `POST /api/sessions/{id}/events` body `{"type":"round","t":123.4,"ally":3,"enemy":2}` bzw. `{"type":"meta","map":..,"mode":..}`
- `POST /api/sessions/{id}/finish` body `{"segments":N,"ally":13,"enemy":9}` → Server finalisiert asynchron.

## Review Focus
- Fehlende Segmente (Upload kaputt) → Finalisieren mit vorhandenen Segmenten, Lücke loggen, nicht abbrechen.
- Client stürzt ab / PC aus → Session ohne finish: Server finalisiert nach 5 min Inaktivität.
- Riot Client nicht gestartet / lockfile fehlt → Client wartet, kein Crash, keine Aufnahme.
- Platte voll während LIVE → Auto-Löschen löscht nur fertige VODs.
- Doppelte Segment-Uploads (Retry nach Timeout) → überschreiben, kein Duplikat.

---

### Task 1: Server-Storage & API
**Files:** `server/main.go`, `server/store.go`, `server/api.go`, `server/finalize.go`, `server/cleanup.go`, `server/*_test.go`
- [ ] Tests: Session anlegen/Segmente PUT/finish → `vods/<id>/meta.json` status `ready`; Liste sortiert absteigend; idempotente Segmente; Stale-Session-Finalisierung; Cleanup-Auswahl (pure Funktion `pickDeletions(vods, freeBytes, minFree) []string`).
- [ ] Finalisieren: `concat:` Protokoll über Segmente → `video.mp4` (`-map 0 -c copy -movflags +faststart`), `mic.m4a` (`-map 0:a:1 -c copy`), `chapters` aus Events in meta.json.
- [ ] On-demand `nomic.mp4` (`-map 0:v -map 0:a:0 -c copy`), gecacht.
- [ ] Live: `/vods/{id}/live.m3u8` generiert aus Segmentliste (EVENT-Playlist).
- [ ] Commit.

### Task 2: Web-Frontend
**Files:** `server/web/index.html`, `vod.html`, `download.html`, `settings.html`, `app.css`, `app.js`, `hls.min.js`
- [ ] Liste (Datum/Uhrzeit, Dauer, Map, Modus, Endstand, Größe, LIVE-Badge), Player mit Mikro-Toggle (2. `<audio>` synchron), Rundenkapitel, Downloads, Löschen; Einstellungsseite; Download-Seite mit Anleitung.
- [ ] Verifikation mit Playwright gegen laufenden Container + Testsession aus Testvideo.
- [ ] Commit.

### Task 3: Windows-Client
**Files:** `client/main.go` (Tray, Install/Autostart), `client/riot.go` (lockfile+presence → State), `client/statemachine.go` (+test, pure), `client/recorder.go` (ffmpeg-Prozess, Encoder-Probe), `client/wasapi_windows.go` (Process-Loopback + Mic), `client/audiofeed.go` (+test: Stille-Auffüllung, pure), `client/uploader.go` (+test gegen httptest), `client/ffmpegdl.go`
- [ ] Tests (laufen auf Linux): Presence-JSON → State/Score; Zustandsautomat liefert Start/Round/Stop-Events; Audio-Feed füllt Lücken; Uploader retried und löscht nach 200.
- [ ] `GOOS=windows go vet ./... && go build` erfolgreich.
- [ ] Commit.

### Task 4: Docker & Deployment
**Files:** `Dockerfile` (stage1: client exe bauen; stage2: server bauen; stage3: alpine+ffmpeg), `docker-compose.yml`, `README.md`
- [ ] `docker compose up -d --build`; `curl :8742/api/settings`; End-to-End-Simulation: Segmente aus ffmpeg-Testquelle (2 Audiospuren) hochladen, finish, VOD abspielbar.
- [ ] Commit.

### Task 5: OBS/SRT-Ingest (Nachtrag)
**Files:** `server/ingest.go`, `server/ingest_test.go`, Download-Seite (OBS-Anleitung), compose: `8743:8743/udp`
- [ ] Ingest-Schleife: `ffmpeg -i srt://0.0.0.0:8743?mode=listener -map 0 -c copy -f hls -hls_time 10 -hls_list_size 0 -hls_segment_filename <tmp>/seg_%05d.ts <tmp>/index.m3u8`; Segmente werden aus der Playlist gelesen und per `Store.PutSegment` übernommen; bei ffmpeg-Ende → `Finish`.
- [ ] Test: `parseM3U8` (pure) liefert Segmentnamen+Dauern; Integrationstest: ffmpeg-Testquelle → srt://127.0.0.1 → Session wird `ready`.
