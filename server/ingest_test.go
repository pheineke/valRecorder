package main

import (
	"fmt"
	"os/exec"
	"testing"
	"time"
)

func TestIngestSRTCreatesSessionAndFinishes(t *testing.T) {
	srv, _, finished := newTestServer(t)
	port := 18743
	url := fmt.Sprintf("srt://127.0.0.1:%d?mode=listener", port)
	done := make(chan error, 1)
	go func() { done <- ingestOnce(srv, url, t.TempDir(), 2) }()
	time.Sleep(500 * time.Millisecond)

	// Simulate OBS: 7 s stream with game + mic audio tracks.
	send := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-re",
		"-f", "lavfi", "-i", "testsrc=size=320x180:rate=30:duration=7",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=7",
		"-f", "lavfi", "-i", "sine=frequency=880:duration=7",
		"-map", "0:v", "-map", "1:a", "-map", "2:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "30", "-c:a", "aac",
		"-f", "mpegts", fmt.Sprintf("srt://127.0.0.1:%d?mode=caller", port))
	if out, err := send.CombinedOutput(); err != nil {
		t.Fatalf("sender: %v %s", err, out)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("ingest did not end after stream stopped")
	}
	var id string
	select {
	case id = <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("finalize not triggered")
	}
	m, err := srv.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if m.Source != "obs" || m.Mode != "OBS" || m.Status != StatusFinalizing {
		t.Fatalf("%+v", m)
	}
	if len(m.Segments) < 3 || m.Duration < 6 {
		t.Fatalf("segments %v duration %v", m.Segments, m.Duration)
	}
	if err := Finalize(srv.store, id); err != nil {
		t.Fatal(err)
	}
	m, _ = srv.store.Get(id)
	if !m.HasMic {
		t.Fatal("expected two audio tracks from OBS stream")
	}
}

func TestIngestNoStreamCreatesNoSession(t *testing.T) {
	srv, _, _ := newTestServer(t)
	// A listener that is never connected to: ffmpeg fails fast on a bad URL.
	_ = ingestOnce(srv, "srt://256.0.0.1:1?mode=listener", t.TempDir(), 2)
	if n := len(srv.store.List()); n != 0 {
		t.Fatalf("sessions created without stream: %d", n)
	}
}
