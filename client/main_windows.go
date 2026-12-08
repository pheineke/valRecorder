//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fyne.io/systray"
	"golang.org/x/sys/windows"
)

// Set at build time: -ldflags "-X main.defaultServer=http://pi:8742 -X main.version=..."
var (
	defaultServer = "http://raspberrypi.local:8742"
	version       = "dev"
)

func logf(format string, args ...any) { log.Printf(format, args...) }

func init() {
	prepareCmd = func(c *exec.Cmd) {
		hidden(c)
		// The game must win every CPU fight against the recorder.
		c.SysProcAttr.CreationFlags |= 0x00004000 // BELOW_NORMAL_PRIORITY_CLASS
	}
}

func setupLogging() {
	_ = os.MkdirAll(appDir(), 0o755)
	p := filepath.Join(appDir(), "valrecorder.log")
	if fi, err := os.Stat(p); err == nil && fi.Size() > 5<<20 {
		_ = os.Rename(p, p+".old")
	}
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		log.SetOutput(io.MultiWriter(f, logBuf))
	}
	log.SetFlags(log.LstdFlags)
}

func loadConfig() config {
	c := config{Server: defaultServer}
	p := filepath.Join(appDir(), "config.json")
	if b, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(b, &c)
	} else {
		b, _ := json.MarshalIndent(c, "", "  ")
		_ = os.WriteFile(p, b, 0o644)
	}
	c.Server = strings.TrimRight(c.Server, "/")
	return c
}

func main() {
	setupLogging()
	exe, _ := os.Executable()
	target := filepath.Join(appDir(), appName+".exe")
	if !strings.EqualFold(filepath.Clean(exe), filepath.Clean(target)) {
		install(exe, target)
		return
	}
	ok, _ := singleInstance()
	if !ok && len(os.Args) > 1 && os.Args[1] == "--restart" {
		for i := 0; i < 60 && !ok; i++ { // old instance is shutting down
			time.Sleep(500 * time.Millisecond)
			ok, _ = singleInstance()
		}
	}
	if !ok {
		messageBox("ValRecorder läuft bereits (Symbol in der Taskleiste unten rechts).")
		return
	}
	logf("ValRecorder %s started", version)
	cleanupOldExe(target)
	app := newApp(loadConfig())
	systray.Run(app.onReady, app.onExit)
}

// install copies the downloaded exe into %LOCALAPPDATA%\ValRecorder, enables
// autostart and launches the installed copy. A running old version is asked to quit.
func install(exe, target string) {
	logf("installing %s -> %s", exe, target)
	if ok, h := singleInstance(); !ok {
		windows.SetEvent(quitEvent())
		for i := 0; i < 60; i++ {
			time.Sleep(500 * time.Millisecond)
			if ok, h2 := singleInstance(); ok {
				windows.CloseHandle(h2)
				break
			}
		}
	} else {
		windows.CloseHandle(h)
	}
	_ = os.MkdirAll(appDir(), 0o755)
	var err error
	for i := 0; i < 10; i++ {
		if err = copyFile(exe, target); err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		messageBox("Installation fehlgeschlagen: " + err.Error())
		return
	}
	if err := setAutostart(target); err != nil {
		logf("autostart: %v", err)
	}
	if err := exec.Command(target).Start(); err != nil {
		messageBox("Start fehlgeschlagen: " + err.Error())
		return
	}
	messageBox("ValRecorder ist installiert und startet ab jetzt automatisch mit Windows.\n\n" +
		"Es läuft unsichtbar im Hintergrund (Symbol unten rechts in der Taskleiste) und nimmt jedes Valorant-Match auf.\n" +
		"Status und Einstellungen: Klick auf das Symbol → „Fenster öffnen“.\n\n" +
		"Beim ersten Start wird ffmpeg heruntergeladen (ca. 200 MB).")
}

type session struct {
	rec       *Recorder
	up        *Uploader
	done      chan struct{}
	mapName   string
	mode      string
	ally      int
	enemy     int
	startErr  error
	capture   string      // gfx | dda, method in use
	transport string      // segments | stream
	begin     func() bool // tries to start the recorder; kept for retries
	lastTry   time.Time
	tries     int
}

