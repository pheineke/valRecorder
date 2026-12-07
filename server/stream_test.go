package main

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// makeTS writes a dur-second MPEG-TS clip with video and two audio tracks,
// as the client streams it in "stream" mode.
func makeTS(t *testing.T, dur string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "clip.ts")
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=size=320x180:rate=30:duration="+dur,
		"-f", "lavfi", "-i", "sine=frequency=440:duration="+dur,
		"-f", "lavfi", "-i", "sine=frequency=880:duration="+dur,
		"-map", "0:v", "-map", "1:a", "-map", "2:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "30", "-c:a", "aac", "-f", "mpegts", p)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	return p
}

func postStream(t *testing.T, url, file string) int {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	resp, err := http.Post(url, "video/mp2t", f)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestStreamEndpointSegmentsAndAppendsOnReconnect(t *testing.T) {
	srv, ts, _ := newTestServer(t)
	m, _ := srv.store.CreateSession(time.Now(), "Ascent", "Competitive")
	clip := makeTS(t, "12")
	url := ts.URL + "/api/sessions/" + m.ID + "/stream"

	if c := postStream(t, url, clip); c != 200 {
		t.Fatalf("first stream: %d", c)
	}
	m1, _ := srv.store.Get(m.ID)
	if len(m1.Segments) < 2 || m1.Duration < 11 || m1.Status != StatusRecording {
		t.Fatalf("after first stream: segments %v duration %v status %s", m1.Segments, m1.Duration, m1.Status)
	}
	// Reconnect after a network drop: the new stream continues the session.
	if c := postStream(t, url, clip); c != 200 {
		t.Fatalf("second stream: %d", c)
	}
	m2, _ := srv.store.Get(m.ID)
	if len(m2.Segments) != 2*len(m1.Segments) || m2.Duration < 2*m1.Duration-0.1 {
		t.Fatalf("after reconnect: segments %v (before %v)", m2.Segments, m1.Segments)
	}
	if err := Finalize(srv.store, m.ID); err != nil {
		t.Fatal(err)
	}
	if m3, _ := srv.store.Get(m.ID); m3.Status != StatusReady || !m3.HasMic || m3.Duration < 23 {
		t.Fatalf("finalized: %+v", m3)
	}
}

func TestStreamEndpointRejectsClosedAndUnknownSessions(t *testing.T) {
	srv, ts, _ := newTestServer(t)
	m, _ := srv.store.CreateSession(time.Now(), "", "")
	_ = srv.store.Update(m.ID, func(m *Meta) { m.Status = StatusFinalizing })
	clip := makeTS(t, "1")
	if c := postStream(t, ts.URL+"/api/sessions/"+m.ID+"/stream", clip); c != 409 {
		t.Fatalf("closed session: %d, want 409", c)
	}
	if c := postStream(t, ts.URL+"/api/sessions/20261207-213000-ffff/stream", clip); c != 404 {
		t.Fatalf("unknown session: %d, want 404", c)
	}
}

func TestSettingsTransport(t *testing.T) {
	_, ts, _ := newTestServer(t)
	var s Settings
	doJSON(t, "GET", ts.URL+"/api/settings", nil, &s)
	if s.Transport != "segments" {
		t.Fatalf("default transport %q, want segments", s.Transport)
	}
	ok := Settings{Width: 1920, Height: 1080, FPS: 60, BitrateKbps: 8000, Transport: "stream"}
	if c := doJSON(t, "PUT", ts.URL+"/api/settings", ok, nil); c != 200 {
		t.Fatalf("PUT stream: %d", c)
	}
	doJSON(t, "GET", ts.URL+"/api/settings", nil, &s)
	if s.Transport != "stream" {
		t.Fatalf("transport %q after PUT", s.Transport)
	}
	bad := ok
	bad.Transport = "carrier-pigeon"
	if c := doJSON(t, "PUT", ts.URL+"/api/settings", bad, nil); c != 400 {
		t.Fatalf("bad transport: %d, want 400", c)
	}
	// Old settings.json / clients without the field mean "segments".
	old := Settings{Width: 1920, Height: 1080, FPS: 60, BitrateKbps: 8000}
	if c := doJSON(t, "PUT", ts.URL+"/api/settings", old, nil); c != 200 {
		t.Fatalf("PUT without transport: %d", c)
	}
	doJSON(t, "GET", ts.URL+"/api/settings", nil, &s)
	if s.Transport != "segments" {
		t.Fatalf("transport %q, want segments", s.Transport)
	}
}
