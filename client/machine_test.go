package main

import (
	"testing"
	"time"
)

func kinds(as []Action) string {
	s := ""
	for _, a := range as {
		s += a.Kind + ";"
	}
	return s
}

func TestMachineFullMatch(t *testing.T) {
	m := &Machine{}
	t0 := time.Unix(1000, 0)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	ok := func(p Presence) PollResult { return PollResult{Presence: p, OK: true, ValorantRunning: true} }

	if a := m.Step(ok(Presence{State: "MENUS"}), at(0)); len(a) != 0 {
		t.Fatalf("menus: %v", kinds(a))
	}
	a := m.Step(ok(Presence{State: "PREGAME", Map: "Ascent", Mode: "Competitive"}), at(1))
	if kinds(a) != "start;" || a[0].Map != "Ascent" || a[0].Mode != "Competitive" {
		t.Fatalf("pregame: %v %+v", kinds(a), a)
	}
	if a := m.Step(ok(Presence{State: "PREGAME", Map: "Ascent"}), at(2)); len(a) != 0 {
		t.Fatalf("repeat: %v", kinds(a))
	}
	if a := m.Step(ok(Presence{State: "INGAME", Map: "Ascent", Mode: "Competitive"}), at(60)); len(a) != 0 {
		t.Fatalf("ingame 0:0: %v", kinds(a))
	}
	a = m.Step(ok(Presence{State: "INGAME", Map: "Ascent", Ally: 1}), at(150))
	if kinds(a) != "round;" || a[0].Ally != 1 || a[0].Enemy != 0 {
		t.Fatalf("round: %v %+v", kinds(a), a)
	}
	a = m.Step(ok(Presence{State: "INGAME", Map: "Ascent", Ally: 1, Enemy: 1}), at(250))
	if kinds(a) != "round;" {
		t.Fatalf("round2: %v", kinds(a))
	}
	// Short MENUS blip is ignored (debounce).
	if a := m.Step(ok(Presence{State: "MENUS"}), at(300)); len(a) != 0 {
		t.Fatalf("blip: %v", kinds(a))
	}
	if a := m.Step(ok(Presence{State: "INGAME", Ally: 1, Enemy: 1}), at(301)); len(a) != 0 {
		t.Fatalf("after blip: %v", kinds(a))
	}
	m.Step(ok(Presence{State: "MENUS"}), at(400))
	a = m.Step(ok(Presence{State: "MENUS"}), at(406))
	if kinds(a) != "stop;" || a[0].Discard || a[0].Ally != 1 || a[0].Enemy != 1 {
		t.Fatalf("stop: %v %+v", kinds(a), a)
	}
	if m.Recording() {
		t.Fatal("still recording")
	}
}

func TestMachineDodgeDiscards(t *testing.T) {
	m := &Machine{}
	t0 := time.Unix(0, 0)
	m.Step(PollResult{OK: true, ValorantRunning: true, Presence: Presence{State: "PREGAME"}}, t0)
	m.Step(PollResult{OK: true, ValorantRunning: true, Presence: Presence{State: "MENUS"}}, t0.Add(80*time.Second))
	a := m.Step(PollResult{OK: true, ValorantRunning: true, Presence: Presence{State: "MENUS"}}, t0.Add(90*time.Second))
	if kinds(a) != "stop;" || !a[0].Discard {
		t.Fatalf("dodge should discard: %v %+v", kinds(a), a)
	}
}

func TestMachineStopsWhenValorantCloses(t *testing.T) {
	m := &Machine{}
	t0 := time.Unix(0, 0)
	m.Step(PollResult{OK: true, ValorantRunning: true, Presence: Presence{State: "INGAME"}}, t0)
	a := m.Step(PollResult{OK: false, ValorantRunning: false}, t0.Add(time.Second))
	if kinds(a) != "stop;" || a[0].Discard {
		t.Fatalf("%v %+v", kinds(a), a)
	}
}

func TestMachinePresenceOutageTolerated(t *testing.T) {
	m := &Machine{}
	t0 := time.Unix(0, 0)
	m.Step(PollResult{OK: true, ValorantRunning: true, Presence: Presence{State: "INGAME"}}, t0)
	if a := m.Step(PollResult{OK: false, ValorantRunning: true}, t0.Add(10*time.Second)); len(a) != 0 {
		t.Fatalf("short outage stopped: %v", kinds(a))
	}
	if a := m.Step(PollResult{OK: false, ValorantRunning: true}, t0.Add(40*time.Second)); kinds(a) != "stop;" {
		t.Fatalf("long outage: %v", kinds(a))
	}
}

func TestMachineMetaWhenMapBecomesKnown(t *testing.T) {
	m := &Machine{}
	t0 := time.Unix(0, 0)
	m.Step(PollResult{OK: true, ValorantRunning: true, Presence: Presence{State: "PREGAME"}}, t0)
	a := m.Step(PollResult{OK: true, ValorantRunning: true, Presence: Presence{State: "INGAME", Map: "Lotus", Mode: "Unrated"}}, t0.Add(time.Minute))
	if kinds(a) != "meta;" || a[0].Map != "Lotus" || a[0].Mode != "Unrated" {
		t.Fatalf("%v %+v", kinds(a), a)
	}
}

func TestMachineNoStartWithoutValorantProcess(t *testing.T) {
	m := &Machine{}
	a := m.Step(PollResult{OK: true, ValorantRunning: false, Presence: Presence{State: "INGAME"}}, time.Unix(0, 0))
	if len(a) != 0 {
		t.Fatalf("%v", kinds(a))
	}
}

// Queued from the range: agent select starts the recording, and the stale
// range map/mode must not end up as the recording's title.
func TestMachineStartsInAgentSelectAfterRange(t *testing.T) {
	m := &Machine{}
	t0 := time.Unix(1000, 0)
	ok := func(p Presence) PollResult { return PollResult{Presence: p, OK: true, ValorantRunning: true} }
	if a := m.Step(ok(Presence{State: "INGAME", Map: "Range", Mode: "Custom", Flow: "ShootingRange"}), t0); len(a) != 0 {
		t.Fatalf("range: %v", kinds(a))
	}
	a := m.Step(ok(Presence{State: "PREGAME", Map: "Range", Mode: "Custom", Flow: "ShootingRange"}), t0.Add(time.Second))
	if kinds(a) != "start;" || a[0].Map != "" || a[0].Mode != "" {
		t.Fatalf("agent select: %v %+v", kinds(a), a)
	}
	if a := m.Step(ok(Presence{State: "PREGAME", Map: "Range", Mode: "Custom", Flow: "ShootingRange"}), t0.Add(2*time.Second)); len(a) != 0 {
		t.Fatalf("still stale: %v %+v", kinds(a), a)
	}
	a = m.Step(ok(Presence{State: "INGAME", Map: "Corrode", Mode: "Unrated", Flow: "Matchmaking"}), t0.Add(3*time.Second))
	if kinds(a) != "meta;" || a[0].Map != "Corrode" || a[0].Mode != "Unrated" {
		t.Fatalf("real map: %v %+v", kinds(a), a)
	}
}
