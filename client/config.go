package main

import (
	"errors"
	"net/url"
	"strings"
)

// config is the PC-side configuration (config.json in the program folder),
// editable in the ValRecorder window.
type config struct {
	Server string `json:"server"`
	// AudioOffsetMs corrects a measured A/V offset: negative moves sound earlier.
	AudioOffsetMs int `json:"audio_offset_ms"`
	// Capture forces "gfx" (window) or "dda" (whole monitor); empty = gfx, then dda.
	Capture string `json:"capture,omitempty"`
	// UploadLimitKbps caps upload speed: 0 = 1.5 × bitrate, -1 = unlimited.
	UploadLimitKbps int `json:"upload_limit_kbps,omitempty"`
}

func (c config) validate() error {
	u, err := url.Parse(c.Server)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("Pi-Adresse muss wie http://192.168.1.50:8742 aussehen")
	}
	switch strings.ToLower(c.Capture) {
	case "", "auto", "gfx", "dda":
	default:
		return errors.New("unbekannte Aufnahmeart")
	}
	if c.AudioOffsetMs < -3000 || c.AudioOffsetMs > 3000 {
		return errors.New("Ton-Versatz muss zwischen -3000 und 3000 ms liegen")
	}
	if c.UploadLimitKbps < -1 || (c.UploadLimitKbps > 0 && c.UploadLimitKbps < 1000) {
		return errors.New("Upload-Limit: mindestens 1000 kbit/s (0 = automatisch, -1 = unbegrenzt)")
	}
	return nil
}
