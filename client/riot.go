package main

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// Presence is the part of the Valorant presence we care about.
type Presence struct {
	State string // MENUS | PREGAME | INGAME
	Map   string // display name, e.g. "Ascent"
	Mode  string // display name, e.g. "Competitive"
	Flow  string // provisioningFlow, e.g. "Matchmaking", "ShootingRange"
	Ally  int
	Enemy int
}

// IsMatch reports whether the presence describes agent select or a running
// match (not menus, not the shooting range). Agent select always counts: the
// range has none, but when queueing from the range the presence can still
// carry the range's map and flow.
func (p Presence) IsMatch() bool {
	switch p.State {
	case "PREGAME":
		return true
	case "INGAME":
		return !p.isRange()
	}
	return false
}

func (p Presence) isRange() bool { return p.Flow == "ShootingRange" || p.Map == "Range" }

func parseLockfile(s string) (port, password string, err error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) < 5 {
		return "", "", errors.New("unexpected lockfile format")
	}
	return parts[2], parts[3], nil
}

var mapNames = map[string]string{
	"Ascent": "Ascent", "Bonsai": "Split", "Canyon": "Fracture", "Duality": "Bind", "Foxtrot": "Breeze",
	"Jam": "Lotus", "Juliett": "Sunset", "Pitt": "Pearl", "Port": "Icebox", "Triad": "Haven",
	"Infinity": "Abyss", "Rook": "Corrode", "Range": "Range", "Poveglia": "Range",
	"HURM_Alley": "District", "HURM_Bowl": "Kasbah", "HURM_Yard": "Piazza", "HURM_Helix": "Drift",
	"HURM_HighTide": "Glitch", "Skirmish_A": "Skirmish A", "Skirmish_B": "Skirmish B", "Skirmish_C": "Skirmish C",
}

// mapName turns "/Game/Maps/Bonsai/Bonsai" into "Split".
func mapName(path string) string {
	if path == "" {
		return ""
	}
	last := path[strings.LastIndex(path, "/")+1:]
	if n, ok := mapNames[last]; ok {
		return n
	}
	return last
}

var modeNames = map[string]string{
	"competitive": "Competitive", "unrated": "Unrated", "swiftplay": "Swiftplay", "deathmatch": "Deathmatch",
	"spikerush": "Spike Rush", "ggteam": "Escalation", "onefa": "Replication", "hurm": "Team Deathmatch",
	"premier": "Premier", "premier-seasonmatch": "Premier", "newmap": "New Map", "snowball": "Snowball Fight",
	"": "Custom",
}

func modeName(q string) string {
	if n, ok := modeNames[q]; ok {
		return n
	}
	return q
}

// findKey searches the decoded JSON (top level first, then nested objects).
func findKey(m map[string]any, key string) (any, bool) {
	if v, ok := m[key]; ok {
		return v, true
	}
	for _, v := range m {
		if sub, ok := v.(map[string]any); ok {
			if r, ok := findKey(sub, key); ok {
				return r, true
			}
		}
	}
	return nil, false
}

func parsePrivate(private string) (Presence, error) {
	raw, err := base64.StdEncoding.DecodeString(private)
	if err != nil {
		raw = []byte(private) // some versions send plain JSON
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return Presence{}, err
	}
	str := func(k string) string {
		v, _ := findKey(m, k)
		s, _ := v.(string)
		return s
	}
	num := func(k string) int {
		v, _ := findKey(m, k)
		f, _ := v.(float64)
		return int(f)
	}
	p := Presence{
		State: str("sessionLoopState"),
		Map:   mapName(str("matchMap")),
		Flow:  str("provisioningFlow"),
		Ally:  num("partyOwnerMatchScoreAllyTeam"),
		Enemy: num("partyOwnerMatchScoreEnemyTeam"),
	}
	if p.Map == "" {
		p.Map = mapName(str("partyOwnerMatchMap"))
	}
	if p.State != "" && p.State != "MENUS" {
		p.Mode = modeName(str("queueId"))
	}
	return p, nil
}

// RiotClient talks to the local Riot Client API (read only).
type RiotClient struct {
	lockfile string
	hc       *http.Client
	puuid    string
	port     string
}

func NewRiotClient(lockfile string) *RiotClient {
	return &RiotClient{lockfile: lockfile, hc: &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, // self-signed localhost cert
	}}
}

func (r *RiotClient) get(port, pw, path string, out any) error {
	req, _ := http.NewRequest("GET", "https://127.0.0.1:"+port+path, nil)
	req.SetBasicAuth("riot", pw)
	resp, err := r.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s: HTTP %d", path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Poll returns the current Valorant presence of the logged-in player.
func (r *RiotClient) Poll() (Presence, error) {
	b, err := os.ReadFile(r.lockfile)
	if err != nil {
		return Presence{}, err
	}
	port, pw, err := parseLockfile(string(b))
	if err != nil {
		return Presence{}, err
	}
	if port != r.port {
		r.port, r.puuid = port, ""
	}
	if r.puuid == "" {
		var s struct {
			PUUID string `json:"puuid"`
		}
		if err := r.get(port, pw, "/chat/v1/session", &s); err != nil {
			return Presence{}, err
		}
		if s.PUUID == "" {
			return Presence{}, errors.New("not logged in")
		}
		r.puuid = s.PUUID
	}
	var pr struct {
		Presences []struct {
			PUUID   string  `json:"puuid"`
			Product string  `json:"product"`
			Private *string `json:"private"`
		} `json:"presences"`
	}
	if err := r.get(port, pw, "/chat/v4/presences", &pr); err != nil {
		return Presence{}, err
	}
	for _, p := range pr.Presences {
		if p.PUUID == r.puuid && p.Product == "valorant" && p.Private != nil {
			return parsePrivate(*p.Private)
		}
	}
	return Presence{}, errors.New("no valorant presence")
}
