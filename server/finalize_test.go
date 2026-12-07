package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// makeSegments renders a test clip as HLS TS segments with the given number
// of audio tracks and returns their paths and durations.
func makeSegments(t *testing.T, seconds, audioTracks int) ([]string, []float64) {
	t.Helper()
	dir := t.TempDir()
	args := []string{"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", fmt.Sprintf("testsrc=size=320x180:rate=30:duration=%d", seconds)}
	for i := 0; i < audioTracks; i++ {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=%d:duration=%d", 440*(i+1), seconds))
	}
	args = append(args, "-map", "0:v")
	for i := 0; i < audioTracks; i++ {
		args = append(args, "-map", fmt.Sprintf("%d:a", i+1))
	}
	args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-g", "30", "-c:a", "aac",
		"-f", "hls", "-hls_time", "4", "-hls_list_size", "0",
		"-hls_segment_filename", filepath.Join(dir, "seg_%05d.ts"), filepath.Join(dir, "index.m3u8"))
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	pl, _ := os.ReadFile(filepath.Join(dir, "index.m3u8"))
	segs := parseM3U8(string(pl))
	var paths []string
	var durs []float64
	for _, s := range segs {
		paths = append(paths, filepath.Join(dir, s.Name))
		durs = append(durs, s.Duration)
	}
	return paths, durs
}

func uploadAll(t *testing.T, s *Store, id string, paths []string, durs []float64, skip int) {
	t.Helper()
	for i, p := range paths {
		if i == skip {
			continue
		}
		f, _ := os.Open(p)
		if err := s.PutSegment(id, i, durs[i], f); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
}

func probeStreams(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_type",
		"-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	return strings.Join(strings.Fields(string(out)), ",")
}

func TestParseM3U8(t *testing.T) {
	pl := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n#EXTINF:10.010000,\nseg_00000.ts\n#EXTINF:4.5,\nseg_00001.ts\n#EXT-X-ENDLIST\n"
	got := parseM3U8(pl)
	if len(got) != 2 || got[0].Name != "seg_00000.ts" || got[0].Duration != 10.01 || got[1].Duration != 4.5 {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(pl, "ENDLIST") || !playlistEnded(pl) {
		t.Fatal("ended not detected")
	}
}

func TestFinalizeTwoTracks(t *testing.T) {
	s := newTestStore(t)
	m, _ := s.CreateSession(time.Now(), "", "")
	paths, durs := makeSegments(t, 10, 2)
	if len(paths) < 2 {
		t.Fatalf("want >=2 segments, got %d", len(paths))
	}
	uploadAll(t, s, m.ID, paths, durs, -1)
	if err := Finalize(s, m.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(m.ID)
	if got.Status != StatusReady || !got.HasMic || got.Size <= 0 || got.Duration < 9 {
		t.Fatalf("%+v", got)
	}
	if st := probeStreams(t, filepath.Join(s.Dir(m.ID), "video.mp4")); st != "video,audio,audio" {
		t.Fatalf("streams %s", st)
	}
	if st := probeStreams(t, filepath.Join(s.Dir(m.ID), "mic.m4a")); st != "audio" {
		t.Fatalf("mic streams %s", st)
	}
	if left, _ := filepath.Glob(filepath.Join(s.Dir(m.ID), "seg_*.ts")); len(left) != 0 {
		t.Fatalf("segments not cleaned: %v", left)
	}
	p, err := NoMic(s, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st := probeStreams(t, p); st != "video,audio" {
		t.Fatalf("nomic streams %s", st)
	}
}

func TestFinalizeMissingSegmentAndSingleTrack(t *testing.T) {
	s := newTestStore(t)
	m, _ := s.CreateSession(time.Now(), "", "")
	paths, durs := makeSegments(t, 12, 1)
	uploadAll(t, s, m.ID, paths, durs, 1)
	if err := Finalize(s, m.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(m.ID)
	if got.Status != StatusReady || got.HasMic {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(filepath.Join(s.Dir(m.ID), "mic.m4a")); err == nil {
		t.Fatal("mic.m4a must not exist for single track")
	}
}

func TestFinalizeNoSegmentsIsError(t *testing.T) {
	s := newTestStore(t)
	m, _ := s.CreateSession(time.Now(), "", "")
	if err := Finalize(s, m.ID); err == nil {
		t.Fatal("expected error")
	}
	got, _ := s.Get(m.ID)
	if got.Status != StatusError {
		t.Fatalf("status %s", got.Status)
	}
}
