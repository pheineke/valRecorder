package main

// Round-by-round view and advanced stats for the VOD page, derived from the
// raw match-details (like tracker sites): KAST, first kills, multi-kills,
// ADR, damage delta, plants/defuses and duels against each opponent.

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
)

type RoundLine struct {
	N          int    `json:"n"` // 1-based
	Win        bool   `json:"win"`
	End        string `json:"end"`  // Eliminated, Bomb detonated, Bomb defused, Round timer expired, Surrendered
	Side       string `json:"side"` // attack | defense
	Kills      int    `json:"kills"`
	Damage     int    `json:"damage"`
	Score      int    `json:"score"`
	Died       bool   `json:"died"`
	Traded     bool   `json:"traded,omitempty"`
	Clutch     int    `json:"clutch,omitempty"` // won a 1vN as the last one alive
	FirstKill  bool   `json:"first_kill,omitempty"`
	FirstDeath bool   `json:"first_death,omitempty"`
	Planted    bool   `json:"planted,omitempty"`
	Defused    bool   `json:"defused,omitempty"`
	Loadout    int    `json:"loadout"`
	Ally       int    `json:"ally"` // score after the round
	Enemy      int    `json:"enemy"`
}

type MatchStats struct {
	ADR         int         `json:"adr"`
	DDDelta     int         `json:"dd_delta"`
	KAST        int         `json:"kast"` // % of rounds
	FirstKills  int         `json:"first_kills"`
	FirstDeaths int         `json:"first_deaths"`
	DamageGiven int         `json:"damage_given"`
	DamageTaken int         `json:"damage_taken"`
	Plants      int         `json:"plants"`
	Defuses     int         `json:"defuses"`
	Clutches    int         `json:"clutches"`
	Multi       map[int]int `json:"multi"` // kills in one round (2..5) → rounds
}

type Duel struct {
	Name      string `json:"name"`
	Agent     string `json:"agent"`
	AgentName string `json:"agent_name,omitempty"`
	Kills     int    `json:"kills"`  // I killed them
	Deaths    int    `json:"deaths"` // they killed me
}

type MatchDetails struct {
	Rounds []RoundLine `json:"rounds"`
	Stats  MatchStats  `json:"stats"`
	Duels  []Duel      `json:"duels"`
}

type riotKill struct {
	Round      int      `json:"round"`
	RoundTime  int      `json:"roundTime"`
	Killer     string   `json:"killer"`
	Victim     string   `json:"victim"`
	Assistants []string `json:"assistants"`
}

type riotDetails struct {
	MatchInfo struct {
		QueueID string `json:"queueId"`
	} `json:"matchInfo"`
	Players []struct {
		Subject     string `json:"subject"`
		GameName    string `json:"gameName"`
		TagLine     string `json:"tagLine"`
		TeamID      string `json:"teamId"`
		CharacterID string `json:"characterId"`
	} `json:"players"`
	Teams []struct {
		TeamID string `json:"teamId"`
	} `json:"teams"`
	RoundResults []struct {
		RoundResult string `json:"roundResult"`
		WinningTeam string `json:"winningTeam"`
		BombPlanter string `json:"bombPlanter"`
		BombDefuser string `json:"bombDefuser"`
		PlayerStats []struct {
			Subject string     `json:"subject"`
			Kills   []riotKill `json:"kills"`
			Damage  []struct {
				Receiver string `json:"receiver"`
				Damage   int    `json:"damage"`
			} `json:"damage"`
			Score   int `json:"score"`
			Economy struct {
				LoadoutValue int `json:"loadoutValue"`
			} `json:"economy"`
		} `json:"playerStats"`
	} `json:"roundResults"`
	Kills []riotKill `json:"kills"`
}

// halfLength is the number of rounds before the teams swap sides.
func halfLength(queue string) int {
	switch queue {
	case "swiftplay":
		return 4
	case "spikerush":
		return 3
	}
	return 12
}

// attacking reports whether team attacks in round i (0-based); Red starts on attack.
func attacking(team string, i, half int) bool {
	first := i < half || (i >= 2*half && (i-2*half)%2 == 0) // overtime alternates
	return (team == "Red") == first
}

const tradeWindowMs = 5000

