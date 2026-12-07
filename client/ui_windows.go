//go:build windows

package main

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/getlantern/systray"
	"golang.org/x/sys/windows/registry"
)

// logBuf feeds the "Protokoll" section of the window.
var logBuf = newLogRing(200)

func (a *App) config() config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg
}

func (a *App) startUI() {
	a.ui = newUIServer(a)
	u, err := a.ui.Start()
	if err != nil {
		logf("window: %v", err)
		return
	}
	a.uiURL = u
}

// --- uiBackend ---

func (a *App) State() UIState {
	a.mu.Lock()
	st := UIState{Version: version, Status: a.status, Icon: a.icon, Encoder: a.enc, Win10: !canHideBorder()}
	if a.update.Available {
		st.Update = a.update.Version
		if st.Update == "" {
			st.Update = "neu"
		}
	}
	if s := a.cur; s != nil && s.rec != nil {
		st.Recording = true
		st.Map, st.Mode, st.Ally, st.Enemy = s.mapName, s.mode, s.ally, s.enemy
		st.Seconds = time.Since(s.rec.Start).Seconds()
		st.Capture, st.Transport = s.capture, s.transport
	}
	a.mu.Unlock()
	var pending int64
	_ = filepath.WalkDir(recordingsDir(), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(p) == ".ts" {
			if fi, err := d.Info(); err == nil {
				pending += fi.Size()
			}
		}
		return nil
	})
	st.PendingMB = float64(pending) / (1 << 20)
	st.Log = logBuf.Lines()
	return st
}

func (a *App) Config() uiConfig {
	return uiConfig{config: a.config(), Autostart: autostartEnabled()}
}

func (a *App) SetConfig(c uiConfig) error {
	b, _ := json.MarshalIndent(c.config, "", "  ")
	if err := os.WriteFile(filepath.Join(appDir(), "config.json"), b, 0o644); err != nil {
		return err
	}
	a.mu.Lock()
	a.cfg = c.config
	a.mu.Unlock()
	if c.Autostart {
		exe, _ := os.Executable()
		if err := setAutostart(exe); err != nil {
			return err
		}
	} else {
		removeAutostart()
	}
	logf("settings saved: capture=%q offset=%d upload_limit=%d autostart=%v server=%s",
		c.Capture, c.AudioOffsetMs, c.UploadLimitKbps, c.Autostart, c.Server)
	return nil
}

func (a *App) Remote() *API {
	return &API{Base: a.config().Server, HC: &http.Client{Timeout: 3 * time.Second}}
}

func (a *App) OpenBorderSettings() error {
	openURL("ms-settings:privacy-graphicscapturewithoutborder")
	return nil
}

func (a *App) OpenSite() { openURL(a.config().Server) }

// Restart starts a fresh copy (which waits for this one to exit) and quits.
func (a *App) Restart() {
	exe, err := os.Executable()
	if err != nil {
		logf("restart: %v", err)
		return
	}
	logf("restarting")
	if err := exec.Command(exe, "--restart").Start(); err != nil {
		logf("restart: %v", err)
		return
	}
	systray.Quit()
}

func autostartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue(appName)
	return err == nil
}

func shooterLogPath() string {
	return filepath.Join(os.Getenv("LOCALAPPDATA"), "VALORANT", "Saved", "Logs", "ShooterGame.log")
}

// matchSyncLoop attaches Riot match data to recorded VODs (see matchsync.go).
func (a *App) matchSyncLoop() {
	sync := &MatchSyncer{Src: NewMatchSource(riotLockfile(), shooterLogPath()), Now: time.Now}
	lastErr := ""
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		if _, err := os.Stat(riotLockfile()); err != nil {
			continue // Riot client not running
		}
		sync.Pi = &API{Base: a.config().Server, HC: &http.Client{Timeout: 30 * time.Second}}
		n, err := sync.SyncOnce()
		if n > 0 {
			logf("match data: %d VOD(s) updated", n)
		}
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if msg != lastErr && msg != "" {
			logf("match data: %s", msg)
		}
		lastErr = msg
	}
}

func (a *App) updater() *Updater {
	exe, _ := os.Executable()
	return &Updater{HC: &http.Client{Timeout: 10 * time.Second}, Exe: exe, Version: version}
}

func (a *App) CheckUpdate(server string) (UpdateInfo, error) {
	info, err := a.updater().Check(server)
	if err == nil && server == a.config().Server {
		a.setUpdate(info)
	}
	return info, err
}

// InstallUpdate replaces the exe with the Pi's build; the UI restarts us after.
// A Pi address that works is saved as the new upload target.
func (a *App) InstallUpdate(server string) (UpdateInfo, error) {
	a.mu.Lock()
	busy := a.cur != nil && a.cur.rec != nil
	a.mu.Unlock()
	if busy {
		return UpdateInfo{}, errRecording
	}
	logf("update: checking %s", server)
	info, err := a.updater().Install(server)
	if err != nil {
		logf("update failed: %v", err)
		return info, err
	}
	if !info.Available {
		return info, nil
	}
	logf("update: installed %s (was %s), restarting", info.Version, version)
	if c := a.config(); c.Server != server {
		c.Server = server
		if err := a.SetConfig(uiConfig{config: c, Autostart: autostartEnabled()}); err != nil {
			logf("update: saving server: %v", err)
		}
	}
	return info, nil
}

func (a *App) setUpdate(info UpdateInfo) {
	a.mu.Lock()
	changed := a.update.Available != info.Available
	a.update = info
	item := a.mUpdate
	a.mu.Unlock()
	if item == nil || !changed {
		return
	}
	if info.Available {
		item.SetTitle("Update verfügbar (" + info.Version + ")")
		item.Show()
		logf("update available: %s", info.Version)
	} else {
		item.Hide()
	}
}

// updateCheckLoop looks for a newer build on the Pi now and then.
func (a *App) updateCheckLoop() {
	wait := 30 * time.Second
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = 3 * time.Hour
		if _, err := a.CheckUpdate(a.config().Server); err != nil {
			wait = 30 * time.Minute
		}
	}
}
