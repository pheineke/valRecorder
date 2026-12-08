package main

// Match data sync: fetches Riot's match-details for recorded matches through
// the logged-in local Riot client and uploads them to the Pi
// (PUT /api/vods/{id}/match). Unofficial endpoints, read only — the same ones
// tracker tools use.

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

type histEntry struct {
	MatchID       string `json:"MatchID"`
	GameStartTime int64  `json:"GameStartTime"` // unix ms
	QueueID       string `json:"QueueID"`
}

var (
	glzRe     = regexp.MustCompile(`https://glz-([a-z]+)-1\.([a-z]+)\.a\.pvp\.net`)
	versionRe = regexp.MustCompile(`CI server version: (\S+)`)
)

// parseShooterLog finds region, shard and client version in Valorant's log.
func parseShooterLog(s string) (region, shard, version string) {
	if m := glzRe.FindStringSubmatch(s); m != nil {
		region, shard = m[1], m[2]
	}
	if m := versionRe.FindStringSubmatch(s); m != nil {
		version = m[1]
	}
	return
}

func shardFor(region string) string {
	switch region {
	case "latam", "br", "na", "pbe":
		return "na"
	}
	return region
}

// pickMatch finds the history entry whose game started closest to the
// recording start (agent select), within -3..+10 minutes.
func pickMatch(h []histEntry, start time.Time) (string, bool) {
	best, bestD := "", time.Duration(1<<62)
	for _, e := range h {
		d := time.UnixMilli(e.GameStartTime).Sub(start)
		if d < -3*time.Minute || d > 10*time.Minute {
			continue
		}
		if d < 0 {
			d = -d
		}
		if d < bestD {
			best, bestD = e.MatchID, d
		}
	}
	return best, best != ""
}

const clientPlatform = `{"platformType":"PC","platformOS":"Windows","platformOSVersion":"10.0.19042.1.256.64bit","platformChipset":"Unknown"}`

// MatchSource reads match history and details with the local client's tokens.
type MatchSource struct {
	lockfile, shooterLog string
	versionURL           string
	localScheme          string
	pdBase               func(shard string) string
	local, web           *http.Client

	mu   sync.Mutex
	auth pdAuth
}

type pdAuth struct{ access, entitlement, puuid, shard, version string }

func NewMatchSource(lockfile, shooterLog string) *MatchSource {
	return &MatchSource{
		lockfile: lockfile, shooterLog: shooterLog,
		versionURL:  "https://valorant-api.com/v1/version",
		localScheme: "https",
		pdBase:      func(shard string) string { return "https://pd." + shard + ".a.pvp.net" },
		local: &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}, // self-signed localhost cert
		web: &http.Client{Timeout: 20 * time.Second},
	}
}

func (s *MatchSource) authenticate() (pdAuth, error) {
	b, err := os.ReadFile(s.lockfile)
	if err != nil {
		return pdAuth{}, fmt.Errorf("Riot-Client läuft nicht: %w", err)
	}
	port, pw, err := parseLockfile(string(b))
	if err != nil {
		return pdAuth{}, err
	}
	req, _ := http.NewRequest("GET", s.localScheme+"://127.0.0.1:"+port+"/entitlements/v1/token", nil)
	req.SetBasicAuth("riot", pw)
	resp, err := s.local.Do(req)
	if err != nil {
		return pdAuth{}, err
	}
	defer resp.Body.Close()
	var tok struct {
		AccessToken string `json:"accessToken"`
		Token       string `json:"token"`
		Subject     string `json:"subject"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&tok) != nil || tok.AccessToken == "" {
		return pdAuth{}, fmt.Errorf("entitlements: HTTP %d", resp.StatusCode)
	}
	a := pdAuth{access: tok.AccessToken, entitlement: tok.Token, puuid: tok.Subject}
	logText, _ := os.ReadFile(s.shooterLog)
	region, shard, version := parseShooterLog(string(logText))
	if shard == "" {
		shard = shardFor(region)
	}
	if shard == "" {
		return pdAuth{}, errors.New("Region unbekannt (Valorant einmal starten)")
	}
	a.shard, a.version = shard, version
	if v := s.fetchVersion(); v != "" {
		a.version = v
	}
	s.mu.Lock()
	s.auth = a
	s.mu.Unlock()
	return a, nil
}

// fetchVersion asks valorant-api.com for the current client version string.
func (s *MatchSource) fetchVersion() string {
	if s.versionURL == "" {
		return ""
	}
	resp, err := s.web.Get(s.versionURL)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var v struct {
		Data struct {
			RiotClientVersion string `json:"riotClientVersion"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&v) != nil {
		return ""
	}
	return v.Data.RiotClientVersion
}

