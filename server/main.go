package main

import (
	"log"
	"net/http"
	"os"
	"time"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	st, err := NewStore(env("DATA_DIR", "/data"))
	if err != nil {
		log.Fatal(err)
	}
	srv, err := NewServer(st)
	if err != nil {
		log.Fatal(err)
	}
	srv.ClientExe = env("CLIENT_EXE", "/app/ValRecorder.exe")
	srv.Maintain(true)
	go func() {
		for range time.Tick(time.Minute) {
			srv.Maintain(false)
		}
	}()
	if addr := env("SRT_LISTEN", "srt://0.0.0.0:8743?mode=listener"); addr != "off" {
		go RunIngest(srv, addr)
	}
	addr := env("LISTEN", ":8742")
	log.Printf("ValRecorder server on %s", addr)
	log.Fatal(http.ListenAndServe(addr, srv.Handler()))
}
