package main

import (
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const me = "aaaaaaaa-0000-0000-0000-000000000001"
const jett = "add6443a-41bd-e414-f6ad-e58d267f4e95"

func readFixture(t *testing.T, name string) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSummarizeCompetitive(t *testing.T) {
	s, players, err := summarize(readFixture(t, "match_comp.json"), me)
	if err != nil {
		t.Fatal(err)
	}
	want := MatchSummary{MatchID: "11111111-2222-3333-4444-555555555555", Queue: "competitive", Agent: jett,
		Kills: 29, Deaths: 10, Assists: 4, ACS: 374, HS: 25, Result: "win", AllyRounds: 13, EnemyRounds: 8, Tier: 15}
	if s.MatchID != want.MatchID || s.Queue != want.Queue || s.Agent != want.Agent || s.Kills != want.Kills ||
		s.Deaths != want.Deaths || s.Assists != want.Assists || s.ACS != want.ACS || s.HS != want.HS ||
		s.Result != want.Result || s.AllyRounds != want.AllyRounds || s.EnemyRounds != want.EnemyRounds || s.Tier != want.Tier {
		t.Fatalf("summary\n got %+v\nwant %+v", s, want)
	}
	if len(players) != 10 {
		t.Fatalf("%d players", len(players))
	}
	// Scoreboard: my team first, sorted by ACS; I am marked.
	if !players[0].Me || players[0].Name != "Player#TEST" || !players[0].Ally || players[5].Ally {
		t.Fatalf("scoreboard order/marking: %+v", players[:6])
	}
	if players[1].HS != 25 { // 1 head of 4 hits
		t.Fatalf("teammate HS %d", players[1].HS)
	}
}

func TestSummarizeDeathmatch(t *testing.T) {
	s, players, err := summarize(readFixture(t, "match_dm.json"), me)
	if err != nil {
		t.Fatal(err)
	}
	if s.Result != "loss" || s.Placement != 2 || s.Kills != 31 || s.ACS != 0 || s.AllyRounds != 0 {
		t.Fatalf("deathmatch summary %+v", s)
	}
	if len(players) != 4 || players[0].Kills != 40 {
		t.Fatalf("deathmatch board sorted by kills: %+v", players)
	}
}

// Real deathmatches carry a single pseudo round (roundNum 0, FreeForAll):
// that must not turn the whole match score into a per-round ACS.
func TestSummarizeDeathmatchWithPseudoRound(t *testing.T) {
	var m map[string]any
	_ = json.Unmarshal(readFixture(t, "match_dm.json"), &m)
	m["roundResults"] = []any{map[string]any{"roundNum": 0, "winningTeamRole": "FreeForAll", "playerStats": []any{}}}
	raw, _ := json.Marshal(m)
	s, players, err := summarize(raw, me)
	if err != nil {
		t.Fatal(err)
	}
	if s.ACS != 0 || s.Rounds != 0 {
		t.Fatalf("deathmatch ACS %d rounds %d", s.ACS, s.Rounds)
	}
	for _, p := range players {
		if p.ACS != 0 {
			t.Fatalf("deathmatch board has ACS: %+v", p)
		}
	}
}

func TestSummarizeRejectsForeignMatch(t *testing.T) {
	if _, _, err := summarize(readFixture(t, "match_comp.json"), "someone-else"); err == nil {
		t.Fatal("match without the player must be rejected")
	}
	if _, _, err := summarize(json.RawMessage(`{"nope":1}`), me); err == nil {
		t.Fatal("garbage must be rejected")
	}
}

func fakeAgentAPI(t *testing.T) (*httptest.Server, *int32) {
	var iconHits int32
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/agents":
			fmt.Fprintf(w, `{"status":200,"data":[{"uuid":%q,"displayName":"Jett","displayIcon":%q,"fullPortrait":%q}]}`, jett, ts.URL+"/icons/jett.png", ts.URL+"/full/jett.png")
		case r.URL.Path == "/full/jett.png": // like Riot's art: wider than tall
			w.Header().Set("Content-Type", "image/png")
			_ = png.Encode(w, image.NewNRGBA(image.Rect(0, 0, 2048, 1860)))
		case r.URL.Path == "/icons/jett.png":
			atomic.AddInt32(&iconHits, 1)
			w.Header().Set("Content-Type", "image/png")
			img := image.NewNRGBA(image.Rect(0, 0, 1024, 1024))
			for i := range img.Pix {
				img.Pix[i] = 0xc8
			}
			_ = png.Encode(w, img)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts, &iconHits
}

func putMatch(t *testing.T, url string, body any) (int, string) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("PUT", url, strings.NewReader(string(b)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

func TestPutMatchStoresSummaryAndScoreboard(t *testing.T) {
	srv, ts, _ := newTestServer(t)
	api, _ := fakeAgentAPI(t)
	srv.agents = NewAgents(api.URL, srv.store.Root())
	m, _ := srv.store.CreateSession(time.Now(), "Sunset", "Competitive")
	_ = srv.store.Update(m.ID, func(m *Meta) { m.Status = StatusReady; m.Ally, m.Enemy = 12, 8 })

	body := map[string]any{"puuid": me, "match": readFixture(t, "match_comp.json")}
	if c, out := putMatch(t, ts.URL+"/api/vods/"+m.ID+"/match", body); c != 200 {
		t.Fatalf("PUT match %d %s", c, out)
	}
	got, _ := srv.store.Get(m.ID)
	if got.Match == nil || got.Match.Kills != 29 || got.Match.AgentName != "Jett" {
		t.Fatalf("meta match %+v", got.Match)
	}
	if got.Ally != 13 || got.Enemy != 8 { // the official score wins over presence polling
		t.Fatalf("score %d:%d", got.Ally, got.Enemy)
	}
	if _, err := os.Stat(filepath.Join(srv.store.Dir(m.ID), "match.json")); err != nil {
		t.Fatal("raw match not stored")
	}
	var list []Meta
	doJSON(t, "GET", ts.URL+"/api/vods", nil, &list)
	if list[0].Match == nil || list[0].Match.ACS != 374 {
		t.Fatal("summary missing from VOD list")
	}
	var detail struct {
		Summary MatchSummary `json:"summary"`
		Players []PlayerLine `json:"players"`
		Rounds  []RoundLine  `json:"rounds"`
	}
	if c := doJSON(t, "GET", ts.URL+"/api/vods/"+m.ID+"/match", nil, &detail); c != 200 || len(detail.Players) != 10 || detail.Players[0].AgentName != "Jett" || len(detail.Rounds) != 20 {
		t.Fatalf("GET match %d %+v", c, detail)
	}

	if c, _ := putMatch(t, ts.URL+"/api/vods/20261207-213000-ffff/match", body); c != 404 {
		t.Fatalf("unknown vod: %d", c)
	}
	if c, _ := putMatch(t, ts.URL+"/api/vods/"+m.ID+"/match", map[string]any{"puuid": "x", "match": readFixture(t, "match_comp.json")}); c != 400 {
		t.Fatalf("foreign match: %d", c)
	}
	if c := doJSON(t, "GET", ts.URL+"/api/vods/"+m.ID+"/match", nil, nil); c != 200 {
		t.Fatal("rejected PUT must not remove existing match data")
	}
}

// A parser fix must reach existing VODs: the summary is rebuilt from
// match.json on startup.
func TestMatchSummaryRebuiltOnStartup(t *testing.T) {
	srv, _, _ := newTestServer(t)
	m, _ := srv.store.CreateSession(time.Now(), "Sunset", "Competitive")
	_ = srv.store.Update(m.ID, func(m *Meta) { m.Status = StatusReady; m.Puuid = me; m.Match = &MatchSummary{Kills: 1} })
	if err := os.WriteFile(filepath.Join(srv.store.Dir(m.ID), "match.json"), readFixture(t, "match_comp.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.Maintain(true)
	got, _ := srv.store.Get(m.ID)
	if got.Match == nil || got.Match.Kills != 29 {
		t.Fatalf("not rebuilt: %+v", got.Match)
	}
}

func TestAgentIconIsCached(t *testing.T) {
	srv, ts, _ := newTestServer(t)
	api, hits := fakeAgentAPI(t)
	srv.agents = NewAgents(api.URL, srv.store.Root())
	for i := 0; i < 2; i++ {
		resp, err := http.Get(ts.URL + "/agents/" + jett + ".png")
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || err != nil {
			t.Fatalf("icon %d %v", resp.StatusCode, err)
		}
		// valorant-api.com only offers 1024 px icons: shrink them for the tiles.
		if b := img.Bounds(); b.Dx() != 128 || b.Dy() != 128 {
			t.Fatalf("icon %v, want 128x128", b)
		}
		if c := color.NRGBAModel.Convert(img.At(64, 64)).(color.NRGBA); c.R != 0xc8 || c.A != 0xc8 {
			t.Fatalf("downscaled color wrong: %+v", c)
		}
	}
	if atomic.LoadInt32(hits) != 1 {
		t.Fatalf("icon downloaded %d times, want 1", *hits)
	}
	for _, bad := range []string{"/agents/nope.png", "/agents/" + strings.Repeat("0", 8) + "-0000-0000-0000-000000000000.png"} {
		if resp, _ := http.Get(ts.URL + bad); resp.StatusCode != 404 {
			t.Errorf("%s: %d, want 404", bad, resp.StatusCode)
		}
	}
}

// Full-body agent art for the profile banner: cached, shrunk, proportions kept.
func TestAgentPortraitIsShrunkKeepingProportions(t *testing.T) {
	srv, ts, _ := newTestServer(t)
	api, _ := fakeAgentAPI(t)
	srv.agents = NewAgents(api.URL, srv.store.Root())
	resp, err := http.Get(ts.URL + "/agents/full/" + jett + ".png")
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || err != nil {
		t.Fatalf("portrait %d %v", resp.StatusCode, err)
	}
	if b := img.Bounds(); b.Dx() != 640 || b.Dy() != 581 {
		t.Fatalf("portrait %v, want 640x581", b)
	}
	if resp, _ := http.Get(ts.URL + "/agents/full/nope.png"); resp.StatusCode != 404 {
		t.Fatalf("bad id: %d", resp.StatusCode)
	}
}

// Hand-made 5-round swiftplay match (half time after 4 rounds); expected
// values worked out by hand in testdata/match_rounds.json.
func TestMatchDetailsRoundsAndStats(t *testing.T) {
	d, err := matchDetails(readFixture(t, "match_rounds.json"), me)
	if err != nil {
		t.Fatal(err)
	}
	type r struct {
		win          bool
		end, side    string
		kills, dmg   int
		died, fk, fd bool
		loadout      int
	}
	want := []r{
		{true, "Eliminated", "defense", 1, 150, false, true, false, 800},
		{false, "Bomb detonated", "defense", 0, 40, true, false, true, 2900},
		{false, "Eliminated", "defense", 0, 0, true, false, true, 1500},
		{true, "Bomb defused", "defense", 2, 300, false, false, false, 3900}, // mate died first: 1v2 clutch
		{true, "Bomb detonated", "attack", 1, 160, false, false, false, 4700},
	}
	if len(d.Rounds) != len(want) {
		t.Fatalf("%d rounds", len(d.Rounds))
	}
	for i, w := range want {
		g := d.Rounds[i]
		if g.N != i+1 || g.Win != w.win || g.End != w.end || g.Side != w.side || g.Kills != w.kills || g.Damage != w.dmg ||
			g.Died != w.died || g.FirstKill != w.fk || g.FirstDeath != w.fd || g.Loadout != w.loadout {
			t.Errorf("round %d: got %+v want %+v", i+1, g, w)
		}
	}
	s := d.Stats
	if d.Rounds[3].Clutch != 2 || d.Rounds[0].Clutch != 0 {
		t.Fatalf("clutch: round 4 %d, round 1 %d", d.Rounds[3].Clutch, d.Rounds[0].Clutch)
	}
	if s.ADR != 130 || s.DDDelta != 72 || s.KAST != 80 || s.FirstKills != 1 || s.Clutches != 1 || s.FirstDeaths != 2 ||
		s.DamageGiven != 650 || s.DamageTaken != 290 || s.Plants != 1 || s.Defuses != 1 || s.Multi[2] != 1 || s.Multi[3] != 0 {
		t.Fatalf("stats %+v", s)
	}
	if !d.Rounds[1].Traded || d.Rounds[2].Traded {
		t.Fatal("round 2: my killer died 2 s later (traded); round 3 not")
	}
	if len(d.Duels) != 2 {
		t.Fatalf("duels %+v", d.Duels)
	}
	for _, du := range d.Duels {
		if du.Kills != 2 || du.Deaths != 1 || (du.Name != "Foe#EUW" && du.Name != "Enemy#EUW") {
			t.Errorf("duel %+v", du)
		}
	}
}

func TestMatchDetailsDeathmatchHasNoRounds(t *testing.T) {
	d, err := matchDetails(readFixture(t, "match_dm.json"), me)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Rounds) != 0 || d.Stats.KAST != 0 {
		t.Fatalf("deathmatch details %+v", d)
	}
}

// The list/front page needs the per-match aggregates without loading match.json.
func TestSummaryCarriesProfileAndAdvancedStats(t *testing.T) {
	s, _, err := summarize(readFixture(t, "match_rounds.json"), me)
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "Player#TEST" || s.Level != 87 || s.Card != "9fb348bc-41a0-91ad-8a3e-818035c4e561" {
		t.Fatalf("profile %q %d %q", s.Name, s.Level, s.Card)
	}
	if s.Rounds != 5 || s.ADR != 130 || s.DDDelta != 72 || s.KAST != 80 || s.FirstKills != 1 || s.FirstDeaths != 2 ||
		s.Clutches != 1 || s.K3 != 0 || s.K4 != 0 || s.Aces != 0 {
		t.Fatalf("stats %+v", s)
	}
	if s.HeadHits != 5 || s.BodyHits != 15 || s.LegHits != 0 {
		t.Fatalf("hits %d/%d/%d", s.HeadHits, s.BodyHits, s.LegHits)
	}
	if s.Position != 1 || s.MVP != "match" {
		t.Fatalf("position %d mvp %q", s.Position, s.MVP)
	}
	if len(s.Mates) != 1 || s.Mates[0] != "Mate#EUW" {
		t.Fatalf("mates %v", s.Mates)
	}
}

// The full match view agrees with the single-player details for me and
// carries the same stats for everyone else.
func TestFullMatchStatsForAllPlayers(t *testing.T) {
	raw := readFixture(t, "match_rounds.json")
	f, err := fullMatch(raw, me)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := matchDetails(raw, me)
	if f.FFA || len(f.Rounds) != 5 || len(f.Teams) != 2 || !f.Teams[0].Ally || len(f.Players) < 4 {
		t.Fatalf("shape: ffa=%v rounds=%d teams=%+v players=%d", f.FFA, len(f.Rounds), f.Teams, len(f.Players))
	}
	var mine *FullPlayer
	kills, deaths := 0, 0
	for i := range f.Players {
		p := &f.Players[i]
		if p.Me {
			mine = p
		}
		for _, v := range p.Versus {
			kills += v.Kills
			deaths += v.Deaths
		}
		if i > 0 && p.Ally && !f.Players[i-1].Ally {
			t.Fatal("my team must come first")
		}
	}
	if mine == nil || !mine.Ally {
		t.Fatal("me missing")
	}
	if int(mine.ADR+0.5) != d.Stats.ADR || mine.DDDelta != d.Stats.DDDelta || mine.KAST != d.Stats.KAST ||
		mine.FK != d.Stats.FirstKills || mine.FD != d.Stats.FirstDeaths {
		t.Fatalf("me %+v, details %+v", mine, d.Stats)
	}
	if kills == 0 || kills != deaths {
		t.Fatalf("duel matrix: %d kills, %d deaths", kills, deaths)
	}
	if got := mine.Attack.Kills + mine.Defense.Kills; got != mine.Kills {
		t.Fatalf("attack+defense kills %d, total %d", got, mine.Kills)
	}
	r := f.Rounds[0]
	if r.N != 1 || len(r.Players) != len(f.Players) || r.Attack == "" || r.Winner == "" {
		t.Fatalf("round %+v", r)
	}
	for i := 1; i < len(f.Rounds[3].Kills); i++ {
		if f.Rounds[3].Kills[i].T < f.Rounds[3].Kills[i-1].T {
			t.Fatal("kills not in time order")
		}
	}
}

func TestFullMatchDeathmatch(t *testing.T) {
	f, err := fullMatch(readFixture(t, "match_dm.json"), me)
	if err != nil {
		t.Fatal(err)
	}
	if !f.FFA || len(f.Rounds) != 0 || len(f.Teams) != 0 || f.Players[0].Kills != 40 || f.Players[0].ACS != 0 {
		t.Fatalf("deathmatch %+v", f)
	}
	if b, _ := json.Marshal(f); !strings.Contains(string(b), `"rounds":[]`) || !strings.Contains(string(b), `"teams":[]`) {
		t.Fatalf("the page needs empty lists, not null: %.120s", b)
	}
}

func TestWeaponKey(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"Weapon", "9C82E19D-4575-0200-1A81-3EACF00CF872"}: "9c82e19d-4575-0200-1a81-3eacf00cf872",
		{"Weapon", ""}: "other", {"Ability", "Ultimate"}: "ability", {"Bomb", ""}: "spike", {"Melee", ""}: "melee", {"", ""}: "other"} {
		if got := weaponKey(in[0], in[1]); got != want {
			t.Errorf("weaponKey(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestPutRRNeedsTheSameMatch(t *testing.T) {
	srv, ts, _ := newTestServer(t)
	m, _ := srv.store.CreateSession(time.Now(), "Sunset", "Competitive")
	rr := map[string]any{"match_id": "11111111-2222-3333-4444-555555555555", "tier": 12, "rr": 45, "earned": -17}
	if c, _ := putMatch(t, ts.URL+"/api/vods/"+m.ID+"/rr", rr); c != 400 {
		t.Fatalf("RR without match data: %d", c)
	}
	if c, out := putMatch(t, ts.URL+"/api/vods/"+m.ID+"/match", map[string]any{"puuid": me, "match": readFixture(t, "match_comp.json")}); c != 200 {
		t.Fatalf("PUT match %d %s", c, out)
	}
	if c, _ := putMatch(t, ts.URL+"/api/vods/"+m.ID+"/rr", map[string]any{"match_id": "other", "tier": 12, "rr": 45}); c != 400 {
		t.Fatalf("RR of another match: %d", c)
	}
	if c, out := putMatch(t, ts.URL+"/api/vods/"+m.ID+"/rr", rr); c != 200 {
		t.Fatalf("PUT rr %d %s", c, out)
	}
	var list []Meta
	doJSON(t, "GET", ts.URL+"/api/vods", nil, &list)
	if list[0].RR == nil || *list[0].RR != (RankUpdate{"11111111-2222-3333-4444-555555555555", 12, 45, -17}) {
		t.Fatalf("rr in list %+v", list[0].RR)
	}
}
