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
