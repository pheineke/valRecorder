package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// clientInfo tells the Windows program which build the Pi serves, so it can
// update itself (GET /api/client).
type clientBuild struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

var (
	clientMu    sync.Mutex
	clientCache = map[string]struct {
		mod time.Time
		b   clientBuild
	}{}
)

func (srv *Server) clientInfo(w http.ResponseWriter, r *http.Request) {
	st, err := os.Stat(srv.ClientExe)
	if srv.ClientExe == "" || err != nil {
		http.NotFound(w, r)
		return
	}
	clientMu.Lock()
	defer clientMu.Unlock()
	c, ok := clientCache[srv.ClientExe]
	if !ok || !c.mod.Equal(st.ModTime()) || c.b.Size != st.Size() {
		f, err := os.Open(srv.ClientExe)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := sha256.New()
		n, err := io.Copy(h, f)
		f.Close()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		v, _ := os.ReadFile(srv.ClientExe + ".version")
		c.mod, c.b = st.ModTime(), clientBuild{strings.TrimSpace(string(v)), hex.EncodeToString(h.Sum(nil)), n}
		clientCache[srv.ClientExe] = c
	}
	writeJSON(w, c.b)
}
