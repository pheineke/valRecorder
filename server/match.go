package main

// Match data from the Riot client (match-details), uploaded by the PC after a
// match: PUT /api/vods/{id}/match {"puuid", "match": <raw match-details>}.
// The raw JSON is kept as match.json; the summary for the list and the
// scoreboard for the VOD page are derived from it (and rebuilt on startup).

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type MatchSummary struct {
	MatchID     string `json:"match_id"`
	Queue       string `json:"queue"`
	Agent       string `json:"agent"` // agent UUID (lowercase)
	AgentName   string `json:"agent_name,omitempty"`
	Kills       int    `json:"kills"`
	Deaths      int    `json:"deaths"`
	Assists     int    `json:"assists"`
	ACS         int    `json:"acs"`    // 0 when the mode has no rounds
	HS          int    `json:"hs"`     // headshot % of hits
	Result      string `json:"result"` // win | loss | draw
	AllyRounds  int    `json:"ally_rounds"`
	EnemyRounds int    `json:"enemy_rounds"`
	Placement   int    `json:"placement,omitempty"` // free-for-all modes
	Tier        int    `json:"tier"`

	// Profile and advanced stats for the front page.
	Name        string   `json:"name,omitempty"` // Name#Tag
	Level       int      `json:"level,omitempty"`
	Card        string   `json:"card,omitempty"` // player card UUID
	Rounds      int      `json:"rounds"`
	ADR         int      `json:"adr"`
	DDDelta     int      `json:"dd_delta"`
	KAST        int      `json:"kast"`
	FirstKills  int      `json:"first_kills"`
	FirstDeaths int      `json:"first_deaths"`
	Clutches    int      `json:"clutches"`
	K3          int      `json:"k3"`
	K4          int      `json:"k4"`
	Aces        int      `json:"aces"`
	HeadHits    int      `json:"head_hits"`
	BodyHits    int      `json:"body_hits"`
	LegHits     int      `json:"leg_hits"`
	Position    int      `json:"position"`      // ACS rank among all players
	MVP         string   `json:"mvp,omitempty"` // match | team
	Mates       []string `json:"mates,omitempty"`
}

type PlayerLine struct {
	Name      string `json:"name"` // Name#Tag
	Agent     string `json:"agent"`
	AgentName string `json:"agent_name,omitempty"`
	Ally      bool   `json:"ally"`
	Me        bool   `json:"me"`
	Kills     int    `json:"kills"`
	Deaths    int    `json:"deaths"`
	Assists   int    `json:"assists"`
	ACS       int    `json:"acs"`
	HS        int    `json:"hs"`
	Tier      int    `json:"tier"`
}

// riotMatch is the part of Riot's match-details we use.
type riotMatch struct {
	MatchInfo struct {
		MatchID string `json:"matchId"`
		QueueID string `json:"queueId"`
	} `json:"matchInfo"`
	Players []struct {
		Subject     string `json:"subject"`
		GameName    string `json:"gameName"`
		TagLine     string `json:"tagLine"`
		TeamID      string `json:"teamId"`
		CharacterID string `json:"characterId"`
		Tier        int    `json:"competitiveTier"`
		Level       int    `json:"accountLevel"`
		PlayerCard  string `json:"playerCard"`
		Stats       struct {
			Score        int `json:"score"`
			RoundsPlayed int `json:"roundsPlayed"`
			Kills        int `json:"kills"`
			Deaths       int `json:"deaths"`
			Assists      int `json:"assists"`
		} `json:"stats"`
	} `json:"players"`
	Teams []struct {
		TeamID    string `json:"teamId"`
		Won       bool   `json:"won"`
		RoundsWon int    `json:"roundsWon"`
	} `json:"teams"`
	RoundResults []struct {
		PlayerStats []struct {
			Subject string `json:"subject"`
			Damage  []struct {
				Legshots  int `json:"legshots"`
				Bodyshots int `json:"bodyshots"`
				Headshots int `json:"headshots"`
			} `json:"damage"`
		} `json:"playerStats"`
	} `json:"roundResults"`
}

func pct(a, b int) int {
	if b == 0 {
		return 0
	}
	return (a*100 + b/2) / b
}

