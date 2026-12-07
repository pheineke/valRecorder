package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeBackend struct {
	mu        sync.Mutex
	cfg       uiConfig
	remote    *API
	border    int
	site      int
	restarted int
	recording bool
	updServer string
	installed string
}

func (f *fakeBackend) State() UIState {
	return UIState{Status: "Valorant läuft – warte auf Match", Icon: "game", Log: []string{"a", "b"}}
}
func (f *fakeBackend) Config() uiConfig { f.mu.Lock(); defer f.mu.Unlock(); return f.cfg }
func (f *fakeBackend) SetConfig(c uiConfig) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cfg = c
	return nil
}
func (f *fakeBackend) Remote() *API { return f.remote }
func (f *fakeBackend) OpenBorderSettings() error {
	f.mu.Lock()
	f.border++
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) OpenSite() { f.mu.Lock(); f.site++; f.mu.Unlock() }
func (f *fakeBackend) Restart()  { f.mu.Lock(); f.restarted++; f.mu.Unlock() }
func (f *fakeBackend) CheckUpdate(server string) (UpdateInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updServer = server
	return UpdateInfo{Server: server, Current: "old", Version: "new", Available: true}, nil
}
func (f *fakeBackend) InstallUpdate(server string) (UpdateInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recording {
		return UpdateInfo{}, errRecording
	}
	f.installed = server
	return UpdateInfo{Server: server, Current: "old", Version: "new", Available: true}, nil
}

func newTestUI(t *testing.T, piURL string) (*fakeBackend, *uiServer, *httptest.Server) {
	t.Helper()
	b := &fakeBackend{cfg: uiConfig{config: config{Server: "http://pi:8742"}, Autostart: true},
		remote: &API{Base: piURL, HC: &http.Client{Timeout: time.Second}}}
	u := newUIServer(b)
	ts := httptest.NewServer(u.Handler())
	t.Cleanup(ts.Close)
	return b, u, ts
}

