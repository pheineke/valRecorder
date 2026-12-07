package main

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

type PlaylistSeg struct {
	Name     string
	Duration float64
}

// parseM3U8 extracts segment file names and durations from an HLS media playlist.
func parseM3U8(pl string) []PlaylistSeg {
	var out []PlaylistSeg
	dur := 0.0
	sc := bufio.NewScanner(strings.NewReader(pl))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			v := strings.TrimPrefix(line, "#EXTINF:")
			if i := strings.IndexByte(v, ','); i >= 0 {
				v = v[:i]
			}
			dur, _ = strconv.ParseFloat(v, 64)
		case line == "" || strings.HasPrefix(line, "#"):
		default:
			out = append(out, PlaylistSeg{Name: filepath.Base(line), Duration: dur})
			dur = 0
		}
	}
	return out
}

func playlistEnded(pl string) bool { return strings.Contains(pl, "#EXT-X-ENDLIST") }

var ffmpegMu sync.Mutex // one remux at a time keeps RAM/IO usage low on the Pi

func runFFmpeg(args ...string) error {
	out, err := exec.Command("ffmpeg", append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func countAudioStreams(path string) int {
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "a",
		"-show_entries", "stream=index", "-of", "csv=p=0", path).Output()
	if err != nil {
		return 0
	}
	return len(strings.Fields(string(out)))
}

func probeDuration(path string) float64 {
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "format=duration",
		"-of", "csv=p=0", path).Output()
	if err != nil {
		return 0
	}
	d, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	return d
}

// Finalize remuxes all uploaded segments of a session into video.mp4 (+ mic.m4a
// when a second audio track exists). Missing segments are skipped.
func Finalize(s *Store, id string) (err error) {
	ffmpegMu.Lock()
	defer ffmpegMu.Unlock()
	if err := s.Update(id, func(m *Meta) { m.Status = StatusFinalizing }); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			log.Printf("finalize %s: %v", id, err)
			_ = s.Update(id, func(m *Meta) { m.Status = StatusError; m.Error = err.Error() })
		}
	}()
	dir := s.Dir(id)
	m, _ := s.Get(id)
	var list strings.Builder
	var segFiles []string
	for n := range m.Segments {
		p := filepath.Join(dir, SegName(n))
		if _, e := os.Stat(p); e != nil {
			log.Printf("finalize %s: segment %d missing, skipping", id, n)
			continue
		}
		segFiles = append(segFiles, p)
		fmt.Fprintf(&list, "file '%s'\n", p)
	}
	if len(segFiles) == 0 {
		if _, e := os.Stat(filepath.Join(dir, "video.mp4")); e == nil {
			return s.Update(id, func(m *Meta) { m.Status = StatusReady; m.Error = ""; m.Size = dirSize(dir) })
		}
		return errors.New("keine Segmente empfangen")
	}
	listPath := filepath.Join(dir, "concat.txt")
	if err := os.WriteFile(listPath, []byte(list.String()), 0o644); err != nil {
		return err
	}
	tmpVideo := filepath.Join(dir, "video.tmp.mp4")
	if err := runFFmpeg("-f", "concat", "-safe", "0", "-i", listPath,
		"-map", "0:v?", "-map", "0:a?", "-c", "copy", "-movflags", "+faststart",
		"-f", "mp4", tmpVideo); err != nil {
		return err
	}
	video := filepath.Join(dir, "video.mp4")
	if err := os.Rename(tmpVideo, video); err != nil {
		return err
	}
	hasMic := countAudioStreams(video) >= 2
	if hasMic {
		if err := runFFmpeg("-i", video, "-map", "0:a:1", "-c", "copy", "-f", "ipod",
			filepath.Join(dir, "mic.m4a")); err != nil {
			return err
		}
	}
	for _, f := range segFiles {
		os.Remove(f)
	}
	os.Remove(listPath)

	dur := probeDuration(video)
	return s.Update(id, func(m *Meta) {
		m.Status = StatusReady
		m.Error = ""
		m.HasMic = hasMic
		m.Size = dirSize(dir)
		if dur > 0 {
			m.Duration = dur
		}
	})
}

func dirSize(dir string) int64 {
	var total int64
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && !fi.IsDir() {
			total += fi.Size()
		}
	}
	return total
}

// NoMic returns the path of a copy of the VOD with only video + game audio,
// creating it on first request.
func NoMic(s *Store, id string) (string, error) {
	m, err := s.Get(id)
	if err != nil {
		return "", err
	}
	if m.Status != StatusReady {
		return "", errors.New("VOD ist noch nicht fertig")
	}
	dir := s.Dir(id)
	out := filepath.Join(dir, "nomic.mp4")
	if _, err := os.Stat(out); err == nil {
		return out, nil
	}
	ffmpegMu.Lock()
	defer ffmpegMu.Unlock()
	if _, err := os.Stat(out); err == nil {
		return out, nil
	}
	tmp := filepath.Join(dir, "nomic.tmp.mp4")
	if err := runFFmpeg("-i", filepath.Join(dir, "video.mp4"), "-map", "0:v?", "-map", "0:a:0?",
		"-c", "copy", "-movflags", "+faststart", "-f", "mp4", tmp); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, out); err != nil {
		return "", err
	}
	_ = s.Update(id, func(m *Meta) { m.Size = dirSize(dir) })
	return out, nil
}
