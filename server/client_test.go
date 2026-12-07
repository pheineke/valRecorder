package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// The Windows program asks the Pi which build it serves, to update itself.
func TestClientInfo(t *testing.T) {
	srv, ts, _ := newTestServer(t)
	exe := filepath.Join(t.TempDir(), "ValRecorder.exe")
	body := []byte("MZ fake windows program")
	_ = os.WriteFile(exe, body, 0o644)
	_ = os.WriteFile(exe+".version", []byte("20261207-1830\n"), 0o644)
	srv.ClientExe = exe
	var info struct {
		Version string `json:"version"`
		SHA256  string `json:"sha256"`
		Size    int64  `json:"size"`
	}
	if c := doJSON(t, "GET", ts.URL+"/api/client", nil, &info); c != 200 {
		t.Fatalf("status %d", c)
	}
	sum := sha256.Sum256(body)
	if info.Version != "20261207-1830" || info.SHA256 != hex.EncodeToString(sum[:]) || info.Size != int64(len(body)) {
		t.Fatalf("info %+v", info)
	}
	srv.ClientExe = filepath.Join(t.TempDir(), "missing.exe")
	if c := doJSON(t, "GET", ts.URL+"/api/client", nil, nil); c != 404 {
		t.Fatalf("missing exe: %d", c)
	}
}

// Rank icons and player cards are cached on the Pi like agent icons.
func TestRankAndCardImages(t *testing.T) {
	srv, ts, _ := newTestServer(t)
	var hits int32
	var api *httptest.Server
	api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		switch r.URL.Path {
		case "/v1/competitivetiers":
			fmt.Fprintf(w, `{"data":[{"uuid":"old","tiers":[{"tier":12,"tierName":"OLD","largeIcon":"x"}]},
				{"uuid":"new","tiers":[{"tier":0,"tierName":"UNRANKED","largeIcon":null},{"tier":12,"tierName":"GOLD 1","largeIcon":%q}]}]}`, api.URL+"/rank12.png")
		case "/rank12.png", "/playercards/9fb348bc-41a0-91ad-8a3e-818035c4e561/wideart.png",
			"/playercards/9fb348bc-41a0-91ad-8a3e-818035c4e561/smallart.png":
			_ = png.Encode(w, image.NewNRGBA(image.Rect(0, 0, 256, 256)))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	srv.media = NewMedia(api.URL, api.URL, srv.store.Root())
	var names map[string]string
	if c := doJSON(t, "GET", ts.URL+"/api/ranks", nil, &names); c != 200 || names["12"] != "Gold 1" {
		t.Fatalf("ranks %d %v", c, names)
	}
	for i := 0; i < 2; i++ {
		for _, p := range []string{"/ranks/12.png", "/cards/9fb348bc-41a0-91ad-8a3e-818035c4e561.png", "/cards/small/9fb348bc-41a0-91ad-8a3e-818035c4e561.png"} {
			resp, err := http.Get(ts.URL + p)
			if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" {
				t.Fatalf("%s: %v %v", p, err, resp)
			}
			resp.Body.Close()
		}
	}
	if n := atomic.LoadInt32(&hits); n != 4 { // tier list + 3 images, then cached
		t.Fatalf("%d upstream requests, want 4", n)
	}
	for _, bad := range []string{"/ranks/99.png", "/ranks/abc.png", "/cards/../x.png", "/cards/nope.png", "/cards/small/nope.png"} {
		if resp, _ := http.Get(ts.URL + bad); resp.StatusCode != 404 {
			t.Errorf("%s: %d", bad, resp.StatusCode)
		}
	}
}

// Minimaps and weapon icons for the match page come from valorant-api, cached on the Pi.
func TestMapsAndWeapons(t *testing.T) {
	srv, ts, _ := newTestServer(t)
	const mapID, gun = "7eaecc1b-4337-bbf6-6ab9-04b8f06b3319", "9c82e19d-4575-0200-1a81-3eacf00cf872"
	var hits int32
	var api *httptest.Server
	api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		switch r.URL.Path {
		case "/v1/maps":
			fmt.Fprintf(w, `{"data":[{"uuid":"x","displayName":"Range","mapUrl":"/Game/Maps/Poveglia/Range","displayIcon":null},
				{"uuid":%q,"displayName":"Ascent","mapUrl":"/Game/Maps/Ascent/Ascent","displayIcon":%q,"xMultiplier":0.00007,"yMultiplier":-0.00007,"xScalarToAdd":0.813895,"yScalarToAdd":0.573242}]}`, mapID, api.URL+"/img.png")
		case "/v1/weapons":
			fmt.Fprintf(w, `{"data":[{"uuid":%q,"displayName":"Vandal","killStreamIcon":%q}]}`, strings.ToUpper(gun), api.URL+"/img.png")
		case "/img.png":
			_ = png.Encode(w, image.NewNRGBA(image.Rect(0, 0, 8, 8)))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	srv.media = NewMedia(api.URL, api.URL, srv.store.Root())

	f := FullMatch{MapID: "/Game/Maps/Ascent/Ascent", Players: []FullPlayer{{Weapons: []WeaponStat{{ID: gun, Kills: 3}, {ID: "ability", Name: "Ability", Kills: 1}}}},
		Rounds: []FullRound{{Kills: []RoundKill{{Weapon: gun}}, Players: []RoundPlayer{{Weapon: gun}, {}}}}}
	srv.decorateFull(&f)
	if f.Map == nil || f.Map.UUID != mapID || f.Map.Name != "Ascent" || f.Map.YMul != -0.00007 {
		t.Fatalf("map %+v", f.Map)
	}
	if w := f.Players[0].Weapons; w[0].Name != "Vandal" || w[1].Name != "Ability" {
		t.Fatalf("weapons %+v", w)
	}
	if f.Rounds[0].Kills[0].WeaponName != "Vandal" || f.Rounds[0].Players[0].WeaponName != "Vandal" || f.Rounds[0].Players[1].WeaponName != "" {
		t.Fatalf("round names %+v", f.Rounds[0])
	}
	for _, p := range []string{"/maps/" + mapID + ".png", "/weapons/" + gun + ".png"} {
		resp, err := http.Get(ts.URL + p)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %v %v", p, err, resp)
		}
		resp.Body.Close()
	}
	for _, bad := range []string{"/maps/x.png", "/maps/" + gun + ".png", "/weapons/" + mapID + ".png"} {
		if resp, _ := http.Get(ts.URL + bad); resp.StatusCode != 404 {
			t.Errorf("%s: %d, want 404", bad, resp.StatusCode)
		}
	}
	srv.media = NewMedia(api.URL, api.URL, srv.store.Root()) // a restart reads the lists from disk
	before := atomic.LoadInt32(&hits)
	if srv.media.MapByPath("/Game/Maps/Ascent/Ascent") == nil || atomic.LoadInt32(&hits) != before {
		t.Fatal("map list not cached on disk")
	}
}
