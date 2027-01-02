package constraints

import (
	"encoding/json"
	"slices"
	"time"
	"unicode/utf8"
)

// Limits of the earlier calls a session keeps. The oldest leaves first.
const (
	MaxPastCalls = 200
	// A check reads a command cut at MaxCheckedCommandBytes, less the bytes
	// of a split character. A text of that length may be cut, so it is over.
	MaxPastTargetBytes = MaxCheckedCommandBytes - utf8.UTFMax
	maxPastBytes       = 256 << 10
	maxRunningCalls    = 64
)

// PastCall is one earlier call as an exact rule reads it. A target that is
// a file is an absolute path where that is known, so each rule sees it
// relative to its own repository.
type PastCall struct {
	Tool   string `json:"tool,omitempty"`
	Kind   string `json:"kind"`
	Target string `json:"target,omitempty"`
	// Withheld marks a target that was not kept: a private call, a secret in
	// the text, content capture off, or a text over the limit.
	Withheld bool `json:"withheld,omitempty"`
	// Failed marks a call that the agent reported as failed. Codex reports it
	// in its session log and not to the hook, so its calls get the mark at the
	// next call (MarkFailedCalls).
	Failed bool `json:"failed,omitempty"`
}

// pastEntry is what one call did, under a digest of its identifier. A call
// that changes several files has a PastCall for each.
type pastEntry struct {
	Key   string     `json:"key"`
	Calls []PastCall `json:"calls"`
	At    time.Time  `json:"at"`
}

// CallHistory is the session's earlier calls, for exact rules that read
// session.history. It is kept from the first allowed call that such a rule
// was active for, and holds nothing in a session without one. A call waits
// in Running until the provider reports that it ran; a refused call leaves.
type CallHistory struct {
	Since   time.Time   `json:"since,omitzero"`
	Ran     []pastEntry `json:"ran,omitempty"`
	Running []pastEntry `json:"running,omitempty"`
	// Lost reports that a call after Since is missing: one that left at a
	// limit or by age, could not be recorded, or was before a session end.
	Lost bool `json:"lost,omitempty"`
}

// UnmarshalJSON never fails: damaged calls are lost calls, and must not make
// the whole session state unreadable.
func (h *CallHistory) UnmarshalJSON(raw []byte) error {
	type wire CallHistory
	var w wire
	if json.Unmarshal(raw, &w) != nil || w.Since.IsZero() {
		*h = CallHistory{Since: nowFn().UTC().Round(0), Lost: true}
		return nil
	}
	*h = CallHistory(w)
	return nil
}

// Recording reports whether the session keeps its calls.
func (h CallHistory) Recording() bool { return !h.Since.IsZero() }

// Finished are the calls that ran, oldest first.
func (h CallHistory) Finished() []PastCall { return pastCalls(h.Ran, "") }

// Unfinished are the allowed calls with no result yet, without the call
// toolUseID names.
func (h CallHistory) Unfinished(toolUseID string) []PastCall {
	return pastCalls(h.Running, pastKey(toolUseID))
}

func pastCalls(entries []pastEntry, except string) []PastCall {
	var out []PastCall
	for _, e := range entries {
		if except == "" || e.Key != except {
			out = append(out, e.Calls...)
		}
	}
	return out
}

func pastKey(toolUseID string) string {
	if toolUseID == "" {
		return ""
	}
	return TextHash(toolUseID)
}

// ProposeCall records an allowed call until its result is reported. Without
// an identifier no result can be matched to it, so it counts as lost.
func ProposeCall(s *State, toolUseID string, calls []PastCall) {
	h, now := &s.Calls, nowFn().UTC().Round(0)
	if !h.Recording() {
		h.Since = now
	}
	key := pastKey(toolUseID)
	if key == "" {
		h.Lost = true
		return
	}
	h.Running = slices.DeleteFunc(slices.Clone(h.Running), func(e pastEntry) bool { return e.Key == key })
	h.Running = append(h.Running, pastEntry{Key: key, Calls: calls, At: now})
	h.trim()
}

// FinishCall moves a call into the history once the provider reports that it
// ran, or forgets it when the provider refused it. A call that ran and was
// never recorded is lost. failed is the provider's report that it did not
// succeed.
func FinishCall(s *State, toolUseID string, refused, failed bool) {
	h := &s.Calls
	if !h.Recording() {
		return
	}
	key := pastKey(toolUseID)
	is := func(e pastEntry) bool { return key != "" && e.Key == key }
	i := slices.IndexFunc(h.Running, is)
	switch {
	case i < 0:
		h.Lost = h.Lost || !refused && !slices.ContainsFunc(h.Ran, is)
		return
	case !refused:
		e := h.Running[i]
		e.At = nowFn().UTC().Round(0)
		if failed {
			e.Calls = slices.Clone(e.Calls)
			for i := range e.Calls {
				e.Calls[i].Failed = true
			}
		}
		h.Ran = append(slices.Clone(h.Ran), e)
	}
	h.Running = slices.Delete(slices.Clone(h.Running), i, i+1)
	h.trim()
}

// MarkFailedCalls marks the calls that ran and failed, where the outcome was
// not known when they finished, and reports whether it changed any.
func MarkFailedCalls(s *State, toolUseIDs []string) bool {
	failed := make(map[string]bool, len(toolUseIDs))
	for _, id := range toolUseIDs {
		if id != "" {
			failed[pastKey(id)] = true
		}
	}
	changed := false
	ran := slices.Clone(s.Calls.Ran)
	for i, e := range ran {
		if !failed[e.Key] || !slices.ContainsFunc(e.Calls, func(c PastCall) bool { return !c.Failed }) {
			continue
		}
		ran[i].Calls = slices.Clone(e.Calls)
		for j := range ran[i].Calls {
			ran[i].Calls[j].Failed = true
		}
		changed = true
	}
	if changed {
		s.Calls.Ran = ran
	}
	return changed
}

func (h *CallHistory) trim() {
	if n := len(h.Running) - maxRunningCalls; n > 0 {
		h.Running, h.Lost = h.Running[n:], true
	}
	calls, size, first := 0, 0, len(h.Ran)
	for first > 0 {
		for _, c := range h.Ran[first-1].Calls {
			calls++
			size += len(c.Tool) + len(c.Target)
		}
		// One place is for the mark that calls are lost.
		if calls >= MaxPastCalls || size > maxPastBytes {
			break
		}
		first--
	}
	if first > 0 {
		h.Ran, h.Lost = h.Ran[first:], true
	}
}

// expire removes what is older than a day, as expireActions does.
func (h *CallHistory) expire() {
	if len(h.Ran) == 0 && len(h.Running) == 0 {
		return
	}
	now := nowFn()
	kept := func(entries []pastEntry) []pastEntry {
		return slices.DeleteFunc(slices.Clone(entries), func(e pastEntry) bool {
			gone := now.Sub(e.At) >= actionLifetime || e.At.Sub(now) > actionClockSkew
			h.Lost = h.Lost || gone
			return gone
		})
	}
	h.Ran, h.Running = kept(h.Ran), kept(h.Running)
}

// end removes the calls with the session. A session that is resumed knows
// that it had some.
func (h *CallHistory) end() {
	if h.Recording() {
		*h = CallHistory{Since: h.Since, Lost: true}
	}
}
