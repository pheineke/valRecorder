package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStreamBufDeliversChunksAlignedToTSPackets(t *testing.T) {
	b := newStreamBuf(10 * streamChunk)
	data := bytes.Repeat([]byte{1, 2, 3, 4}, streamChunk) // 4 chunks
	go b.fill(bytes.NewReader(data))
	r := b.reader()
	first := make([]byte, streamChunk)
	if _, err := io.ReadFull(r, first); err != nil {
		t.Fatal(err)
	}
	// A reconnect takes a fresh reader; it must start at a chunk boundary.
	rest, err := io.ReadAll(b.reader())
	if err != nil {
		t.Fatal(err)
	}
	if got := append(first, rest...); !bytes.Equal(got, data) {
		t.Fatalf("got %d bytes, want %d", len(got), len(data))
	}
	if streamChunk%188 != 0 {
		t.Fatal("chunks must be whole MPEG-TS packets")
	}
	if !b.drained() {
		t.Fatal("drained() false after EOF and full read")
	}
}

// ffmpeg must never block on stdout (that would stall the capture): when the
// network is gone the oldest data is dropped instead.
func TestStreamBufDropsOldestWhenFull(t *testing.T) {
	b := newStreamBuf(2 * streamChunk)
	var data []byte
	for i := 0; i < 5; i++ {
		data = append(data, bytes.Repeat([]byte{byte(i)}, streamChunk)...)
	}
	done := make(chan struct{})
	go func() { b.fill(bytes.NewReader(data)); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("fill blocked on a full buffer")
	}
	got, _ := io.ReadAll(b.reader())
	if len(got) != 2*streamChunk || got[0] != 3 || got[len(got)-1] != 4 {
		t.Fatalf("kept %d bytes starting with %d, want the newest 2 chunks (3, 4)", len(got), got[0])
	}
	if b.Dropped() != 3 {
		t.Fatalf("dropped %d chunks, want 3", b.Dropped())
	}
}

func TestBuildArgsStreamWritesMPEGTSToStdout(t *testing.T) {
	a := strings.Join(buildArgs(RecOpts{Encoder: "h264_nvenc", Capture: "gfx", Width: 1920, Height: 1080, FPS: 60, BitrateKbps: 8000, Stream: true, OutDir: "o"}), " ")
	if !strings.HasSuffix(a, "-f mpegts pipe:1") || strings.Contains(a, "-f hls") {
		t.Fatalf("stream mode args:\n%s", a)
	}
}

func TestRecorderStreamModeProducesMPEGTS(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	o := RecOpts{Encoder: "libx264", Capture: "test", Width: 320, Height: 180, FPS: 30, BitrateKbps: 1000, Stream: true, OutDir: t.TempDir()}
	rec, err := StartRecorder("ffmpeg", o, toneSource, toneSource, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	read := make(chan struct{})
	go func() { got, _ = io.ReadAll(rec.Stream.reader()); close(read) }()
	time.Sleep(3 * time.Second)
	if err := rec.Stop(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not end after Stop")
	}
	if len(got) < 10*188 || got[0] != 0x47 {
		t.Fatalf("got %d bytes, first byte %#x; want MPEG-TS", len(got), got[0])
	}
}

type fakeStreamServer struct {
	mu       sync.Mutex
	streamed []byte
	streams  int
	events   int
	finished bool
}

func newFakeStreamServer(t *testing.T) (*fakeStreamServer, *httptest.Server) {
	f := &fakeStreamServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/sessions", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"20261207-213000-abcd"}`))
	})
	mux.HandleFunc("POST /api/sessions/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.streams++
		f.mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.streamed = append(f.streamed, b...)
		f.mu.Unlock()
	})
	mux.HandleFunc("POST /api/sessions/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.events++
		f.mu.Unlock()
	})
	mux.HandleFunc("POST /api/sessions/{id}/finish", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.finished = true
		f.mu.Unlock()
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return f, ts
}

func TestUploaderStreamModeStreamsSendsLiveEventsAndFinishes(t *testing.T) {
	f, ts := newFakeStreamServer(t)
	api := &API{Base: ts.URL, HC: &http.Client{Timeout: time.Second}}
	buf := newStreamBuf(100 * streamChunk)
	pr, pw := io.Pipe()
	go buf.fill(pr)
	done := make(chan struct{})
	u := &Uploader{API: api, Dir: t.TempDir(), RetryDelay: 10 * time.Millisecond, Stream: buf,
		Create: func() (string, error) { return api.CreateSession(time.Now(), "Ascent", "Competitive") }}
	runErr := make(chan error, 1)
	go func() { runErr <- u.Run(context.Background(), done) }()

	data := bytes.Repeat([]byte{0x47}, 3*streamChunk)
	_, _ = pw.Write(data)
	// A round ends while the stream is still running: the event must reach
	// the server live, not only after the match (longer than the 1 s HTTP timeout).
	time.Sleep(1500 * time.Millisecond)
	u.AddEvent(map[string]any{"type": "round", "t": 30.0, "ally": 1, "enemy": 0})
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		ev := f.events
		f.mu.Unlock()
		if ev == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("round event not sent while streaming")
		}
		time.Sleep(50 * time.Millisecond)
	}
	pw.Close() // ffmpeg exited
	u.SetFinal(13, 7, false)
	close(done)
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !bytes.Equal(f.streamed, data) || !f.finished || f.streams != 1 {
		t.Fatalf("streamed %d/%d bytes in %d streams, finished %v", len(f.streamed), len(data), f.streams, f.finished)
	}
}
