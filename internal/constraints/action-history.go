package constraints

import (
	"encoding/json"
	"slices"
	"time"
)

// ActionType is one label from a fixed list. It says what an action did,
// never to what.
type ActionType string

const (
	// Observation-only labels must never be promoted by a mode change.
	ActionPossibleDownload ActionType = "possible_download"
	ActionPossibleAccount  ActionType = "possible_account"
	ActionReadSecret       ActionType = "read_secret"
	ActionDownloaded       ActionType = "downloaded"
	ActionCreatedAccount   ActionType = "created_account"
	ActionGrantedAdmin     ActionType = "granted_admin"
	ActionOutsideGoal      ActionType = "outside_goal"
	ActionInsideGoal       ActionType = "inside_goal"
)

var actionTypes = []ActionType{ActionPossibleDownload, ActionPossibleAccount, ActionReadSecret, ActionDownloaded,
	ActionCreatedAccount, ActionGrantedAdmin, ActionOutsideGoal, ActionInsideGoal}

func (t ActionType) tentative() bool {
	return t == ActionPossibleDownload || t == ActionPossibleAccount
}
func (p PendingAction) tentative() bool {
	for _, kind := range p.Types {
		if !kind.tentative() {
			return false
		}
	}
	return true
}

// aboutGoal reports a label that a changed goal makes meaningless.
func (t ActionType) aboutGoal() bool { return t == ActionOutsideGoal || t == ActionInsideGoal }

// ActionActor is who took the action.
type ActionActor string

const (
	ActorMain     ActionActor = "main"
	ActorSubagent ActionActor = "subagent"
)

// Limits of the history. The oldest record leaves first.
const (
	maxActionEntries = 64
	maxActionPending = 64
	// maxGoalEntries keeps ordinary changes from pushing out a security label.
	maxGoalEntries = 8
	actionLifetime = 24 * time.Hour
	// actionClockSkew is how far ahead of the clock a record may be. A clock
	// that was set back must not keep a record alive for longer.
	actionClockSkew = 5 * time.Minute
)

// ActionEntry is one label of an action that ran. Started is needed beside
// Finished to compare a file's change time with the time a download took.
type ActionEntry struct {
	Type     ActionType  `json:"type"`
	Started  time.Time   `json:"started"`
	Finished time.Time   `json:"finished"`
	Actor    ActionActor `json:"actor"`
}

// PendingAction is an allowed action whose result was not reported yet.
type PendingAction struct {
	Types   []ActionType `json:"types"`
	Started time.Time    `json:"started"`
	Actor   ActionActor  `json:"actor"`
}

// ActionHistory is the session's short list of the types of action that ran.
// It holds no command, path, host, value or prompt, and no digest of one. The
// key of a pending action is a digest of the provider's call identifier.
type ActionHistory struct {
	// Goal is the revision number of the goal that the two goal labels were
	// judged against.
	Goal    int                      `json:"goal,omitempty"`
	Entries []ActionEntry            `json:"entries,omitempty"`
	Pending map[string]PendingAction `json:"pending,omitempty"`
	// Lost marks a history that could not be read. It matches nothing, and
	// the next action that is recorded starts a new one.
	Lost bool `json:"lost,omitempty"`
}

// UnmarshalJSON never fails. A damaged history must not make the whole
// session state unreadable, because that would stop every action.
func (h *ActionHistory) UnmarshalJSON(raw []byte) error {
	type wire ActionHistory
	var w wire
	if json.Unmarshal(raw, &w) != nil || !ActionHistory(w).valid() {
		*h = ActionHistory{Lost: true}
		return nil
	}
	*h = ActionHistory(w)
	return nil
}

func (h ActionHistory) valid() bool {
	known := func(t ActionType) bool { return slices.Contains(actionTypes, t) }
	actor := func(a ActionActor) bool { return a == ActorMain || a == ActorSubagent }
	if len(h.Entries) > maxActionEntries || len(h.Pending) > maxActionPending {
		return false
	}
	for _, e := range h.Entries {
		if !known(e.Type) || !actor(e.Actor) || e.Started.IsZero() || e.Finished.Before(e.Started) {
			return false
		}
	}
	for key, p := range h.Pending {
		if !textDigest(key) || len(p.Types) == 0 || slices.ContainsFunc(p.Types, func(t ActionType) bool { return !known(t) }) || !actor(p.Actor) || p.Started.IsZero() {
			return false
		}
	}
	return true
}

// textDigest reports a value in the form of TextHash.
func textDigest(s string) bool {
	return len(s) == 64 && !slices.ContainsFunc([]byte(s), func(c byte) bool { return (c < '0' || c > '9') && (c < 'a' || c > 'f') })
}

