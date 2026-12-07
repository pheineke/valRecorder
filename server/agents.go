package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Agents resolves agent UUIDs (from match data) to names and icons via
// valorant-api.com. The list and the icons are cached in DATA_DIR/agents so the
// browser only ever talks to the Pi.
type Agents struct {
	base string
	dir  string
	hc   *http.Client

	mu      sync.Mutex
	list    map[string]agentInfo
	fetched time.Time
	tried   time.Time
}

type agentInfo struct {
	UUID        string `json:"uuid"`
	DisplayName string `json:"displayName"`
	DisplayIcon string `json:"displayIcon"`
	IconSmall   string `json:"displayIconSmall"` // 128 px, plenty for tiles
	Portrait    string `json:"fullPortrait"`     // full-body art
}

var agentUUIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func NewAgents(base, dataDir string) *Agents {
	a := &Agents{base: base, dir: filepath.Join(dataDir, "agents"), hc: &http.Client{Timeout: 15 * time.Second}}
	_ = os.MkdirAll(a.dir, 0o755)
	if b, err := os.ReadFile(filepath.Join(a.dir, "agents.json")); err == nil {
		var l []agentInfo
		if json.Unmarshal(b, &l) == nil {
			a.list = index(l)
		}
	}
	return a
}

func index(l []agentInfo) map[string]agentInfo {
	m := map[string]agentInfo{}
	for _, x := range l {
		m[x.UUID] = x
	}
	return m
}

// lookup returns the agent, refreshing the list when it is unknown (new agent)
// at most every 10 minutes.
func (a *Agents) lookup(uuid string) (agentInfo, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if x, ok := a.list[uuid]; ok {
		return x, true
	}
	if time.Since(a.tried) < 10*time.Minute {
		return agentInfo{}, false
	}
	a.tried = time.Now()
	resp, err := a.hc.Get(a.base + "/v1/agents?isPlayableCharacter=true")
	if err != nil {
		log.Printf("agents: %v", err)
		return agentInfo{}, false
	}
	defer resp.Body.Close()
	var r struct {
		Data []agentInfo `json:"data"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&r) != nil || len(r.Data) == 0 {
		log.Printf("agents: bad response %d", resp.StatusCode)
		return agentInfo{}, false
	}
	a.list, a.fetched = index(r.Data), time.Now()
	b, _ := json.Marshal(r.Data)
	_ = os.WriteFile(filepath.Join(a.dir, "agents.json"), b, 0o644)
	x, ok := a.list[uuid]
	return x, ok
}

func (a *Agents) Name(uuid string) string {
	x, _ := a.lookup(uuid)
	return x.DisplayName
}

// IconPath returns the cached icon file, downloading it on first use.
func (a *Agents) IconPath(uuid string) (string, error) { return a.imagePath(uuid, false) }

// PortraitPath returns the cached full-body art, portraitSize px wide.
func (a *Agents) PortraitPath(uuid string) (string, error) { return a.imagePath(uuid, true) }

func (a *Agents) imagePath(uuid string, portrait bool) (string, error) {
	if !agentUUIDRe.MatchString(uuid) {
		return "", ErrNotFound
	}
	p, size := filepath.Join(a.dir, uuid+".png"), iconSize
	if portrait {
		p, size = filepath.Join(a.dir, uuid+"-full.png"), portraitSize
	}
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	x, ok := a.lookup(uuid)
	icon := x.IconSmall
	if icon == "" {
		icon = x.DisplayIcon
	}
	if portrait {
		icon = x.Portrait
		if icon == "" { // agent list cached before portraits were known
			icon = strings.Replace(x.DisplayIcon, "displayicon.png", "fullportrait.png", 1)
			if icon == x.DisplayIcon {
				icon = ""
			}
		}
	}
	if !ok || icon == "" {
		return "", ErrNotFound
	}
	resp, err := a.hc.Get(icon)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("icon: HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	if small, err := shrinkPNG(b, size); err == nil {
		b = small
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return "", err
	}
	return p, os.Rename(tmp, p)
}

func (srv *Server) serveAgentIcon(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if srv.agents == nil || filepath.Ext(name) != ".png" {
		http.NotFound(w, r)
		return
	}
	get := srv.agents.IconPath
	if strings.HasPrefix(r.URL.Path, "/agents/full/") {
		get = srv.agents.PortraitPath
	}
	p, err := get(name[:len(name)-4])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=604800")
	http.ServeFile(w, r, p)
}

const (
	iconSize     = 128
	portraitSize = 640
)

// shrinkPNG box-filters a square PNG down to size px (straight alpha kept;
// colors weighted by alpha so transparent edges do not darken).
func shrinkPNG(b []byte, size int) ([]byte, error) {
	src, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	sb := src.Bounds()
	if sb.Dx() <= size {
		return b, nil
	}
	h := size * sb.Dy() / sb.Dx() // keep the proportions
	dst := image.NewNRGBA(image.Rect(0, 0, size, h))
	for y := 0; y < h; y++ {
		y0, y1 := sb.Min.Y+y*sb.Dy()/h, sb.Min.Y+(y+1)*sb.Dy()/h
		for x := 0; x < size; x++ {
			x0, x1 := sb.Min.X+x*sb.Dx()/size, sb.Min.X+(x+1)*sb.Dx()/size
			var r, g, bl, a, n uint64
			for yy := y0; yy < y1; yy++ {
				for xx := x0; xx < x1; xx++ {
					c := color.NRGBAModel.Convert(src.At(xx, yy)).(color.NRGBA)
					r += uint64(c.R) * uint64(c.A)
					g += uint64(c.G) * uint64(c.A)
					bl += uint64(c.B) * uint64(c.A)
					a += uint64(c.A)
					n++
				}
			}
			if a > 0 {
				dst.SetNRGBA(x, y, color.NRGBA{uint8(r / a), uint8(g / a), uint8(bl / a), uint8(a / n)})
			}
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, dst); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
