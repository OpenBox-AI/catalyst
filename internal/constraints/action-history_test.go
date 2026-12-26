package constraints

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// historyClock sets the clock of the session state and moves it on demand.
func historyClock(t *testing.T) func(time.Duration) {
	t.Helper()
	at, prev := time.Now().UTC().Round(0), nowFn
	nowFn = func() time.Time { return at }
	t.Cleanup(func() { nowFn = prev })
	return func(d time.Duration) { at = at.Add(d) }
}

func historyScope(t *testing.T, sid string) Scope {
	t.Helper()
	isolate(t)
	return sc(sid)
}

func historyUpdate(t *testing.T, scope Scope, change func(*State)) State {
	t.Helper()
	s, err := Update(scope, func(s *State) error { change(s); return nil })
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func propose(s *State, id string, types ...ActionType) {
	ProposeAction(s, TextHash(id), PendingAction{Types: types, Started: nowFn(), Actor: ActorMain}, s.EffectiveGoal().Revision)
}

func ranTypes(s State) (out []ActionType) {
	for _, e := range s.RecentActions() {
		out = append(out, e.Type)
	}
	return out
}

func TestActionJoinsTheHistoryOnlyAfterItsResult(t *testing.T) {
	scope, clock := historyScope(t, "history-join"), historyClock(t)
	s := historyUpdate(t, scope, func(s *State) {
		propose(s, "ran", ActionDownloaded, ActionCreatedAccount)
		propose(s, "refused", ActionReadSecret)
		propose(s, "no-answer", ActionCreatedAccount)
	})
	if len(s.Actions.Pending) != 3 || len(s.RecentActions()) != 0 {
		t.Fatalf("an action counts before it ran: %+v", s.Actions)
	}
	clock(time.Minute)
	s = historyUpdate(t, scope, func(s *State) {
		FinishAction(s, TextHash("ran"))
		FinishAction(s, TextHash("ran"))
		FinishAction(s, TextHash("never-seen"))
		DropAction(s, TextHash("refused"))
	})
	if got := ranTypes(s); !slices.Equal(got, []ActionType{ActionDownloaded, ActionCreatedAccount}) || len(s.Actions.Pending) != 1 {
		t.Fatalf("history %v, pending %+v", got, s.Actions.Pending)
	}
	if e := s.Actions.Entries[0]; e.Finished.Sub(e.Started) != time.Minute || e.Actor != ActorMain {
		t.Fatalf("the entry lost its times or its actor: %+v", e)
	}
}

func TestHistoryIsBounded(t *testing.T) {
	scope, clock := historyScope(t, "history-full"), historyClock(t)
	s := historyUpdate(t, scope, func(s *State) {
		propose(s, "first", ActionReadSecret)
		FinishAction(s, TextHash("first"))
		for i := range maxActionEntries {
			clock(time.Second)
			propose(s, fmt.Sprint(i), ActionDownloaded)
			FinishAction(s, TextHash(fmt.Sprint(i)))
		}
	})
	if got := ranTypes(s); len(got) != maxActionEntries || slices.Contains(got, ActionReadSecret) {
		t.Fatalf("%d entries, oldest %v", len(got), got[0])
	}
	s = historyUpdate(t, scope, func(s *State) {
		propose(s, "oldest", ActionReadSecret)
		for i := range maxActionPending {
			clock(time.Second)
			propose(s, fmt.Sprint("p", i), ActionDownloaded)
		}
	})
	if _, kept := s.Actions.Pending[TextHash("oldest")]; kept || len(s.Actions.Pending) != maxActionPending {
		t.Fatalf("%d pending, oldest kept %t", len(s.Actions.Pending), kept)
	}
	if loaded, err := Load(scope); err != nil || loaded.Actions.Lost || len(loaded.Actions.Entries) != maxActionEntries {
		t.Fatalf("a full history does not load: %v %+v", err, loaded.Actions.Lost)
	}
}

// A long run of ordinary changes must not push out a security label.
func TestOrdinaryChangesKeepTheSecurityLabels(t *testing.T) {
	scope, clock := historyScope(t, "history-changes"), historyClock(t)
	s := historyUpdate(t, scope, func(s *State) {
		SetGoal(s, "Fix the login page")
		propose(s, "secret", ActionReadSecret)
		FinishAction(s, TextHash("secret"))
		for i := range 2 * maxActionEntries {
			clock(time.Second)
			label := ActionInsideGoal
			if i == 2*maxActionEntries-1 {
				label = ActionOutsideGoal
			}
			ProposeAction(s, TextHash(fmt.Sprint(i)), PendingAction{Types: []ActionType{label}, Started: nowFn(), Actor: ActorMain}, s.EffectiveGoal().Revision)
			FinishAction(s, TextHash(fmt.Sprint(i)))
		}
	})
	got := ranTypes(s)
	if len(got) != maxGoalEntries+1 || got[0] != ActionReadSecret || got[len(got)-1] != ActionOutsideGoal {
		t.Fatalf("the history kept %v", got)
	}
}

func TestHistoryExpiresAfterADay(t *testing.T) {
	scope, clock := historyScope(t, "history-expiry"), historyClock(t)
	historyUpdate(t, scope, func(s *State) {
		propose(s, "old", ActionReadSecret)
		FinishAction(s, TextHash("old"))
		propose(s, "waiting", ActionDownloaded)
	})
	clock(actionLifetime - time.Second)
	if s, err := Load(scope); err != nil || len(s.RecentActions()) != 1 || len(s.Actions.Pending) != 1 {
		t.Fatalf("expired early: %v %+v", err, s.Actions)
	}
	clock(time.Second)
	if s, err := Load(scope); err != nil || !s.Actions.empty() {
		t.Fatalf("still there after a day: %v %+v", err, s.Actions)
	}
	historyUpdate(t, scope, func(s *State) {})
	if raw, err := os.ReadFile(statePath(t, scope)); err != nil || bytes.Contains(raw, []byte(ActionReadSecret)) {
		t.Fatalf("the expired entry is still on disk: %v", err)
	}
	// A clock that was set back does not keep an entry for longer.
	historyUpdate(t, scope, func(s *State) {
		propose(s, "future", ActionReadSecret)
		FinishAction(s, TextHash("future"))
	})
	clock(-actionClockSkew - time.Second)
	if s, err := Load(scope); err != nil || len(s.RecentActions()) != 0 {
		t.Fatalf("an entry from the future counts: %v %+v", err, s.Actions)
	}
}

func TestChangedGoalRestartsOnlyTheGoalLabels(t *testing.T) {
	scope := historyScope(t, "history-goal")
	historyClock(t)
	s := historyUpdate(t, scope, func(s *State) {
		SetGoal(s, "Fix the login page")
		propose(s, "secret", ActionReadSecret)
		propose(s, "change", ActionOutsideGoal)
		FinishAction(s, TextHash("secret"))
		FinishAction(s, TextHash("change"))
		propose(s, "waiting", ActionOutsideGoal)
		propose(s, "both", ActionDownloaded, ActionOutsideGoal)
	})
	if got := ranTypes(s); !slices.Equal(got, []ActionType{ActionReadSecret, ActionOutsideGoal}) {
		t.Fatalf("history %v", got)
	}
	s = historyUpdate(t, scope, func(s *State) { SetGoal(s, "Write the release notes") })
	if got := ranTypes(s); !slices.Equal(got, []ActionType{ActionReadSecret}) {
		t.Fatalf("after a new goal: %v", got)
	}
	s = historyUpdate(t, scope, func(s *State) {
		FinishAction(s, TextHash("waiting"))
		FinishAction(s, TextHash("both"))
		// This call was judged against the goal before the change.
		ProposeAction(s, TextHash("late"), PendingAction{Types: []ActionType{ActionOutsideGoal}, Started: nowFn(), Actor: ActorMain}, s.EffectiveGoal().Revision-1)
	})
	if got := ranTypes(s); !slices.Equal(got, []ActionType{ActionReadSecret, ActionDownloaded}) || len(s.Actions.Pending) != 0 {
		t.Fatalf("a label of the old goal counts for the new one: %v %+v", got, s.Actions.Pending)
	}
}

func TestDamagedHistoryNeverDamagesTheSession(t *testing.T) {
	key := TextHash("k")
	at := time.Now().UTC().Format(time.RFC3339)
	entry := func(kind, actor string) string {
		return fmt.Sprintf(`{"type":%q,"started":%q,"finished":%q,"actor":%q}`, kind, at, at, actor)
	}
	for name, damaged := range map[string]string{
		"not an object":    `"text"`,
		"wrong field type": `{"entries":7}`,
		"unknown label":    `{"entries":[` + entry("sample text", "main") + `]}`,
		"unknown actor":    `{"entries":[` + entry("read_secret", "sample") + `]}`,
		"no time":          `{"entries":[{"type":"read_secret","actor":"main"}]}`,
		"too many":         `{"entries":[` + strings.TrimSuffix(strings.Repeat(entry("read_secret", "main")+",", maxActionEntries+1), ",") + `]}`,
		"readable key":     `{"pending":{"sample":{"types":["read_secret"],"started":"` + at + `","actor":"main"}}}`,
		"empty pending":    `{"pending":{"` + key + `":{"types":[],"started":"` + at + `","actor":"main"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			scope := historyScope(t, "history-damaged")
			historyUpdate(t, scope, func(s *State) {
				SetGoal(s, "Fix the login page")
				propose(s, "secret", ActionReadSecret)
				FinishAction(s, TextHash("secret"))
			})
			p := statePath(t, scope)
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			var file, state map[string]json.RawMessage
			if err := errors.Join(json.Unmarshal(raw, &file), json.Unmarshal(file["state"], &state)); err != nil {
				t.Fatal(err)
			}
			if state["actions"] == nil {
				t.Fatalf("no history on disk: %s", raw)
			}
			state["actions"] = json.RawMessage(damaged)
			if file["state"], err = json.Marshal(state); err != nil {
				t.Fatal(err)
			}
			if raw, err = json.Marshal(file); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			s, err := Load(scope)
			if err != nil || s.Recovery != nil || s.EffectiveGoal().Text != "Fix the login page" {
				t.Fatalf("the session is damaged too: %v %+v", err, s.Recovery)
			}
			if !s.Actions.Lost || len(s.RecentActions()) != 0 {
				t.Fatalf("the damaged history counts: %+v", s.Actions)
			}
			s = historyUpdate(t, scope, func(s *State) {
				propose(s, "next", ActionDownloaded)
				FinishAction(s, TextHash("next"))
			})
			if got := ranTypes(s); s.Actions.Lost || !slices.Equal(got, []ActionType{ActionDownloaded}) {
				t.Fatalf("no new history was started: %+v", s.Actions)
			}
		})
	}
}

func TestSessionEndClearsTheHistory(t *testing.T) {
	for name, end := range map[string]func(Scope) error{
		"sealed":     func(s Scope) error { return Seal(s, "other") },
		"protection": EndProtection,
	} {
		for _, goal := range []string{"", "Fix the login page"} {
			t.Run(name+"/"+goal, func(t *testing.T) {
				scope := historyScope(t, "history-end")
				historyUpdate(t, scope, func(s *State) {
					if goal != "" {
						SetGoal(s, goal)
					}
					propose(s, "secret", ActionReadSecret)
					FinishAction(s, TextHash("secret"))
					propose(s, "waiting", ActionDownloaded)
				})
				if err := end(scope); err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(statePath(t, scope))
				if err != nil {
					t.Fatal(err)
				}
				if s, err := Load(scope); err != nil || !s.Actions.empty() || bytes.Contains(raw, []byte(`"actions"`)) {
					t.Fatalf("the history outlived the session: %v %s", err, raw)
				}
			})
		}
	}
}

func TestSessionsKeepSeparateHistories(t *testing.T) {
	one, two := historyScope(t, "history-one"), sc("history-two")
	historyUpdate(t, one, func(s *State) {
		propose(s, "same-id", ActionReadSecret)
		FinishAction(s, TextHash("same-id"))
	})
	if s := historyUpdate(t, two, func(s *State) { FinishAction(s, TextHash("same-id")) }); len(s.RecentActions()) != 0 {
		t.Fatalf("one session sees another's history: %+v", s.Actions)
	}
}

// The stored form has no place for text that an action could choose.
func TestStoredHistoryHasOnlyFixedFields(t *testing.T) {
	scope := historyScope(t, "history-fields")
	historyUpdate(t, scope, func(s *State) {
		propose(s, "one", ActionReadSecret)
		FinishAction(s, TextHash("one"))
		propose(s, "two", ActionDownloaded)
		// Neither a key that is not a digest nor an action without a label is kept.
		ProposeAction(s, "sample call id", PendingAction{Types: []ActionType{ActionDownloaded}, Started: nowFn(), Actor: ActorMain}, 0)
		propose(s, "empty")
	})
	raw, err := os.ReadFile(statePath(t, scope))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		State struct {
			Actions struct {
				Entries []map[string]string        `json:"entries"`
				Pending map[string]json.RawMessage `json:"pending"`
			} `json:"actions"`
		} `json:"state"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	stored := file.State
	if len(stored.Actions.Entries) != 1 || len(stored.Actions.Entries[0]) != 4 || len(stored.Actions.Pending) != 1 {
		t.Fatalf("stored %+v", stored.Actions)
	}
	if _, ok := stored.Actions.Pending[TextHash("two")]; !ok {
		t.Fatal("the pending action is not kept by the digest of its call")
	}
}

func TestTentativeActionsCannotEvictKnownHistory(t *testing.T) {
	var s State
	for i := range maxActionEntries {
		id := fmt.Sprint(i)
		propose(&s, id, ActionReadSecret)
		FinishAction(&s, TextHash(id))
	}
	propose(&s, "maybe", ActionPossibleAccount)
	FinishAction(&s, TextHash("maybe"))
	if len(s.Actions.Entries) != maxActionEntries || slices.Contains(ranTypes(s), ActionPossibleAccount) {
		t.Fatal("tentative event displaced confirmed evidence")
	}
	for i := range maxActionPending {
		propose(&s, fmt.Sprint(i), ActionCreatedAccount)
	}
	propose(&s, "maybe", ActionPossibleDownload)
	if _, ok := s.Actions.Pending[TextHash("maybe")]; ok || len(s.Actions.Pending) != maxActionPending {
		t.Fatal("tentative action displaced pending evidence")
	}
}
