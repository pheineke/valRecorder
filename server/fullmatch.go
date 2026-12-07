package main

// Everything the match page shows about all ten players (like tracker
// sites): scoreboard stats, attack/defense split, duels, weapons, and per
// round the economy, the kill feed and where everyone stood.

import (
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strings"
)

type FullMatch struct {
	MapID   string       `json:"map_id,omitempty"` // Riot map path
	Map     *MapInfo     `json:"map,omitempty"`    // minimap + coordinate transform
	FFA     bool         `json:"ffa"`
	Teams   []FullTeam   `json:"teams"`   // mine first
	Players []FullPlayer `json:"players"` // my team first, by ACS
	Rounds  []FullRound  `json:"rounds"`
}

type FullTeam struct {
	ID      string `json:"id"`
	Ally    bool   `json:"ally"`
	Rounds  int    `json:"rounds"`
	Won     bool   `json:"won"`
	AvgTier int    `json:"avg_tier"` // of ranked players, 0 = none
}

type SideKDA struct {
	Kills   int `json:"kills"`
	Deaths  int `json:"deaths"`
	Assists int `json:"assists"`
}

type Versus struct {
	Kills    int `json:"kills"`    // I killed them
	Deaths   int `json:"deaths"`   // they killed me
	Dealt    int `json:"dealt"`    // damage
	Received int `json:"received"` // damage
}

type WeaponStat struct {
	ID    string `json:"id"` // weapon uuid, or "ability" | "spike" | "melee" | "other"
	Name  string `json:"name"`
	Kills int    `json:"kills"`
}

type FullPlayer struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"` // Name#Tag
	Team      string             `json:"team"`
	Ally      bool               `json:"ally"`
	Me        bool               `json:"me"`
	Agent     string             `json:"agent"`
	AgentName string             `json:"agent_name,omitempty"`
	Tier      int                `json:"tier"`
	Level     int                `json:"level"`
	ACS       int                `json:"acs"`
	Kills     int                `json:"kills"`
	Deaths    int                `json:"deaths"`
	Assists   int                `json:"assists"`
	ADR       float64            `json:"adr"`
	DDDelta   int                `json:"dd_delta"`
	HS        int                `json:"hs"`
	KAST      int                `json:"kast"`
	FK        int                `json:"fk"`
	FD        int                `json:"fd"`
	MK        int                `json:"mk"` // rounds with 3+ kills
	Attack    SideKDA            `json:"attack"`
	Defense   SideKDA            `json:"defense"`
	Versus    map[string]*Versus `json:"versus"` // by opponent id
	Weapons   []WeaponStat       `json:"weapons"`
}

type RoundPlayer struct {
	ID         string `json:"id"`
	Score      int    `json:"score"`
	Kills      int    `json:"kills"`
	Died       bool   `json:"died"`
	Assists    int    `json:"assists"`
	Loadout    int    `json:"loadout"`
	Spent      int    `json:"spent"`
	Remaining  int    `json:"remaining"`
	Weapon     string `json:"weapon,omitempty"`
	WeaponName string `json:"weapon_name,omitempty"`
}

type Pos struct {
	ID string `json:"id,omitempty"`
	X  int    `json:"x"`
	Y  int    `json:"y"`
}

type RoundKill struct {
	T          int      `json:"t"` // ms into the round
	Killer     string   `json:"killer"`
	Victim     string   `json:"victim"`
	Assistants []string `json:"assistants,omitempty"`
	Weapon     string   `json:"weapon"` // like WeaponStat.ID
	WeaponName string   `json:"weapon_name"`
	At         *Pos     `json:"at,omitempty"`   // where the victim died
	Locs       []Pos    `json:"locs,omitempty"` // everyone alive at that moment
	Dist       int      `json:"dist,omitempty"` // metres between killer and victim
}

type FullRound struct {
	N       int           `json:"n"`
	Winner  string        `json:"winner"`
	End     string        `json:"end"`    // Eliminated, Bomb detonated, Bomb defused, Round timer expired, Surrendered
	Attack  string        `json:"attack"` // attacking team
	Site    string        `json:"site,omitempty"`
	Players []RoundPlayer `json:"players"`
	Kills   []RoundKill   `json:"kills"`
}