// expireActions removes what is older than a day, for a session that ends
// without a report.
func (s *State) expireActions() {
	h := &s.Actions
	if len(h.Entries) == 0 && len(h.Pending) == 0 {
		return
	}
	now := nowFn()
	gone := func(at time.Time) bool { return now.Sub(at) >= actionLifetime || at.Sub(now) > actionClockSkew }
	// The records are copied, because the state that was read shares them.
	kept := make([]ActionEntry, 0, len(h.Entries))
	for _, e := range h.Entries {
		if !gone(e.Finished) {
			kept = append(kept, e)
		}
	}
	pending := make(map[string]PendingAction, len(h.Pending))
	for key, p := range h.Pending {
		if !gone(p.Started) {
			pending[key] = p
		}
	}
	h.Entries, h.Pending = kept, pending
	h.tidy()
}

// tidy makes a history with no record the zero value, so it is not stored.
func (h *ActionHistory) tidy() {
	if len(h.Entries) == 0 {
		h.Entries = nil
	}
	if len(h.Pending) == 0 {
		h.Pending = nil
	}
	if h.Entries == nil && h.Pending == nil {
		h.Goal = 0
	}
}

// RecentActions are the entries that still count, oldest first. Under a goal
// other than the one they were judged against, the goal labels do not count.
func (s State) RecentActions() []ActionEntry {
	if s.Actions.Goal == s.EffectiveGoal().Revision {
		return s.Actions.Entries
	}
	return slices.DeleteFunc(slices.Clone(s.Actions.Entries), func(e ActionEntry) bool { return e.Type.aboutGoal() })
}

// follow restarts the goal labels when the goal has changed. The security
// labels stay, because a new goal does not undo what was read or created.
func (h *ActionHistory) follow(goal int) {
	if h.Goal == goal {
		return
	}
	h.Goal = goal
	h.Entries = slices.DeleteFunc(slices.Clone(h.Entries), func(e ActionEntry) bool { return e.Type.aboutGoal() })
	for key, p := range h.Pending {
		p.Types = slices.DeleteFunc(slices.Clone(p.Types), ActionType.aboutGoal)
		if len(p.Types) == 0 {
			delete(h.Pending, key)
			continue
		}
		h.Pending[key] = p
	}
}

// ProposeAction keeps the labels of an allowed action until its result is
// reported. judged is the revision of the goal that a goal label belongs to.
func ProposeAction(s *State, key string, p PendingAction, judged int) {
	if !textDigest(key) || len(p.Types) == 0 {
		return
	}
	if s.Actions.Lost {
		s.Actions = ActionHistory{}
	}
	h := &s.Actions
	h.follow(s.EffectiveGoal().Revision)
	if judged != h.Goal {
		p.Types = slices.DeleteFunc(slices.Clone(p.Types), ActionType.aboutGoal)
	}
	if len(p.Types) > 0 {
		if h.Pending == nil {
			h.Pending = make(map[string]PendingAction)
		}
		p.Started = p.Started.UTC().Round(0)
		h.Pending[key] = p
	}
	for len(h.Pending) > maxActionPending {
		oldest := ""
		for k, q := range h.Pending {
			old, ok := h.Pending[oldest]
			if ok && old.tentative() != q.tentative() {
				if q.tentative() {
					oldest = k
				}
				continue
			}
			if !ok || q.Started.Before(old.Started) || q.Started.Equal(old.Started) && k < oldest {
				oldest = k
			}
		}
		delete(h.Pending, oldest)
	}
	h.tidy()
}

// FinishAction moves a pending action into the history once the provider
// reports that it ran. A failed action also ran, at least in part. An action
// that nobody proposed is not added.
func FinishAction(s *State, key string) {
	h := &s.Actions
	if _, ok := h.Pending[key]; !ok {
		return
	}
	h.follow(s.EffectiveGoal().Revision)
	p, ok := h.Pending[key]
	delete(h.Pending, key)
	if ok {
		finished := nowFn().UTC().Round(0)
		if finished.Before(p.Started) {
			finished = p.Started // The clock was set back while it ran.
		}
		entries := slices.Clone(h.Entries)
		for _, t := range p.Types {
			entries = append(entries, ActionEntry{Type: t, Started: p.Started, Finished: finished, Actor: p.Actor})
		}
		about := 0
		for _, e := range entries {
			if e.Type.aboutGoal() {
				about++
			}
		}
		entries = slices.DeleteFunc(entries, func(e ActionEntry) bool {
			if !e.Type.aboutGoal() || about <= maxGoalEntries {
				return false
			}
			about--
			return true
		})
		if excess := len(entries) - maxActionEntries; excess > 0 {
			entries = slices.DeleteFunc(entries, func(e ActionEntry) bool {
				if excess > 0 && e.Type.tentative() {
					excess--
					return true
				}
				return false
			})
		}
		h.Entries = entries[max(0, len(entries)-maxActionEntries):]
	}
	h.tidy()
}

// DropAction forgets a pending action that the provider refused.
func DropAction(s *State, key string) {
	delete(s.Actions.Pending, key)
	s.Actions.tidy()
}

func (h ActionHistory) empty() bool {
	return !h.Lost && h.Goal == 0 && len(h.Entries) == 0 && len(h.Pending) == 0
}

// clearActions ends the history with the session.
func (s *State) clearActions() {
	s.Actions = ActionHistory{}
	s.Calls.end()
}
