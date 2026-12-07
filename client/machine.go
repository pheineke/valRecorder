package main

import "time"

// PollResult is one observation of the game state.
type PollResult struct {
	Presence        Presence
	OK              bool // presence could be read
	ValorantRunning bool // game process exists
}

// Action is what the recorder loop must do after a Step.
type Action struct {
	Kind    string // "start" | "round" | "meta" | "stop"
	Map     string
	Mode    string
	Ally    int
	Enemy   int
	Discard bool // stop: match never reached INGAME (dodge) → delete the recording
}

const (
	menusDebounce = 5 * time.Second
	outageTimeout = 30 * time.Second
)

// Machine turns presence observations into recording actions.
type Machine struct {
	recording   bool
	reachedGame bool
	mapName     string
	mode        string
	ally, enemy int
	menusSince  time.Time
	lastOK      time.Time
}

func (m *Machine) Recording() bool { return m.recording }

func (m *Machine) Step(r PollResult, now time.Time) []Action {
	if !m.recording {
		if r.OK && r.ValorantRunning && r.Presence.IsMatch() {
			p := r.Presence
			if p.isRange() { // left over from the range, the real map follows
				p.Map, p.Mode = "", ""
			}
			m.recording, m.reachedGame = true, p.State == "INGAME"
			m.mapName, m.mode, m.ally, m.enemy = p.Map, p.Mode, p.Ally, p.Enemy
			m.menusSince, m.lastOK = time.Time{}, now
			return []Action{{Kind: "start", Map: p.Map, Mode: p.Mode}}
		}
		return nil
	}

	if !r.ValorantRunning {
		return m.stop()
	}
	if !r.OK {
		if now.Sub(m.lastOK) > outageTimeout {
			return m.stop()
		}
		return nil
	}
	m.lastOK = now
	p := r.Presence

	if !p.IsMatch() {
		if m.menusSince.IsZero() {
			m.menusSince = now
		}
		if now.Sub(m.menusSince) >= menusDebounce {
			return m.stop()
		}
		return nil
	}
	m.menusSince = time.Time{}
	if p.isRange() {
		p.Map, p.Mode = "", ""
	}

	var out []Action
	if p.State == "INGAME" {
		m.reachedGame = true
	}
	if (p.Map != "" && p.Map != m.mapName) || (p.Mode != "" && p.Mode != m.mode) {
		if p.Map != "" {
			m.mapName = p.Map
		}
		if p.Mode != "" {
			m.mode = p.Mode
		}
		out = append(out, Action{Kind: "meta", Map: m.mapName, Mode: m.mode})
	}
	if p.State == "INGAME" && p.Ally+p.Enemy > m.ally+m.enemy {
		m.ally, m.enemy = p.Ally, p.Enemy
		out = append(out, Action{Kind: "round", Ally: p.Ally, Enemy: p.Enemy})
	}
	return out
}

func (m *Machine) stop() []Action {
	a := Action{Kind: "stop", Map: m.mapName, Mode: m.mode, Ally: m.ally, Enemy: m.enemy, Discard: !m.reachedGame}
	*m = Machine{}
	return []Action{a}
}
