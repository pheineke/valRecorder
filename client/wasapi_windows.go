//go:build windows

package main

// Minimal WASAPI via raw COM vtable calls (no cgo):
//   - microphone: default capture endpoint, shared mode, auto-converted to s16le/48k/stereo
//   - game audio: process loopback (Windows 10 2004+) of the Valorant process tree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32                       = windows.NewLazySystemDLL("ole32.dll")
	procCoInitializeEx          = ole32.NewProc("CoInitializeEx")
	procCoUninitialize          = ole32.NewProc("CoUninitialize")
	procCoCreateInstance        = ole32.NewProc("CoCreateInstance")
	procCoTaskMemFree           = ole32.NewProc("CoTaskMemFree")
	mmdevapi                    = windows.NewLazySystemDLL("mmdevapi.dll")
	procActivateAudioInterfaceA = mmdevapi.NewProc("ActivateAudioInterfaceAsync")
)

var (
	clsidMMDeviceEnumerator = windows.GUID{Data1: 0xBCDE0395, Data2: 0xE52F, Data3: 0x467C, Data4: [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator  = windows.GUID{Data1: 0xA95664D2, Data2: 0x9614, Data3: 0x4F35, Data4: [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioClient         = windows.GUID{Data1: 0x1CB9AD4C, Data2: 0xDBFA, Data3: 0x4C32, Data4: [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidIAudioCaptureClient  = windows.GUID{Data1: 0xC8ADBD64, Data2: 0xE71E, Data3: 0x48A0, Data4: [8]byte{0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}}
	iidIUnknown             = windows.GUID{Data1: 0x00000000, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIAgileObject         = windows.GUID{Data1: 0x94EA2B94, Data2: 0xE9CC, Data3: 0x49E0, Data4: [8]byte{0xC0, 0xFF, 0xEE, 0x64, 0xCA, 0x8F, 0x5B, 0x90}}
	iidCompletionHandler    = windows.GUID{Data1: 0x41D949AB, Data2: 0x9862, Data3: 0x444A, Data4: [8]byte{0x80, 0xF6, 0xC2, 0x61, 0x33, 0x4D, 0xA5, 0xEB}}
)

const (
	clsctxAll              = 0x17
	eCapture               = 1
	eCommunications        = 2
	eConsole               = 0
	shareModeShared        = 0
	flagLoopback           = 0x00020000
	flagEventCallback      = 0x00040000
	flagAutoConvertPCM     = 0x80000000
	flagSrcDefaultQuality  = 0x08000000
	bufferFlagSilent       = 0x2
	vtBlob                 = 65
	activationTypeLoopback = 1
	loopbackIncludeTree    = 0
)

type waveFormatEx struct {
	FormatTag      uint16
	Channels       uint16
	SamplesPerSec  uint32
	AvgBytesPerSec uint32
	BlockAlign     uint16
	BitsPerSample  uint16
	CbSize         uint16
}

var pcmFormat = waveFormatEx{FormatTag: 1, Channels: 2, SamplesPerSec: sampleRate,
	AvgBytesPerSec: sampleRate * frameBytes, BlockAlign: frameBytes, BitsPerSample: 16}

// comCall invokes vtable method idx on a COM object.
// uintptrescapes keeps &local arguments (converted to uintptr by callers)
// alive and in place for the duration of the call.
//
//go:uintptrescapes
func comCall(obj uintptr, idx int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	fn := *(*uintptr)(unsafe.Pointer(vtbl + uintptr(idx)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return r
}

func comRelease(obj uintptr) {
	if obj != 0 {
		comCall(obj, 2)
	}
}

func hrErr(what string, hr uintptr) error {
	if int32(hr) < 0 {
		return fmt.Errorf("%s: HRESULT 0x%08X", what, uint32(hr))
	}
	return nil
}

// audioStream is an initialized, started IAudioClient + IAudioCaptureClient.
type audioStream struct {
	client  uintptr
	capture uintptr
	event   windows.Handle
}

func (s *audioStream) Close() {
	if s.client != 0 {
		comCall(s.client, 11) // Stop
	}
	comRelease(s.capture)
	comRelease(s.client)
	if s.event != 0 {
		windows.CloseHandle(s.event)
	}
}

// startClient initializes an IAudioClient for s16le/48k/stereo capture.
func startClient(client uintptr, flags uint32, useEvent bool) (*audioStream, error) {
	s := &audioStream{client: client}
	if useEvent {
		flags |= flagEventCallback
	}
	hr := comCall(client, 3, shareModeShared, uintptr(flags), uintptr(2_000_000) /* 200 ms */, 0,
		uintptr(unsafe.Pointer(&pcmFormat)), 0)
	if err := hrErr("IAudioClient.Initialize", hr); err != nil {
		s.Close()
		return nil, err
	}
	if useEvent {
		ev, err := windows.CreateEvent(nil, 0, 0, nil)
		if err != nil {
			s.Close()
			return nil, err
		}
		s.event = ev
		if err := hrErr("SetEventHandle", comCall(client, 13, uintptr(ev))); err != nil {
			s.Close()
			return nil, err
		}
	}
	if err := hrErr("GetService", comCall(client, 14, uintptr(unsafe.Pointer(&iidIAudioCaptureClient)), uintptr(unsafe.Pointer(&s.capture)))); err != nil {
		s.Close()
		return nil, err
	}
	if err := hrErr("Start", comCall(client, 10)); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// readPackets drains all available packets, appending PCM to buf.
func (s *audioStream) readPackets(buf []byte) ([]byte, error) {
	if s.event != 0 {
		windows.WaitForSingleObject(s.event, 20)
	} else {
		time.Sleep(10 * time.Millisecond)
	}
	for {
		var packet uint32
		if err := hrErr("GetNextPacketSize", comCall(s.capture, 5, uintptr(unsafe.Pointer(&packet)))); err != nil {
			return buf, err
		}
		if packet == 0 {
			return buf, nil
		}
		var data uintptr
		var frames, flags uint32
		hr := comCall(s.capture, 3, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&frames)), uintptr(unsafe.Pointer(&flags)), 0, 0)
		if err := hrErr("GetBuffer", hr); err != nil {
			return buf, err
		}
		n := int(frames) * frameBytes
		if flags&bufferFlagSilent != 0 || data == 0 {
			buf = append(buf, make([]byte, n)...)
		} else {
			buf = append(buf, unsafe.Slice((*byte)(unsafe.Pointer(data)), n)...)
		}
		comCall(s.capture, 4, uintptr(frames)) // ReleaseBuffer
	}
}

// openMic opens the default communications microphone (falls back to console).
func openMic() (*audioStream, error) {
	var enum uintptr
	hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&enum)))
	if err := hrErr("CoCreateInstance(MMDeviceEnumerator)", hr); err != nil {
		return nil, err
	}
	defer comRelease(enum)
	var dev uintptr
	if int32(comCall(enum, 4, eCapture, eCommunications, uintptr(unsafe.Pointer(&dev)))) < 0 {
		if err := hrErr("GetDefaultAudioEndpoint", comCall(enum, 4, eCapture, eConsole, uintptr(unsafe.Pointer(&dev)))); err != nil {
			return nil, errors.New("kein Mikrofon gefunden")
		}
	}
	defer comRelease(dev)
	var client uintptr
	if err := hrErr("IMMDevice.Activate", comCall(dev, 3, uintptr(unsafe.Pointer(&iidIAudioClient)), clsctxAll, 0, uintptr(unsafe.Pointer(&client)))); err != nil {
		return nil, err
	}
	return startClient(client, flagAutoConvertPCM|flagSrcDefaultQuality, false)
}

// ---- process loopback activation (async COM with a Go-implemented handler) ----

type completionHandler struct {
	vtbl *[4]uintptr
	done windows.Handle
}

var (
	handlerOnce sync.Once
	handlerVtbl [4]uintptr
	activateMu  sync.Mutex // one activation at a time: the handler is global
	theHandler  completionHandler

	loopbackParams activationParams
	loopbackPV     propVariantBlob
)

func initHandlerVtbl() {
	handlerVtbl = [4]uintptr{
		syscall.NewCallback(func(this, riid, ppv uintptr) uintptr { // QueryInterface
			g := *(*windows.GUID)(unsafe.Pointer(riid))
			if g == iidIUnknown || g == iidIAgileObject || g == iidCompletionHandler {
				*(*uintptr)(unsafe.Pointer(ppv)) = this
				return 0
			}
			*(*uintptr)(unsafe.Pointer(ppv)) = 0
			return 0x80004002 // E_NOINTERFACE
		}),
		syscall.NewCallback(func(this uintptr) uintptr { return 1 }), // AddRef (static object)
		syscall.NewCallback(func(this uintptr) uintptr { return 1 }), // Release
		syscall.NewCallback(func(this, op uintptr) uintptr { // ActivateCompleted
			h := (*completionHandler)(unsafe.Pointer(this))
			windows.SetEvent(h.done)
			return 0
		}),
	}
}

type activationParams struct {
	ActivationType      uint32
	TargetProcessID     uint32
	ProcessLoopbackMode uint32
}

type propVariantBlob struct {
	vt       uint16
	r1       uint16
	r2       uint16
	r3       uint16
	cbSize   uint32
	_        uint32
	pBlobDat uintptr
}

// openProcessLoopback captures only the audio of the given process tree.
func openProcessLoopback(pid uint32) (*audioStream, error) {
	if err := procActivateAudioInterfaceA.Find(); err != nil {
		return nil, errors.New("Prozess-Audio braucht Windows 10 Version 2004 oder neuer")
	}
	handlerOnce.Do(initHandlerVtbl)
	activateMu.Lock()
	defer activateMu.Unlock()
	ev, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return nil, err
	}
	closeEv := true
	defer func() {
		if closeEv { // on timeout a late callback may still signal it: leak instead
			windows.CloseHandle(ev)
		}
	}()
	theHandler = completionHandler{vtbl: &handlerVtbl, done: ev}

	// Package-level so the memory stays valid however long Windows keeps the pointer.
	loopbackParams = activationParams{ActivationType: activationTypeLoopback, TargetProcessID: pid, ProcessLoopbackMode: loopbackIncludeTree}
	loopbackPV = propVariantBlob{vt: vtBlob, cbSize: uint32(unsafe.Sizeof(loopbackParams)), pBlobDat: uintptr(unsafe.Pointer(&loopbackParams))}
	pv := &loopbackPV
	path, _ := windows.UTF16PtrFromString("VAD\\Process_Loopback")
	var op uintptr
	hr, _, _ := procActivateAudioInterfaceA.Call(uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&iidIAudioClient)),
		uintptr(unsafe.Pointer(pv)), uintptr(unsafe.Pointer(&theHandler)), uintptr(unsafe.Pointer(&op)))
	if err := hrErr("ActivateAudioInterfaceAsync", hr); err != nil {
		return nil, err
	}
	defer comRelease(op)
	if r, _ := windows.WaitForSingleObject(ev, 5000); r != windows.WAIT_OBJECT_0 {
		closeEv = false
		return nil, errors.New("process loopback activation timed out")
	}
	var actHR uintptr
	var unk uintptr
	if err := hrErr("GetActivateResult", comCall(op, 3, uintptr(unsafe.Pointer(&actHR)), uintptr(unsafe.Pointer(&unk)))); err != nil {
		return nil, err
	}
	if err := hrErr("process loopback activation", uintptr(uint32(actHR))); err != nil {
		comRelease(unk)
		return nil, err
	}
	var client uintptr
	if err := hrErr("QueryInterface(IAudioClient)", comCall(unk, 0, uintptr(unsafe.Pointer(&iidIAudioClient)), uintptr(unsafe.Pointer(&client)))); err != nil {
		comRelease(unk)
		return nil, err
	}
	comRelease(unk)
	return startClient(client, flagLoopback|flagAutoConvertPCM|flagSrcDefaultQuality, true)
}

// runCapture streams one audio source into w as continuous real-time PCM.
// If the source cannot be opened (no mic, old Windows) it streams silence so
// ffmpeg keeps running. Returns when ctx is cancelled or w fails.
func runCapture(ctx context.Context, name string, open func() (*audioStream, error), w io.Writer, logf func(string, ...any)) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	procCoInitializeEx.Call(0, 0) // COINIT_MULTITHREADED
	defer procCoUninitialize.Call()

	stream, err := open()
	if err != nil {
		logf("%s: %v (es wird Stille aufgenommen)", name, err)
	} else {
		logf("%s: Aufnahme läuft", name)
	}
	defer func() {
		if stream != nil {
			stream.Close()
		}
	}()
	feeder := NewFeeder(time.Now())
	var buf []byte
	for ctx.Err() == nil {
		var out []byte
		if stream != nil {
			buf, err = stream.readPackets(buf[:0])
			if err != nil {
				logf("%s: %v (weiter mit Stille)", name, err)
				stream.Close()
				stream = nil
			}
			if len(buf) > 0 {
				out = feeder.Write(buf, time.Now())
			}
		} else {
			time.Sleep(10 * time.Millisecond)
		}
		out = append(out, feeder.Fill(time.Now().Add(-30*time.Millisecond))...)
		if len(out) > 0 {
			if _, err := w.Write(out); err != nil {
				return
			}
		}
	}
}
