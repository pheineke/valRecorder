package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func newTestServer(t *testing.T) (*Server, *httptest.Server, chan string) {
	t.Helper()
	st := newTestStore(t)
	srv, err := NewServer(st)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan string, 4)
	srv.finalize = func(id string) { finished <- id }
	srv.agents = nil // tests never call valorant-api.com; set a fake where needed
	srv.media = nil
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, finished
}

func doJSON(t *testing.T, method, url string, body any, out any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, r)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		_ = json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func TestSettingsDefaultsAndUpdate(t *testing.T) {
	_, ts, _ := newTestServer(t)
	var s Settings
	if c := doJSON(t, "GET", ts.URL+"/api/settings", nil, &s); c != 200 {
		t.Fatal(c)
	}
	if s != (Settings{Width: 1920, Height: 1080, FPS: 60, BitrateKbps: 8000, Transport: "segments"}) {
		t.Fatalf("defaults %+v", s)
	}
	if c := doJSON(t, "PUT", ts.URL+"/api/settings", Settings{Width: 2560, Height: 1440, FPS: 60, BitrateKbps: 16000}, nil); c != 200 {
		t.Fatal(c)
	}
	doJSON(t, "GET", ts.URL+"/api/settings", nil, &s)
	if s.Width != 2560 || s.BitrateKbps != 16000 {
		t.Fatalf("not saved %+v", s)
	}
	if c := doJSON(t, "PUT", ts.URL+"/api/settings", Settings{Width: 1, Height: 1080, FPS: 60, BitrateKbps: 8000}, nil); c != 400 {
		t.Fatalf("invalid accepted: %d", c)
	}
}

func TestSessionLifecycleOverHTTP(t *testing.T) {
	srv, ts, finished := newTestServer(t)
	var created struct{ ID string }
	if c := doJSON(t, "POST", ts.URL+"/api/sessions", map[string]any{"started_at": "2026-12-07T21:30:00+01:00", "map": "Ascent", "mode": "Competitive"}, &created); c != 200 {
		t.Fatal(c)
	}
	req, _ := http.NewRequest("PUT", ts.URL+"/api/sessions/"+created.ID+"/segments/0", strings.NewReader("tsdata"))
	req.Header.Set("X-Duration", "10.01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("put segment: %v %v", err, resp.StatusCode)
	}
	if c := doJSON(t, "POST", ts.URL+"/api/sessions/"+created.ID+"/events", Event{Type: "round", T: 100, Ally: 1}, nil); c != 200 {
		t.Fatal(c)
	}
	var list []Meta
	doJSON(t, "GET", ts.URL+"/api/vods", nil, &list)
	if len(list) != 1 || list[0].Map != "Ascent" || list[0].Duration != 10.01 || len(list[0].Rounds) != 1 {
		t.Fatalf("list %+v", list)
	}
	pl := get(t, ts.URL+"/vods/"+created.ID+"/live.m3u8")
	if !strings.Contains(pl, "#EXTINF:10.010,") || !strings.Contains(pl, "seg_00000.ts") || strings.Contains(pl, "ENDLIST") {
		t.Fatalf("playlist:\n%s", pl)
	}
	if body := get(t, ts.URL+"/vods/"+created.ID+"/seg_00000.ts"); body != "tsdata" {
		t.Fatalf("segment body %q", body)
	}
	if c := doJSON(t, "POST", ts.URL+"/api/sessions/"+created.ID+"/finish", map[string]int{"ally": 13, "enemy": 9}, nil); c != 200 {
		t.Fatal(c)
	}
	if id := <-finished; id != created.ID {
		t.Fatal(id)
	}
	m, _ := srv.store.Get(created.ID)
	if m.Ally != 13 || m.Enemy != 9 {
		t.Fatalf("final score %+v", m)
	}
	if c := doJSON(t, "DELETE", ts.URL+"/api/vods/"+created.ID, nil, nil); c != 200 {
		t.Fatal(c)
	}
	if _, err := os.Stat(srv.store.Dir(created.ID)); err == nil {
		t.Fatal("dir not deleted")
	}
}

func TestPathTraversalRejected(t *testing.T) {
	_, ts, _ := newTestServer(t)
	resp, _ := http.Get(ts.URL + "/vods/..%2F..%2Fetc/passwd")
	if resp.StatusCode == 200 {
		t.Fatal("traversal served")
	}
	resp, _ = http.Get(ts.URL + "/vods/20261207-213000-abcd/../../settings.json")
	if resp.StatusCode == 200 {
		t.Fatal("traversal served")
	}
}

func get(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s: %d %s", url, resp.StatusCode, b)
	}
	return string(b)
}

func TestDownloadName(t *testing.T) {
	start := time.Date(2026, 12, 8, 23, 39, 0, 0, time.Local)
	m := Meta{StartedAt: start, Map: "Plummet", Mode: "Competitive",
		Match: &MatchSummary{Queue: "competitive", AgentName: "KAY/O"}}
	for file, want := range map[string]string{
		"video.mp4": "Valorant_2026-12-08_23-39_Plummet_Competitive_KAY-O.mp4",
		"nomic.mp4": "Valorant_2026-12-08_23-39_Plummet_Competitive_KAY-O_ohne-Mikro.mp4",
		"mic.m4a":   "Valorant_2026-12-08_23-39_Plummet_Competitive_KAY-O_Mikrofon.m4a",
	} {
		if got := downloadName(m, file); got != want {
			t.Errorf("%s: got %q, want %q", file, got, want)
		}
	}
	if got := downloadName(Meta{StartedAt: start}, "video.mp4"); got != "Valorant_2026-12-08_23-39.mp4" {
		t.Errorf("bare meta: got %q", got)
	}
	m.Mode = ""
	if got := downloadName(m, "video.mp4"); got != "Valorant_2026-12-08_23-39_Plummet_competitive_KAY-O.mp4" {
		t.Errorf("mode from queue: got %q", got)
	}
}
