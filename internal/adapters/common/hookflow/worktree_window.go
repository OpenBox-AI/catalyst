package hookflow

import (
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

const memberLifetime = 10 * time.Minute

type windowEvent struct {
	GoalRevision                                            *int
	Provider, Invocation, Turn                              string
	RewriteFingerprint                                      string
	Kind, Member, ID, Session, Agent, ToolKind, Fingerprint string
	DeclaredPaths                                           []string
	At                                                      time.Time
	Rewritten, Background                                   bool
}

type windowMember struct {
	Turn                                           string `json:",omitempty"`
	GoalRevision                                   *int   `json:",omitempty"`
	Provider                                       string `json:",omitempty"`
	Invocation                                     string `json:",omitempty"`
	RewriteFingerprint                             string `json:",omitempty"`
	Key, ID, Session, Agent, ToolKind, Fingerprint string
	DeclaredPaths                                  []string `json:",omitempty"`
	At                                             time.Time
	Done, Rewritten                                bool
}

type window struct {
	Capture, AllowJoin                  bool
	ID, Checkout                        string
	Members                             []windowMember
	Overlapping                         []windowMember `json:",omitempty"`
	Opened                              time.Time
	ScanDone, BaselineUncertain, Closed bool
	Gaps                                []string          `json:",omitempty"`
	Before                              *worktreeSnapshot `json:",omitempty"`
	GoalRevision                        int
}

func (w *window) gap(code string) {
	if !slices.Contains(w.Gaps, code) {
		w.Gaps = append(w.Gaps, code)
	}
}

func (w *window) single() bool {
	return len(w.Members) == 1 && !w.BaselineUncertain && !slices.Contains(w.Gaps, "background_member")
}

func (w *window) member(key string) *windowMember {
	for i := range w.Members {
		if w.Members[i].Key == key {
			return &w.Members[i]
		}
	}
	return nil
}

// apply returns true only on the transition that closes the window.
func (w *window) apply(ev windowEvent) bool {
	if w.Closed {
		return false
	}
	switch ev.Kind {
	case "begin":
		if ev.ToolKind == check.KindFile || len(w.Members) == 0 && ev.ToolKind != check.KindShell && !w.AllowJoin || w.member(ev.Member) != nil {
			return false
		}
		if len(w.Members) >= maxWorktreeCalls {
			w.Closed = true
			return true
		}
		if len(w.Members) == 0 {
			w.Opened = ev.At
		} else if !w.ScanDone {
			w.BaselineUncertain = true
			w.gap("baseline_uncertain")
		}
		w.Members = append(w.Members, windowMember{GoalRevision: ev.GoalRevision, Provider: ev.Provider, Invocation: ev.Invocation, Turn: ev.Turn, Key: ev.Member, ID: ev.ID, Session: ev.Session, Agent: ev.Agent, ToolKind: ev.ToolKind, Fingerprint: ev.Fingerprint, RewriteFingerprint: ev.RewriteFingerprint, DeclaredPaths: ev.DeclaredPaths, At: ev.At, Rewritten: ev.Rewritten})
		return false
	case "scan_done":
		w.ScanDone = true
		return false
	case "finish":
		m := w.member(ev.Member)
		if m == nil || m.Done {
			return false
		}
		m.Done = true
		if ev.Background {
			w.gap("background_member")
		}
	case "turn_end", "native_turn_end", "agent_end", "expire":
		for i := range w.Members {
			m := &w.Members[i]
			if m.Done {
				continue
			}
			if ev.Kind == "expire" && m.Session != ev.Session && ev.At.Sub(m.At) >= memberLifetime || ev.endsMember(*m) {
				m.Done = true
				w.gap("missing_completion")
			}
		}
	default:
		return false
	}
	w.Closed = len(w.Members) > 0 && !slices.ContainsFunc(w.Members, func(m windowMember) bool { return !m.Done })
	return w.Closed
}

// WindowEffect describes the checkout comparison shared by all its members.
type WindowEffect struct {
	ID, Checkout  string
	Members       []string
	nativeMembers []windowMember
	// OtherRunning identifies members from previous windows that were still
	// active when this bounded window opened.
	OtherRunning []string
	Single       bool
	Paths        []constraints.FileChange
	DeclaredBy   map[string]string
	Gaps         []string
}

// endsMember is shared by active, carried and background members. Session
// termination covers every owner. A turn end covers only its native owner.
func (ev windowEvent) endsMember(m windowMember) bool {
	if m.Session != ev.Session {
		return false
	}
	switch ev.Kind {
	case "native_turn_end":
		return m.Agent == ev.Agent && m.Turn == ev.Turn
	case "agent_end":
		return ev.Agent != "" && m.Agent == ev.Agent && (ev.Turn == "" || m.Turn == "" || m.Turn == ev.Turn)
	case "turn_end":
		return true
	default:
		return false
	}
}
