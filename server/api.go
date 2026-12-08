package main

// HTTP API. Protocol (client -> server):
//   GET  /api/settings                        -> Settings
//   PUT  /api/settings                        <- Settings
//   POST /api/sessions                        <- {"started_at","map","mode"} -> {"id"}
//   PUT  /api/sessions/{id}/segments/{n}      <- raw .ts bytes, header X-Duration: seconds
//   POST /api/sessions/{id}/stream            <- live MPEG-TS (chunked), "stream" transport
//   POST /api/sessions/{id}/events            <- Event
//   POST /api/sessions/{id}/finish            <- {"ally","enemy"}
//   GET  /api/vods                            -> []Meta (newest first)
//   PUT  /api/vods/{id}/match                 <- {"puuid","match"} Riot match-details (match.go)
//   GET  /api/vods/{id}/match                 -> {"summary","players"}
//   DELETE /api/vods/{id}
//   GET  /vods/{id}/{video.mp4|mic.m4a|nomic.mp4|live.m3u8|seg_NNNNN.ts}[?dl=1]

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

type Settings struct {
	Width       int `json:"width"`
	Height      int `json:"height"`
	FPS         int `json:"fps"`
	BitrateKbps int `json:"bitrate_kbps"`
	// Transport: "segments" (client buffers 10 s pieces on disk and uploads
	// them, survives network drops) or "stream" (live HTTP stream, no disk).
	Transport string `json:"transport"`
}

var DefaultSettings = Settings{Width: 1920, Height: 1080, FPS: 60, BitrateKbps: 8000, Transport: "segments"}

// normalize fills defaults for fields older settings files and clients lack.
func (s Settings) normalize() Settings {
	if s.Transport == "" {
		s.Transport = "segments"
	}
	return s
}

func (s Settings) Valid() bool {
	return (s.Transport == "segments" || s.Transport == "stream") && s.Width >= 640 && s.Width <= 7680 && s.Height >= 360 && s.Height <= 4320 &&
		s.FPS >= 24 && s.FPS <= 240 && s.BitrateKbps >= 1000 && s.BitrateKbps <= 100000
}

type Server struct {
	store     *Store
	mu        sync.Mutex
	settings  Settings
	finalize  func(id string)
	agents    *Agents
	media     *Media
	ClientExe string // path to ValRecorder.exe
}

func NewServer(st *Store) (*Server, error) {
	srv := &Server{store: st, settings: DefaultSettings, agents: NewAgents("https://valorant-api.com", st.Root()),
		media: NewMedia("https://valorant-api.com", "https://media.valorant-api.com", st.Root())}
	if b, err := os.ReadFile(srv.settingsPath()); err == nil {
		var s Settings
		if json.Unmarshal(b, &s) == nil && s.normalize().Valid() {
			srv.settings = s.normalize()
		}
	}
	srv.finalize = func(id string) {
		go func() {
			_ = Finalize(st, id)
			srv.Cleanup()
		}()
	}
	return srv, nil
}

func (srv *Server) settingsPath() string { return filepath.Join(srv.store.Root(), "settings.json") }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// httpErr maps store errors to status codes. 5xx means "temporary, retry"
// for the client; it must never be used for I/O failures like a full disk.
func httpErr(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch err {
	case ErrNotFound:
		code = http.StatusNotFound
	case ErrSessionClosed:
		code = http.StatusConflict
	case ErrBadRequest:
		code = http.StatusBadRequest
	}
	if code >= 500 {
		log.Printf("error: %v", err)
	}
	http.Error(w, err.Error(), code)
}

var vodFileRe = regexp.MustCompile(`^(video\.mp4|mic\.m4a|nomic\.mp4|live\.m3u8|seg_\d{5}\.ts)$`)

