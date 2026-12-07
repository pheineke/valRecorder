package main

import (
	"fmt"
	"strconv"
	"strings"
)

// RecOpts configures one ffmpeg recording run.
type RecOpts struct {
	Encoder     string // h264_nvenc | h264_amf | h264_qsv | libx264
	Capture     string // gfx (window capture, FFmpeg >= 8.1) | dda (desktop duplication fallback)
	Width       int
	Height      int
	FPS         int
	BitrateKbps int
	GamePort    int
	MicPort     int
	OutDir      string
	// AudioOffsetMs shifts both audio tracks (negative = earlier) to correct
	// a measured A/V offset on the user's PC. Configured in config.json.
	AudioOffsetMs int
	// Stream: write MPEG-TS to stdout ("stream" transport) instead of HLS files.
	Stream bool
}

// hwEncoder: encoder accepts D3D11 frames straight from the capture filter.
func hwEncoder(enc string) bool { return enc == "h264_nvenc" || enc == "h264_amf" }

// swPixFmt is the system-memory pixel format the software path converts to.
func swPixFmt(enc string) string {
	if enc == "h264_qsv" {
		return "nv12"
	}
	return "yuv420p"
}

func videoFilter(o RecOpts) string {
	if o.Capture == "test" { // synthetic source for pipeline tests
		return fmt.Sprintf("testsrc2=size=%dx%d:rate=%d,format=%s[v]", o.Width, o.Height, o.FPS, swPixFmt(o.Encoder))
	}
	if o.Capture == "dda" {
		// Fallback: desktop duplication of the primary monitor, scaled on the CPU.
		// Stretch to the output size (stretched resolutions like 1440x1080 look
		// as the player sees them); setsar=1 stops players from undoing it.
		return fmt.Sprintf("ddagrab=output_idx=0:framerate=%d:draw_mouse=0,hwdownload,format=bgra,scale=%d:%d,setsar=1,format=%s,fps=%d[v]",
			o.FPS, o.Width, o.Height, swPixFmt(o.Encoder), o.FPS)
	}
	f := fmt.Sprintf(`gfxcapture=window_exe='(?i)^VALORANT-Win64-Shipping\.exe$':max_framerate=%d:capture_cursor=0:width=%d:height=%d:resize_mode=scale`,
		o.FPS, o.Width, o.Height)
	if !hwEncoder(o.Encoder) {
		f += ",hwdownload,format=bgra,format=" + swPixFmt(o.Encoder)
	}
	return f + fmt.Sprintf(",setsar=1,fps=%d[v]", o.FPS)
}

func encoderArgs(o RecOpts) []string {
	br := strconv.Itoa(o.BitrateKbps) + "k"
	a := []string{"-c:v", o.Encoder, "-b:v", br, "-maxrate", strconv.Itoa(o.BitrateKbps*3/2) + "k",
		"-bufsize", strconv.Itoa(o.BitrateKbps*2) + "k", "-g", strconv.Itoa(o.FPS * 2)}
	switch o.Encoder {
	case "h264_nvenc":
		a = append(a, "-preset", "p4", "-rc", "vbr")
	case "h264_amf":
		a = append(a, "-quality", "balanced", "-rc", "vbr_peak")
	case "h264_qsv":
		a = append(a, "-preset", "faster")
	default:
		a = append(a, "-preset", "veryfast", "-pix_fmt", "yuv420p")
	}
	return a
}

func buildArgs(o RecOpts) []string {
	audioIn := func(port int) []string {
		a := []string{"-f", "s16le", "-ar", "48000", "-ac", "2"}
		if o.AudioOffsetMs != 0 {
			a = append(a, "-itsoffset", fmt.Sprintf("%.3f", float64(o.AudioOffsetMs)/1000))
		}
		return append(a, "-i", fmt.Sprintf("tcp://127.0.0.1:%d?listen=1", port))
	}
	a := []string{"-hide_banner", "-loglevel", "warning", "-y"}
	a = append(a, audioIn(o.GamePort)...)
	a = append(a, audioIn(o.MicPort)...)
	a = append(a, "-filter_complex", videoFilter(o), "-map", "[v]", "-map", "0:a", "-map", "1:a")
	a = append(a, encoderArgs(o)...)
	a = append(a, "-c:a", "aac", "-b:a", "160k",
		"-metadata:s:a:0", "title=Valorant", "-metadata:s:a:1", "title=Mikrofon")
	if o.Stream {
		return append(a, "-f", "mpegts", "pipe:1")
	}
	a = append(a, "-f", "hls", "-hls_time", "10", "-hls_list_size", "0", "-hls_segment_type", "mpegts",
		"-hls_segment_filename", o.OutDir+"/seg_%05d.ts", o.OutDir+"/index.m3u8")
	return a
}

// captureOrder returns the capture methods to try, from config.json "capture":
// "gfx" or "dda" forces one method. Otherwise the game window (gfx) comes first
// and the whole monitor (dda) is only the fallback, on every Windows version:
// monitor capture recorded the desktop instead of the game while Valorant ran
// in exclusive fullscreen. On Windows 10 the price is the yellow capture border.
func captureOrder(pref string, canHideBorder bool) []string {
	switch strings.ToLower(pref) {
	case "gfx":
		return []string{"gfx"}
	case "dda":
		return []string{"dda"}
	}
	return []string{"gfx", "dda"}
}
