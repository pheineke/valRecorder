package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SessionInfo is stored next to the local segments so an interrupted upload
// (PC shut down, server offline) can resume on the next program start.
type SessionInfo struct {
	ID      string `json:"id"`
	Ally    int    `json:"ally"`
	Enemy   int    `json:"enemy"`
	Discard bool   `json:"discard"`
	Ended   bool   `json:"ended"` // recording finished; finish once everything is uploaded
	Dir     string `json:"-"`
}

func SaveSessionInfo(dir string, si SessionInfo) error {
	b, _ := json.Marshal(si)
	return os.WriteFile(filepath.Join(dir, "session.json"), b, 0o644)
}

// PendingSessions lists recording dirs under root that still need uploading.
func PendingSessions(root string) []SessionInfo {
	var out []SessionInfo
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		b, err := os.ReadFile(filepath.Join(dir, "session.json"))
		if err != nil {
			continue
		}
		var si SessionInfo
		if json.Unmarshal(b, &si) == nil {
			si.Dir = dir
			out = append(out, si)
		}
	}
	return out
}

// ResumeUploader continues an interrupted upload. If the match never ended
// cleanly the score is unknown, so finish is sent without one (the server
// keeps the score from the round events).
func ResumeUploader(api *API, si SessionInfo, retry time.Duration) *Uploader {
	u := &Uploader{API: api, Dir: si.Dir, ID: si.ID, RetryDelay: retry, noScore: !si.Ended,
		Create: func() (string, error) { return api.CreateSession(time.Now(), "", "") }}
	u.SetFinal(si.Ally, si.Enemy, si.Discard)
	return u
}

func closedChan() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

// Uploader sends completed HLS segments of one recording to the server.
type Uploader struct {
	API        *API
	Dir        string
	ID         string
	RetryDelay time.Duration

	// Create, if set and ID is empty, is retried until it yields a session ID
	// (server unreachable at match start must not stop the recording).
	Create func() (string, error)

	// Stream, if set, is sent live ("stream" transport) instead of uploading
	// segment files from Dir.
	Stream *streamBuf

	// Rate limits upload speed in bytes/s (0 = unlimited), see uploadRate.
	Rate float64

	noScore bool
	evMu    sync.Mutex // one event sender at a time (stream mode sends live)

	mu          sync.Mutex
	ally, enemy int
	discard     bool
	events      []map[string]any
	uploaded    map[string]bool
}

// AddEvent queues an event (round, meta) to be sent once the session exists.
func (u *Uploader) AddEvent(ev map[string]any) {
	u.mu.Lock()
	u.events = append(u.events, ev)
	u.mu.Unlock()
}

// prepare makes sure the session exists and queued events are sent.
func (u *Uploader) prepare() error {
	if u.ID == "" {
		if u.Create == nil {
			return errors.New("no session id")
		}
		id, err := u.Create()
		if err != nil {
			return err
		}
		u.ID = id
		_ = SaveSessionInfo(u.Dir, SessionInfo{ID: id})
	}
	return u.flushEvents(u.ID)
}

// flushEvents sends queued events to session id, in order.
func (u *Uploader) flushEvents(id string) error {
	u.evMu.Lock()
	defer u.evMu.Unlock()
	for {
		u.mu.Lock()
		if len(u.events) == 0 {
			u.mu.Unlock()
			return nil
		}
		ev := u.events[0]
		u.mu.Unlock()
		if err := u.API.Event(id, ev); err != nil {
			var he *HTTPError
			if !errors.As(err, &he) || he.Code >= 500 {
				return err
			}
			log.Printf("event %s rejected: %v", id, err)
		}
		u.mu.Lock()
		u.events = u.events[1:]
		u.mu.Unlock()
	}
}

func (u *Uploader) SetFinal(ally, enemy int, discard bool) {
	u.mu.Lock()
	u.ally, u.enemy, u.discard = ally, enemy, discard
	u.mu.Unlock()
}

type plSeg struct {
	name string
	dur  string
}

func readPlaylist(path string) (segs []plSeg, ended bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	dur := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(l, "#EXTINF:"):
			dur = strings.TrimPrefix(l, "#EXTINF:")
			if i := strings.IndexByte(dur, ','); i >= 0 {
				dur = dur[:i]
			}
		case l == "#EXT-X-ENDLIST":
			ended = true
		case l == "" || strings.HasPrefix(l, "#"):
		default:
			segs = append(segs, plSeg{filepath.Base(l), dur})
		}
	}
	return segs, ended
}

