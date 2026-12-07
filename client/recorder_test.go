package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// toneSource writes real-time PCM (constant non-zero samples) until ctx ends.
func toneSource(ctx context.Context, w io.Writer) {
	f := NewFeeder(time.Now())
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			b := f.Fill(time.Now())
			for i := range b {
				b[i] = 0x10
			}
			if _, err := w.Write(b); err != nil {
				return
			}
		}
	}
}

func TestRecorderPipelineProducesHLSWithTwoAudioTracks(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	o := RecOpts{Encoder: "libx264", Capture: "test", Width: 640, Height: 360, FPS: 30, BitrateKbps: 1000, OutDir: dir}
	rec, err := StartRecorder("ffmpeg", o, toneSource, toneSource, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(12 * time.Second)
	if err := rec.Stop(20 * time.Second); err != nil {
		t.Fatal(err)
	}
	pl, err := os.ReadFile(filepath.Join(dir, "index.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pl), "#EXT-X-ENDLIST") || !strings.Contains(string(pl), "seg_00001.ts") {
		t.Fatalf("playlist:\n%s", pl)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "format=nb_streams:stream=codec_type", "-of", "json",
		filepath.Join(dir, "seg_00000.ts")).Output()
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		Format struct {
			NbStreams int `json:"nb_streams"`
		} `json:"format"`
		Streams []struct {
			CodecType string `json:"codec_type"`
		} `json:"streams"`
	}
	_ = json.Unmarshal(out, &probe)
	if probe.Format.NbStreams != 3 || len(probe.Streams) < 3 || probe.Streams[0].CodecType != "video" ||
		probe.Streams[1].CodecType != "audio" || probe.Streams[2].CodecType != "audio" {
		t.Fatalf("streams %s", out)
	}
	dur, _ := exec.Command("ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0",
		filepath.Join(dir, "seg_00000.ts")).Output()
	if d, _ := strconv.ParseFloat(strings.TrimSpace(string(dur)), 64); d < 9 {
		t.Fatalf("first segment duration %v", d)
	}
}

func TestRecorderReportsEarlyExit(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	o := RecOpts{Encoder: "no_such_encoder", Capture: "test", Width: 640, Height: 360, FPS: 30, BitrateKbps: 1000, OutDir: t.TempDir()}
	rec, err := StartRecorder("ffmpeg", o, toneSource, toneSource, io.Discard)
	if err != nil {
		return // failing at start is fine too
	}
	select {
	case <-rec.Exited:
	case <-time.After(10 * time.Second):
		t.Fatal("ffmpeg with bad encoder did not exit")
	}
	_ = rec.Stop(time.Second)
	if rec.Output() == "" {
		t.Fatal("Output() is empty after ffmpeg failed")
	}
}

// When ffmpeg dies during startup, its last error line must end up in the
// returned error so valrecorder.log alone explains the failure.
func TestRecorderStartErrorIncludesFFmpegOutput(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fakeffmpeg")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'Error opening input files: Invalid argument' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	o := RecOpts{Encoder: "libx264", Capture: "test", Width: 640, Height: 360, FPS: 30, BitrateKbps: 1000, OutDir: dir}
	_, err := StartRecorder(script, o, toneSource, toneSource, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "Error opening input files: Invalid argument") {
		t.Fatalf("error %v does not contain ffmpeg output", err)
	}
}
