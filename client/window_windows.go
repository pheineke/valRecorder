//go:build windows

package main

import (
	"encoding/binary"
	"path/filepath"
	"runtime"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

// The ValRecorder window: the local UI in an embedded WebView2 control inside
// our own Win32 window (no browser is started). Runs on its own locked OS
// thread with its own message loop, next to the tray's loop.

var (
	procCreateIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	procSendMessage              = user32.NewProc("SendMessageW")
	procShowWindow               = user32.NewProc("ShowWindow")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
)

func (a *App) openWindow() {
	if a.uiURL == "" {
		return
	}
	a.mu.Lock()
	if a.winHwnd != 0 { // already open: bring it to the front
		h := a.winHwnd
		a.mu.Unlock()
		procShowWindow.Call(h, 9) // SW_RESTORE
		procSetForegroundWindow.Call(h)
		return
	}
	if a.winOpening {
		a.mu.Unlock()
		return
	}
	a.winOpening = true
	a.mu.Unlock()

	if v, err := webviewloader.GetInstalledVersion(); err != nil || v == "" {
		logf("window: WebView2 runtime not found (%v), using the default browser", err)
		a.mu.Lock()
		a.winOpening = false
		a.mu.Unlock()
		messageBox("Für das ValRecorder-Fenster fehlt die „Microsoft Edge WebView2 Runtime“ " +
			"(bei Windows 11 normalerweise dabei). Die Einstellungen öffnen sich jetzt im Browser.")
		openURL(a.uiURL)
		return
	}
	go a.runWindow()
}

func (a *App) runWindow() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	_ = windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED)
	defer windows.CoUninitialize()
	defer func() {
		a.mu.Lock()
		a.winHwnd, a.winOpening = 0, false
		a.mu.Unlock()
	}()

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		AutoFocus: true,
		DataPath:  filepath.Join(appDir(), "window"),
		WindowOptions: webview2.WindowOptions{
			Title: "ValRecorder", Width: 900, Height: 660, Center: true,
		},
	})
	if w == nil {
		logf("window: WebView2 could not be started")
		return
	}
	hwnd := uintptr(w.Window())
	if ico := iconFromICO(makeICO(0xee, 0x4b, 0x3e)); ico != 0 {
		procSendMessage.Call(hwnd, 0x0080, 1, ico) // WM_SETICON, ICON_BIG
		procSendMessage.Call(hwnd, 0x0080, 0, ico) // ICON_SMALL
	}
	a.mu.Lock()
	a.winHwnd = hwnd
	a.mu.Unlock()
	w.Navigate(a.uiURL)
	w.Run() // returns when the window is closed
}

// iconFromICO turns the largest image of an .ico file into an HICON.
func iconFromICO(ico []byte) uintptr {
	if len(ico) < 6 {
		return 0
	}
	n := int(binary.LittleEndian.Uint16(ico[4:]))
	best, bestW := -1, 0
	for i := 0; i < n; i++ {
		e := ico[6+16*i:]
		w := int(e[0])
		if w == 0 {
			w = 256
		}
		if w > bestW {
			best, bestW = i, w
		}
	}
	if best < 0 {
		return 0
	}
	e := ico[6+16*best:]
	size := binary.LittleEndian.Uint32(e[8:])
	off := binary.LittleEndian.Uint32(e[12:])
	img := ico[off : off+size]
	h, _, _ := procCreateIconFromResourceEx.Call(uintptr(unsafe.Pointer(&img[0])), uintptr(size), 1, 0x00030000, uintptr(bestW), uintptr(bestW), 0)
	return h
}
