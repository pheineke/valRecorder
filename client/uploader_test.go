package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type fakeServer struct {
	mu       sync.Mutex
	segs     map[string]string
	durs     map[string]string
	fail     map[string]int
	finished map[string]any
	deleted  bool
}

func newFakeServer() (*fakeServer, *httptest.Server) {
	f := &fakeServer{segs: map[string]string{}, durs: map[string]string{}, fail: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/sessions/{id}/segments/{n}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := r.PathValue("n")
		if f.fail[n] > 0 {
			f.fail[n]--
			w.WriteHeader(500)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.segs[n] = string(b)
		f.durs[n] = r.Header.Get("X-Duration")
	})
	mux.HandleFunc("POST /api/sessions/{id}/finish", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewDecoder(r.Body).Decode(&f.finished)
	})
	mux.HandleFunc("DELETE /api/vods/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.deleted = true
	})
	mux.HandleFunc("POST /api/sessions", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"20261207-213000-abcd"}`))
	})
	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"width":2560,"height":1440,"fps":60,"bitrate_kbps":12000}`))
	})
	return f, httptest.NewServer(mux)
}

func writeSeg(t *testing.T, dir string, names []string, durs []string, ended bool) {
	t.Helper()
	pl := "#EXTM3U\n#EXT-X-TARGETDURATION:10\n"
	for i, n := range names {
		pl += "#EXTINF:" + durs[i] + ",\n" + n + "\n"
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			_ = os.WriteFile(filepath.Join(dir, n), []byte("data-"+n), 0o644)
		}
	}
	if ended {
		pl += "#EXT-X-ENDLIST\n"
	}
	_ = os.WriteFile(filepath.Join(dir, "index.m3u8"), []byte(pl), 0o644)
}