type App struct {
	cfg    config
	api    *API
	riot   *RiotClient
	ffmpeg string
	enc    string
	ready  chan struct{}

	mu      sync.Mutex
	status  string
	icon    string
	cur     *session
	uploads sync.WaitGroup
	ctx     context.Context
	cancel  context.CancelFunc

	ui         *uiServer
	uiURL      string
	winHwnd    uintptr // open ValRecorder window, 0 = closed
	winOpening bool
	mStatus    *systray.MenuItem
	icons      map[string][]byte
	ffLog      io.Writer
	update     UpdateInfo
	mUpdate    *systray.MenuItem
}

func newApp(cfg config) *App {
	ctx, cancel := context.WithCancel(context.Background())
	return &App{
		cfg:   cfg,
		api:   &API{Base: cfg.Server, HC: &http.Client{Timeout: 2 * time.Minute}},
		riot:  NewRiotClient(riotLockfile()),
		ready: make(chan struct{}),
		ctx:   ctx, cancel: cancel,
		icons: map[string][]byte{
			"idle": makeICO(0x8c, 0x8c, 0x8c), // grey: Valorant not running
			"game": makeICO(0x3c, 0xc8, 0x5a), // green: Valorant detected
			"rec":  makeICO(0xee, 0x4b, 0x3e),
			"warn": makeICO(0xf4, 0xc1, 0x52),
		},
	}
}

func (a *App) setStatus(icon, s string) {
	a.mu.Lock()
	changed := a.status != s
	a.status, a.icon = s, icon
	a.mu.Unlock()
	if !changed {
		return
	}
	logf("status: %s", s)
	systray.SetIcon(a.icons[icon])
	systray.SetTooltip("ValRecorder – " + s)
	if a.mStatus != nil {
		a.mStatus.SetTitle(s)
	}
}

func (a *App) onReady() {
	systray.SetTitle(appName)
	// Left click opens the window; the menu stays on the right click. (Over a
	// fullscreen game the menu ends up behind the taskbar.)
	systray.SetOnTapped(func() { go a.openWindow() })
	mWindow := systray.AddMenuItem("Fenster öffnen", "Status und Einstellungen")
	a.mStatus = systray.AddMenuItem("Starte …", "")
	mUpdate := systray.AddMenuItem("Update verfügbar", "Neue Version vom Pi installieren")
	mUpdate.Hide()
	a.mu.Lock()
	a.mUpdate = mUpdate
	a.mu.Unlock()
	a.mStatus.Disable()
	systray.AddSeparator()
	mOpen := systray.AddMenuItem("Aufnahmen ansehen", "Website auf dem Pi öffnen")
	mLog := systray.AddMenuItem("Logdatei öffnen", "")
	mFolder := systray.AddMenuItem("Programmordner öffnen", "Hier liegt config.json mit der Server-Adresse")
	systray.AddSeparator()
	mUninstall := systray.AddMenuItem("Autostart entfernen und beenden", "")
	mQuit := systray.AddMenuItem("Beenden", "")
	a.setStatus("idle", "Starte …")

	go func() {
		q := quitEvent()
		windows.ResetEvent(q)
		windows.WaitForSingleObject(q, windows.INFINITE)
		logf("quit requested by new version")
		systray.Quit()
	}()
	go func() {
		for {
			select {
			case <-mWindow.ClickedCh:
				a.openWindow()
			case <-mUpdate.ClickedCh:
				a.openWindow() // the window's update page shows it
			case <-mOpen.ClickedCh:
				openURL(a.config().Server)
			case <-mLog.ClickedCh:
				openURL(filepath.Join(appDir(), "valrecorder.log"))
			case <-mFolder.ClickedCh:
				openURL(appDir())
			case <-mUninstall.ClickedCh:
				removeAutostart()
				messageBox("Autostart entfernt. Zum vollständigen Entfernen den Ordner\n" + appDir() + "\nlöschen.")
				systray.Quit()
			case <-mQuit.ClickedCh:
				systray.Quit()
			}
		}
	}()
	a.startUI()
	go a.prepare()
	go a.loop()
}

func (a *App) onExit() {
	logf("exiting")
	a.mu.Lock()
	s := a.cur
	a.mu.Unlock()
	if s != nil {
		a.finishSession(s, Action{Kind: "stop", Ally: s.ally, Enemy: s.enemy})
	}
	done := make(chan struct{})
	go func() { a.uploads.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		logf("uploads still pending, will resume on next start")
	}
	a.cancel()
}

func recordingsDir() string { return filepath.Join(appDir(), "recordings") }

