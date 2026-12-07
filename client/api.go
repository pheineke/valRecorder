package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

type Settings struct {
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	FPS         int    `json:"fps"`
	BitrateKbps int    `json:"bitrate_kbps"`
	Transport   string `json:"transport"` // "segments" (default) | "stream"
}

var defaultSettings = Settings{Width: 1920, Height: 1080, FPS: 60, BitrateKbps: 8000}

// API is the ValRecorder server API (see server/api.go).
type API struct {
	Base string
	HC   *http.Client
}

// HTTPError carries the status code so callers can tell permanent from temporary failures.
type HTTPError struct {
	Code int
	Msg  string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Code, e.Msg) }

func (a *API) do(method, path string, body io.Reader, hdr map[string]string, out any) error {
	req, err := http.NewRequest(method, a.Base+path, body)
	if err != nil {
		return err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := a.HC.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &HTTPError{resp.StatusCode, string(bytes.TrimSpace(b))}
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func jsonBody(v any) io.Reader {
	b, _ := json.Marshal(v)
	return bytes.NewReader(b)
}

func (a *API) Settings() (Settings, error) {
	var s Settings
	err := a.do("GET", "/api/settings", nil, nil, &s)
	return s, err
}

func (a *API) PutSettings(s Settings) (Settings, error) {
	var out Settings
	err := a.do("PUT", "/api/settings", jsonBody(s), nil, &out)
	return out, err
}

func (a *API) CreateSession(start time.Time, mapName, mode string) (string, error) {
	var r struct {
		ID string `json:"id"`
	}
	err := a.do("POST", "/api/sessions", jsonBody(map[string]any{"started_at": start, "map": mapName, "mode": mode}), nil, &r)
	return r.ID, err
}

func (a *API) PutSegment(id string, n int, dur string, data io.Reader) error {
	return a.do("PUT", fmt.Sprintf("/api/sessions/%s/segments/%d", id, n), data, map[string]string{"X-Duration": dur}, nil)
}

func (a *API) Event(id string, ev map[string]any) error {
	return a.do("POST", "/api/sessions/"+id+"/events", jsonBody(ev), nil, nil)
}

func (a *API) Finish(id string, ally, enemy int) error {
	return a.do("POST", "/api/sessions/"+id+"/finish", jsonBody(map[string]int{"ally": ally, "enemy": enemy}), nil, nil)
}

func (a *API) FinishNoScore(id string) error {
	return a.do("POST", "/api/sessions/"+id+"/finish", jsonBody(map[string]any{}), nil, nil)
}

func (a *API) Discard(id string) error {
	return a.do("DELETE", "/api/vods/"+id, nil, nil, nil)
}
