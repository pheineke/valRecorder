package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// closingServer rejects segments for session "old" with 409 (finalized by the
// server after an outage) and accepts everything for any other session.
type rec struct {
	mu       sync.Mutex
	segs     map[string]bool // "id/n"
	finished map[string]map[string]any
	created  int
}

func newClosingServer() (*rec, *httptest.Server) {
	r := &rec{segs: map[string]bool{}, finished: map[string]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/sessions/{id}/segments/{n}", func(w http.ResponseWriter, q *http.Request) {
		_, _ = io.ReadAll(q.Body)
		if q.PathValue("id") == "old" {
			http.Error(w, "closed", http.StatusConflict)
			return
		}
		r.mu.Lock()
		r.segs[q.PathValue("id")+"/"+q.PathValue("n")] = true
		r.mu.Unlock()
	})
	mux.HandleFunc("POST /api/sessions", func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		r.created++
		r.mu.Unlock()
		_, _ = w.Write([]byte(`{"id":"new"}`))
	})
	mux.HandleFunc("POST /api/sessions/{id}/finish", func(w http.ResponseWriter, q *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(q.Body).Decode(&body)
		r.mu.Lock()
		r.finished[q.PathValue("id")] = body
		r.mu.Unlock()
	})
	return r, httptest.NewServer(mux)
}

func TestUploaderContinuesInNewSessionAfter409(t *testing.T) {
	r, ts := newClosingServer()
	defer ts.Close()
	dir := t.TempDir()
	api := &API{Base: ts.URL, HC: ts.Client()}
	u := &Uploader{API: api, Dir: dir, ID: "old", RetryDelay: 5 * time.Millisecond,
		Create: func() (string, error) { return api.CreateSession(time.Now(), "", "") }}
	writeSeg(t, dir, []string{"seg_00000.ts", "seg_00001.ts"}, []string{"10", "10"}, true)
	u.SetFinal(4, 2, false)
	if err := u.Run(context.Background(), closedChan()); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.segs["new/0"] || !r.segs["new/1"] || r.created != 1 {
		t.Fatalf("segs=%v created=%d", r.segs, r.created)
	}
	if r.finished["new"] == nil {
		t.Fatalf("finish not sent for follow-up session: %v", r.finished)
	}
}

func TestResumeOfUnendedSessionSendsNoScore(t *testing.T) {
	r, ts := newClosingServer()
	defer ts.Close()
	root := t.TempDir()
	dir := filepath.Join(root, "x")
	_ = os.MkdirAll(dir, 0o755)
	writeSeg(t, dir, []string{"seg_00000.ts"}, []string{"10"}, false)
	_ = SaveSessionInfo(dir, SessionInfo{ID: "abc"}) // written at match start, score unknown
	api := &API{Base: ts.URL, HC: ts.Client()}
	u := ResumeUploader(api, PendingSessions(root)[0], 5*time.Millisecond)
	if err := u.Run(context.Background(), closedChan()); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	body, ok := r.finished["abc"]
	if !ok {
		t.Fatal("no finish")
	}
	if _, has := body["ally"]; has {
		t.Fatalf("finish sent a score for an unended session: %v", body)
	}
}

func TestPendingIncludesSessionsWithoutID(t *testing.T) {
	r, ts := newClosingServer()
	defer ts.Close()
	root := t.TempDir()
	dir := filepath.Join(root, "x")
	_ = os.MkdirAll(dir, 0o755)
	writeSeg(t, dir, []string{"seg_00000.ts"}, []string{"10"}, true)
	_ = SaveSessionInfo(dir, SessionInfo{}) // server was never reachable
	pend := PendingSessions(root)
	if len(pend) != 1 {
		t.Fatalf("pending %v", pend)
	}
	api := &API{Base: ts.URL, HC: ts.Client()}
	u := ResumeUploader(api, pend[0], 5*time.Millisecond)
	if err := u.Run(context.Background(), closedChan()); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.segs["new/0"] {
		t.Fatalf("segs %v", r.segs)
	}
}

func TestUploaderUploadsSegmentsMissingFromPlaylist(t *testing.T) {
	r, ts := newClosingServer()
	defer ts.Close()
	dir := t.TempDir()
	writeSeg(t, dir, []string{"seg_00000.ts"}, []string{"10"}, false)
	_ = os.WriteFile(filepath.Join(dir, "seg_00001.ts"), []byte("last"), 0o644) // playlist rename failed
	api := &API{Base: ts.URL, HC: ts.Client()}
	u := &Uploader{API: api, Dir: dir, ID: "s", RetryDelay: 5 * time.Millisecond}
	if err := u.Run(context.Background(), closedChan()); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.segs["s/1"] {
		t.Fatalf("orphan segment not uploaded: %v", r.segs)
	}
}

func TestAudioOffsetArgs(t *testing.T) {
	a := strings.Join(buildArgs(RecOpts{Encoder: "libx264", Capture: "test", Width: 640, Height: 360, FPS: 30, BitrateKbps: 1000, OutDir: "o", AudioOffsetMs: -250}), " ")
	if strings.Count(a, "-itsoffset -0.250") != 2 {
		t.Fatalf("offset not applied to both audio inputs:\n%s", a)
	}
	a = strings.Join(buildArgs(RecOpts{Encoder: "libx264", Capture: "test", Width: 640, Height: 360, FPS: 30, BitrateKbps: 1000, OutDir: "o"}), " ")
	if strings.Contains(a, "itsoffset") {
		t.Fatal("offset without config")
	}
}
