package main

import "time"

// Audio format sent to ffmpeg: s16le, 48 kHz, stereo.
const (
	sampleRate  = 48000
	frameBytes  = 4 // 2 channels * 2 bytes
	toleranceMs = 20
	maxAheadMs  = 200
)

// Feeder turns bursty capture packets (WASAPI loopback delivers nothing while
// the game is silent) into a continuous real-time stream by inserting silence,
// so audio stays in sync with the video clock.
type Feeder struct {
	start   time.Time
	written int64 // frames written so far
}

func NewFeeder(start time.Time) *Feeder { return &Feeder{start: start} }

func (f *Feeder) expected(now time.Time) int64 {
	return int64(now.Sub(f.start)) * sampleRate / int64(time.Second)
}

// Fill returns the silence needed to bring the stream up to now.
func (f *Feeder) Fill(now time.Time) []byte {
	missing := f.expected(now) - f.written
	if missing <= 0 {
		return nil
	}
	f.written += missing
	return make([]byte, missing*frameBytes)
}

// Write returns the bytes to send for a packet that ended at now: leading
// silence if the stream fell behind, the packet (trimmed if far ahead).
func (f *Feeder) Write(pcm []byte, now time.Time) []byte {
	pcm = pcm[:len(pcm)/frameBytes*frameBytes]
	frames := int64(len(pcm) / frameBytes)
	exp := f.expected(now)
	var out []byte
	// Behind by more than the tolerance: pad silence so the packet ends at now.
	if gap := exp - (f.written + frames); gap > sampleRate*toleranceMs/1000 {
		out = make([]byte, gap*frameBytes, (gap+frames)*frameBytes)
		f.written += gap
	}
	// Ahead by more than maxAhead: drop the excess at the start of the packet.
	if over := f.written + frames - exp - sampleRate*maxAheadMs/1000; over > 0 {
		if over >= frames {
			return out
		}
		pcm = pcm[over*frameBytes:]
		frames -= over
	}
	f.written += frames
	return append(out, pcm...)
}
