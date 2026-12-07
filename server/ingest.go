package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// segmentStream copies a live MPEG-TS input (an SRT URL, or stdin when input
// is "pipe:0") into HLS segments in tmp without re-encoding, and hands every
// finished segment to put(n, duration, path). It returns when the input ends,
// ctx is cancelled, put fails, or no new segment arrived within watchdog.
func segmentStream(ctx context.Context, input string, stdin io.Reader, tmp string, segSeconds int,
	watchdog time.Duration, put func(n int, dur float64, path string) error) error {
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	playlist := filepath.Join(tmp, "index.m3u8")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error",
		"-i", input, "-map", "0:v?", "-map", "0:a?", "-c", "copy",
		"-f", "hls", "-hls_time", strconv.Itoa(segSeconds), "-hls_list_size", "0",
		"-hls_segment_filename", filepath.Join(tmp, "seg_%05d.ts"), playlist)
	cmd.Stdin = stdin
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	moved := map[string]bool{}
	started := false
	lastNew := time.Now()
	var putErr error
	sync := func() {
		b, err := os.ReadFile(playlist)
		if err != nil || putErr != nil {
			return
		}
		for _, seg := range parseM3U8(string(b)) {
			if moved[seg.Name] {
				continue
			}
			n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(seg.Name, "seg_"), ".ts"))
			if err != nil {
				continue
			}
			p := filepath.Join(tmp, seg.Name)
			if err := put(n, seg.Duration, p); err != nil {
				putErr = err
				cancel()
				return
			}
			os.Remove(p)
			moved[seg.Name] = true
			started = true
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
			if started && time.Since(lastNew) > watchdog {
				log.Printf("segmenter: no new data for %v, stopping", watchdog)
				cancel()
			}
		}
	}
	sync()
	if putErr != nil {
		return putErr
	}
	if runErr != nil && !started && ctx.Err() == nil && stderr.Len() > 0 {
		return fmt.Errorf("ffmpeg: %s", strings.TrimSpace(stderr.String()))
	}
	return nil
}

func putFile(st *Store, id string, n int, dur float64, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return st.PutSegment(id, n, dur, f)
}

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

// ingestOnce waits for one SRT stream and turns it into a new session.
// Returns when the stream ends.
func ingestOnce(srv *Server, url, tmp string, segSeconds int) error {
	id := ""
	err := segmentStream(context.Background(), url, nil, tmp, segSeconds,
		time.Duration(segSeconds*4+20)*time.Second, func(n int, dur float64, path string) error {
			if id == "" {
				m, err := srv.store.CreateSession(time.Now().Add(-time.Duration(dur*float64(time.Second))), "", "OBS")
				if err != nil {
					return err
				}
				id = m.ID
				_ = srv.store.Update(id, func(m *Meta) { m.Source = "obs" })
				log.Printf("ingest: OBS stream started, session %s", id)
			}
			if err := putFile(srv.store, id, n, dur, path); err != nil {
				log.Printf("ingest: segment %d: %v", n, err)
			}
			return nil
		})
	if id == "" {
		return err
	}
	_ = srv.store.Update(id, func(m *Meta) { m.Status = StatusFinalizing })
	log.Printf("ingest: OBS stream ended, finalizing %s", id)
	srv.finalize(id)
	return nil
}

// streamSegSeconds is the segment length for client streams (like the client's
// own HLS segments in "segments" mode).
const streamSegSeconds = 10

// handleStream receives a live MPEG-TS recording from the client in
// "stream" mode (POST /api/sessions/{id}/stream, chunked body) and appends its
// segments to the session. A reconnect after a network drop posts a new stream
// that continues after the last segment. Responds once every segment is stored,
// so the client may call finish right after.
func (srv *Server) handleStream(ctx context.Context, id string, body io.Reader) error {
	m, err := srv.store.Get(id)
	if err != nil {
		return err
	}
	if m.Status != StatusRecording {
		return ErrSessionClosed
	}
	offset := len(m.Segments)
	tmp := filepath.Join(srv.store.Dir(id), fmt.Sprintf("stream-%d", time.Now().UnixNano()))
	log.Printf("session %s: stream connected (from segment %d)", id, offset)
	err = segmentStream(ctx, "pipe:0", body, tmp, streamSegSeconds, 90*time.Second,
		func(n int, dur float64, path string) error {
			return putFile(srv.store, id, offset+n, dur, path)
		})
	after, _ := srv.store.Get(id)
	log.Printf("session %s: stream ended after %d segments (%v)", id, len(after.Segments)-offset, err)
	if errors.Is(err, ErrSessionClosed) || errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}
