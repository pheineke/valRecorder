package main

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestParseLockfile(t *testing.T) {
	port, pw, err := parseLockfile("Riot Client:1234:54321:s3cr3t:https")
	if err != nil || port != "54321" || pw != "s3cr3t" {
		t.Fatalf("%v %v %v", port, pw, err)
	}
	if _, _, err := parseLockfile("garbage"); err == nil {
		t.Fatal("accepted garbage")
	}
}

func TestParsePrivateFlat(t *testing.T) {
	p, err := parsePrivate(b64(`{"sessionLoopState":"INGAME","matchMap":"/Game/Maps/Ascent/Ascent","queueId":"competitive","partyOwnerMatchScoreAllyTeam":7,"partyOwnerMatchScoreEnemyTeam":5,"provisioningFlow":"Matchmaking"}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.State != "INGAME" || p.Map != "Ascent" || p.Mode != "Competitive" || p.Ally != 7 || p.Enemy != 5 {
		t.Fatalf("%+v", p)
	}
}

func TestParsePrivateNested(t *testing.T) {
	p, err := parsePrivate(b64(`{"matchPresenceData":{"gameScoreType":"Rounds","matchMap":"/Game/Maps/Bonsai/Bonsai","queueId":"unrated","sessionLoopState":"INGAME"},"partyOwnerMatchScoreAllyTeam":10,"partyOwnerMatchScoreEnemyTeam":12}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.State != "INGAME" || p.Map != "Split" || p.Mode != "Unrated" || p.Ally != 10 || p.Enemy != 12 {
		t.Fatalf("%+v", p)
	}
}

func TestParsePrivateRangeIsNotAMatch(t *testing.T) {
	p, _ := parsePrivate(b64(`{"matchPresenceData":{"sessionLoopState":"INGAME","matchMap":"/Game/Maps/Poveglia/Range","provisioningFlow":"ShootingRange"}}`))
	if p.IsMatch() {
		t.Fatalf("range counted as match: %+v", p)
	}
	p, _ = parsePrivate(b64(`{"sessionLoopState":"PREGAME","matchMap":"/Game/Maps/Triad/Triad"}`))
	if !p.IsMatch() || p.Map != "Haven" {
		t.Fatalf("%+v", p)
	}
}

// Queueing from the range: agent select can still carry the range's map and
// flow. There is no agent select for the range, so PREGAME is always a match.
func TestAgentSelectAfterRangeIsAMatch(t *testing.T) {
	p, _ := parsePrivate(b64(`{"matchPresenceData":{"sessionLoopState":"PREGAME","matchMap":"/Game/Maps/Poveglia/Range","provisioningFlow":"ShootingRange"}}`))
	if !p.IsMatch() {
		t.Fatalf("agent select not counted as match: %+v", p)
	}
}

func TestModeNames(t *testing.T) {
	cases := map[string]string{"competitive": "Competitive", "unrated": "Unrated", "swiftplay": "Swiftplay",
		"deathmatch": "Deathmatch", "spikerush": "Spike Rush", "": "Custom", "newmode": "newmode"}
	for in, want := range cases {
		if got := modeName(in); got != want {
			t.Errorf("modeName(%q) = %q want %q", in, got, want)
		}
	}
}

func TestRiotPollFindsOwnPresence(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "riot" || p != "pw" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/chat/v1/session":
			_, _ = w.Write([]byte(`{"puuid":"me","game_name":"x"}`))
		case "/chat/v4/presences":
			_, _ = w.Write([]byte(`{"presences":[
				{"puuid":"friend","product":"valorant","private":"` + b64(`{"sessionLoopState":"INGAME"}`) + `"},
				{"puuid":"me","product":"league_of_legends","private":"{}"},
				{"puuid":"me","product":"valorant","private":"` + b64(`{"sessionLoopState":"PREGAME","matchMap":"/Game/Maps/Duality/Duality"}`) + `"}]}`))
		}
	}))
	defer ts.Close()
	lock := filepath.Join(t.TempDir(), "lockfile")
	port := ts.URL[len("https://127.0.0.1:"):]
	_ = os.WriteFile(lock, []byte("Riot Client:1:"+port+":pw:https"), 0o644)
	rc := NewRiotClient(lock)
	p, err := rc.Poll()
	if err != nil {
		t.Fatal(err)
	}
	if p.State != "PREGAME" || p.Map != "Bind" {
		t.Fatalf("%+v", p)
	}
}

func TestRiotPollNoLockfile(t *testing.T) {
	rc := NewRiotClient(filepath.Join(t.TempDir(), "missing"))
	if _, err := rc.Poll(); err == nil {
		t.Fatal("expected error without lockfile")
	}
}
