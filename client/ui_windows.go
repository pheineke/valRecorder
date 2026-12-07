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

// openWindow shows the UI in an Edge app window (no tabs or address bar),
// falling back to the default browser.
func (a *App) openWindow() {
	if a.uiURL == "" {
		return
	}
	for _, base := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), filepath.Join(os.Getenv("LOCALAPPDATA"))} {
		edge := filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe")
		if _, err := os.Stat(edge); err != nil {
			continue
		}
		cmd := exec.Command(edge, "--app="+a.uiURL, "--window-size=620,900",
			"--user-data-dir="+filepath.Join(appDir(), "window"), "--no-first-run", "--no-default-browser-check")
		if err := cmd.Start(); err == nil {
			go func() { _ = cmd.Wait() }()
			return
		}
	}
	openURL(a.uiURL)
}

// --- uiBackend ---

func (a *App) State() UIState {
	a.mu.Lock()
	st := UIState{Version: version, Status: a.status, Icon: a.icon, Encoder: a.enc}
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
