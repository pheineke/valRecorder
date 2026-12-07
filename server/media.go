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
