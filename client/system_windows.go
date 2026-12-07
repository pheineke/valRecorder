//go:build windows

package main

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// canHideBorder: only Windows 11 (build 22000+) has the setting that lets apps
// record a window without the yellow capture border.
func canHideBorder() bool {
	_, _, build := windows.RtlGetNtVersionNumbers()
	return build >= 22000
}

const (
	gameExe   = "VALORANT-Win64-Shipping.exe"
	ffmpegURL = "https://github.com/BtbN/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-win64-gpl.zip"
	runKey    = `Software\Microsoft\Windows\CurrentVersion\Run`
	appName   = "ValRecorder"
)

func appDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, appName)
}

func riotLockfile() string {
	return filepath.Join(os.Getenv("LOCALAPPDATA"), "Riot Games", "Riot Client", "Config", "lockfile")
}

// findProcess returns the PID of the first process with the given exe name.
func findProcess(name string) (uint32, bool) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, false
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if strings.EqualFold(windows.UTF16ToString(e.ExeFile[:]), name) {
			return e.ProcessID, true
		}
	}
	return 0, false
}

// hidden makes child processes run without a console window.
func hidden(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	return cmd
}

// ffmpegHasGfxcapture checks whether this ffmpeg build has window capture (>= 8.1).
func ffmpegHasGfxcapture(ffmpeg string) bool {
	out, err := hidden(exec.Command(ffmpeg, "-hide_banner", "-h", "filter=gfxcapture")).CombinedOutput()
	return err == nil && strings.Contains(string(out), "window_exe")
}

// ensureFFmpeg downloads ffmpeg.exe into the app dir if missing or too old.
func ensureFFmpeg(status func(string)) (string, error) {
	path := filepath.Join(appDir(), "ffmpeg.exe")
	if _, err := os.Stat(path); err == nil && ffmpegHasGfxcapture(path) {
		return path, nil
	}
	status("Lade ffmpeg herunter …")
	logf("downloading ffmpeg from %s", ffmpegURL)
	tmp := filepath.Join(appDir(), "ffmpeg-download.zip")
	if err := download(ffmpegURL, tmp, func(done, total int64) {
		if total > 0 {
			status(fmt.Sprintf("Lade ffmpeg herunter … %d %%", done*100/total))
		}
	}); err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	zr, err := zip.OpenReader(tmp)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "/bin/ffmpeg.exe") {
			rc, err := f.Open()
			if err != nil {
				return "", err
			}
			out, err := os.Create(path + ".tmp")
			if err != nil {
				rc.Close()
				return "", err
			}
			_, err = io.Copy(out, rc)
			rc.Close()
			out.Close()
			if err != nil {
				return "", err
			}
			if err := os.Rename(path+".tmp", path); err != nil {
				return "", err
			}
			logf("ffmpeg installed")
			return path, nil
		}
	}
	return "", errors.New("ffmpeg.exe nicht im Download gefunden")
}

func download(url, dst string, progress func(done, total int64)) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	var done int64
	buf := make([]byte, 1<<20)
	last := time.Now()
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			if time.Since(last) > 500*time.Millisecond {
				progress(done, resp.ContentLength)
				last = time.Now()
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// probeEncoder returns the first H.264 encoder that works on this PC.
func probeEncoder(ffmpeg string) string {
	for _, enc := range []string{"h264_nvenc", "h264_amf", "h264_qsv"} {
		cmd := hidden(exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-f", "lavfi",
			"-i", "color=black:s=1280x720:r=30:d=0.5", "-c:v", enc, "-f", "null", "-"))
		if err := cmd.Run(); err == nil {
			return enc
		}
	}
	return "libx264"
}

func openURL(u string) {
	_ = windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(u), nil, nil, windows.SW_SHOWNORMAL)
}

var (
	user32         = windows.NewLazySystemDLL("user32.dll")
	procMessageBox = user32.NewProc("MessageBoxW")
)

func messageBox(text string) {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString(appName)
	procMessageBox.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), 0x40) // MB_ICONINFORMATION
}

// singleInstance returns false if another instance holds the mutex.
func singleInstance() (bool, windows.Handle) {
	name, _ := windows.UTF16PtrFromString("Local\\ValRecorderInstance")
	h, err := windows.CreateMutex(nil, false, name)
	if err == windows.ERROR_ALREADY_EXISTS {
		windows.CloseHandle(h)
		return false, 0
	}
	return true, h
}

// quitEvent lets a newly downloaded copy ask the running instance to exit (for updates).
func quitEvent() windows.Handle {
	name, _ := windows.UTF16PtrFromString("Local\\ValRecorderQuit")
	h, _ := windows.CreateEvent(nil, 1, 0, name)
	return h
}

func setAutostart(exe string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(appName, `"`+exe+`"`)
}

func removeAutostart() {
	if k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE); err == nil {
		_ = k.DeleteValue(appName)
		k.Close()
	}
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst + ".new")
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	out.Close()
	_ = os.Remove(dst)
	return os.Rename(dst+".new", dst)
}
