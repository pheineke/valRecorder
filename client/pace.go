package main

import (
	"io"
	"time"
)

// pacedReader spreads reads evenly at rate bytes/s (0 = unlimited). Full-speed
// uploads of 10 MB segments clog the PC's uplink and show up in game as RTT
// spikes; pacing keeps the queue short.
type pacedReader struct {
	r     io.Reader
	rate  float64
	start time.Time
	n     int64
}

func newPacedReader(r io.Reader, rate float64) io.Reader {
	if rate <= 0 {
		return r
	}
	return &pacedReader{r: r, rate: rate}
}

const (
	paceBurst = 16 << 10
	maxCredit = 100 * time.Millisecond
)

func (p *pacedReader) Read(b []byte) (int, error) {
	if p.start.IsZero() {
		p.start = time.Now()
	}
	if len(b) > paceBurst {
		b = b[:paceBurst]
	}
	n, err := p.r.Read(b)
	p.n += int64(n)
	due := p.start.Add(time.Duration(float64(p.n) / p.rate * float64(time.Second)))
	if d := time.Until(due); d > 0 {
		time.Sleep(d)
	} else if -d > maxCredit {
		// Waited for data: keep at most maxCredit of unused budget, no burst.
		p.start = p.start.Add(-d - maxCredit)
	}
	return n, err
}

// uploadRate returns the upload pace in bytes/s: 1.5 × the recording bitrate,
// or config.json "upload_limit_kbps" (> 0 = that limit, -1 = unlimited).
func uploadRate(bitrateKbps, limitKbps int) float64 {
	switch {
	case limitKbps < 0:
		return 0
	case limitKbps > 0:
		return float64(limitKbps) * 1000 / 8
	}
	return float64(bitrateKbps) * 1000 / 8 * 1.5
}
