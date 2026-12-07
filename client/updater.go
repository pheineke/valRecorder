package main

// Self-update: the Pi serves the current build (GET /api/client for its
// checksum, /download/ValRecorder.exe for the file). The running exe cannot be
// overwritten on Windows, but it can be renamed: it becomes ValRecorder.exe.old
// and the new build takes its place; the restarted program deletes the .old.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type UpdateInfo struct {
	Server    string `json:"server"`
	Current   string `json:"current"` // running version
	Version   string `json:"version"` // version on the Pi
	Available bool   `json:"available"`
}

var errRecording = errors.New("Während einer Aufnahme kann nicht aktualisiert werden – nach dem Match nochmal versuchen.")

type Updater struct {
	HC      *http.Client
	Exe     string // installed exe
	Version string
}

// normalizeServer accepts "192.168.1.50:8742", "pi" or a full URL.
func normalizeServer(s string) (string, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	if s == "" || strings.HasSuffix(s, ":") {
		return "", errors.New("Adresse fehlt oder unvollständig (Beispiel: 192.168.1.50:8742)")
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Path != "" || strings.ContainsAny(u.Host, " ") {
		return "", fmt.Errorf("ungültige Adresse %q (Beispiel: 192.168.1.50:8742)", s)
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("ungültiger Port %q", p)
		}
	} else if u.Scheme == "http" {
		u.Host = net.JoinHostPort(u.Hostname(), "8742")
	}
	return u.Scheme + "://" + u.Host, nil
}

type clientBuild struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (u *Updater) remote(server string) (clientBuild, error) {
	var b clientBuild
	api := &API{Base: server, HC: u.HC}
	if err := api.do("GET", "/api/client", nil, nil, &b); err != nil {
		var he *HTTPError
		if errors.As(err, &he) && he.Code == http.StatusNotFound {
			return b, fmt.Errorf("%s liefert kein Programm – ist das der ValRecorder-Pi?", server)
		}
		return b, fmt.Errorf("Kein ValRecorder-Pi unter %s erreichbar – IP und Port prüfen.", server)
	}
	if len(b.SHA256) != 64 {
		return b, errors.New("Pi liefert kein Programm (alte Server-Version?)")
	}
	return b, nil
}

// Check compares the installed exe with the build the Pi serves.
func (u *Updater) Check(server string) (UpdateInfo, error) {
	info := UpdateInfo{Server: server, Current: u.Version}
	b, err := u.remote(server)
	if err != nil {
		return info, err
	}
	mine, err := fileSHA256(u.Exe)
	if err != nil {
		return info, err
	}
	info.Version, info.Available = b.Version, !strings.EqualFold(mine, b.SHA256)
	return info, nil
}

// Install downloads and verifies the Pi's build and puts it in place of the
// installed exe. The caller restarts the program afterwards.
func (u *Updater) Install(server string) (UpdateInfo, error) {
	info := UpdateInfo{Server: server, Current: u.Version}
	b, err := u.remote(server)
	if err != nil {
		return info, err
	}
	mine, err := fileSHA256(u.Exe)
	if err != nil {
		return info, err
	}
	info.Version, info.Available = b.Version, !strings.EqualFold(mine, b.SHA256)
	if !info.Available {
		return info, nil
	}
	newPath := u.Exe + ".new"
	if err := u.download(server, newPath, b.SHA256); err != nil {
		os.Remove(newPath)
		return info, err
	}
	old := u.Exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(u.Exe, old); err != nil {
		os.Remove(newPath)
		return info, fmt.Errorf("Programm lässt sich nicht ersetzen: %w", err)
	}
	if err := os.Rename(newPath, u.Exe); err != nil {
		_ = os.Rename(old, u.Exe)
		os.Remove(newPath)
		return info, fmt.Errorf("Programm lässt sich nicht ersetzen: %w", err)
	}
	return info, nil
}

func (u *Updater) download(server, path, want string) error {
	hc := *u.HC
	hc.Timeout = 0 // the exe is ~15 MB; the request context is not limited
	resp, err := hc.Get(server + "/download/ValRecorder.exe")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("Download: HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	head := &bytes.Buffer{}
	_, err = io.Copy(io.MultiWriter(f, h, &limitedWriter{head, 2}), io.LimitReader(resp.Body, 200<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("Download abgebrochen: %w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, want) {
		return errors.New("Download beschädigt (Prüfsumme falsch) – nochmal versuchen")
	}
	if head.String() != "MZ" {
		return errors.New("Download ist kein Windows-Programm")
	}
	return nil
}

type limitedWriter struct {
	w *bytes.Buffer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if rest := l.n - l.w.Len(); rest > 0 {
		l.w.Write(p[:min(rest, len(p))])
	}
	return len(p), nil
}

// cleanupOldExe removes the previous build left behind by an update.
func cleanupOldExe(exe string) { _ = os.Remove(exe + ".old") }
