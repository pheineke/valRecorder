package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCreateSessionIDAndMeta(t *testing.T) {
	s := newTestStore(t)
	start := time.Date(2026, 12, 7, 21, 30, 0, 0, time.Local)
	m, err := s.CreateSession(start, "Ascent", "Competitive")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(m.ID, "20261207-213000-") {
		t.Fatalf("id = %q", m.ID)
	}
	if m.Status != StatusRecording || m.Map != "Ascent" || m.Mode != "Competitive" {
		t.Fatalf("meta = %+v", m)
	}
	got, err := s.Get(m.ID)
	if err != nil || got.ID != m.ID {
		t.Fatalf("get: %v %+v", err, got)
	}
}

func TestListSortedNewestFirst(t *testing.T) {
	s := newTestStore(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	a, _ := s.CreateSession(base, "", "")
	c, _ := s.CreateSession(base.Add(48*time.Hour), "", "")
	b, _ := s.CreateSession(base.Add(24*time.Hour), "", "")
	l := s.List()
	if len(l) != 3 || l[0].ID != c.ID || l[1].ID != b.ID || l[2].ID != a.ID {
		t.Fatalf("order: %v %v %v", l[0].ID, l[1].ID, l[2].ID)
	}
}

func TestPutSegmentIdempotent(t *testing.T) {
	s := newTestStore(t)
	m, _ := s.CreateSession(time.Now(), "", "")
	if err := s.PutSegment(m.ID, 0, 10.0, strings.NewReader("aaaa")); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSegment(m.ID, 0, 10.0, strings.NewReader("bb")); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSegment(m.ID, 1, 9.5, strings.NewReader("cc")); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(m.ID)
	if len(got.Segments) != 2 || got.Segments[0] != 10.0 || got.Segments[1] != 9.5 {
		t.Fatalf("segments %+v", got.Segments)
	}
	b, _ := os.ReadFile(filepath.Join(s.Dir(m.ID), "seg_00000.ts"))
	if string(b) != "bb" {
		t.Fatalf("seg0 = %q", b)
	}
	if got.Duration != 19.5 {
		t.Fatalf("duration %v", got.Duration)
	}
}

func TestRejectsBadIDs(t *testing.T) {
	s := newTestStore(t)
	for _, id := range []string{"../etc", "a/b", "", "x"} {
		if err := s.PutSegment(id, 0, 1, strings.NewReader("x")); err == nil {
			t.Fatalf("accepted id %q", id)
		}
	}
	m, _ := s.CreateSession(time.Now(), "", "")
	if err := s.PutSegment(m.ID, -1, 1, strings.NewReader("x")); err == nil {
		t.Fatal("accepted negative segment")
	}
	if err := s.PutSegment(m.ID, 0, 1, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	s.mustSetStatus(t, m.ID, StatusReady)
	if err := s.PutSegment(m.ID, 1, 1, strings.NewReader("x")); err == nil {
		t.Fatal("accepted segment after finish")
	}
}

func (s *Store) mustSetStatus(t *testing.T, id, st string) {
	t.Helper()
	if err := s.Update(id, func(m *Meta) { m.Status = st }); err != nil {
		t.Fatal(err)
	}
}

func TestEventsRoundsAndMeta(t *testing.T) {
	s := newTestStore(t)
	m, _ := s.CreateSession(time.Now(), "", "")
	_ = s.AddEvent(m.ID, Event{Type: "round", T: 95.5, Ally: 1, Enemy: 0})
	_ = s.AddEvent(m.ID, Event{Type: "meta", Map: "Bind", Mode: "Unrated"})
	_ = s.AddEvent(m.ID, Event{Type: "round", T: 190, Ally: 1, Enemy: 1})
	got, _ := s.Get(m.ID)
	if len(got.Rounds) != 2 || got.Rounds[1].T != 190 || got.Map != "Bind" || got.Mode != "Unrated" {
		t.Fatalf("%+v", got)
	}
	if got.Ally != 1 || got.Enemy != 1 {
		t.Fatalf("score %d:%d", got.Ally, got.Enemy)
	}
}

func TestStaleSessions(t *testing.T) {
	s := newTestStore(t)
	m1, _ := s.CreateSession(time.Now(), "", "")
	m2, _ := s.CreateSession(time.Now(), "", "")
	_ = s.Update(m1.ID, func(m *Meta) { m.LastActivity = time.Now().Add(-6 * time.Minute) })
	st := s.Stale(time.Now(), 5*time.Minute)
	if len(st) != 1 || st[0] != m1.ID {
		t.Fatalf("stale %v (m2=%s)", st, m2.ID)
	}
}

func TestDelete(t *testing.T) {
	s := newTestStore(t)
	m, _ := s.CreateSession(time.Now(), "", "")
	if err := s.Delete(m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(m.ID); err == nil {
		t.Fatal("still there")
	}
	if len(s.List()) != 0 {
		t.Fatal("list not empty")
	}
}

func TestPickDeletions(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	vods := []Meta{
		{ID: "new", StartedAt: t0.Add(3 * time.Hour), Status: StatusReady, Size: 5},
		{ID: "live", StartedAt: t0, Status: StatusRecording, Size: 100},
		{ID: "old", StartedAt: t0.Add(time.Hour), Status: StatusReady, Size: 3},
		{ID: "mid", StartedAt: t0.Add(2 * time.Hour), Status: StatusReady, Size: 4},
	}
	if got := pickDeletions(vods, 20, 10); len(got) != 0 {
		t.Fatalf("enough space but deleted %v", got)
	}
	got := pickDeletions(vods, 5, 10)
	if len(got) != 2 || got[0] != "old" || got[1] != "mid" {
		t.Fatalf("got %v", got)
	}
	got = pickDeletions(vods, 0, 1000)
	if len(got) != 3 {
		t.Fatalf("must never delete live: %v", got)
	}
}