func TestUploaderUploadsRetriesAndFinishes(t *testing.T) {
	fs, ts := newFakeServer()
	defer ts.Close()
	dir := t.TempDir()
	fs.fail["1"] = 2
	writeSeg(t, dir, []string{"seg_00000.ts", "seg_00001.ts"}, []string{"10.0", "10.010"}, false)
	// A segment being written but not yet in the playlist must not be uploaded.
	_ = os.WriteFile(filepath.Join(dir, "seg_00002.ts"), []byte("partial"), 0o644)

	u := &Uploader{API: &API{Base: ts.URL, HC: ts.Client()}, Dir: dir, ID: "20261207-213000-abcd", RetryDelay: 10 * time.Millisecond}
	done := make(chan struct{})
	res := make(chan error, 1)
	go func() { res <- u.Run(context.Background(), done) }()
	time.Sleep(300 * time.Millisecond)
	fs.mu.Lock()
	if _, ok := fs.segs["2"]; ok {
		t.Fatal("uploaded unfinished segment")
	}
	fs.mu.Unlock()
	writeSeg(t, dir, []string{"seg_00000.ts", "seg_00001.ts", "seg_00002.ts"}, []string{"10.0", "10.010", "3.5"}, true)
	u.SetFinal(13, 9, false)
	close(done)
	select {
	case err := <-res:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("uploader did not finish")
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.segs["0"] != "data-seg_00000.ts" || fs.segs["1"] != "data-seg_00001.ts" || fs.segs["2"] != "partial" {
		t.Fatalf("segs %v", fs.segs)
	}
	if fs.durs["1"] != "10.010" {
		t.Fatalf("durs %v", fs.durs)
	}
	if fs.finished == nil || fs.finished["ally"].(float64) != 13 {
		t.Fatalf("finish %v", fs.finished)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("local dir not removed after full upload")
	}
}

func TestUploaderDiscardDeletesSession(t *testing.T) {
	fs, ts := newFakeServer()
	defer ts.Close()
	dir := t.TempDir()
	writeSeg(t, dir, []string{"seg_00000.ts"}, []string{"10.0"}, true)
	u := &Uploader{API: &API{Base: ts.URL, HC: ts.Client()}, Dir: dir, ID: "20261207-213000-abcd", RetryDelay: 10 * time.Millisecond}
	u.SetFinal(0, 0, true)
	done := make(chan struct{})
	close(done)
	if err := u.Run(context.Background(), done); err != nil {
		t.Fatal(err)
	}
	if !fs.deleted || fs.finished != nil {
		t.Fatalf("deleted=%v finished=%v", fs.deleted, fs.finished)
	}
}

func TestUploaderResumeFromDisk(t *testing.T) {
	fs, ts := newFakeServer()
	defer ts.Close()
	root := t.TempDir()
	dir := filepath.Join(root, "20261207-213000-abcd")
	_ = os.MkdirAll(dir, 0o755)
	writeSeg(t, dir, []string{"seg_00000.ts"}, []string{"10.0"}, false)
	if err := SaveSessionInfo(dir, SessionInfo{ID: "20261207-213000-abcd", Ally: 5, Enemy: 3, Ended: true}); err != nil {
		t.Fatal(err)
	}
	pend := PendingSessions(root)
	if len(pend) != 1 || pend[0].ID != "20261207-213000-abcd" || pend[0].Ally != 5 {
		t.Fatalf("%+v", pend)
	}
	u := ResumeUploader(&API{Base: ts.URL, HC: ts.Client()}, pend[0], 10*time.Millisecond)
	done := make(chan struct{})
	close(done)
	if err := u.Run(context.Background(), done); err != nil {
		t.Fatal(err)
	}
	if fs.segs["0"] == "" || fs.finished["ally"].(float64) != 5 {
		t.Fatalf("segs=%v finish=%v", fs.segs, fs.finished)
	}
}

func TestAPISettingsAndCreate(t *testing.T) {
	_, ts := newFakeServer()
	defer ts.Close()
	a := &API{Base: ts.URL, HC: ts.Client()}
	s, err := a.Settings()
	if err != nil || s.Width != 2560 || s.BitrateKbps != 12000 {
		t.Fatalf("%+v %v", s, err)
	}
	id, err := a.CreateSession(time.Now(), "Ascent", "Competitive")
	if err != nil || id != "20261207-213000-abcd" {
		t.Fatalf("%q %v", id, err)
	}
}

func TestUploaderCreatesSessionLazilyAndSendsEvents(t *testing.T) {
	fs, ts := newFakeServer()
	defer ts.Close()
	var evMu sync.Mutex
	var events []map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/sessions/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		var e map[string]any
		_ = json.NewDecoder(r.Body).Decode(&e)
		evMu.Lock()
		events = append(events, e)
		evMu.Unlock()
	})
	mux.Handle("/", ts.Config.Handler)
	ts2 := httptest.NewServer(mux)
	defer ts2.Close()

	dir := t.TempDir()
	api := &API{Base: ts2.URL, HC: ts2.Client()}
	fails := 2
	u := &Uploader{API: api, Dir: dir, RetryDelay: 10 * time.Millisecond, Create: func() (string, error) {
		if fails > 0 {
			fails--
			return "", &HTTPError{Code: 502, Msg: "down"}
		}
		return api.CreateSession(time.Now(), "Ascent", "Competitive")
	}}
	u.AddEvent(map[string]any{"type": "round", "t": 95.0, "ally": 1, "enemy": 0})
	writeSeg(t, dir, []string{"seg_00000.ts"}, []string{"10.0"}, true)
	u.SetFinal(1, 0, false)
	done := make(chan struct{})
	close(done)
	if err := u.Run(context.Background(), done); err != nil {
		t.Fatal(err)
	}
	evMu.Lock()
	defer evMu.Unlock()
	if u.ID != "20261207-213000-abcd" || len(events) != 1 || events[0]["ally"].(float64) != 1 {
		t.Fatalf("id=%q events=%v", u.ID, events)
	}
	if fs.segs["0"] == "" || fs.finished == nil {
		t.Fatalf("segs=%v finished=%v", fs.segs, fs.finished)
	}
}
