package main

import (
	"bytes"
	"testing"
	"time"
)

const bps = 48000 * 2 * 2 // bytes per second, s16le stereo 48 kHz

func TestFeederFillsSilenceForElapsedTime(t *testing.T) {
	t0 := time.Unix(100, 0)
	f := NewFeeder(t0)
	out := f.Fill(t0.Add(100 * time.Millisecond))
	if len(out) != bps/10 || !bytes.Equal(out, make([]byte, len(out))) {
		t.Fatalf("got %d bytes, want %d zeros", len(out), bps/10)
	}
	if out := f.Fill(t0.Add(100 * time.Millisecond)); len(out) != 0 {
		t.Fatalf("second fill at same time gave %d", len(out))
	}
}

func TestFeederPassesDataAndPadsGapsBeforeIt(t *testing.T) {
	t0 := time.Unix(100, 0)
	f := NewFeeder(t0)
	pcm := bytes.Repeat([]byte{1, 2, 3, 4}, 480) // 10 ms
	// Data arrives at 50 ms: 40 ms of silence expected before it (pos covers data end).
	out := f.Write(pcm, t0.Add(50*time.Millisecond))
	if len(out) != bps*50/1000 {
		t.Fatalf("len %d want %d", len(out), bps*50/1000)
	}
	if !bytes.Equal(out[len(out)-len(pcm):], pcm) {
		t.Fatal("data not at end")
	}
	if !bytes.Equal(out[:len(out)-len(pcm)], make([]byte, len(out)-len(pcm))) {
		t.Fatal("padding not silent")
	}
}

func TestFeederSmallJitterNotPadded(t *testing.T) {
	t0 := time.Unix(100, 0)
	f := NewFeeder(t0)
	pcm := make([]byte, bps/100) // 10 ms
	for i := range pcm {
		pcm[i] = 7
	}
	f.Write(pcm, t0.Add(10*time.Millisecond))
	out := f.Write(pcm, t0.Add(35*time.Millisecond)) // 5 ms late: within tolerance
	if len(out) != len(pcm) {
		t.Fatalf("jitter padded: %d", len(out))
	}
}

func TestFeederDropsWhenFarAhead(t *testing.T) {
	t0 := time.Unix(100, 0)
	f := NewFeeder(t0)
	big := make([]byte, bps) // 1 s of data arriving at t=0
	out := f.Write(big, t0)
	if len(out) > bps*maxAheadMs/1000+4 {
		t.Fatalf("not trimmed: %d", len(out))
	}
	if len(out)%4 != 0 {
		t.Fatal("misaligned frame")
	}
}