func matchDetails(raw json.RawMessage, puuid string) (MatchDetails, error) {
	var m riotDetails
	if err := json.Unmarshal(raw, &m); err != nil {
		return MatchDetails{}, err
	}
	d := MatchDetails{Stats: MatchStats{Multi: map[int]int{}}}
	team := map[string]string{}
	me, myTeam := "", ""
	for _, p := range m.Players {
		team[p.Subject] = p.TeamID
		if strings.EqualFold(p.Subject, puuid) {
			me, myTeam = p.Subject, p.TeamID
		}
	}
	if me == "" {
		return d, errors.New("Spieler ist nicht in diesem Match")
	}
	ffa := len(m.Teams) > 2

	// Kills per round: playerStats[].kills, else the top-level list.
	kills := make([][]riotKill, len(m.RoundResults))
	n := 0
	for i, r := range m.RoundResults {
		for _, ps := range r.PlayerStats {
			kills[i] = append(kills[i], ps.Kills...)
			n += len(ps.Kills)
		}
	}
	if n == 0 {
		for _, k := range m.Kills {
			if k.Round >= 0 && k.Round < len(kills) {
				kills[k.Round] = append(kills[k.Round], k)
			}
		}
	}
	for i := range kills {
		sort.SliceStable(kills[i], func(a, b int) bool { return kills[i][a].RoundTime < kills[i][b].RoundTime })
	}

	killedMe, iKilled := map[string]int{}, map[string]int{}
	all := kills
	if ffa && len(m.RoundResults) == 0 {
		all = [][]riotKill{m.Kills}
	}
	for _, ks := range all {
		for _, k := range ks {
			if k.Killer == me && k.Victim != me {
				iKilled[k.Victim]++
			}
			if k.Victim == me && k.Killer != me {
				killedMe[k.Killer]++
			}
		}
	}

	half := halfLength(m.MatchInfo.QueueID)
	kast, ally, enemy := 0, 0, 0
	for i, r := range m.RoundResults {
		if ffa {
			break
		}
		l := RoundLine{N: i + 1, Win: r.WinningTeam == myTeam, End: r.RoundResult, Side: "defense",
			Planted: r.BombPlanter == me, Defused: r.BombDefuser == me}
		if attacking(myTeam, i, half) {
			l.Side = "attack"
		}
		if l.Win {
			ally++
		} else {
			enemy++
		}
		l.Ally, l.Enemy = ally, enemy
		for _, ps := range r.PlayerStats {
			for _, dm := range ps.Damage {
				switch {
				case ps.Subject == me && dm.Receiver != me && team[dm.Receiver] != myTeam:
					l.Damage += dm.Damage
				case dm.Receiver == me && ps.Subject != me:
					d.Stats.DamageTaken += dm.Damage
				}
			}
			if ps.Subject == me {
				l.Score, l.Loadout = ps.Score, ps.Economy.LoadoutValue
			}
		}
		assisted := false
		deathAt, killer := -1, ""
		for j, k := range kills[i] {
			if k.Killer == me && k.Victim != me {
				l.Kills++
			}
			for _, a := range k.Assistants {
				if a == me {
					assisted = true
				}
			}
			if k.Victim == me {
				l.Died, deathAt, killer = true, k.RoundTime, k.Killer
			}
			if j == 0 {
				l.FirstKill, l.FirstDeath = k.Killer == me, k.Victim == me
			}
		}
		l.Clutch = clutchSize(kills[i], team, me, myTeam)
		if !l.Win {
			l.Clutch = 0
		}
		if l.Clutch > 0 {
			d.Stats.Clutches++
		}
		if l.Died {
			for _, k := range kills[i] {
				if k.Victim == killer && team[k.Killer] == myTeam && k.RoundTime >= deathAt && k.RoundTime-deathAt <= tradeWindowMs {
					l.Traded = true
				}
			}
		}
		if l.Kills > 0 || assisted || !l.Died || l.Traded {
			kast++
		}
		if l.Kills >= 2 {
			d.Stats.Multi[min(l.Kills, 5)]++
		}
		if l.FirstKill {
			d.Stats.FirstKills++
		}
		if l.FirstDeath {
			d.Stats.FirstDeaths++
		}
		if l.Planted {
			d.Stats.Plants++
		}
		if l.Defused {
			d.Stats.Defuses++
		}
		d.Stats.DamageGiven += l.Damage
		d.Rounds = append(d.Rounds, l)
	}
	if nr := len(d.Rounds); nr > 0 {
		d.Stats.ADR = (d.Stats.DamageGiven + nr/2) / nr
		d.Stats.DDDelta = (d.Stats.DamageGiven - d.Stats.DamageTaken) / nr
		d.Stats.KAST = pct(kast, nr)
	}

	for _, p := range m.Players {
		if p.Subject == me || (!ffa && p.TeamID == myTeam) {
			continue
		}
		name := p.GameName
		if p.TagLine != "" {
			name += "#" + p.TagLine
		}
		d.Duels = append(d.Duels, Duel{Name: name, Agent: strings.ToLower(p.CharacterID),
			Kills: iKilled[p.Subject], Deaths: killedMe[p.Subject]})
	}
	sort.SliceStable(d.Duels, func(i, j int) bool {
		a, b := d.Duels[i], d.Duels[j]
		return a.Kills+a.Deaths > b.Kills+b.Deaths
	})
	return d, nil
}

// clutchSize returns N when the player became the last one alive on their
// team against N enemies (0 otherwise). Everyone is alive at round start.
func clutchSize(kills []riotKill, team map[string]string, me, myTeam string) int {
	allies, enemies := 0, 0
	for _, t := range team {
		if t == myTeam {
			allies++
		} else {
			enemies++
		}
	}
	dead := map[string]bool{}
	for _, k := range kills {
		if dead[k.Victim] {
			continue
		}
		dead[k.Victim] = true
		if team[k.Victim] == myTeam {
			allies--
		} else {
			enemies--
		}
		if dead[me] {
			return 0
		}
		if allies == 1 && enemies > 0 {
			return enemies
		}
	}
	return 0
}
