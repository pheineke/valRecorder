package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

const (
	StatusRecording  = "recording"
	StatusFinalizing = "finalizing"
	StatusReady      = "ready"
	StatusError      = "error"
)

// Round is a round-end marker: T seconds into the video, score after the round.
type Round struct {
	T     float64 `json:"t"`
	Ally  int     `json:"ally"`
	Enemy int     `json:"enemy"`
}

// Event is posted by the client during a recording.
type Event struct {
	Type  string  `json:"type"` // "round" | "meta"
	T     float64 `json:"t,omitempty"`
	Ally  int     `json:"ally,omitempty"`
	Enemy int     `json:"enemy,omitempty"`
	Map   string  `json:"map,omitempty"`
	Mode  string  `json:"mode,omitempty"`
}

type Meta struct {
	ID           string    `json:"id"`
	StartedAt    time.Time `json:"started_at"`
	Source       string    `json:"source"` // "client" | "obs"
	Map          string    `json:"map"`
	Mode         string    `json:"mode"`
	Status       string    `json:"status"`
	Error        string    `json:"error,omitempty"`
	Segments     []float64 `json:"segments"` // duration per segment index, 0 = missing
	Duration     float64   `json:"duration"`
	Size         int64     `json:"size"`
	Ally         int       `json:"ally"`
	Enemy        int       `json:"enemy"`
	Rounds       []Round   `json:"rounds"`
	HasMic       bool      `json:"has_mic"`
	LastActivity time.Time `json:"last_activity"`
	// Match data from the Riot client (see match.go).
	Puuid string        `json:"puuid,omitempty"`
	Match *MatchSummary `json:"match,omitempty"`
	RR    *RankUpdate   `json:"rr,omitempty"` // competitive only, from the client
}

var idRe = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{4}$`)

var (
	ErrNotFound      = errors.New("not found")
	ErrSessionClosed = errors.New("session ist bereits beendet")
	ErrBadRequest    = errors.New("bad request")
)

type Store struct {
	root string
	mu   sync.Mutex
	vods map[string]*Meta
}

func NewStore(root string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(root, "vods"), 0o755); err != nil {
		return nil, err
	}
	s := &Store{root: root, vods: map[string]*Meta{}}
	entries, _ := os.ReadDir(filepath.Join(root, "vods"))
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(root, "vods", e.Name(), "meta.json"))
		if err != nil {
			continue
		}
		var m Meta
		if json.Unmarshal(b, &m) == nil && m.ID == e.Name() {
			s.vods[m.ID] = &m
		}
	}
	return s, nil
}

func (s *Store) Root() string         { return s.root }
func (s *Store) Dir(id string) string { return filepath.Join(s.root, "vods", id) }

func (s *Store) CreateSession(start time.Time, mapName, mode string) (Meta, error) {
	var rnd [2]byte
	_, _ = rand.Read(rnd[:])
	m := &Meta{
		ID:           start.Local().Format("20060102-150405") + "-" + hex.EncodeToString(rnd[:]),
		StartedAt:    start,
		Source:       "client",
		Map:          mapName,
		Mode:         mode,
		Status:       StatusRecording,
		Segments:     []float64{},
		Rounds:       []Round{},
		LastActivity: time.Now(),
	}
	if err := os.MkdirAll(s.Dir(m.ID), 0o755); err != nil {
		return Meta{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vods[m.ID] = m
	return *m, s.saveLocked(m)
}

func (s *Store) saveLocked(m *Meta) error {
	b, _ := json.MarshalIndent(m, "", " ")
	tmp := filepath.Join(s.Dir(m.ID), "meta.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.Dir(m.ID), "meta.json"))
}

func (s *Store) Get(id string) (Meta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.vods[id]
	if !ok {
		return Meta{}, ErrNotFound
	}
	c := *m
	c.Segments = append([]float64(nil), m.Segments...)
	c.Rounds = append([]Round(nil), m.Rounds...)
	return c, nil
}

// Update applies fn to the meta and persists it.
func (s *Store) Update(id string, fn func(m *Meta)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.vods[id]
	if !ok {
		return ErrNotFound
	}
	fn(m)
	return s.saveLocked(m)
}

func (s *Store) List() []Meta {
	s.mu.Lock()
	out := make([]Meta, 0, len(s.vods))
	for _, m := range s.vods {
		out = append(out, *m)
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].StartedAt.After(out[j].StartedAt)
	})
	return out
}

func SegName(n int) string { return fmt.Sprintf("seg_%05d.ts", n) }

func (s *Store) PutSegment(id string, n int, dur float64, r io.Reader) error {
	if !idRe.MatchString(id) {
		return ErrNotFound
	}
	if n < 0 || n > 99999 {
		return ErrBadRequest
	}
	if _, err := s.Get(id); err != nil {
		return err
	}
	if s.status(id) != StatusRecording {
		return ErrSessionClosed
	}
	tmp, err := os.CreateTemp(s.Dir(id), "upload-*")
	if err != nil {
		return err
	}
	_, err = io.Copy(tmp, r)
	tmp.Close()
	if err != nil {
		os.Remove(tmp.Name())
		return err
	}
	final := filepath.Join(s.Dir(id), SegName(n))
	if err := os.Rename(tmp.Name(), final); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	closed := false
	err = s.Update(id, func(m *Meta) {
		if m.Status != StatusRecording { // finalize started meanwhile
			closed = true
			return
		}
		for len(m.Segments) <= n {
			m.Segments = append(m.Segments, 0)
		}
		m.Segments[n] = dur
		m.Duration = 0
		for _, d := range m.Segments {
			m.Duration += d
		}
		m.LastActivity = time.Now()
	})
	if closed {
		os.Remove(final)
		return ErrSessionClosed
	}
	return err
}

func (s *Store) status(id string) string {
	m, err := s.Get(id)
	if err != nil {
		return ""
	}
	return m.Status
}

func (s *Store) AddEvent(id string, e Event) error {
	return s.Update(id, func(m *Meta) {
		switch e.Type {
		case "round":
			m.Rounds = append(m.Rounds, Round{T: e.T, Ally: e.Ally, Enemy: e.Enemy})
			m.Ally, m.Enemy = e.Ally, e.Enemy
		case "meta":
			if e.Map != "" {
				m.Map = e.Map
			}
			if e.Mode != "" {
				m.Mode = e.Mode
			}
		}
		m.LastActivity = time.Now()
	})
}

// Stale returns recording sessions without activity for longer than timeout.
func (s *Store) Stale(now time.Time, timeout time.Duration) []string {
	var out []string
	for _, m := range s.List() {
		if m.Status == StatusRecording && now.Sub(m.LastActivity) > timeout {
			out = append(out, m.ID)
		}
	}
	return out
}

func (s *Store) Delete(id string) error {
	if !idRe.MatchString(id) {
		return ErrNotFound
	}
	s.mu.Lock()
	_, ok := s.vods[id]
	delete(s.vods, id)
	s.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	return os.RemoveAll(s.Dir(id))
}

// pickDeletions returns IDs of finished VODs to delete (oldest first) until
// free space reaches minFree. Never touches sessions that are not ready/error.
func pickDeletions(vods []Meta, free, minFree int64) []string {
	if free >= minFree {
		return nil
	}
	c := append([]Meta(nil), vods...)
	sort.Slice(c, func(i, j int) bool { return c[i].StartedAt.Before(c[j].StartedAt) })
	var out []string
	for _, m := range c {
		if free >= minFree {
			break
		}
		if m.Status != StatusReady && m.Status != StatusError {
			continue
		}
		out = append(out, m.ID)
		free += m.Size
	}
	return out
}