// summarize derives the summary for player puuid and the scoreboard.
func summarize(raw json.RawMessage, puuid string) (MatchSummary, []PlayerLine, error) {
	var m riotMatch
	if err := json.Unmarshal(raw, &m); err != nil {
		return MatchSummary{}, nil, err
	}
	if m.MatchInfo.MatchID == "" || len(m.Players) == 0 {
		return MatchSummary{}, nil, errors.New("keine Matchdaten")
	}
	head, body, legs, hits := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	for _, r := range m.RoundResults {
		for _, ps := range r.PlayerStats {
			for _, d := range ps.Damage {
				head[ps.Subject] += d.Headshots
				body[ps.Subject] += d.Bodyshots
				legs[ps.Subject] += d.Legshots
				hits[ps.Subject] += d.Headshots + d.Bodyshots + d.Legshots
			}
		}
	}
	// Deathmatch has no real rounds (Riot sends one free-for-all pseudo round).
	ffa := len(m.Teams) > 2
	hasRounds := len(m.RoundResults) > 0 && !ffa
	myTeam := ""
	for _, p := range m.Players {
		if strings.EqualFold(p.Subject, puuid) {
			myTeam = p.TeamID
		}
	}
	if myTeam == "" {
		return MatchSummary{}, nil, errors.New("Spieler ist nicht in diesem Match")
	}
	var s MatchSummary
	var lines []PlayerLine
	for _, p := range m.Players {
		l := PlayerLine{Name: p.GameName, Agent: strings.ToLower(p.CharacterID), Ally: p.TeamID == myTeam,
			Me: strings.EqualFold(p.Subject, puuid), Kills: p.Stats.Kills, Deaths: p.Stats.Deaths,
			Assists: p.Stats.Assists, HS: pct(head[p.Subject], hits[p.Subject]), Tier: p.Tier}
		if p.TagLine != "" {
			l.Name += "#" + p.TagLine
		}
		if hasRounds && p.Stats.RoundsPlayed > 0 {
			l.ACS = (p.Stats.Score + p.Stats.RoundsPlayed/2) / p.Stats.RoundsPlayed
		}
		lines = append(lines, l)
		if l.Me {
			s = MatchSummary{MatchID: m.MatchInfo.MatchID, Queue: m.MatchInfo.QueueID, Agent: l.Agent,
				Kills: l.Kills, Deaths: l.Deaths, Assists: l.Assists, ACS: l.ACS, HS: l.HS, Tier: l.Tier,
				Name: l.Name, Level: p.Level, Card: strings.ToLower(p.PlayerCard),
				HeadHits: head[p.Subject], BodyHits: body[p.Subject], LegHits: legs[p.Subject]}
		}
	}
	if ffa {
		// Free-for-all (deathmatch): every player is a team; rank by kills.
		sort.SliceStable(lines, func(i, j int) bool { return lines[i].Kills > lines[j].Kills })
		for i, l := range lines {
			if l.Me {
				s.Placement = i + 1
			}
		}
	} else {
		sort.SliceStable(lines, func(i, j int) bool {
			if lines[i].Ally != lines[j].Ally {
				return lines[i].Ally
			}
			return lines[i].ACS > lines[j].ACS
		})
	}
	if !ffa {
		byACS := append([]PlayerLine(nil), lines...)
		sort.SliceStable(byACS, func(i, j int) bool { return byACS[i].ACS > byACS[j].ACS })
		teamTop := true
		for i, l := range byACS {
			if l.Me {
				s.Position = i + 1
				break
			}
			if l.Ally {
				teamTop = false
			}
		}
		switch {
		case s.Position == 1:
			s.MVP = "match"
		case teamTop:
			s.MVP = "team"
		}
		for _, l := range lines {
			if l.Ally && !l.Me {
				s.Mates = append(s.Mates, l.Name)
			}
		}
	} else {
		s.Position = s.Placement
	}
	if d, err := matchDetails(raw, puuid); err == nil {
		st := d.Stats
		s.Rounds, s.ADR, s.DDDelta, s.KAST = len(d.Rounds), st.ADR, st.DDDelta, st.KAST
		s.FirstKills, s.FirstDeaths, s.Clutches = st.FirstKills, st.FirstDeaths, st.Clutches
		s.K3, s.K4, s.Aces = st.Multi[3], st.Multi[4], st.Multi[5]
	}
	s.Result = "draw"
	for _, t := range m.Teams {
		if t.TeamID == myTeam {
			s.AllyRounds = t.RoundsWon
			if t.Won {
				s.Result = "win"
			}
		} else if !ffa {
			s.EnemyRounds = t.RoundsWon
		}
	}
	if s.Result == "draw" && (ffa || s.AllyRounds != s.EnemyRounds) {
		s.Result = "loss"
	}
	if ffa {
		s.AllyRounds = 0
	}
	return s, lines, nil
}

