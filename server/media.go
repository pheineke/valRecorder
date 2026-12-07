package main

// Rank icons and player cards from valorant-api.com, cached in DATA_DIR/media
// (GET /api/ranks, /ranks/{tier}.png, /cards/{uuid}.png, /cards/small/{uuid}.png).

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Media struct {
	api, cdn string
	dir      string
	hc       *http.Client

	mu    sync.Mutex
	tiers map[int]rankTier
	tried time.Time
	lists map[string]json.RawMessage // other valorant-api lists by name (maps, weapons)
	listT map[string]time.Time
	dl    sync.Mutex // one download at a time
}

type rankTier struct {
	Tier      int    `json:"tier"`
	TierName  string `json:"tierName"`
	LargeIcon string `json:"largeIcon"`
}

func NewMedia(api, cdn, dataDir string) *Media {
	m := &Media{api: api, cdn: cdn, dir: filepath.Join(dataDir, "media"), hc: &http.Client{Timeout: 15 * time.Second}}
	_ = os.MkdirAll(m.dir, 0o755)
	if b, err := os.ReadFile(filepath.Join(m.dir, "tiers.json")); err == nil {
		var l []rankTier
		if json.Unmarshal(b, &l) == nil {
			m.tiers = indexTiers(l)
		}
	}
	return m
}

func indexTiers(l []rankTier) map[int]rankTier {
	t := map[int]rankTier{}
	for _, x := range l {
		if x.LargeIcon != "" && x.Tier > 0 {
			t[x.Tier] = x
		}
	}
	return t
}

