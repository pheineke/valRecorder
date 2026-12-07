package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// "stream" transport: ffmpeg writes MPEG-TS to stdout, it is held in a bounded
// in-memory buffer and POSTed live to /api/sessions/{id}/stream. Nothing
// touches the disk; a network drop longer than the buffer loses that part.

const (
	tsPacket       = 188
	streamChunk    = tsPacket * 348 // ~64 KiB, always whole TS packets
	streamBufBytes = 64 << 20       // ~1 minute at 8 Mbit/s
)

type streamBuf struct {
	ch      chan []byte
	closed  atomic.Bool
	dropped atomic.Int64
}

func newStreamBuf(maxBytes int) *streamBuf {
	n := maxBytes / streamChunk
	if n < 1 {
		n = 1
	}
	return &streamBuf{ch: make(chan []byte, n)}
}

// fill copies r (ffmpeg's stdout) into the buffer in whole-packet chunks
// until EOF. It never blocks on a full buffer: the oldest chunk is dropped.
func (b *streamBuf) fill(r io.Reader) {
	defer func() { b.closed.Store(true); close(b.ch) }()
	for {
		c := make([]byte, streamChunk)
		n, err := io.ReadFull(r, c)
		if n > 0 {
			b.put(c[:n])
		}
		if err != nil {
			return
		}
	}
}

func (b *streamBuf) put(c []byte) {
	for {
		select {
		case b.ch <- c:
			return
		default:
		}
		select {
		case <-b.ch:
			b.dropped.Add(1)
		default:
		}
	}
}

// Dropped is the number of chunks lost because the buffer was full.
func (b *streamBuf) Dropped() int64 { return b.dropped.Load() }

// drained: ffmpeg's output ended and everything was read.
func (b *streamBuf) drained() bool { return b.closed.Load() && len(b.ch) == 0 }

// reader returns a reader for one HTTP connection. It starts at the next chunk
// boundary; a partial chunk of a broken connection is lost.
func (b *streamBuf) reader() io.Reader { return &streamReader{b: b} }

type streamReader struct {
	b   *streamBuf
	cur []byte
}

func (r *streamReader) Read(p []byte) (int, error) {
	if len(r.cur) == 0 {
		c, ok := <-r.b.ch
		if !ok {
			return 0, io.EOF
		}
		r.cur = c
	}
	n := copy(p, r.cur)
	r.cur = r.cur[n:]
	return n, nil
}

// Stream posts one live connection; returns when body ends or the connection
// breaks. No overall timeout: a match takes as long as it takes.
func (a *API) Stream(ctx context.Context, id string, body io.Reader) error {
	req, err := http.NewRequestWithContext(ctx, "POST", a.Base+"/api/sessions/"+id+"/stream", io.NopCloser(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "video/mp2t")
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &HTTPError{resp.StatusCode, string(b)}
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// streamOnce streams until ffmpeg's output is drained (nil) or the connection
// breaks (error, caller reconnects). Events are flushed live meanwhile.
func (u *Uploader) streamOnce(ctx context.Context) error {
	if u.Stream.drained() {
		return nil
	}
	id := u.ID
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if err := u.flushEvents(id); err != nil {
					log.Printf("event %s: %v (retrying)", id, err)
				}
			}
		}
	}()
	before := u.Stream.Dropped()
	err := u.API.Stream(ctx, id, newPacedReader(u.Stream.reader(), u.Rate))
	close(stop)
	wg.Wait()
	if d := u.Stream.Dropped() - before; d > 0 {
		log.Printf("stream %s: %d chunks (~%d KB) dropped while the Pi was unreachable", id, d, d*streamChunk/1024)
	}
	var he *HTTPError
	if errors.As(err, &he) && he.Code == 409 && u.Create != nil {
		log.Printf("stream %s: session closed by server, starting follow-up session", id)
		u.ID = ""
	}
	return err
}