func (srv *Server) matchPath(id string) string { return filepath.Join(srv.store.Dir(id), "match.json") }

func (srv *Server) nameAgents(s *MatchSummary, lines []PlayerLine) {
	if srv.agents == nil {
		return
	}
	s.AgentName = srv.agents.Name(s.Agent)
	for i := range lines {
		lines[i].AgentName = srv.agents.Name(lines[i].Agent)
	}
}

// applyMatch stores the summary in the meta; the official score replaces
// the one polled from the presence.
func (srv *Server) applyMatch(id, puuid string, s MatchSummary) error {
	return srv.store.Update(id, func(m *Meta) {
		m.Puuid, m.Match = puuid, &s
		if s.Placement == 0 && (s.AllyRounds > 0 || s.EnemyRounds > 0) {
			m.Ally, m.Enemy = s.AllyRounds, s.EnemyRounds
		}
	})
}

func (srv *Server) putMatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := srv.store.Get(id); err != nil {
		httpErr(w, err)
		return
	}
	var req struct {
		Puuid string          `json:"puuid"`
		Match json.RawMessage `json:"match"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&req); err != nil {
		http.Error(w, "ungültige Daten", http.StatusBadRequest)
		return
	}
	s, lines, err := summarize(req.Match, req.Puuid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	srv.nameAgents(&s, lines)
	if err := os.WriteFile(srv.matchPath(id), req.Match, 0o644); err != nil {
		httpErr(w, err)
		return
	}
	if err := srv.applyMatch(id, req.Puuid, s); err != nil {
		httpErr(w, err)
		return
	}
	log.Printf("session %s: match data %s (%s %d/%d/%d)", id, s.MatchID, s.AgentName, s.Kills, s.Deaths, s.Assists)
	writeJSON(w, s)
}

// RankUpdate is the rank a competitive match left the player with (Riot's
// competitive updates; the match details carry only the tier).
type RankUpdate struct {
	MatchID string `json:"match_id"`
	Tier    int    `json:"tier"`
	RR      int    `json:"rr"`     // ranked rating after the match
	Earned  int    `json:"earned"` // RR won or lost in the match
}

func (srv *Server) putRR(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m, err := srv.store.Get(id)
	if err != nil {
		httpErr(w, err)
		return
	}
	var u RankUpdate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&u); err != nil || u.Tier < 0 || u.Tier > 27 || u.RR < 0 {
		http.Error(w, "ungültige Daten", http.StatusBadRequest)
		return
	}
	if m.Match == nil || m.Match.MatchID != u.MatchID {
		http.Error(w, "anderes Match", http.StatusBadRequest)
		return
	}
	if err := srv.store.Update(id, func(m *Meta) { m.RR = &u }); err != nil {
		httpErr(w, err)
		return
	}
	log.Printf("session %s: rank %d, %d RR (%+d)", id, u.Tier, u.RR, u.Earned)
	writeJSON(w, u)
}

func (srv *Server) getMatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m, err := srv.store.Get(id)
	if err != nil {
		httpErr(w, err)
		return
	}
	raw, err := os.ReadFile(srv.matchPath(id))
	if err != nil || m.Puuid == "" {
		http.NotFound(w, r)
		return
	}
	s, lines, err := summarize(raw, m.Puuid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	srv.nameAgents(&s, lines)
	d, err := matchDetails(raw, m.Puuid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if srv.agents != nil {
		for i := range d.Duels {
			d.Duels[i].AgentName = srv.agents.Name(d.Duels[i].Agent)
		}
	}
	full, err := fullMatch(raw, m.Puuid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	srv.decorateFull(&full)
	writeJSON(w, map[string]any{"summary": s, "players": lines, "rounds": d.Rounds, "stats": d.Stats, "duels": d.Duels, "full": full})
}

// rebuildMatches re-derives every stored summary (after a parser fix).
func (srv *Server) rebuildMatches() {
	for _, m := range srv.store.List() {
		if m.Puuid == "" {
			continue
		}
		raw, err := os.ReadFile(srv.matchPath(m.ID))
		if err != nil {
			continue
		}
		s, lines, err := summarize(raw, m.Puuid)
		if err != nil {
			log.Printf("match %s: %v", m.ID, err)
			continue
		}
		srv.nameAgents(&s, lines)
		_ = srv.applyMatch(m.ID, m.Puuid, s)
	}
}