// rankTiers returns the current episode's tiers (fetched once, retried hourly).
func (m *Media) rankTiers() map[int]rankTier {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tiers != nil || time.Since(m.tried) < time.Hour {
		return m.tiers
	}
	m.tried = time.Now()
	resp, err := m.hc.Get(m.api + "/v1/competitivetiers")
	if err != nil {
		log.Printf("ranks: %v", err)
		return nil
	}
	defer resp.Body.Close()
	var r struct {
		Data []struct {
			Tiers []rankTier `json:"tiers"`
		} `json:"data"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&r) != nil || len(r.Data) == 0 {
		log.Printf("ranks: bad response %d", resp.StatusCode)
		return nil
	}
	l := r.Data[len(r.Data)-1].Tiers // latest episode
	m.tiers = indexTiers(l)
	b, _ := json.Marshal(l)
	_ = os.WriteFile(filepath.Join(m.dir, "tiers.json"), b, 0o644)
	return m.tiers
}

// titleCase turns "GOLD 1" into "Gold 1".
func titleCase(s string) string {
	w := strings.Fields(strings.ToLower(s))
	for i, x := range w {
		w[i] = strings.ToUpper(x[:1]) + x[1:]
	}
	return strings.Join(w, " ")
}

func (m *Media) fetch(url, path string, shrink bool) (string, error) {
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	m.dl.Lock()
	defer m.dl.Unlock()
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	resp, err := m.hc.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	if shrink {
		if small, err := shrinkPNG(b, iconSize); err == nil {
			b = small
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return "", err
	}
	return path, os.Rename(tmp, path)
}

func (srv *Server) serveRanks(w http.ResponseWriter, r *http.Request) {
	names := map[string]string{}
	if srv.media != nil {
		for t, x := range srv.media.rankTiers() {
			names[strconv.Itoa(t)] = titleCase(x.TierName)
		}
	}
	w.Header().Set("Cache-Control", "max-age=3600")
	writeJSON(w, names)
}

func (srv *Server) serveImage(w http.ResponseWriter, r *http.Request, path string, err error) {
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "max-age=604800")
	http.ServeFile(w, r, path)
}

func (srv *Server) serveRankIcon(w http.ResponseWriter, r *http.Request) {
	tier, err := strconv.Atoi(strings.TrimSuffix(r.PathValue("file"), ".png"))
	if srv.media == nil || err != nil || !strings.HasSuffix(r.PathValue("file"), ".png") {
		http.NotFound(w, r)
		return
	}
	x, ok := srv.media.rankTiers()[tier]
	if !ok {
		http.NotFound(w, r)
		return
	}
	p, err := srv.media.fetch(x.LargeIcon, filepath.Join(srv.media.dir, fmt.Sprintf("rank-%d.png", tier)), true)
	srv.serveImage(w, r, p, err)
}

func (srv *Server) serveCard(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(r.PathValue("file"), ".png")
	if srv.media == nil || !agentUUIDRe.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	art, name := "wideart", "card-"+id+".png" // the banner
	if strings.HasPrefix(r.URL.Path, "/cards/small/") {
		art, name = "smallart", "card-small-"+id+".png" // the square profile picture
	}
	p, err := srv.media.fetch(srv.media.cdn+"/playercards/"+id+"/"+art+".png", filepath.Join(srv.media.dir, name), false)
	srv.serveImage(w, r, p, err)
}

// MapInfo is a map's minimap and how game coordinates land on it:
// u = y*XMul + XAdd, v = x*YMul + YAdd (fractions of the image).
type MapInfo struct {
	UUID string  `json:"uuid"`
	Name string  `json:"name"`
	XMul float64 `json:"x_mul"`
	YMul float64 `json:"y_mul"`
	XAdd float64 `json:"x_add"`
	YAdd float64 `json:"y_add"`
}

type apiMap struct {
	UUID        string  `json:"uuid"`
	DisplayName string  `json:"displayName"`
	DisplayIcon string  `json:"displayIcon"`
	MapURL      string  `json:"mapUrl"`
	XMul        float64 `json:"xMultiplier"`
	YMul        float64 `json:"yMultiplier"`
	XAdd        float64 `json:"xScalarToAdd"`
	YAdd        float64 `json:"yScalarToAdd"`
}

type apiWeapon struct {
	UUID           string `json:"uuid"`
	DisplayName    string `json:"displayName"`
	KillStreamIcon string `json:"killStreamIcon"`
}

// list returns the "data" array of a valorant-api list, cached on disk
// (name.json) and in memory; a failed download is retried after an hour.
func (m *Media) list(name, path string, out any) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lists == nil {
		m.lists, m.listT = map[string]json.RawMessage{}, map[string]time.Time{}
	}
	file := filepath.Join(m.dir, name+".json")
	if m.lists[name] == nil {
		if b, err := os.ReadFile(file); err == nil {
			m.lists[name] = b
		}
	}
	if m.lists[name] == nil && time.Since(m.listT[name]) >= time.Hour {
		m.listT[name] = time.Now()
		resp, err := m.hc.Get(m.api + path)
		if err != nil {
			log.Printf("%s: %v", name, err)
			return false
		}
		defer resp.Body.Close()
		var r struct {
			Data json.RawMessage `json:"data"`
		}
		if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&r) != nil || len(r.Data) < 3 {
			log.Printf("%s: bad response %d", name, resp.StatusCode)
			return false
		}
		m.lists[name] = r.Data
		_ = os.WriteFile(file, r.Data, 0o644)
	}
	return m.lists[name] != nil && json.Unmarshal(m.lists[name], out) == nil
}

func (m *Media) maps() []apiMap {
	var l []apiMap
	m.list("maps", "/v1/maps", &l)
	return l
}

func (m *Media) weapons() []apiWeapon {
	var l []apiWeapon
	m.list("weapons", "/v1/weapons", &l)
	return l
}

// MapByPath finds a map by Riot's map id (e.g. /Game/Maps/Ascent/Ascent).
func (m *Media) MapByPath(path string) *MapInfo {
	for _, x := range m.maps() {
		if path != "" && strings.EqualFold(x.MapURL, path) && x.DisplayIcon != "" {
			return &MapInfo{UUID: x.UUID, Name: x.DisplayName, XMul: x.XMul, YMul: x.YMul, XAdd: x.XAdd, YAdd: x.YAdd}
		}
	}
	return nil
}

// WeaponNames maps weapon uuids to their names.
func (m *Media) WeaponNames() map[string]string {
	names := map[string]string{}
	for _, w := range m.weapons() {
		names[strings.ToLower(w.UUID)] = w.DisplayName
	}
	return names
}

func (srv *Server) serveMapImage(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(r.PathValue("file"), ".png")
	if srv.media == nil || !agentUUIDRe.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	for _, x := range srv.media.maps() {
		if x.UUID == id && x.DisplayIcon != "" {
			p, err := srv.media.fetch(x.DisplayIcon, filepath.Join(srv.media.dir, "map-"+id+".png"), false)
			srv.serveImage(w, r, p, err)
			return
		}
	}
	http.NotFound(w, r)
}

func (srv *Server) serveWeaponIcon(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(r.PathValue("file"), ".png")
	if srv.media == nil || !agentUUIDRe.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	for _, x := range srv.media.weapons() {
		if strings.ToLower(x.UUID) == id && x.KillStreamIcon != "" {
			p, err := srv.media.fetch(x.KillStreamIcon, filepath.Join(srv.media.dir, "weapon-"+id+".png"), false)
			srv.serveImage(w, r, p, err)
			return
		}
	}
	http.NotFound(w, r)
}

// decorateFull adds what needs the caches: agent and weapon names, the minimap.
func (srv *Server) decorateFull(f *FullMatch) {
	names := map[string]string{}
	if srv.media != nil {
		names = srv.media.WeaponNames()
		f.Map = srv.media.MapByPath(f.MapID)
	}
	name := func(id, fallback string) string {
		if n := names[id]; n != "" {
			return n
		}
		if fallback == "" {
			return "Weapon"
		}
		return fallback
	}
	for i := range f.Players {
		p := &f.Players[i]
		if srv.agents != nil {
			p.AgentName = srv.agents.Name(p.Agent)
		}
		for j := range p.Weapons {
			p.Weapons[j].Name = name(p.Weapons[j].ID, p.Weapons[j].Name)
		}
	}
	for i := range f.Rounds {
		for j := range f.Rounds[i].Kills {
			k := &f.Rounds[i].Kills[j]
			k.WeaponName = name(k.Weapon, k.WeaponName)
		}
		for j := range f.Rounds[i].Players {
			rp := &f.Rounds[i].Players[j]
			if rp.Weapon != "" {
				rp.WeaponName = name(rp.Weapon, "")
			}
		}
	}
}