func (srv *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		writeJSON(w, srv.settings)
	})
	mux.HandleFunc("PUT /api/settings", func(w http.ResponseWriter, r *http.Request) {
		var s Settings
		err := json.NewDecoder(r.Body).Decode(&s)
		s = s.normalize()
		if err != nil || !s.Valid() {
			http.Error(w, "ungültige Einstellungen", http.StatusBadRequest)
			return
		}
		srv.mu.Lock()
		srv.settings = s
		b, _ := json.Marshal(s)
		err = os.WriteFile(srv.settingsPath(), b, 0o644)
		srv.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		writeJSON(w, s)
	})

	mux.HandleFunc("POST /api/sessions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			StartedAt time.Time `json:"started_at"`
			Map       string    `json:"map"`
			Mode      string    `json:"mode"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.StartedAt.IsZero() {
			req.StartedAt = time.Now()
		}
		m, err := srv.store.CreateSession(req.StartedAt, req.Map, req.Mode)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		log.Printf("session %s started (%s %s)", m.ID, m.Map, m.Mode)
		writeJSON(w, map[string]string{"id": m.ID})
	})
	mux.HandleFunc("PUT /api/sessions/{id}/segments/{n}", func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(r.PathValue("n"))
		if err != nil {
			http.Error(w, "bad index", 400)
			return
		}
		dur, _ := strconv.ParseFloat(r.Header.Get("X-Duration"), 64)
		if err := srv.store.PutSegment(r.PathValue("id"), n, dur, r.Body); err != nil {
			httpErr(w, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/sessions/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
		if err := srv.handleStream(r.Context(), r.PathValue("id"), r.Body); err != nil {
			httpErr(w, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/sessions/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		var e Event
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if err := srv.store.AddEvent(r.PathValue("id"), e); err != nil {
			httpErr(w, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/sessions/{id}/finish", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var req struct{ Ally, Enemy *int }
		_ = json.NewDecoder(r.Body).Decode(&req)
		m, err := srv.store.Get(id)
		if err != nil {
			httpErr(w, err)
			return
		}
		if m.Status != StatusRecording {
			writeJSON(w, map[string]bool{"ok": true}) // idempotent
			return
		}
		_ = srv.store.Update(id, func(m *Meta) {
			if req.Ally != nil && req.Enemy != nil {
				m.Ally, m.Enemy = *req.Ally, *req.Enemy
			}
			m.Status = StatusFinalizing
		})
		log.Printf("session %s finished, finalizing", id)
		srv.finalize(id)
		writeJSON(w, map[string]bool{"ok": true})
	})

	mux.HandleFunc("GET /api/vods", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, srv.store.List())
	})
	mux.HandleFunc("GET /api/vods/{id}", func(w http.ResponseWriter, r *http.Request) {
		m, err := srv.store.Get(r.PathValue("id"))
		if err != nil {
			httpErr(w, err)
			return
		}
		writeJSON(w, m)
	})
	mux.HandleFunc("DELETE /api/vods/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := srv.store.Delete(r.PathValue("id")); err != nil {
			httpErr(w, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /api/disk", func(w http.ResponseWriter, r *http.Request) {
		free, total := diskSpace(srv.store.Root())
		writeJSON(w, map[string]int64{"free": free, "total": total, "min_free": MinFreeBytes})
	})

	mux.HandleFunc("PUT /api/vods/{id}/match", srv.putMatch)
	mux.HandleFunc("GET /api/vods/{id}/match", srv.getMatch)
	mux.HandleFunc("PUT /api/vods/{id}/rr", srv.putRR)
	mux.HandleFunc("GET /agents/{file}", srv.serveAgentIcon)
	mux.HandleFunc("GET /agents/full/{file}", srv.serveAgentIcon)
	mux.HandleFunc("GET /api/ranks", srv.serveRanks)
	mux.HandleFunc("GET /ranks/{file}", srv.serveRankIcon)
	mux.HandleFunc("GET /cards/{file}", srv.serveCard)
	mux.HandleFunc("GET /maps/{file}", srv.serveMapImage)
	mux.HandleFunc("GET /weapons/{file}", srv.serveWeaponIcon)
	mux.HandleFunc("GET /cards/small/{file}", srv.serveCard)
	mux.HandleFunc("GET /vods/{id}/{file}", srv.serveVodFile)

	mux.HandleFunc("GET /api/client", srv.clientInfo)
	mux.HandleFunc("GET /download/ValRecorder.exe", func(w http.ResponseWriter, r *http.Request) {
		if srv.ClientExe == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="ValRecorder.exe"`)
		http.ServeFile(w, r, srv.ClientExe)
	})

	sub, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(sub))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vod", "/download", "/settings":
			r.URL.Path += ".html"
		}
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
	return logRequests(mux)
}

func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			log.Printf("%s %s", r.Method, r.URL.Path)
		}
		h.ServeHTTP(w, r)
	})
}

func (srv *Server) serveVodFile(w http.ResponseWriter, r *http.Request) {
	id, file := r.PathValue("id"), r.PathValue("file")
	if !idRe.MatchString(id) || !vodFileRe.MatchString(file) {
		http.NotFound(w, r)
		return
	}
	m, err := srv.store.Get(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(srv.store.Dir(id), file)
	switch file {
	case "live.m3u8":
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte(livePlaylist(m)))
		return
	case "nomic.mp4":
		if path, err = NoMic(srv.store, id); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
	}
	// Name the file even when it is not a ?dl=1 link: the video player's own
	// download menu fetches the plain URL and would otherwise save "video.mp4".
	if file == "video.mp4" || file == "nomic.mp4" || file == "mic.m4a" {
		disp := "inline"
		if r.URL.Query().Get("dl") == "1" {
			disp = "attachment"
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename="%s"`, disp, downloadName(m, file)))
	}
	http.ServeFile(w, r, path)
}

func downloadName(m Meta, file string) string {
	name := "Valorant_" + m.StartedAt.Local().Format("2006-01-02_15-04")
	mode, agent := m.Mode, ""
	if m.Match != nil {
		if mode == "" {
			mode = m.Match.Queue
		}
		agent = m.Match.AgentName
	}
	for _, part := range []string{m.Map, mode, agent} {
		if part != "" {
			name += "_" + safeName(part)
		}
	}
	switch file {
	case "mic.m4a":
		return name + "_Mikrofon.m4a"
	case "nomic.mp4":
		return name + "_ohne-Mikro.mp4"
	}
	return name + filepath.Ext(file)
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '-'
	}, s)
}

// livePlaylist builds an HLS EVENT playlist from the received segments.
func livePlaylist(m Meta) string {
	var b strings.Builder
	target := 1.0
	for _, d := range m.Segments {
		if d > target {
			target = d
		}
	}
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:0\n", int(target+0.999))
	gap := false
	for n, d := range m.Segments {
		if d <= 0 {
			gap = true
			continue
		}
		if gap {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
			gap = false
		}
		fmt.Fprintf(&b, "#EXTINF:%.3f,\n%s\n", d, SegName(n))
	}
	if m.Status != StatusRecording {
		b.WriteString("#EXT-X-ENDLIST\n")
	}
	return b.String()
}