type riotLoc struct {
	X int `json:"x"`
	Y int `json:"y"`
}

type riotFullKill struct {
	Round           int      `json:"round"`
	RoundTime       int      `json:"roundTime"`
	Killer          string   `json:"killer"`
	Victim          string   `json:"victim"`
	Assistants      []string `json:"assistants"`
	VictimLocation  *riotLoc `json:"victimLocation"`
	PlayerLocations []struct {
		Subject  string  `json:"subject"`
		Location riotLoc `json:"location"`
	} `json:"playerLocations"`
	FinishingDamage struct {
		DamageType string `json:"damageType"`
		DamageItem string `json:"damageItem"`
	} `json:"finishingDamage"`
}

type riotFull struct {
	MatchInfo struct {
		QueueID  string `json:"queueId"`
		QueueID2 string `json:"queueID"`
		MapID    string `json:"mapId"`
	} `json:"matchInfo"`
	Players []struct {
		Subject     string `json:"subject"`
		GameName    string `json:"gameName"`
		TagLine     string `json:"tagLine"`
		TeamID      string `json:"teamId"`
		CharacterID string `json:"characterId"`
		Tier        int    `json:"competitiveTier"`
		Level       int    `json:"accountLevel"`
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
		RoundResult string `json:"roundResult"`
		WinningTeam string `json:"winningTeam"`
		PlantSite   string `json:"plantSite"`
		PlayerStats []struct {
			Subject string         `json:"subject"`
			Kills   []riotFullKill `json:"kills"`
			Damage  []struct {
				Receiver  string `json:"receiver"`
				Damage    int    `json:"damage"`
				Legshots  int    `json:"legshots"`
				Bodyshots int    `json:"bodyshots"`
				Headshots int    `json:"headshots"`
			} `json:"damage"`
			Score   int `json:"score"`
			Economy struct {
				LoadoutValue int    `json:"loadoutValue"`
				Weapon       string `json:"weapon"`
				Remaining    int    `json:"remaining"`
				Spent        int    `json:"spent"`
			} `json:"economy"`
		} `json:"playerStats"`
	} `json:"roundResults"`
	Kills []riotFullKill `json:"kills"`
}

// weaponKey names what a kill was made with: a weapon uuid or a generic bucket.
func weaponKey(damageType, item string) string {
	switch strings.ToLower(damageType) {
	case "weapon":
		if agentUUIDRe.MatchString(strings.ToLower(item)) {
			return strings.ToLower(item)
		}
		return "other"
	case "ability":
		return "ability"
	case "bomb":
		return "spike"
	case "melee":
		return "melee"
	}
	return "other"
}

var genericWeapons = map[string]string{"ability": "Ability", "spike": "Spike", "melee": "Melee", "other": "Other"}

