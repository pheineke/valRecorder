package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func putSeg(t *testing.T, url string) int {
	t.Helper()
	req, _ := http.NewRequest("PUT", url, strings.NewReader("x"))
	req.Header.Set("X-Duration", "10")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestSegmentAfterFinishIs409(t *testing.T) {
	srv, ts, _ := newTestServer(t)
	m, _ := srv.store.CreateSession(time.Now(), "", "")
	_ = srv.store.Update(m.ID, func(mm *Meta) { mm.Status = StatusReady })
	if c := putSeg(t, ts.URL+"/api/sessions/"+m.ID+"/segments/0"); c != http.StatusConflict {
		t.Fatalf("got %d want 409", c)
	}
}

func TestSegmentIOErrorIs5xx(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores permissions")
	}
	srv, ts, _ := newTestServer(t)
	m, _ := srv.store.CreateSession(time.Now(), "", "")
	_ = os.Chmod(srv.store.Dir(m.ID), 0o555)
	defer os.Chmod(srv.store.Dir(m.ID), 0o755)
	if c := putSeg(t, ts.URL+"/api/sessions/"+m.ID+"/segments/0"); c < 500 {
		t.Fatalf("got %d want 5xx (client must retry)", c)
	}
}

func TestStartupGivesRecordingSessionsGrace(t *testing.T) {
	srv, _, finished := newTestServer(t)
	m, _ := srv.store.CreateSession(time.Now(), "", "")
	_ = srv.store.Update(m.ID, func(mm *Meta) { mm.LastActivity = time.Now().Add(-time.Hour) })
	srv.Maintain(true)
	select {
	case id := <-finished:
		t.Fatalf("finalized %s right after server restart", id)
	default:
	}
	got, _ := srv.store.Get(m.ID)
	if got.Status != StatusRecording {
		t.Fatalf("status %s", got.Status)
	}
}

func TestFinalizeIdempotentWhenVideoExists(t *testing.T) {
	s := newTestStore(t)
	m, _ := s.CreateSession(time.Now(), "", "")
	paths, durs := makeSegments(t, 6, 2)
	uploadAll(t, s, m.ID, paths, durs, -1)
	if err := Finalize(s, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := Finalize(s, m.ID); err != nil {
		t.Fatalf("second finalize: %v", err)
	}
	got, _ := s.Get(m.ID)
	if got.Status != StatusReady {
		t.Fatalf("status %s", got.Status)
	}
}

func TestLateSegmentDuringFinalizeRejected(t *testing.T) {
	s := newTestStore(t)
	m, _ := s.CreateSession(time.Now(), "", "")
	_ = s.Update(m.ID, func(mm *Meta) { mm.Status = StatusFinalizing })
	err := s.PutSegment(m.ID, 0, 10, strings.NewReader("x"))
	if err != ErrSessionClosed {
		t.Fatalf("err %v", err)
	}
	if _, e := os.Stat(filepath.Join(s.Dir(m.ID), SegName(0))); e == nil {
		t.Fatal("rejected segment left on disk")
	}
}
