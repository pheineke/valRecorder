package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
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
