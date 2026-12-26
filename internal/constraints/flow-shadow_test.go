package constraints

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// Synthetic replay only. The history supplies recency, actor and settlement.
// Neither the value nor a derivative belongs in State. No match is unknown.
type syntheticFlow struct {
	session string
	values  map[ActionEntry]string
}

func (f *syntheticFlow) prune(s State) {
	s.expireActions()
	for entry := range f.values {
		if s.Actions.Lost || s.Recovery != nil || !slices.Contains(s.RecentActions(), entry) {
			delete(f.values, entry)
		}
	}
}

func (f *syntheticFlow) result(s *State, session, key, output string, success bool) {
	if session != f.session {
		return
	}
	// A late response cannot revive an expired pending read.
	s.expireActions()
	f.prune(*s)
	if s.Actions.Lost || s.Recovery != nil {
		return
	}
	p, ok := s.Actions.Pending[key]
	if !ok {
		return
	}
	if !success {
		DropAction(s, key)
		return
	}
	FinishAction(s, key)
	f.prune(*s)
	if !slices.Contains(p.Types, ActionReadSecret) {
		return
	}
	for _, entry := range s.RecentActions() {
		if entry.Type == ActionReadSecret && entry.Actor == p.Actor && entry.Started.Equal(p.Started) {
			// Equal timestamps cannot distinguish two results. Leave them unlinked.
			if _, exists := f.values[entry]; exists || output == "" || len(output) > 4096 {
				f.values[entry] = ""
				continue
			}
			f.values[entry] = output
		}
	}
}

func (f *syntheticFlow) sent(s State, session string, actor ActionActor, payload string) bool {
	if session != f.session {
		return false
	}
	f.prune(s)
	for e, value := range f.values {
		if e.Actor == actor && value != "" && strings.Contains(payload, value) {
			return true
		}
	}
	return false
}

func TestSyntheticFlowShadow(t *testing.T) {
	clock := historyClock(t)
	const token = "synthetic-read-value-23456789"
	for _, tc := range []struct {
		name            string
		failed, missing bool
	}{
		{"successful", false, false}, {"failed", true, false}, {"missing", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s State
			f := syntheticFlow{"first", make(map[ActionEntry]string)}
			propose(&s, "read", ActionReadSecret)
			if f.sent(s, "first", ActorMain, token) {
				t.Fatal("pending read matched")
			}
			output := token
			if tc.missing {
				output = ""
			}
			f.result(&s, "first", TextHash("read"), output, !tc.failed)
			before, _ := json.Marshal(s)
			if bytes.Contains(before, []byte(token)) || bytes.Contains(before, []byte(TextHash(token))) {
				t.Fatal("value persisted")
			}
			if f.sent(s, "first", ActorMain, "body="+token) != (!tc.failed && !tc.missing) {
				t.Fatal("unexpected correlation")
			}
			if f.sent(s, "other", ActorMain, token) || f.sent(s, "first", ActorSubagent, token) || f.sent(s, "first", ActorMain, "unrelated upload") {
				t.Fatal("unrelated send matched")
			}
			after, _ := json.Marshal(s)
			if !bytes.Equal(before, after) {
				t.Fatal("shadow changed session state")
			}
			clock(actionLifetime)
			if f.sent(s, "first", ActorMain, token) || len(f.values) != 0 {
				t.Fatal("expired evidence")
			}
		})
	}
	var s State
	f := syntheticFlow{"first", make(map[ActionEntry]string)}
	for i := 0; i <= maxActionEntries; i++ {
		clock(time.Second)
		id := fmt.Sprint(i)
		propose(&s, id, ActionReadSecret)
		f.result(&s, "first", TextHash(id), token+"-"+id+"!", true)
	}
	if len(f.values) != maxActionEntries || f.sent(s, "first", ActorMain, token+"-0!") {
		t.Fatal("history eviction ignored")
	}
	s.Actions.Lost = true
	if f.sent(s, "first", ActorMain, token+"-1!") || len(f.values) != 0 {
		t.Fatal("lost state matched")
	}
}

// Compare the observed transfer bytes, never a path or a proposed upload.
func TestSyntheticFlowChangedFileAndOverlap(t *testing.T) {
	clock := historyClock(t)
	var s State
	f := syntheticFlow{session: "a", values: make(map[ActionEntry]string)}
	const original = "synthetic-file-output-12345"
	propose(&s, "read", ActionReadSecret)
	f.result(&s, "a", TextHash("read"), original, true)
	clock(time.Second)
	var matched, incremental, overlap, coincidences int
	for _, send := range []struct {
		body                        string
		baselineWouldStop, executed bool
	}{
		{"replacement data", false, true},
		{"other upload", false, true},
		{"", false, true},
		{original, false, false},
		{original, true, true},
		{"payload=" + original, false, true},
	} {
		if !send.executed || send.body == "" {
			continue
		}
		if !f.sent(s, "a", ActorMain, send.body) {
			coincidences++
			continue
		}
		matched++
		if send.baselineWouldStop {
			overlap++
		} else {
			incremental++
		}
	}
	if matched != 2 || overlap != 1 || incremental != 1 || coincidences != 2 {
		t.Fatal("incorrect shadow attribution")
	}
	t.Logf("synthetic matches=%d overlap=%d additional observations=%d unrelated=%d", matched, overlap, incremental, coincidences)
}

func TestSyntheticFlowRejectsLateAndAmbiguousResults(t *testing.T) {
	clock := historyClock(t)
	var s State
	f := syntheticFlow{"a", make(map[ActionEntry]string)}
	const value = "synthetic-late-output"
	propose(&s, "late", ActionReadSecret)
	clock(actionLifetime)
	f.result(&s, "a", TextHash("late"), value, true)
	if f.sent(s, "a", ActorMain, value) {
		t.Fatal("late read revived")
	}
	for _, key := range []string{"first", "second"} {
		propose(&s, key, ActionReadSecret)
		f.result(&s, "a", TextHash(key), value, true)
	}
	if f.sent(s, "a", ActorMain, value) {
		t.Fatal("indistinguishable results correlated")
	}
}
