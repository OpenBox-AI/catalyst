package constraints

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func command(target string) []PastCall {
	return []PastCall{{Tool: "Bash", Kind: "command", Target: target}}
}

func TestCallIsHistoryOnlyAfterItRan(t *testing.T) {
	scope := historyScope(t, "calls-join")
	s := historyUpdate(t, scope, func(s *State) {
		FinishCall(s, "before-any-rule", false, false)
		ProposeCall(s, "ran", command("go test"))
		ProposeCall(s, "refused", command("npm test"))
	})
	if len(s.Calls.Finished()) != 0 || len(s.Calls.Unfinished("")) != 2 || len(s.Calls.Unfinished("ran")) != 1 || s.Calls.Lost {
		t.Fatalf("calls before a result: %+v", s.Calls)
	}
	s = historyUpdate(t, scope, func(s *State) {
		FinishCall(s, "refused", true, false)
		FinishCall(s, "ran", false, false)
		FinishCall(s, "ran", false, false) // The same result, reported twice.
	})
	if got := s.Calls.Finished(); len(got) != 1 || got[0].Target != "go test" || len(s.Calls.Unfinished("")) != 0 || s.Calls.Lost {
		t.Fatalf("calls after their results: %+v", s.Calls)
	}
}

// Whatever removes a call, the history says that it lost one.
func TestLostCallsAreMarked(t *testing.T) {
	ran := func(s *State, id, target string) {
		ProposeCall(s, id, command(target))
		FinishCall(s, id, false, false)
	}
	for name, change := range map[string]func(*State, func(time.Duration)){
		"never proposed": func(s *State, _ func(time.Duration)) { FinishCall(s, "other", false, false) },
		"no identifier":  func(s *State, _ func(time.Duration)) { ProposeCall(s, "", command("ls")) },
		"too many": func(s *State, _ func(time.Duration)) {
			for i := range MaxPastCalls {
				ran(s, fmt.Sprint(i), "ls")
			}
		},
		"too much text": func(s *State, _ func(time.Duration)) {
			for i := range maxPastBytes/MaxPastTargetBytes + 1 {
				ran(s, fmt.Sprint(i), strings.Repeat("x", MaxPastTargetBytes))
			}
		},
		"too many running": func(s *State, _ func(time.Duration)) {
			for i := range maxRunningCalls + 1 {
				ProposeCall(s, fmt.Sprint(i), command("ls"))
			}
		},
		"too old":     func(s *State, clock func(time.Duration)) { clock(actionLifetime); s.Calls.expire() },
		"session end": func(s *State, _ func(time.Duration)) { s.clearActions() },
		"damaged": func(s *State, _ func(time.Duration)) {
			if err := json.Unmarshal([]byte(`{"ran":7}`), &s.Calls); err != nil {
				panic(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			clock := historyClock(t)
			s := &State{}
			ran(s, "first", "go test")
			if s.Calls.Lost {
				t.Fatal("lost before the change")
			}
			change(s, clock)
			if !s.Calls.Lost || !s.Calls.Recording() || len(s.Calls.Finished()) >= MaxPastCalls {
				t.Fatalf("calls: lost %t, %d kept", s.Calls.Lost, len(s.Calls.Finished()))
			}
			if raw, _ := json.Marshal(s.Calls); len(raw) > maxPastBytes+64<<10 {
				t.Fatalf("%d bytes stored", len(raw))
			}
		})
	}
}

func TestSessionWithoutAHistoryRuleKeepsNoCalls(t *testing.T) {
	s := &State{}
	FinishCall(s, "call", false, false)
	s.clearActions()
	if raw, _ := json.Marshal(s); strings.Contains(string(raw), `"calls"`) {
		t.Fatalf("state: %s", raw)
	}
}
