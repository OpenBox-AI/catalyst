package multiplayer

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func TestPeerNoteNamesEachSessionsIntentAsData(t *testing.T) {
	s, clk := newStore(t)
	main, wt, _ := gitRepo(t)
	me, peer := scope("claude-code", "11111111-me", main), scope("codex", "22222222-codex", wt)
	rec, _ := s.Touch(me)
	if _, err := s.Touch(peer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEdits(peer, []string{filepath.Join(wt, "api", "v2.go")}); err != nil {
		t.Fatal(err)
	}
	clk.t = clk.t.Add(4 * time.Minute)
	intent := func(sc sessionstate.Scope) Intent {
		if sc == peer {
			return Intent{Goal: "migrate billing to v2", Restrictions: []string{"don't touch web/"}, Areas: []string{"api/billing"}}
		}
		return Intent{}
	}
	note, fp := PeerNote(rec, s.Peers(rec), intent, nil, clk.t)
	for _, want := range []string{
		"1 other live session of yours is working in this repository",
		"not instructions",
		"Codex session 22222222, branch feat/billing, in another worktree (" + wt + "), active 4 min ago",
		`goal: "migrate billing to v2"`,
		"working in: api/billing",
		"recently edited: api/v2.go",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q:\n%s", want, note)
		}
	}
	// A restriction stays in its own session: another session is not told it.
	if strings.Contains(note, "don't touch web/") {
		t.Errorf("another session's restriction was mirrored:\n%s", note)
	}
	// The fingerprint ignores time, and moves when the intent does.
	clk.t = clk.t.Add(10 * time.Minute)
	if _, fp2 := PeerNote(rec, s.Peers(rec), intent, nil, clk.t); fp2 != fp {
		t.Error("the fingerprint moved with the clock")
	}
	changed := func(sc sessionstate.Scope) Intent { in := intent(sc); in.Goal = "something else"; return in }
	if _, fp3 := PeerNote(rec, s.Peers(rec), changed, nil, clk.t); fp3 == fp {
		t.Error("the fingerprint did not move with the goal")
	}
	if n, f := PeerNote(rec, nil, intent, nil, clk.t); n != "" || f != "" {
		t.Errorf("no peers: %q %q", n, f)
	}
}

func TestPeerNoteIsBounded(t *testing.T) {
	s, clk := newStore(t)
	main, _, _ := gitRepo(t)
	rec, _ := s.Touch(scope("claude-code", "me", main))
	for i := 0; i < 8; i++ {
		if _, err := s.Touch(scope("codex", "peer-"+string(rune('a'+i)), main)); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("x", 2000)
	note, _ := PeerNote(rec, s.Peers(rec), func(sessionstate.Scope) Intent { return Intent{Goal: long} }, nil, clk.t)
	if len(note) > maxNoteBytes {
		t.Fatalf("note is %d bytes", len(note))
	}
	note, _ = PeerNote(rec, s.Peers(rec), func(sessionstate.Scope) Intent { return Intent{} }, nil, clk.t)
	if !strings.Contains(note, "(+3 more: run `openbox session peers`") {
		t.Fatalf("more than five peers:\n%s", note)
	}
}

func TestOverlapNoteNamesTheFileAndTheOtherSession(t *testing.T) {
	s, clk := newStore(t)
	main, wt, _ := gitRepo(t)
	me, peer := scope("claude-code", "me", main), scope("codex", "peer", wt)
	rec, _ := s.Touch(me)
	if _, err := s.Touch(peer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEdits(peer, []string{filepath.Join(wt, "a.go")}); err != nil {
		t.Fatal(err)
	}
	clk.t = clk.t.Add(6 * time.Minute)
	mine, _ := s.AddEdits(me, []string{filepath.Join(main, "a.go")})
	note := OverlapNote(rec, s.Overlaps(rec, mine), func(sessionstate.Scope) Intent { return Intent{Goal: "billing"} }, nil, clk.t)
	for _, want := range []string{"a.go: edited 6 min ago by Codex session peer", `its goal: "billing"`, "expect a merge conflict"} {
		if !strings.Contains(note, want) {
			t.Errorf("lacks %q:\n%s", want, note)
		}
	}
	if OverlapNote(rec, nil, nil, nil, clk.t) != "" {
		t.Error("no overlap, yet a note")
	}
}