// prepare downloads ffmpeg, picks an encoder and resumes unfinished uploads.
func (a *App) prepare() {
	for _, si := range PendingSessions(recordingsDir()) {
		logf("resuming upload of %s", si.ID)
		a.startUpload(ResumeUploader(a.api, si, time.Second), closedChan())
	}
	for {
		ff, err := ensureFFmpeg(func(s string) { a.setStatus("warn", s) })
		if err == nil {
			a.ffmpeg = ff
			break
		}
		logf("ffmpeg: %v", err)
		a.setStatus("warn", "ffmpeg-Download fehlgeschlagen, neuer Versuch in 1 Minute")
		time.Sleep(time.Minute)
	}
	a.enc = probeEncoder(a.ffmpeg)
	logf("encoder: %s", a.enc)
	if f, err := os.OpenFile(filepath.Join(appDir(), "ffmpeg.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		a.ffLog = f
	} else {
		a.ffLog = io.Discard
	}
	close(a.ready)
	go a.matchSyncLoop()
	go a.updateCheckLoop()
}

func (a *App) startUpload(u *Uploader, done chan struct{}) {
	a.uploads.Add(1)
	go func() {
		defer a.uploads.Done()
		if err := u.Run(a.ctx, done); err != nil && a.ctx.Err() == nil {
			logf("upload %s: %v", u.ID, err)
		}
	}()
}

func (a *App) loop() {
	<-a.ready
	var m Machine
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for range tick.C {
		pid, running := findProcess(gameExe)
		pr := PollResult{ValorantRunning: running}
		if running {
			p, err := a.riot.Poll()
			pr.OK, pr.Presence = err == nil, p
		}
		for _, act := range m.Step(pr, time.Now()) {
			a.handle(act, pid)
		}
		a.mu.Lock()
		s := a.cur
		a.mu.Unlock()
		switch {
		case s != nil && s.rec != nil:
			select {
			case <-s.rec.Exited:
				a.setStatus("warn", "Aufnahme abgebrochen (siehe Logdatei)")
			default:
				a.setStatus("rec", fmt.Sprintf("Aufnahme: %s %d:%d", nonEmpty(s.mapName, "Match"), s.ally, s.enemy))
			}
		case s != nil:
			a.setStatus("warn", "Aufnahme fehlgeschlagen, neuer Versuch … (siehe Logdatei)")
			if s.begin != nil && time.Since(s.lastTry) >= retryWait(s.tries) {
				if s.begin() {
					logf("recording started after %d attempts", s.tries)
				}
			}
		case running:
			a.setStatus("game", "Valorant läuft – warte auf Match")
		default:
			a.setStatus("idle", "Bereit – warte auf Valorant")
		}
	}
}

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (a *App) handle(act Action, pid uint32) {
	a.mu.Lock()
	s := a.cur
	a.mu.Unlock()
	switch act.Kind {
	case "start":
		a.startSession(act, pid)
	case "meta":
		if s != nil {
			s.mapName, s.mode = act.Map, act.Mode
			s.up.AddEvent(map[string]any{"type": "meta", "map": act.Map, "mode": act.Mode})
		}
	case "round":
		if s != nil {
			s.ally, s.enemy = act.Ally, act.Enemy
			t := 0.0
			if s.rec != nil {
				t = time.Since(s.rec.Start).Seconds()
			}
			logf("round end %d:%d at %.1fs", act.Ally, act.Enemy, t)
			s.up.AddEvent(map[string]any{"type": "round", "t": t, "ally": act.Ally, "enemy": act.Enemy})
		}
	case "stop":
		if s != nil {
			a.finishSession(s, act)
		}
	}
}

func (a *App) startSession(act Action, pid uint32) {
	start := time.Now()
	logf("match start: map=%q mode=%q pid=%d", act.Map, act.Mode, pid)
	quick := &API{Base: a.api.Base, HC: &http.Client{Timeout: 3 * time.Second}}
	settings, err := quick.Settings()
	if err != nil || settings.Width == 0 {
		logf("settings: %v (using defaults)", err)
		settings = defaultSettings
	}
	dir := filepath.Join(recordingsDir(), start.Format("20060102-150405"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logf("mkdir: %v", err)
		return
	}
	_ = SaveSessionInfo(dir, SessionInfo{}) // lets a later start resume even if the Pi is unreachable now
	s := &session{mapName: act.Map, mode: act.Mode, done: make(chan struct{})}
	s.up = &Uploader{API: a.api, Dir: dir, RetryDelay: time.Second, Create: func() (string, error) {
		return a.api.CreateSession(start, s.mapName, s.mode)
	}}
	opts := RecOpts{Encoder: a.enc, Capture: "gfx", Width: settings.Width, Height: settings.Height,
		FPS: settings.FPS, BitrateKbps: settings.BitrateKbps, OutDir: filepath.ToSlash(dir), AudioOffsetMs: a.config().AudioOffsetMs,
		Stream: settings.Transport == "stream"}
	game := func(ctx context.Context, w io.Writer) {
		runCapture(ctx, "Spielton", func() (*audioStream, error) { return openProcessLoopback(pid) }, w, logf)
	}
	mic := func(ctx context.Context, w io.Writer) { runCapture(ctx, "Mikrofon", openMic, w, logf) }

	s.transport = map[bool]string{false: "segments", true: "stream"}[opts.Stream]
	// The capture can fail at the wrong moment (the game window changes while a
	// map loads), so the loop calls begin again until it works or the match ends.
	s.begin = func() bool {
		s.lastTry, s.tries = time.Now(), s.tries+1
		rec, capture, err := a.startWithFallback(opts, game, mic)
		if err != nil {
			if s.tries == 1 || s.tries%20 == 0 { // the full ffmpeg output only now and then
				logf("recording failed (attempt %d): %v", s.tries, err)
			} else {
				logf("recording failed (attempt %d), same as before", s.tries)
			}
			s.startErr = err
			return false
		}
		s.startErr = nil
		a.mu.Lock()
		s.rec, s.capture = rec, capture
		a.mu.Unlock()
		s.up.Stream = rec.Stream // nil unless "stream" transport
		s.up.Rate = uploadRate(settings.BitrateKbps, a.config().UploadLimitKbps)
		a.startUpload(s.up, s.done)
		return true
	}
	a.mu.Lock()
	a.cur = s
	a.mu.Unlock()
	s.begin()
}

// retryWait is how long to wait before trying to start a failed recording
// again: quickly at first (a loading screen passes), then every 20 seconds.
func retryWait(tries int) time.Duration {
	if tries < 6 {
		return 5 * time.Second
	}
	return 20 * time.Second
}

// startWithFallback tries the capture methods in captureOrder, one after the other.
func (a *App) startWithFallback(o RecOpts, game, mic AudioSource) (*Recorder, string, error) {
	var lastErr error
	for _, capture := range captureOrder(a.config().Capture, canHideBorder()) {
		o.Capture = capture
		fmt.Fprintf(a.ffLog, "\n=== %s capture=%s encoder=%s %dx%d@%d %dk\n", time.Now().Format(time.RFC3339), capture, o.Encoder, o.Width, o.Height, o.FPS, o.BitrateKbps)
		rec, err := StartRecorder(a.ffmpeg, o, game, mic, a.ffLog)
		if err == nil {
			select {
			case <-rec.Exited: // died right away (e.g. window not found)
				err = fmt.Errorf("ffmpeg (%s) beendet sich sofort: %s", capture, rec.Output())
			case <-time.After(5 * time.Second):
				logf("recording with %s capture, encoder %s, transport %s", capture, o.Encoder, map[bool]string{false: "segments", true: "stream"}[o.Stream])
				return rec, capture, nil
			}
			_ = rec.Stop(time.Second)
		}
		lastErr = fmt.Errorf("%s: %w", capture, err)
		// Start over in a clean directory for the next attempt.
		entries, _ := os.ReadDir(o.OutDir)
		for _, e := range entries {
			os.Remove(filepath.Join(o.OutDir, e.Name()))
		}
	}
	return nil, "", lastErr
}

func (a *App) finishSession(s *session, act Action) {
	a.mu.Lock()
	if a.cur != s { // already finished (e.g. quit and match end at the same time)
		a.mu.Unlock()
		return
	}
	a.cur = nil
	a.mu.Unlock()
	logf("match end: %d:%d discard=%v", act.Ally, act.Enemy, act.Discard)
	if s.rec == nil {
		_ = os.RemoveAll(s.up.Dir)
		return
	}
	if err := s.rec.Stop(20 * time.Second); err != nil {
		logf("stop: %v", err)
	}
	s.up.SetFinal(act.Ally, act.Enemy, act.Discard)
	close(s.done)
}
