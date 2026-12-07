package main

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strings"
)

// The ValRecorder window: a small local web UI (127.0.0.1 only) shown in an
// Edge app window. Every API call needs the random token from the window URL,
// so other websites in the user's browser cannot change settings.

//go:embed ui
var uiFS embed.FS

// UIState is what the window shows live.
type UIState struct {
	Version   string   `json:"version"`
	Update    string   `json:"update,omitempty"` // version available on the Pi
	Status    string   `json:"status"`
	Icon      string   `json:"icon"` // idle | game | rec | warn
	Recording bool     `json:"recording"`
	Map       string   `json:"map"`
	Mode      string   `json:"mode"`
	Ally      int      `json:"ally"`
	Enemy     int      `json:"enemy"`
	Seconds   float64  `json:"seconds"`   // recording length so far
	Encoder   string   `json:"encoder"`   // e.g. h264_nvenc
	Capture   string   `json:"capture"`   // method in use: gfx | dda
	Win10     bool     `json:"win10"`     // no setting to hide the yellow capture border
	Transport string   `json:"transport"` // segments | stream
	PendingMB float64  `json:"pending_mb"`
	Log       []string `json:"log"`
}

// uiConfig is the PC config plus the autostart switch (stored in the registry).
type uiConfig struct {
	config
	Autostart bool `json:"autostart"`
}

type uiBackend interface {
	State() UIState
	Config() uiConfig
	SetConfig(uiConfig) error
	Remote() *API // Pi API with a short timeout
	OpenBorderSettings() error
	OpenSite() // the recordings website on the Pi
	Restart()
	CheckUpdate(server string) (UpdateInfo, error)
	InstallUpdate(server string) (UpdateInfo, error) // errRecording while a match is recorded
}

type uiServer struct {
	b     uiBackend
	token string
}

func newUIServer(b uiBackend) *uiServer {
	var t [16]byte
	_, _ = rand.Read(t[:])
	return &uiServer{b: b, token: hex.EncodeToString(t[:])}
}

// Start listens on a random localhost port and returns the window URL.
func (u *uiServer) Start() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	go func() { _ = http.Serve(l, u.Handler()) }()
	return "http://" + l.Addr().String() + "/#" + u.token, nil
}

func localHost(host string) bool {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	return h == "127.0.0.1" || h == "localhost"
}

func (u *uiServer) Handler() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(uiFS, "ui")
	mux.Handle("GET /", http.FileServer(http.FS(sub)))

	api := func(pattern string, h func(w http.ResponseWriter, r *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Token")), []byte(u.token)) != 1 {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			h(w, r)
		})
	}
	api("GET /api/state", func(w http.ResponseWriter, r *http.Request) { writeUIJSON(w, u.b.State()) })
	api("GET /api/config", func(w http.ResponseWriter, r *http.Request) { writeUIJSON(w, u.b.Config()) })
	api("PUT /api/config", func(w http.ResponseWriter, r *http.Request) {
		var c uiConfig
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			http.Error(w, "ungültige Daten", http.StatusBadRequest)
			return
		}
		c.Server = strings.TrimRight(strings.TrimSpace(c.Server), "/")
		if err := c.validate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := u.b.SetConfig(c); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeUIJSON(w, u.b.Config())
	})
	api("GET /api/remote", func(w http.ResponseWriter, r *http.Request) {
		s, err := u.b.Remote().Settings()
		if err != nil {
			remoteErr(w, err)
			return
		}
		writeUIJSON(w, s)
	})
	api("PUT /api/remote", func(w http.ResponseWriter, r *http.Request) {
		var s Settings
		if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
			http.Error(w, "ungültige Daten", http.StatusBadRequest)
			return
		}
		out, err := u.b.Remote().PutSettings(s)
		if err != nil {
			remoteErr(w, err)
			return
		}
		writeUIJSON(w, out)
	})
	api("POST /api/border", func(w http.ResponseWriter, r *http.Request) {
		if err := u.b.OpenBorderSettings(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeUIJSON(w, map[string]bool{"ok": true})
	})
	api("POST /api/open-site", func(w http.ResponseWriter, r *http.Request) {
		u.b.OpenSite()
		writeUIJSON(w, map[string]bool{"ok": true})
	})
	updateReq := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		var req struct {
			Server string `json:"server"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
		server, err := normalizeServer(req.Server)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return "", false
		}
		return server, true
	}
	api("POST /api/update/check", func(w http.ResponseWriter, r *http.Request) {
		server, ok := updateReq(w, r)
		if !ok {
			return
		}
		info, err := u.b.CheckUpdate(server)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeUIJSON(w, info)
	})
	api("POST /api/update/install", func(w http.ResponseWriter, r *http.Request) {
		server, ok := updateReq(w, r)
		if !ok {
			return
		}
		info, err := u.b.InstallUpdate(server)
		if errors.Is(err, errRecording) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeUIJSON(w, info)
		if info.Available {
			go u.b.Restart()
		}
	})
	api("POST /api/restart", func(w http.ResponseWriter, r *http.Request) {
		writeUIJSON(w, map[string]bool{"ok": true})
		go u.b.Restart()
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !localHost(r.Host) { // DNS rebinding protection
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func writeUIJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// remoteErr passes the Pi's validation errors through; anything else means
// the Pi is unreachable.
func remoteErr(w http.ResponseWriter, err error) {
	var he *HTTPError
	if errors.As(err, &he) && he.Code < 500 {
		http.Error(w, he.Msg, he.Code)
		return
	}
	http.Error(w, "Pi nicht erreichbar: "+err.Error(), http.StatusBadGateway)
}