// syncOnce uploads every finished segment not yet uploaded. Returns an error
// on a temporary failure (caller retries).
func (u *Uploader) syncOnce() error {
	if u.uploaded == nil {
		u.uploaded = map[string]bool{}
	}
	segs, _ := readPlaylist(filepath.Join(u.Dir, "index.m3u8"))
	for _, s := range segs {
		if u.uploaded[s.name] {
			continue
		}
		p := filepath.Join(u.Dir, s.name)
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(s.name, "seg_"), ".ts"))
		f, ferr := os.Open(p)
		if err != nil || ferr != nil {
			u.uploaded[s.name] = true // already uploaded in an earlier run, or garbage
			continue
		}
		err = u.API.PutSegment(u.ID, n, s.dur, newPacedReader(f, u.Rate))
		f.Close()
		var he *HTTPError
		if errors.As(err, &he) && he.Code == 409 && u.Create != nil {
			// Server already closed this session (e.g. after a long outage):
			// continue the rest of the match in a follow-up session.
			log.Printf("upload %s %s: session closed by server, starting follow-up session", u.ID, s.name)
			u.ID = ""
			return err
		}
		if errors.As(err, &he) && he.Code >= 400 && he.Code < 500 {
			log.Printf("upload %s %s rejected (%v), dropping", u.ID, s.name, err)
		} else if err != nil {
			return err
		}
		u.uploaded[s.name] = true
		os.Remove(p)
	}
	return nil
}

// Run uploads segments as they appear until done is closed, then uploads the
// rest and finishes (or discards) the session. Local files are removed at the end.
func (u *Uploader) Run(ctx context.Context, done <-chan struct{}) error {
	finished := false
	for {
		select {
		case <-done:
			finished = true
		default:
		}
		err := u.prepare()
		if err == nil {
			if u.Stream != nil {
				err = u.streamOnce(ctx)
			} else {
				err = u.syncOnce()
			}
		}
		if err == nil && finished {
			if err = u.prepare(); err == nil { // events queued during the last transfer
				break
			}
		}
		if err != nil {
			log.Printf("upload %s: %v (retrying)", u.ID, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(u.retryDelay(err)):
		}
	}
	u.uploadOrphans()
	u.mu.Lock()
	ally, enemy, discard := u.ally, u.enemy, u.discard
	u.mu.Unlock()
	if !u.noScore {
		_ = SaveSessionInfo(u.Dir, SessionInfo{ID: u.ID, Ally: ally, Enemy: enemy, Discard: discard, Ended: true})
	}
	for {
		var err error
		switch {
		case u.ID == "":
			err = nil // session never created and nothing to finish
		case discard:
			err = u.API.Discard(u.ID)
		case u.noScore:
			err = u.API.FinishNoScore(u.ID)
		default:
			err = u.API.Finish(u.ID, ally, enemy)
		}
		var he *HTTPError
		if err == nil || (errors.As(err, &he) && he.Code >= 400 && he.Code < 500) {
			break
		}
		log.Printf("finish %s: %v (retrying)", u.ID, err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(u.retryDelay(err)):
		}
	}
	return os.RemoveAll(u.Dir)
}

func (u *Uploader) retryDelay(err error) time.Duration {
	d := u.RetryDelay
	if d == 0 {
		d = time.Second
	}
	if err != nil {
		return d * 5
	}
	return d
}

// uploadOrphans sends segment files that never made it into the playlist
// (e.g. ffmpeg's final playlist rewrite failed). Best effort, one attempt each.
func (u *Uploader) uploadOrphans() {
	if u.ID == "" {
		return
	}
	files, _ := filepath.Glob(filepath.Join(u.Dir, "seg_*.ts"))
	for _, p := range files {
		name := filepath.Base(p)
		if u.uploaded[name] {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "seg_"), ".ts"))
		if err != nil {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		err = u.API.PutSegment(u.ID, n, "0", f)
		f.Close()
		if err != nil {
			log.Printf("upload %s %s (not in playlist): %v", u.ID, name, err)
		}
	}
}