func (s *MatchSource) pdGet(a pdAuth, path string) ([]byte, error) {
	return s.pdDo(a, "GET", path, nil)
}

func (s *MatchSource) pdDo(a pdAuth, method, path string, body io.Reader) ([]byte, error) {
	req, _ := http.NewRequest(method, s.pdBase(a.shard)+path, body)
	req.Header.Set("Authorization", "Bearer "+a.access)
	req.Header.Set("X-Riot-Entitlements-JWT", a.entitlement)
	req.Header.Set("X-Riot-ClientPlatform", base64.StdEncoding.EncodeToString([]byte(clientPlatform)))
	req.Header.Set("X-Riot-ClientVersion", a.version)
	resp, err := s.web.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, &HTTPError{resp.StatusCode, strings.TrimSpace(string(b[:min(len(b), 200)]))}
	}
	return b, nil
}

// History returns the player's puuid and their last n matches.
func (s *MatchSource) History(n int) (string, []histEntry, error) {
	a, err := s.authenticate()
	if err != nil {
		return "", nil, err
	}
	b, err := s.pdGet(a, fmt.Sprintf("/match-history/v1/history/%s?startIndex=0&endIndex=%d", a.puuid, n))
	if err != nil {
		return "", nil, err
	}
	var h struct {
		History []histEntry `json:"History"`
	}
	if err := json.Unmarshal(b, &h); err != nil {
		return "", nil, err
	}
	return a.puuid, h.History, nil
}

// Details returns the raw match-details (uses the tokens from History).
func (s *MatchSource) Details(id string) (json.RawMessage, error) {
	s.mu.Lock()
	a := s.auth
	s.mu.Unlock()
	if a.access == "" {
		return nil, errors.New("not authenticated")
	}
	return s.pdGet(a, "/match-details/v1/matches/"+id)
}

// compUpdate is one entry of Riot's competitive updates: the rank and RR a
// competitive match left the player with.
type compUpdate struct {
	MatchID                 string `json:"MatchID"`
	TierAfterUpdate         int    `json:"TierAfterUpdate"`
	RankedRatingAfterUpdate int    `json:"RankedRatingAfterUpdate"`
	RankedRatingEarned      int    `json:"RankedRatingEarned"`
}

// CompUpdates returns the rank changes of the player's last n competitive matches.
func (s *MatchSource) CompUpdates(n int) ([]compUpdate, error) {
	a, err := s.authenticate()
	if err != nil {
		return nil, err
	}
	b, err := s.pdGet(a, fmt.Sprintf("/mmr/v1/players/%s/competitiveupdates?startIndex=0&endIndex=%d&queue=competitive", a.puuid, n))
	if err != nil {
		return nil, err
	}
	var u struct {
		Matches []compUpdate `json:"Matches"`
	}
	if err := json.Unmarshal(b, &u); err != nil {
		return nil, err
	}
	return u.Matches, nil
}

// playerName is a Riot ID (Name#Tag).
type playerName struct{ Name, Tag string }

// Names resolves Riot IDs: match-details come without them.
func (s *MatchSource) Names(puuids []string) (map[string]playerName, error) {
	s.mu.Lock()
	a := s.auth
	s.mu.Unlock()
	if a.access == "" {
		return nil, errors.New("not authenticated")
	}
	names := map[string]playerName{}
	ids, _ := json.Marshal(puuids)
	b, err := s.pdDo(a, "PUT", "/name-service/v2/players", strings.NewReader(string(ids)))
	if err == nil {
		var l []struct {
			Subject  string `json:"Subject"`
			GameName string `json:"GameName"`
			TagLine  string `json:"TagLine"`
		}
		if err = json.Unmarshal(b, &l); err == nil {
			for _, x := range l {
				if x.GameName != "" {
					names[x.Subject] = playerName{x.GameName, x.TagLine}
				}
			}
		}
	}
	// The player's own Riot ID is also known to the local client.
	if _, ok := names[a.puuid]; !ok {
		if n, ok := s.selfName(a.puuid); ok {
			names[a.puuid] = n
		}
	}
	if len(names) == 0 && err != nil {
		return nil, err
	}
	return names, nil
}

