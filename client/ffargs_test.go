package main

import (
	"strings"
	"testing"
)

func TestBuildArgsGfxNvenc(t *testing.T) {
	a := strings.Join(buildArgs(RecOpts{Encoder: "h264_nvenc", Capture: "gfx", Width: 1920, Height: 1080, FPS: 60,
		BitrateKbps: 8000, GamePort: 5001, MicPort: 5002, OutDir: `C:\rec`}), " ")
	for _, want := range []string{
		"-f s16le -ar 48000 -ac 2", "-i tcp://127.0.0.1:5001?listen=1", "-i tcp://127.0.0.1:5002?listen=1",
		`gfxcapture=window_exe='(?i)^VALORANT-Win64-Shipping\.exe$'`, "max_framerate=60", "capture_cursor=0",
		"width=1920:height=1080:resize_mode=scale,", ",fps=60[v]",
		"-map [v] -map 0:a -map 1:a", "-c:v h264_nvenc", "-b:v 8000k", "-g 120",
		"-c:a aac", "-f hls -hls_time 10 -hls_list_size 0",
		`-hls_segment_filename C:\rec/seg_%05d.ts C:\rec/index.m3u8`,
	} {
		if !strings.Contains(a, want) {
			t.Errorf("missing %q in\n%s", want, a)
		}
	}
	if strings.Contains(a, "hwdownload") {
		t.Error("nvenc must take d3d11 frames directly")
	}
}

func TestBuildArgsDdaX264(t *testing.T) {
	a := strings.Join(buildArgs(RecOpts{Encoder: "libx264", Capture: "dda", Width: 1280, Height: 720, FPS: 30,
		BitrateKbps: 5000, GamePort: 1, MicPort: 2, OutDir: "out"}), " ")
	for _, want := range []string{"ddagrab=output_idx=0:framerate=30", "hwdownload,format=bgra", "scale=1280:720,setsar=1", "format=yuv420p", "-c:v libx264", "-preset veryfast", "-g 60"} {
		if !strings.Contains(a, want) {
			t.Errorf("missing %q in\n%s", want, a)
		}
	}
}

func TestBuildArgsQsvUsesNV12(t *testing.T) {
	for _, c := range []string{"gfx", "dda"} {
		a := strings.Join(buildArgs(RecOpts{Encoder: "h264_qsv", Capture: c, Width: 1920, Height: 1080, FPS: 60, BitrateKbps: 8000, OutDir: "o"}), " ")
		if !strings.Contains(a, "format=nv12") || strings.Contains(a, "yuv420p") {
			t.Errorf("%s: qsv needs nv12:\n%s", c, a)
		}
	}
}

// FFmpeg 8 rejects -thread_queue_size before an input ("cannot be applied to
// input url"), which killed every recording on the first real Windows test.
func TestBuildArgsNoInputThreadQueueSize(t *testing.T) {
	o := RecOpts{Encoder: "h264_nvenc", Capture: "gfx", Width: 1920, Height: 1080, FPS: 60, BitrateKbps: 8000, GamePort: 1, MicPort: 2, OutDir: "C:/x"}
	for _, a := range buildArgs(o) {
		if a == "-thread_queue_size" {
			t.Fatal("-thread_queue_size must not be used as an input option")
		}
	}
}

// config.json "capture" lets the user force one method. Automatic always tries
// the game window first, also on Windows 10 where that shows a yellow border:
// monitor capture recorded the desktop instead of the game (Valorant runs in
// exclusive fullscreen), and a border beats a recording without the match.
func TestCaptureOrder(t *testing.T) {
	cases := map[string][]string{"": {"gfx", "dda"}, "auto": {"gfx", "dda"}, "gfx": {"gfx"}, "dda": {"dda"}, "DDA": {"dda"}, "bogus": {"gfx", "dda"}}
	for in, want := range cases {
		if got := captureOrder(in, true); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("captureOrder(%q, win11) = %v, want %v", in, got, want)
		}
	}
	win10 := map[string][]string{"": {"gfx", "dda"}, "auto": {"gfx", "dda"}, "gfx": {"gfx"}, "dda": {"dda"}}
	for in, want := range win10 {
		if got := captureOrder(in, false); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("captureOrder(%q, win10) = %v, want %v", in, got, want)
		}
	}
}

// Stretched resolutions (e.g. 1440x1080 on a 16:9 monitor) must be stretched to
// the output size like the player sees them, never letterboxed.
func TestBuildArgsStretchesInsteadOfLetterbox(t *testing.T) {
	for _, c := range []string{"gfx", "dda"} {
		a := strings.Join(buildArgs(RecOpts{Encoder: "h264_nvenc", Capture: c, Width: 1920, Height: 1080, FPS: 60, BitrateKbps: 8000, OutDir: "o"}), " ")
		if !strings.Contains(a, "setsar=1") {
			t.Errorf("%s: missing setsar=1 (players would show stretched video as 4:3)", c)
		}
		for _, bad := range []string{"scale_aspect", "force_original_aspect_ratio", "pad="} {
			if strings.Contains(a, bad) {
				t.Errorf("%s: %q letterboxes stretched resolutions:\n%s", c, bad, a)
			}
		}
	}
}
