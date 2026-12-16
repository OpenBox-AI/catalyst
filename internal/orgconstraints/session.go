package orgconstraints

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

// Per-session org bookkeeping: the short handles a deny shows for Core's
// opaque finding IDs, the continuations an acknowledgement returned, and the
// ticket and first-change facts the sequence check reports. It is local
// bookkeeping only; Core holds every grant, and a lost file costs a fresh
// acknowledgement, never an unauthorized pass.

const (
	maxHandles       = 64
	maxContinuations = 16
)

// Handle is one finding a deny showed the developer.
type Handle struct {
	FindingID  string    `json:"finding_id"`
	DecisionID string    `json:"decision_id"`
	Label      string    `json:"label"`
	Result     string    `json:"result"`
	Path       string    `json:"path,omitempty"`
	Approver   string    `json:"approver"`
	Replies    []string  `json:"replies"`
	InputKey   string    `json:"input_key"`
	At         time.Time `json:"at"`
}

// Continuation is a single-use retry token for one action input.
type Continuation struct {
	Token     string    `json:"token"`
	InputKey  string    `json:"input_key"`
	ExpiresAt time.Time `json:"expires_at"`
}

// State is one session's org bookkeeping.
type State struct {
	Next          int               `json:"next"`
	Handles       map[string]Handle `json:"handles,omitempty"`
	Continuations []Continuation    `json:"continuations,omitempty"`
	TicketKey     string            `json:"ticket_key,omitempty"`
	TicketRead    bool              `json:"ticket_read,omitempty"`
	Mutations     int               `json:"mutations,omitempty"`
}

// Store is the per-session org state, kept by the session-state owner in
// its own directory so it never shares a file with local constraints.
type Store struct{ st sessionstate.Store }

// StoreFor returns the provider's org session store.
func StoreFor(provider string) (Store, error) {
	home, err := devconfig.Home()
	if err != nil {
		return Store{}, err
	}
	return Store{st: sessionstate.Store{Dir: filepath.Join(home, "org-sessions", provider)}}, nil
}

// NewStore is a store in an explicit directory (tests).
func NewStore(dir string) Store { return Store{st: sessionstate.Store{Dir: dir}} }

// Load returns the session's state (zero when none or unusable).
func (s Store) Load(scope sessionstate.Scope) State {
	raw, err := s.st.Load(scope)
	var st State
	if err != nil || raw == nil || json.Unmarshal(raw, &st) != nil {
		return State{}
	}
	return st
}

// Update applies fn to the session's state under its lock.
func (s Store) Update(ctx context.Context, scope sessionstate.Scope, fn func(*State) error) (State, error) {
	var out State
	_, err := s.st.Update(ctx, scope, func(cur json.RawMessage, _ string) (json.RawMessage, error) {
		var st State
		if cur != nil {
			_ = json.Unmarshal(cur, &st) // an unusable file restarts empty
		}
		before, _ := json.Marshal(st)
		if err := fn(&st); err != nil {
			return nil, err
		}
		out = st
		after, err := json.Marshal(st)
		if err != nil || string(after) == string(before) {
			return nil, err
		}
		return after, nil
	})
	return out, err
}

// RecordFindings gives each unresolved finding of a decision a handle
// (reusing one already shown) and returns them in the decision's order.
func (s Store) RecordFindings(ctx context.Context, scope sessionstate.Scope, d *client.ConstraintDecision, inputKey string, now time.Time) ([]string, State, error) {
	var names []string
	st, err := s.Update(ctx, scope, func(st *State) error {
		names = names[:0]
		if st.Handles == nil {
			st.Handles = map[string]Handle{}
		}
		byFinding := map[string]string{}
		for name, h := range st.Handles {
			byFinding[h.FindingID] = name
		}
		for _, f := range d.Unresolved {
			if name, ok := byFinding[f.FindingID]; ok {
				names = append(names, name)
				continue
			}
			st.Next++
			name := "O-" + strconv.Itoa(st.Next)
			st.Handles[name] = Handle{FindingID: f.FindingID, DecisionID: d.DecisionID, Label: f.Label, Result: f.Result,
				Path: f.Path, Approver: f.Approver, Replies: append([]string{}, f.Replies...), InputKey: inputKey, At: now}
			names = append(names, name)
		}
		pruneHandles(st)
		return nil
	})
	return names, st, err
}

func pruneHandles(st *State) {
	if len(st.Handles) <= maxHandles {
		return
	}
	type kv struct {
		name string
		at   time.Time
	}
	all := make([]kv, 0, len(st.Handles))
	for n, h := range st.Handles {
		all = append(all, kv{n, h.At})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	for _, e := range all[:len(all)-maxHandles] {
		delete(st.Handles, e.name)
	}
}

// AddContinuation stores a continuation for one action input.
func (s Store) AddContinuation(ctx context.Context, scope sessionstate.Scope, c Continuation, now time.Time) error {
	_, err := s.Update(ctx, scope, func(st *State) error {
		kept := st.Continuations[:0]
		for _, x := range st.Continuations {
			if x.InputKey != c.InputKey && now.Before(x.ExpiresAt) {
				kept = append(kept, x)
			}
		}
		st.Continuations = append(kept, c)
		if n := len(st.Continuations); n > maxContinuations {
			st.Continuations = st.Continuations[n-maxContinuations:]
		}
		return nil
	})
	return err
}

// ContinuationFor returns the live continuation for an action input, if
// any. It is not removed here: a retry that never reached Core keeps it.
func (s Store) ContinuationFor(scope sessionstate.Scope, inputKey string, now time.Time) string {
	for _, c := range s.Load(scope).Continuations {
		if c.InputKey == inputKey && now.Before(c.ExpiresAt) {
			return c.Token
		}
	}
	return ""
}

// ClearContinuation drops an input's continuation once Core decided the
// attempt that carried it (it is spent or no longer needed).
func (s Store) ClearContinuation(ctx context.Context, scope sessionstate.Scope, inputKey string) error {
	_, err := s.Update(ctx, scope, func(st *State) error {
		kept := st.Continuations[:0]
		for _, c := range st.Continuations {
			if c.InputKey != inputKey {
				kept = append(kept, c)
			}
		}
		st.Continuations = kept
		return nil
	})
	return err
}

// NoteMutation counts a change this session made (after its tool ran).
func (s Store) NoteMutation(ctx context.Context, scope sessionstate.Scope) error {
	_, err := s.Update(ctx, scope, func(st *State) error { st.Mutations++; return nil })
	return err
}

// NoteTicket records the ticket the session references and, separately,
// a successful completed read of it. A read is only ever recorded from a
// tool that ran and succeeded, never from an attempted or failed call.
func (s Store) NoteTicket(ctx context.Context, scope sessionstate.Scope, key string, read bool) error {
	key = strings.TrimSpace(key)
	if !ticketRe.MatchString(key) {
		return fmt.Errorf("not a ticket key: %q", key)
	}
	_, err := s.Update(ctx, scope, func(st *State) error {
		if st.TicketKey != key {
			st.TicketKey, st.TicketRead = key, false
		}
		if read {
			st.TicketRead = true
		}
		return nil
	})
	return err
}