// selfName asks the local Riot client who is logged in.
func (s *MatchSource) selfName(puuid string) (playerName, bool) {
	b, err := os.ReadFile(s.lockfile)
	if err != nil {
		return playerName{}, false
	}
	port, pw, err := parseLockfile(string(b))
	if err != nil {
		return playerName{}, false
	}
	req, _ := http.NewRequest("GET", s.localScheme+"://127.0.0.1:"+port+"/chat/v1/session", nil)
	req.SetBasicAuth("riot", pw)
	resp, err := s.local.Do(req)
	if err != nil {
		return playerName{}, false
	}
	defer resp.Body.Close()
	var c struct {
		GameName string `json:"game_name"`
		GameTag  string `json:"game_tag"`
		Puuid    string `json:"puuid"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&c) != nil || c.GameName == "" || !strings.EqualFold(c.Puuid, puuid) {
		return playerName{}, false
	}
	return playerName{c.GameName, c.GameTag}, true
}

func decodeMatch(raw json.RawMessage) (map[string]any, []map[string]any) {
	var m map[string]any
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber() // keep timestamps exact
	if d.Decode(&m) != nil {
		return nil, nil
	}
	list, _ := m["players"].([]any)
	var players []map[string]any
	for _, x := range list {
		if p, ok := x.(map[string]any); ok {
			players = append(players, p)
		}
	}
	return m, players
}

// playerIDs lists the puuids of a match's players.
func playerIDs(raw json.RawMessage) []string {
	_, players := decodeMatch(raw)
	var ids []string
	for _, p := range players {
		if id, _ := p["subject"].(string); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// fillNames writes Riot IDs into players that have none.
func fillNames(raw json.RawMessage, names map[string]playerName) json.RawMessage {
	m, players := decodeMatch(raw)
	changed := false
	for _, p := range players {
		id, _ := p["subject"].(string)
		have, _ := p["gameName"].(string)
		if n, ok := names[id]; ok && have == "" {
			p["gameName"], p["tagLine"] = n.Name, n.Tag
			changed = true
		}
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

type matchFetcher interface {
	History(n int) (string, []histEntry, error)
	Details(id string) (json.RawMessage, error)
	Names(puuids []string) (map[string]playerName, error)
	CompUpdates(n int) ([]compUpdate, error)
}

// MatchSyncer attaches match data to the Pi's VODs that lack it.
type MatchSyncer struct {
	Pi  *API
	Src matchFetcher
	Now func() time.Time

	mu      sync.Mutex
	lastTry map[string]time.Time
	giveUp  map[string]bool
	// The same for the RR of competitive matches (see syncRR).
	rrTry    map[string]time.Time
	rrGiveUp map[string]bool
}

const (
	syncRetry  = 3 * time.Minute
	syncGiveUp = 3 * time.Hour       // no history entry after this: not a real match
	syncMaxAge = 14 * 24 * time.Hour // older VODs are out of the history window
)

func (m *MatchSyncer) gaveUp(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.giveUp[id]
}

type vodInfo struct {
	ID        string          `json:"id"`
	Source    string          `json:"source"`
	Status    string          `json:"status"`
	StartedAt time.Time       `json:"started_at"`
	Match     json.RawMessage `json:"match"`
	RR        json.RawMessage `json:"rr"`
}

// SyncOnce uploads match data for every VOD that needs it and is due, then
// the RR of competitive matches. It returns how many VODs were updated.
func (m *MatchSyncer) SyncOnce() (int, error) {
	var vods []vodInfo
	if err := m.Pi.do("GET", "/api/vods", nil, nil, &vods); err != nil {
		return 0, err
	}
	n, err := m.syncMatches(vods)
	if err != nil {
		return n, err
	}
	if n > 0 { // the new match data decides which VODs need RR
		if err := m.Pi.do("GET", "/api/vods", nil, nil, &vods); err != nil {
			return n, err
		}
	}
	r, err := m.syncRR(vods)
	return n + r, err
}

// syncRR attaches rank and RR after the match to competitive VODs that have
// match data but no RR yet. Riot keeps the last 20 competitive matches there.
func (m *MatchSyncer) syncRR(vods []vodInfo) (int, error) {
	now := m.Now()
	m.mu.Lock()
	if m.rrTry == nil {
		m.rrTry, m.rrGiveUp = map[string]time.Time{}, map[string]bool{}
	}
	todo := map[string]vodInfo{} // by Riot match id
	for _, v := range vods {
		var ms struct {
			MatchID string `json:"match_id"`
			Queue   string `json:"queue"`
		}
		if len(v.Match) == 0 || json.Unmarshal(v.Match, &ms) != nil || ms.Queue != "competitive" || ms.MatchID == "" ||
			(len(v.RR) > 0 && string(v.RR) != "null") || m.rrGiveUp[v.ID] || now.Sub(m.rrTry[v.ID]) < syncRetry {
			continue
		}
		m.rrTry[v.ID] = now
		todo[ms.MatchID] = v
	}
	m.mu.Unlock()
	if len(todo) == 0 {
		return 0, nil
	}
	ups, err := m.Src.CompUpdates(20)
	if err != nil {
		return 0, err
	}
	found := map[string]compUpdate{}
	for _, u := range ups {
		found[u.MatchID] = u
	}
	n := 0
	for mid, v := range todo {
		u, ok := found[mid]
		if !ok {
			if now.Sub(v.StartedAt) > syncGiveUp { // older than the last 20, or never ranked
				m.mu.Lock()
				m.rrGiveUp[v.ID] = true
				m.mu.Unlock()
			}
			continue
		}
		body := map[string]any{"match_id": mid, "tier": u.TierAfterUpdate, "rr": u.RankedRatingAfterUpdate, "earned": u.RankedRatingEarned}
		err := m.Pi.do("PUT", "/api/vods/"+v.ID+"/rr", jsonBody(body), nil, nil)
		var he *HTTPError
		if errors.As(err, &he) && he.Code >= 400 && he.Code < 500 {
			m.mu.Lock()
			m.rrGiveUp[v.ID] = true
			m.mu.Unlock()
			continue
		}
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// syncMatches uploads match data for every VOD that needs it and is due.
func (m *MatchSyncer) syncMatches(vods []vodInfo) (int, error) {
	now := m.Now()
	m.mu.Lock()
	if m.lastTry == nil {
		m.lastTry, m.giveUp = map[string]time.Time{}, map[string]bool{}
	}
	var todo []vodInfo
	nameless := map[string]bool{} // synced before, but without player names
	for _, v := range vods {
		hasMatch := len(v.Match) > 0 && string(v.Match) != "null"
		if hasMatch {
			var ms struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(v.Match, &ms) == nil && ms.Name == "" {
				hasMatch, nameless[v.ID] = false, true
			}
		}
		if v.Source != "client" || hasMatch || v.Status == "recording" || m.giveUp[v.ID] ||
			now.Sub(v.StartedAt) > syncMaxAge || now.Sub(m.lastTry[v.ID]) < syncRetry {
			continue
		}
		m.lastTry[v.ID] = now
		todo = append(todo, v)
	}
	m.mu.Unlock()
	if len(todo) == 0 {
		return 0, nil
	}
	puuid, hist, err := m.Src.History(20)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, v := range todo {
		id, ok := pickMatch(hist, v.StartedAt)
		if !ok {
			if now.Sub(v.StartedAt) > syncGiveUp {
				m.mu.Lock()
				m.giveUp[v.ID] = true
				m.mu.Unlock()
			}
			continue
		}
		raw, err := m.Src.Details(id)
		if err != nil {
			continue // not processed yet; retried later
		}
		names, _ := m.Src.Names(playerIDs(raw))
		if nameless[v.ID] && names[puuid].Name == "" {
			m.mu.Lock()
			m.giveUp[v.ID] = true // nothing new to add; tried again after a restart
			m.mu.Unlock()
			continue
		}
		raw = fillNames(raw, names)
		body := map[string]any{"puuid": puuid, "match": raw}
		err = m.Pi.do("PUT", "/api/vods/"+v.ID+"/match", jsonBody(body), nil, nil)
		var he *HTTPError
		if errors.As(err, &he) && he.Code >= 400 && he.Code < 500 {
			m.mu.Lock()
			m.giveUp[v.ID] = true // Pi rejected it (wrong player / deleted)
			m.mu.Unlock()
			continue
		}
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