func uiReq(t *testing.T, method, url, token string, body any) (int, string) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, r)
	if token != "" {
		req.Header.Set("X-Token", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

func TestUIServesWindowPage(t *testing.T) {
	_, _, ts := newTestUI(t, "")
	c, body := uiReq(t, "GET", ts.URL+"/", "", nil)
	if c != 200 || !strings.Contains(body, "ValRecorder") {
		t.Fatalf("index: %d", c)
	}
}

// Any website open in the user's browser could call localhost: every API call
// needs the random token from the window URL.
func TestUIRequiresToken(t *testing.T) {
	_, u, ts := newTestUI(t, "")
	for _, p := range []string{"/api/state", "/api/config", "/api/remote"} {
		if c, _ := uiReq(t, "GET", ts.URL+p, "", nil); c != 403 {
			t.Errorf("%s without token: %d, want 403", p, c)
		}
		if c, _ := uiReq(t, "GET", ts.URL+p, "wrong", nil); c != 403 {
			t.Errorf("%s wrong token: %d, want 403", p, c)
		}
	}
	if c, _ := uiReq(t, "GET", ts.URL+"/api/state", u.token, nil); c != 200 {
		t.Fatalf("with token: %d", c)
	}
}

// DNS rebinding: a foreign host name pointing at 127.0.0.1 must be refused.
func TestUIRejectsForeignHost(t *testing.T) {
	_, u, ts := newTestUI(t, "")
	req, _ := http.NewRequest("GET", ts.URL+"/api/state", nil)
	req.Host = "evil.example:80"
	req.Header.Set("X-Token", u.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("foreign host: %d, want 403", resp.StatusCode)
	}
}

func TestUIStateAndBorderButton(t *testing.T) {
	b, u, ts := newTestUI(t, "")
	c, body := uiReq(t, "GET", ts.URL+"/api/state", u.token, nil)
	var s UIState
	_ = json.Unmarshal([]byte(body), &s)
	if c != 200 || s.Icon != "game" || len(s.Log) != 2 {
		t.Fatalf("state %d %s", c, body)
	}
	if c, _ := uiReq(t, "POST", ts.URL+"/api/border", u.token, nil); c != 200 || b.border != 1 {
		t.Fatalf("border: %d, calls %d", c, b.border)
	}
	if c, _ := uiReq(t, "POST", ts.URL+"/api/restart", u.token, nil); c != 200 {
		t.Fatalf("restart: %d", c)
	}
	time.Sleep(50 * time.Millisecond)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.restarted != 1 {
		t.Fatal("restart not triggered")
	}
}

func TestUIConfigRoundTripAndValidation(t *testing.T) {
	b, u, ts := newTestUI(t, "")
	c, body := uiReq(t, "GET", ts.URL+"/api/config", u.token, nil)
	if c != 200 || !strings.Contains(body, `"server":"http://pi:8742"`) || !strings.Contains(body, `"autostart":true`) {
		t.Fatalf("GET config %d %s", c, body)
	}
	good := map[string]any{"server": "http://192.168.1.50:8742", "capture": "dda", "audio_offset_ms": -250, "upload_limit_kbps": 20000, "autostart": false}
	if c, body := uiReq(t, "PUT", ts.URL+"/api/config", u.token, good); c != 200 {
		t.Fatalf("PUT good config %d %s", c, body)
	}
	got := b.Config()
	if got.Capture != "dda" || got.AudioOffsetMs != -250 || got.UploadLimitKbps != 20000 || got.Autostart || got.Server != "http://192.168.1.50:8742" {
		t.Fatalf("saved %+v", got)
	}
	for _, bad := range []map[string]any{
		{"server": "192.168.1.50:8742"},                       // no scheme
		{"server": "http://pi:8742", "capture": "screen"},      // unknown method
		{"server": "http://pi:8742", "audio_offset_ms": 99999}, // absurd offset
		{"server": "http://pi:8742", "upload_limit_kbps": 50},  // below any sane bitrate
		{"server": "http://pi:8742", "upload_limit_kbps": -5},  // only -1 means unlimited
	} {
		if c, _ := uiReq(t, "PUT", ts.URL+"/api/config", u.token, bad); c != 400 {
			t.Errorf("PUT %v: %d, want 400", bad, c)
		}
	}
	if b.Config().Capture != "dda" {
		t.Fatal("invalid config was saved")
	}
}

func TestUIRemoteSettingsProxy(t *testing.T) {
	var mu sync.Mutex
	saved := `{"width":1920,"height":1080,"fps":60,"bitrate_kbps":8000,"transport":"segments"}`
	pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "PUT" {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), `"fps":7`) {
				http.Error(w, "ungültige Einstellungen", 400)
				return
			}
			saved = string(b)
		}
		fmt.Fprint(w, saved)
	}))
	defer pi.Close()
	_, u, ts := newTestUI(t, pi.URL)
	c, body := uiReq(t, "GET", ts.URL+"/api/remote", u.token, nil)
	if c != 200 || !strings.Contains(body, `"transport":"segments"`) {
		t.Fatalf("GET remote %d %s", c, body)
	}
	s := Settings{Width: 2560, Height: 1440, FPS: 60, BitrateKbps: 12000, Transport: "stream"}
	if c, body := uiReq(t, "PUT", ts.URL+"/api/remote", u.token, s); c != 200 || !strings.Contains(body, `"transport":"stream"`) {
		t.Fatalf("PUT remote %d %s", c, body)
	}
	s.FPS = 7
	if c, body := uiReq(t, "PUT", ts.URL+"/api/remote", u.token, s); c != 400 || !strings.Contains(body, "ungültige Einstellungen") {
		t.Fatalf("PUT invalid remote %d %s", c, body)
	}
	pi.Close()
	if c, _ := uiReq(t, "GET", ts.URL+"/api/remote", u.token, nil); c != 502 {
		t.Fatalf("Pi down: %d, want 502", c)
	}
}

func TestLogRingKeepsLastLines(t *testing.T) {
	r := newLogRing(3)
	fmt.Fprint(r, "one\ntwo\nthr")
	fmt.Fprint(r, "ee\nfour\n")
	got := strings.Join(r.Lines(), "|")
	if got != "two|three|four" {
		t.Fatalf("lines %q", got)
	}
}

func TestUIOpenSiteButton(t *testing.T) {
	b, u, ts := newTestUI(t, "")
	if c, _ := uiReq(t, "POST", ts.URL+"/api/open-site", u.token, nil); c != 200 {
		t.Fatalf("open-site: %d", c)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.site != 1 {
		t.Fatal("website not opened")
	}
}
