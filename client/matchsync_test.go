package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const me = "aaaaaaaa-0000-0000-0000-000000000001"

func TestParseShooterLog(t *testing.T) {
	log := `[2026.12.07-14.00.00:000][  0]LogShooter: Display: CI server version: release-09.11-shipping-6-2789123
[2026.12.07-14.00.05:000][  0]LogPlatformCommon: Platform HTTP Query End. QueryName: [Party_FetchCustomGameConfigs], URL [GET https://glz-eu-1.eu.a.pvp.net/parties/v1/parties/customgameconfigs], Response Code: [200]`
	region, shard, version := parseShooterLog(log)
	if region != "eu" || shard != "eu" || version != "release-09.11-shipping-6-2789123" {
		t.Fatalf("got %q %q %q", region, shard, version)
	}
	if r, s, _ := parseShooterLog("https://glz-latam-1.na.a.pvp.net/x"); r != "latam" || s != "na" {
		t.Fatalf("latam: %q %q", r, s)
	}
}

func TestShardForRegion(t *testing.T) {
	for region, shard := range map[string]string{"eu": "eu", "na": "na", "latam": "na", "br": "na", "ap": "ap", "kr": "kr"} {
		if got := shardFor(region); got != shard {
			t.Errorf("shardFor(%q) = %q, want %q", region, got, shard)
		}
	}
}

func TestPickMatchByStartTime(t *testing.T) {
	start := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC) // agent select began
	ms := func(d time.Duration) int64 { return start.Add(d).UnixMilli() }
	h := []histEntry{
		{MatchID: "earlier", GameStartTime: ms(-40 * time.Minute)},
		{MatchID: "this", GameStartTime: ms(95 * time.Second)}, // game starts after agent select
		{MatchID: "later", GameStartTime: ms(45 * time.Minute)},
	}
	if id, ok := pickMatch(h, start); !ok || id != "this" {
		t.Fatalf("picked %q %v", id, ok)
	}
	if _, ok := pickMatch(h[:1], start); ok {
		t.Fatal("must not pick a match 40 minutes away")
	}
}