func fullMatch(raw json.RawMessage, puuid string) (FullMatch, error) {
	var m riotFull
	if err := json.Unmarshal(raw, &m); err != nil {
		return FullMatch{}, err
	}
	queue := m.MatchInfo.QueueID
	if queue == "" {
		queue = m.MatchInfo.QueueID2
	}
	f := FullMatch{MapID: m.MatchInfo.MapID, FFA: len(m.Teams) > 2, Teams: []FullTeam{}, Players: []FullPlayer{}, Rounds: []FullRound{}}
	team := map[string]string{}
	myTeam := ""
	for _, p := range m.Players {
		team[p.Subject] = p.TeamID
		if strings.EqualFold(p.Subject, puuid) {
			myTeam = p.TeamID
		}
	}
	if myTeam == "" {
		return f, errors.New("Spieler ist nicht in diesem Match")
	}

	type acc struct {
		dealt, taken, head, hits, kast int
		weapons                        map[string]int
	}
	accs := map[string]*acc{}
	players := map[string]*FullPlayer{}
	for _, p := range m.Players {
		name := p.GameName
		if p.TagLine != "" {
			name += "#" + p.TagLine
		}
		fp := &FullPlayer{ID: p.Subject, Name: name, Team: p.TeamID, Ally: !f.FFA && p.TeamID == myTeam,
			Me: strings.EqualFold(p.Subject, puuid), Agent: strings.ToLower(p.CharacterID), Tier: p.Tier, Level: p.Level,
			Kills: p.Stats.Kills, Deaths: p.Stats.Deaths, Assists: p.Stats.Assists, Versus: map[string]*Versus{}, Weapons: []WeaponStat{}}
		if !f.FFA && p.Stats.RoundsPlayed > 0 {
			fp.ACS = (p.Stats.Score + p.Stats.RoundsPlayed/2) / p.Stats.RoundsPlayed
		}
		players[p.Subject] = fp
		accs[p.Subject] = &acc{weapons: map[string]int{}}
	}
	versus := func(a, b string) *Versus {
		p := players[a]
		if p == nil {
			return &Versus{}
		}
		if p.Versus[b] == nil {
			p.Versus[b] = &Versus{}
		}
		return p.Versus[b]
	}
	countKill := func(k riotFullKill) {
		if k.Killer == k.Victim || players[k.Killer] == nil || players[k.Victim] == nil {
			return
		}
		versus(k.Killer, k.Victim).Kills++
		versus(k.Victim, k.Killer).Deaths++
		accs[k.Killer].weapons[weaponKey(k.FinishingDamage.DamageType, k.FinishingDamage.DamageItem)]++
	}

	half := halfLength(queue)
	for i, r := range m.RoundResults {
		var kills []riotFullKill
		for _, ps := range r.PlayerStats {
			kills = append(kills, ps.Kills...)
		}
		if len(kills) == 0 {
			for _, k := range m.Kills {
				if k.Round == i {
					kills = append(kills, k)
				}
			}
		}
		sort.SliceStable(kills, func(a, b int) bool { return kills[a].RoundTime < kills[b].RoundTime })
		for _, k := range kills {
			countKill(k)
		}
		if f.FFA {
			continue // deathmatch: one pseudo round, no round stats
		}
		fr := FullRound{N: i + 1, Winner: r.WinningTeam, End: r.RoundResult, Site: r.PlantSite, Attack: "Blue", Players: []RoundPlayer{}, Kills: []RoundKill{}}
		if attacking("Red", i, half) {
			fr.Attack = "Red"
		}
		rk, ra := map[string]int{}, map[string]int{}
		died, killedBy, diedAt := map[string]bool{}, map[string]string{}, map[string]int{}
		for j, k := range kills {
			if k.Killer != k.Victim {
				rk[k.Killer]++
			}
			for _, a := range k.Assistants {
				ra[a]++
			}
			if !died[k.Victim] {
				died[k.Victim], killedBy[k.Victim], diedAt[k.Victim] = true, k.Killer, k.RoundTime
			}
			if j == 0 && players[k.Killer] != nil && players[k.Victim] != nil {
				players[k.Killer].FK++
				players[k.Victim].FD++
			}
			key := weaponKey(k.FinishingDamage.DamageType, k.FinishingDamage.DamageItem)
			out := RoundKill{T: k.RoundTime, Killer: k.Killer, Victim: k.Victim, Assistants: k.Assistants, Weapon: key, WeaponName: genericWeapons[key]}
			if k.VictimLocation != nil {
				out.At = &Pos{X: k.VictimLocation.X, Y: k.VictimLocation.Y}
			}
			for _, l := range k.PlayerLocations {
				out.Locs = append(out.Locs, Pos{ID: l.Subject, X: l.Location.X, Y: l.Location.Y})
				if l.Subject == k.Killer && k.VictimLocation != nil {
					dx, dy := float64(l.Location.X-k.VictimLocation.X), float64(l.Location.Y-k.VictimLocation.Y)
					out.Dist = int(math.Round(math.Hypot(dx, dy) / 100)) // game units are centimetres
				}
			}
			fr.Kills = append(fr.Kills, out)
		}
		for _, ps := range r.PlayerStats {
			p := players[ps.Subject]
			if p == nil {
				continue
			}
			a := accs[ps.Subject]
			for _, dm := range ps.Damage {
				a.head += dm.Headshots
				a.hits += dm.Headshots + dm.Bodyshots + dm.Legshots
				if dm.Receiver == ps.Subject || team[dm.Receiver] == p.Team {
					continue
				}
				a.dealt += dm.Damage
				versus(ps.Subject, dm.Receiver).Dealt += dm.Damage
				if accs[dm.Receiver] != nil {
					accs[dm.Receiver].taken += dm.Damage
					versus(dm.Receiver, ps.Subject).Received += dm.Damage
				}
			}
			traded := false
			if died[ps.Subject] {
				for _, k := range kills {
					if k.Victim == killedBy[ps.Subject] && team[k.Killer] == p.Team && k.RoundTime >= diedAt[ps.Subject] &&
						k.RoundTime-diedAt[ps.Subject] <= tradeWindowMs {
						traded = true
					}
				}
			}
			if rk[ps.Subject] > 0 || ra[ps.Subject] > 0 || !died[ps.Subject] || traded {
				a.kast++
			}
			if rk[ps.Subject] >= 3 {
				p.MK++
			}
			side := &p.Defense
			if fr.Attack == p.Team {
				side = &p.Attack
			}
			side.Kills += rk[ps.Subject]
			side.Assists += ra[ps.Subject]
			if died[ps.Subject] {
				side.Deaths++
			}
			fr.Players = append(fr.Players, RoundPlayer{ID: ps.Subject, Score: ps.Score, Kills: rk[ps.Subject], Died: died[ps.Subject],
				Assists: ra[ps.Subject], Loadout: ps.Economy.LoadoutValue, Spent: ps.Economy.Spent, Remaining: ps.Economy.Remaining,
				Weapon: strings.ToLower(ps.Economy.Weapon)})
		}
		f.Rounds = append(f.Rounds, fr)
	}
	if f.FFA && len(m.RoundResults) == 0 {
		for _, k := range m.Kills {
			countKill(k)
		}
	}

	nr := len(f.Rounds)
	tierSum, tierN := map[string]int{}, map[string]int{}
	for _, p := range m.Players {
		fp, a := players[p.Subject], accs[p.Subject]
		fp.HS = pct(a.head, a.hits)
		if nr > 0 {
			fp.ADR = math.Round(float64(a.dealt)/float64(nr)*10) / 10
			fp.DDDelta = int(math.Round(float64(a.dealt-a.taken) / float64(nr)))
			fp.KAST = pct(a.kast, nr)
		}
		for key, n := range a.weapons {
			fp.Weapons = append(fp.Weapons, WeaponStat{ID: key, Name: genericWeapons[key], Kills: n})
		}
		sort.Slice(fp.Weapons, func(i, j int) bool {
			if fp.Weapons[i].Kills != fp.Weapons[j].Kills {
				return fp.Weapons[i].Kills > fp.Weapons[j].Kills
			}
			return fp.Weapons[i].ID < fp.Weapons[j].ID
		})
		if p.Tier > 2 {
			tierSum[p.TeamID] += p.Tier
			tierN[p.TeamID]++
		}
		f.Players = append(f.Players, *fp)
	}
	sort.SliceStable(f.Players, func(i, j int) bool {
		a, b := f.Players[i], f.Players[j]
		if f.FFA {
			return a.Kills > b.Kills
		}
		if a.Ally != b.Ally {
			return a.Ally
		}
		return a.ACS > b.ACS
	})
	if !f.FFA {
		for _, t := range m.Teams {
			ft := FullTeam{ID: t.TeamID, Ally: t.TeamID == myTeam, Rounds: t.RoundsWon, Won: t.Won}
			if tierN[t.TeamID] > 0 {
				ft.AvgTier = (tierSum[t.TeamID] + tierN[t.TeamID]/2) / tierN[t.TeamID]
			}
			f.Teams = append(f.Teams, ft)
		}
		sort.SliceStable(f.Teams, func(i, j int) bool { return f.Teams[i].Ally && !f.Teams[j].Ally })
	}
	return f, nil
}
