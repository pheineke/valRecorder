package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// AudioSource streams real-time s16le/48k/stereo PCM into w until ctx ends.
type AudioSource func(ctx context.Context, w io.Writer)

// prepareCmd is overridden on Windows to hide console windows.
var prepareCmd = func(*exec.Cmd) {}

// Recorder is one running ffmpeg process plus its two audio feeders.
type Recorder struct {
	Start  time.Time
	Exited chan struct{} // closed when ffmpeg exits
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	cancel context.CancelFunc
	conns  []net.Conn
	wg     sync.WaitGroup
	once   sync.Once
	tail   *tailBuffer
	// Stream holds ffmpeg's live output in stream mode (nil otherwise).
	Stream *streamBuf
}

// Output returns the last lines ffmpeg printed (for error messages).
func (r *Recorder) Output() string { return r.tail.String() }

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// StartRecorder launches ffmpeg and connects the game and mic audio sources
// to its TCP inputs. ffmpeg's stderr goes to logw.
func StartRecorder(ffmpeg string, o RecOpts, game, mic AudioSource, logw io.Writer) (*Recorder, error) {
	var err error
	if o.GamePort, err = freePort(); err != nil {
		return nil, err
	}
	if o.MicPort, err = freePort(); err != nil {
		return nil, err
	}
	cmd := exec.Command(ffmpeg, buildArgs(o)...)
	prepareCmd(cmd)
	tail := &tailBuffer{}
	cmd.Stderr = io.MultiWriter(logw, tail)
	// Own pipe instead of StdoutPipe: cmd.Wait closes StdoutPipe as soon as
	// ffmpeg exits, which could cut off the end of the stream.
	var out, outW *os.File
	if o.Stream {
		if out, outW, err = os.Pipe(); err != nil {
			return nil, err
		}
		cmd.Stdout = outW
	} else {
		cmd.Stdout = cmd.Stderr
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	err = cmd.Start()
	if outW != nil {
		outW.Close() // ffmpeg holds its own copy
	}
	if err != nil {
		if out != nil {
			out.Close()
		}
		return nil, err
	}
	r := &Recorder{Start: time.Now(), Exited: make(chan struct{}), cmd: cmd, stdin: stdin, tail: tail}
	if out != nil {
		r.Stream = newStreamBuf(streamBufBytes)
		go func() { r.Stream.fill(out); out.Close() }()
	}
	go func() { _ = cmd.Wait(); close(r.Exited) }()

	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	// ffmpeg opens its inputs in order: game port first, then mic port.
	for _, src := range []struct {
		port int
		run  AudioSource
	}{{o.GamePort, game}, {o.MicPort, mic}} {
		conn, err := dialRetry(src.port, r.Exited, 15*time.Second)
		if err != nil {
			_ = r.Stop(time.Second)
			if t := tail.String(); t != "" {
				err = fmt.Errorf("%v: %s", err, t)
			}
			return nil, err
		}
		r.conns = append(r.conns, conn)
		r.wg.Add(1)
		go func(run AudioSource, c net.Conn) {
			defer r.wg.Done()
			run(ctx, c)
		}(src.run, conn)
	}
	r.Start = time.Now()
	return r, nil
}

func dialRetry(port int, exited <-chan struct{}, timeout time.Duration) (net.Conn, error) {
	deadline := time.Now().Add(timeout)
	for {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err == nil {
			return c, nil
		}
		select {
		case <-exited:
			return nil, errors.New("ffmpeg beendet sich direkt nach dem Start")
		default:
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("ffmpeg audio input %d: %v", port, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Stop asks ffmpeg to finish cleanly (closing the last segment and writing
// ENDLIST), stops the audio feeders and kills ffmpeg after timeout.
func (r *Recorder) Stop(timeout time.Duration) error {
	var err error
	r.once.Do(func() {
		_, _ = r.stdin.Write([]byte("q"))
		select {
		case <-r.Exited:
		case <-time.After(3 * time.Second):
		}
		r.cancel()
		for _, c := range r.conns {
			c.Close()
		}
		r.wg.Wait()
		_ = r.stdin.Close()
		select {
		case <-r.Exited:
		case <-time.After(timeout):
			_ = r.cmd.Process.Kill()
			<-r.Exited
			err = errors.New("ffmpeg reagierte nicht, wurde beendet")
		}
	})
	return err
}

// tailBuffer keeps the last bytes of ffmpeg's output for error messages.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

const tailMax = 2000 // enough to include the capture filter's own error line, not only ffmpeg's summary

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailMax {
		t.buf = t.buf[len(t.buf)-tailMax:]
	}
	return len(p), nil
}

// String returns the buffered output as one trimmed line.
func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(strings.Fields(strings.ReplaceAll(string(t.buf), "\n", " | ")), " ")
}
