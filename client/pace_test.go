package main

import (
	"bytes"
	"io"
	"testing"
	"time"
)

// Uploads at full speed caused ~110 ms RTT spikes in game every 10 s; the
// upload must be spread out at a fixed rate instead.
func TestPacedReaderLimitsRate(t *testing.T) {
	data := bytes.Repeat([]byte{1}, 300_000)
	start := time.Now()
	got, err := io.ReadAll(newPacedReader(bytes.NewReader(data), 1_000_000)) // 1 MB/s
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read %d bytes, err %v", len(got), err)
	}
	if d := time.Since(start); d < 270*time.Millisecond || d > 600*time.Millisecond {
		t.Fatalf("300 KB at 1 MB/s took %v, want ~300ms", d)
	}
}

func TestPacedReaderUnlimitedWhenRateZero(t *testing.T) {
	data := bytes.Repeat([]byte{1}, 5_000_000)
	start := time.Now()
	got, _ := io.ReadAll(newPacedReader(bytes.NewReader(data), 0))
	if len(got) != len(data) || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("unlimited read too slow or short: %d bytes in %v", len(got), time.Since(start))
	}
}

func TestUploadRate(t *testing.T) {
	if r := uploadRate(8000, 0); r != 1_500_000 { // 1.5 × 8 Mbit/s in bytes/s
		t.Fatalf("default rate %v", r)
	}
	if r := uploadRate(8000, 40000); r != 5_000_000 { // config override in kbit/s
		t.Fatalf("override rate %v", r)
	}
	if r := uploadRate(8000, -1); r != 0 { // -1 = unlimited
		t.Fatalf("unlimited rate %v", r)
	}
}

type slowStart struct {
	r     io.Reader
	slept bool
}

func (s *slowStart) Read(b []byte) (int, error) {
	if !s.slept {
		s.slept = true
		time.Sleep(500 * time.Millisecond) // live stream: no data for a while
		return 0, nil
	}
	return s.r.Read(b)
}

// Idle time must not build up credit for a burst afterwards (stream mode
// waits for ffmpeg all the time).
func TestPacedReaderNoBurstAfterIdle(t *testing.T) {
	data := bytes.Repeat([]byte{1}, 300_000)
	p := newPacedReader(&slowStart{r: bytes.NewReader(data)}, 1_000_000)
	b := make([]byte, 1)
	if n, _ := p.Read(b); n != 0 {
		t.Fatal("expected idle read")
	}
	start := time.Now()
	got, _ := io.ReadAll(p)
	if len(got) != len(data) {
		t.Fatalf("short read %d", len(got))
	}
	if d := time.Since(start); d < 170*time.Millisecond {
		t.Fatalf("300 KB after idle took %v: burst instead of ~300ms", d)
	}
}
