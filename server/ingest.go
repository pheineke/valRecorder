package main

import (
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// RunIngest keeps an SRT listener open forever. Each OBS stream (connect →
// disconnect) becomes one VOD with Source "obs".
func RunIngest(srv *Server, addr string) {
	tmp := filepath.Join(srv.store.Root(), "ingest")
	for {
		if err := ingestOnce(srv, addr, tmp, 10); err != nil {
			log.Printf("ingest: %v", err)
		}
		time.Sleep(2 * time.Second)
	}
}

// ingestOnce waits for one SRT stream, copies it into HLS segments and moves
// every completed segment into a new session. Returns when the stream ends.
func ingestOnce(srv *Server, url, tmp string, segSeconds int) error {
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	playlist := filepath.Join(tmp, "index.m3u8")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error",
		"-i", url, "-map", "0:v?", "-map", "0:a?", "-c", "copy",
		"-f", "hls", "-hls_time", strconv.Itoa(segSeconds), "-hls_list_size", "0",
		"-hls_segment_filename", filepath.Join(tmp, "seg_%05d.ts"), playlist)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	id := ""
	moved := map[string]bool{}
	lastNew := time.Now()
	sync := func() {
		b, err := os.ReadFile(playlist)
		if err != nil {
			return
		}
		for _, seg := range parseM3U8(string(b)) {
			if moved[seg.Name] {
				continue
			}
			if id == "" {
				m, err := srv.store.CreateSession(time.Now().Add(-time.Duration(seg.Duration*float64(time.Second))), "", "OBS")
				if err != nil {
					log.Printf("ingest: create session: %v", err)
					return
				}
				id = m.ID
				_ = srv.store.Update(id, func(m *Meta) { m.Source = "obs" })
				log.Printf("ingest: OBS stream started, session %s", id)
			}
			n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(seg.Name, "seg_"), ".ts"))
			if err != nil {
				continue
			}
			p := filepath.Join(tmp, seg.Name)
			f, err := os.Open(p)
			if err != nil {
				continue
			}
			err = srv.store.PutSegment(id, n, seg.Duration, f)
			f.Close()
			if err != nil {
				log.Printf("ingest: segment %d: %v", n, err)
				continue
			}
			os.Remove(p)
			moved[seg.Name] = true
			lastNew = time.Now()
		}
	}

	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var runErr error
loop:
	for {
		select {
		case runErr = <-exited:
			break loop
		case <-tick.C:
			sync()
			// Watchdog: stream silently gone (no new segment for a while).
			if id != "" && time.Since(lastNew) > time.Duration(segSeconds*4+20)*time.Second {
				log.Printf("ingest: no data for session %s, stopping", id)
				cancel()
			}
		}
	}
	sync()
	if id == "" {
		if runErr != nil && stderr.Len() > 0 {
			log.Printf("ingest ffmpeg: %s", strings.TrimSpace(stderr.String()))
		}
		return nil
	}
	_ = srv.store.Update(id, func(m *Meta) { m.Status = StatusFinalizing })
	log.Printf("ingest: OBS stream ended, finalizing %s", id)
	srv.finalize(id)
	return nil
}