// fakeRiot serves the local client API (lockfile auth) and the PD service.
func fakeRiot(t *testing.T) (*MatchSource, *int) {
	t.Helper()
	detailsCalls := 0
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "riot" || p != "secretpw" {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/entitlements/v1/token" {
			fmt.Fprint(w, `{"accessToken":"ACCESS","token":"ENTITLEMENT","subject":"`+me+`"}`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(local.Close)
	pd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ACCESS" || r.Header.Get("X-Riot-Entitlements-JWT") != "ENTITLEMENT" ||
			r.Header.Get("X-Riot-ClientVersion") != "release-09.11-shipping-6-2789123" {
			w.WriteHeader(403)
			return
		}
		if p, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Riot-ClientPlatform")); err != nil || !strings.Contains(string(p), "Windows") {
			w.WriteHeader(403)
			return
		}
		switch {
		case r.URL.Path == "/match-history/v1/history/"+me:
			fmt.Fprint(w, `{"Subject":"`+me+`","History":[{"MatchID":"m1","GameStartTime":1765111295000,"QueueID":"competitive"}]}`)
		case r.URL.Path == "/match-details/v1/matches/m1":
			detailsCalls++
			fmt.Fprint(w, `{"matchInfo":{"matchId":"m1"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(pd.Close)
	dir := t.TempDir()
	lock := filepath.Join(dir, "lockfile")
	_ = os.WriteFile(lock, []byte("Riot Client:1234:"+strings.TrimPrefix(local.URL, "http://127.0.0.1:")+":secretpw:https"), 0o644)
	logp := filepath.Join(dir, "ShooterGame.log")
	_ = os.WriteFile(logp, []byte("CI server version: release-09.11-shipping-6-2789123\nGET https://glz-eu-1.eu.a.pvp.net/x\n"), 0o644)
	src := NewMatchSource(lock, logp)
	src.localScheme = "http"
	src.pdBase = func(shard string) string {
		if shard != "eu" {
			t.Errorf("shard %q", shard)
		}
		return pd.URL
	}
	src.versionURL = "" // offline: version from the log
	return src, &detailsCalls
}

func TestMatchSourceHistoryAndDetails(t *testing.T) {
	src, calls := fakeRiot(t)
	puuid, h, err := src.History(20)
	if err != nil {
		t.Fatal(err)
	}
	if puuid != me || len(h) != 1 || h[0].MatchID != "m1" || h[0].GameStartTime != 1765111295000 {
		t.Fatalf("history %q %+v", puuid, h)
	}
	raw, err := src.Details("m1")
	if err != nil || !strings.Contains(string(raw), `"m1"`) || *calls != 1 {
		t.Fatalf("details %s %v", raw, err)
	}
}

// --- syncing with the Pi ---

type fakeFetcher struct {
	history []histEntry
	details map[string]string
	err     error
}

func (f *fakeFetcher) History(int) (string, []histEntry, error) { return me, f.history, f.err }
func (f *fakeFetcher) Details(id string) (json.RawMessage, error) {
	if d, ok := f.details[id]; ok {
		return json.RawMessage(d), nil
	}
	return nil, &HTTPError{404, "not found"}
}

type fakePi struct {
	mu   sync.Mutex
	vods []map[string]any
	puts map[string]string
	code int
}

func newFakePi(t *testing.T, vods []map[string]any) (*fakePi, *API) {
	f := &fakePi{vods: vods, puts: map[string]string{}, code: 200}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/vods":
			_ = json.NewEncoder(w).Encode(f.vods)
		case r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/match"):
			b, _ := io.ReadAll(r.Body)
			f.puts[strings.Split(r.URL.Path, "/")[3]] = string(b)
			w.WriteHeader(f.code)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return f, &API{Base: ts.URL, HC: &http.Client{Timeout: time.Second}}
}

func TestMatchSyncerUploadsMatchForUnsyncedClientVODs(t *testing.T) {
	now := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	start := now.Add(-time.Hour)
	vod := func(id, source, status string, at time.Time, match any) map[string]any {
		return map[string]any{"id": id, "source": source, "status": status, "started_at": at, "match": match}
	}
	pi, api := newFakePi(t, []map[string]any{
		vod("todo", "client", "ready", start, nil),
		vod("done", "client", "ready", start, map[string]any{"kills": 3}),
		vod("obs", "obs", "ready", start, nil),
		vod("live", "client", "recording", now, nil),
		vod("lost", "client", "ready", now.Add(-5*time.Hour), nil), // no history entry, old: give up
	})
	f := &fakeFetcher{history: []histEntry{{MatchID: "m1", GameStartTime: start.Add(90 * time.Second).UnixMilli()}},
		details: map[string]string{"m1": `{"matchInfo":{"matchId":"m1"}}`}}
	s := &MatchSyncer{Pi: api, Src: f, Now: func() time.Time { return now }}
	n, err := s.SyncOnce()
	if err != nil || n != 1 {
		t.Fatalf("synced %d, err %v", n, err)
	}
	pi.mu.Lock()
	body := pi.puts["todo"]
	others := len(pi.puts)
	pi.mu.Unlock()
	if others != 1 || !strings.Contains(body, `"puuid":"`+me+`"`) || !strings.Contains(body, `"matchId":"m1"`) {
		t.Fatalf("puts %v", pi.puts)
	}
	if !s.gaveUp("lost") {
		t.Fatal("old VOD without a history entry should be given up")
	}
}

func TestMatchSyncerRetriesLaterAndStopsWhenNothingToDo(t *testing.T) {
	now := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	start := now.Add(-2 * time.Minute) // match just ended: details not processed yet
	_, api := newFakePi(t, []map[string]any{{"id": "new", "source": "client", "status": "ready", "started_at": start}})
	f := &fakeFetcher{history: []histEntry{{MatchID: "m2", GameStartTime: start.Add(90 * time.Second).UnixMilli()}}, details: map[string]string{}}
	s := &MatchSyncer{Pi: api, Src: f, Now: func() time.Time { return now }}
	if n, _ := s.SyncOnce(); n != 0 || s.gaveUp("new") {
		t.Fatalf("synced %d / gave up too early", n)
	}
	f.details["m2"] = `{"matchInfo":{"matchId":"m2"}}`
	if n, _ := s.SyncOnce(); n != 0 { // retried too soon
		t.Fatal("retried within the back-off")
	}
	now = now.Add(4 * time.Minute)
	if n, err := s.SyncOnce(); n != 1 || err != nil {
		t.Fatalf("second attempt synced %d, err %v", n, err)
	}

	// Riot client offline: nothing to sync means no Riot calls at all.
	_, empty := newFakePi(t, nil)
	f2 := &fakeFetcher{err: fmt.Errorf("riot client not running")}
	if n, err := (&MatchSyncer{Pi: empty, Src: f2, Now: time.Now}).SyncOnce(); n != 0 || err != nil {
		t.Fatalf("idle sync: %d %v", n, err)
	}
}
