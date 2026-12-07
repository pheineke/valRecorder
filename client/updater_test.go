package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizeServer(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.50:8742": "http://192.168.1.50:8742",
		" http://pi:8742/ ":  "http://pi:8742",
		"https://vods.lan":   "https://vods.lan",
		"192.168.1.50":      "http://192.168.1.50:8742", // default port
	} {
		if got, err := normalizeServer(in); err != nil || got != want {
			t.Errorf("normalizeServer(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "ftp://pi", "http://", "pi:abc", "a b:80"} {
		if _, err := normalizeServer(bad); err == nil {
			t.Errorf("normalizeServer(%q) accepted", bad)
		}
	}
}

// fakeUpdatePi serves /api/client and the exe; served can differ from what
// the info claims, to test the checksum.
func fakeUpdatePi(t *testing.T, version string, exe []byte, served *[]byte) *httptest.Server {
	sum := sha256.Sum256(exe)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/client":
			fmt.Fprintf(w, `{"version":%q,"sha256":%q,"size":%d}`, version, hex.EncodeToString(sum[:]), len(exe))
		case "/download/ValRecorder.exe":
			_, _ = w.Write(*served)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func newTestUpdater(t *testing.T, installed string) *Updater {
	exe := filepath.Join(t.TempDir(), "ValRecorder.exe")
	_ = os.WriteFile(exe, []byte(installed), 0o755)
	return &Updater{HC: &http.Client{Timeout: 5 * time.Second}, Exe: exe, Version: "old"}
}

func TestUpdaterCheck(t *testing.T) {
	u := newTestUpdater(t, "MZ old build")
	same := []byte("MZ old build")
	info, err := u.Check(fakeUpdatePi(t, "v1", same, &same).URL)
	if err != nil || info.Available || info.Current != "old" || info.Version != "v1" {
		t.Fatalf("same build: %+v %v", info, err)
	}
	newer := []byte("MZ new build")
	info, err = u.Check(fakeUpdatePi(t, "v2", newer, &newer).URL)
	if err != nil || !info.Available || info.Version != "v2" {
		t.Fatalf("new build: %+v %v", info, err)
	}
	if _, err := u.Check("http://127.0.0.1:1"); err == nil || strings.Contains(err.Error(), "dial tcp") || !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Fatalf("unreachable Pi: want a short message naming the address, got %v", err)
	}
}

func TestUpdaterInstallReplacesExe(t *testing.T) {
	u := newTestUpdater(t, "MZ old build")
	newer := []byte("MZ new build " + strings.Repeat("x", 100000))
	info, err := u.Install(fakeUpdatePi(t, "v2", newer, &newer).URL)
	if err != nil || !info.Available {
		t.Fatalf("install: %+v %v", info, err)
	}
	if b, _ := os.ReadFile(u.Exe); string(b) != string(newer) {
		t.Fatal("exe not replaced")
	}
	if b, _ := os.ReadFile(u.Exe + ".old"); string(b) != "MZ old build" {
		t.Fatal("running exe must be kept as .old (Windows cannot delete it while running)")
	}
	if _, err := os.Stat(u.Exe + ".new"); !os.IsNotExist(err) {
		t.Fatal(".new left behind")
	}
	cleanupOldExe(u.Exe)
	if _, err := os.Stat(u.Exe + ".old"); !os.IsNotExist(err) {
		t.Fatal(".old not cleaned up")
	}
}

func TestUpdaterInstallRejectsCorruptDownload(t *testing.T) {
	u := newTestUpdater(t, "MZ old build")
	newer := []byte("MZ new build")
	broken := []byte("MZ new bui") // cut off
	if _, err := u.Install(fakeUpdatePi(t, "v2", newer, &broken).URL); err == nil {
		t.Fatal("checksum mismatch accepted")
	}
	if b, _ := os.ReadFile(u.Exe); string(b) != "MZ old build" {
		t.Fatal("installed exe damaged by a failed update")
	}
	if _, err := os.Stat(u.Exe + ".new"); !os.IsNotExist(err) {
		t.Fatal(".new left behind")
	}
}

func TestUpdaterInstallNothingToDo(t *testing.T) {
	u := newTestUpdater(t, "MZ same")
	same := []byte("MZ same")
	info, err := u.Install(fakeUpdatePi(t, "v1", same, &same).URL)
	if err != nil || info.Available {
		t.Fatalf("%+v %v", info, err)
	}
	if _, err := os.Stat(u.Exe + ".old"); !os.IsNotExist(err) {
		t.Fatal("swapped although already current")
	}
}

// --- window API ---

func TestUIUpdateEndpoints(t *testing.T) {
	b, u, ts := newTestUI(t, "")
	c, body := uiReq(t, "POST", ts.URL+"/api/update/check", u.token, map[string]string{"server": "192.168.1.50:8742"})
	if c != 200 || !strings.Contains(body, `"available":true`) || b.updServer != "http://192.168.1.50:8742" {
		t.Fatalf("check %d %s (server %q)", c, body, b.updServer)
	}
	if c, _ := uiReq(t, "POST", ts.URL+"/api/update/check", u.token, map[string]string{"server": "ftp://x"}); c != 400 {
		t.Fatalf("bad address: %d", c)
	}
	b.recording = true
	if c, body := uiReq(t, "POST", ts.URL+"/api/update/install", u.token, map[string]string{"server": "pi:8742"}); c != 409 || !strings.Contains(body, "Aufnahme") {
		t.Fatalf("install while recording: %d %s", c, body)
	}
	b.recording = false
	if c, body := uiReq(t, "POST", ts.URL+"/api/update/install", u.token, map[string]string{"server": "pi:8742"}); c != 200 || !strings.Contains(body, `"available":true`) {
		t.Fatalf("install %d %s", c, body)
	}
	time.Sleep(50 * time.Millisecond)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.installed != "http://pi:8742" || b.restarted != 1 {
		t.Fatalf("installed %q restarted %d", b.installed, b.restarted)
	}
}
