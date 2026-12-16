package hookflow

import (
	"encoding/json"
	"errors"
	"log"
	"path/filepath"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/multiplayer"
)

// Personal Multiplayer in the hooks (internal/multiplayer,
// docs/architecture.md). Every hook of a governed
// session keeps its registry record current; SessionStart and a prompt tell
// the agent about the developer's other live sessions in the same
// repository, and an edit is warned about when another live session edited
// the same file recently. It only ever adds context to the hook's one
// answer line, through WithContextNote: it never blocks, never asks, and a
// failure is logged and read as "no peers".

// MultiplayerEvent is one hook as personal Multiplayer reads it.
type MultiplayerEvent struct {
	// Scope is the session (LiveGoalScope); a zero scope turns it off.
	Scope constraints.Scope
	// Main is set for the developer's own agent, not a subagent: only it is
	// told about peers at start and on a prompt. A subagent's edits still
	// count and are still warned about.
	Main  bool
	Tool  string
	Input json.RawMessage
	Cwd   string
	// Failed is a PostToolUse for a call that did not run or failed.
	Failed bool
	// NoContext is a hook whose answer the agent never reads (Muse's
	// PostToolUse runs async): no room message is taken from the inbox, so
	// none is marked told and lost; they wait for a hook that is read.
	NoContext bool
}

// multiplayerStoreFn opens the registry; tests replace it.
var multiplayerStoreFn = func() *multiplayer.Store {
	if !devconfig.ResolveMultiplayer() {
		return nil
	}
	home, err := devconfig.Home()
	if err != nil {
		return nil
	}
	return multiplayer.Open(home)
}

func multiplayerGuard(logger *log.Logger, what string) {
	if r := recover(); r != nil {
		logger.Printf("multiplayer: %s: recovered: %v", what, r)
	}
}

// MultiplayerNote updates the session's registry record for hook and
// returns the context the agent is given, or "".
func MultiplayerNote(logger *log.Logger, hook string, ev MultiplayerEvent) (note string) {
	defer multiplayerGuard(logger, hook)
	if ev.Scope.SessionID == "" {
		return ""
	}
	s := multiplayerStoreFn()
	if s == nil {
		return ""
	}
	switch hook {
	case "SessionStart", "UserPromptSubmit":
		rec, err := s.Touch(ev.Scope)
		if err != nil {
			logger.Printf("multiplayer: record: %v", err)
			return ""
		}
		if hook == "SessionStart" {
			s.GC(rec.Key())
		}
		if !ev.Main {
			return ""
		}
		inbox := roomInboxNote(s, rec)
		note, fp := multiplayer.PeerNote(rec, s.Peers(rec), sessionIntent, constraints.Quoted, s.Clock())
		if tn, tfp := multiplayer.TeamNote(teammates(s, rec), constraints.Quoted, s.Clock()); tn != "" {
			note, fp = JoinNotes(note, tn), fp+"+"+tfp
		}
		// A start always tells; a prompt tells only what changed (room
		// messages are told once each, whenever they arrive).
		if hook == "UserPromptSubmit" && fp == rec.ToldPeers {
			return inbox
		}
		note = JoinNotes(note, inbox)
		if fp != rec.ToldPeers {
			rec.ToldPeers = fp
			if err := s.Save(rec); err != nil {
				logger.Printf("multiplayer: record: %v", err)
			}
		}
		return note
	case "PostToolUse":
		if ev.Failed {
			return ""
		}
		paths := editedPaths(ev.Tool, ev.Input, ev.Cwd, ev.Scope.Checkout)
		if len(paths) == 0 {
			if !ev.Main || ev.NoContext {
				return ""
			}
			rec, err := s.Load(ev.Scope.Key())
			if err != nil {
				return ""
			}
			return roomInboxNote(s, rec)
		}
		rec, err := s.Touch(ev.Scope)
		if err != nil {
			logger.Printf("multiplayer: record: %v", err)
			return ""
		}
		edits, err := s.AddEdits(ev.Scope, paths)
		if err != nil {
			logger.Printf("multiplayer: edits: %v", err)
			return ""
		}
		overlaps := s.Overlaps(rec, edits)
		// Muse ignores post-tool output. Deliver merge advice on the next readable hook.
		if ev.NoContext && ev.Main {
			for _, o := range overlaps {
				if !o.SharedFile && o.Peer.Scope.Checkout != rec.Scope.Checkout {
					if err := s.Notice(o.Peer.Record, rec.Key(), "Separate worktree, possible merge conflict on "+o.Path+". Review both changes before merging."); err != nil {
						logger.Printf("multiplayer: merge notice: %v", err)
					}
				}
			}
		}
		note := JoinNotes(multiplayer.OverlapNote(rec, overlaps, sessionIntent, constraints.Quoted, s.Clock()),
			multiplayer.TeamOverlapNote(multiplayer.TeamOverlaps(teammates(s, rec), edits), constraints.Quoted))
		if ev.Main && !ev.NoContext {
			note = JoinNotes(note, roomInboxNote(s, rec))
		}
		return note
	}
	return ""
}

// MultiplayerEnd marks the session ended in the registry.
func MultiplayerEnd(logger *log.Logger, ev MultiplayerEvent) {
	defer multiplayerGuard(logger, "end")
	if ev.Scope.SessionID == "" {
		return
	}
	if s := multiplayerStoreFn(); s != nil {
		if err := s.End(ev.Scope); err != nil {
			logger.Printf("multiplayer: end: %v", err)
		}
	}
}

// teammates are the teammates' sessions in rec's repository, from the
// list the resource lane last fetched (team presence); none when
// team presence is off, the repository has no origin, or the list is stale.
// A hook never waits on the network.
func teammates(s *multiplayer.Store, rec multiplayer.Record) []multiplayer.Teammate {
	if rec.Remote == "" || !devconfig.ResolveTeamPresence() {
		return nil
	}
	c, err := s.Team(rec.Remote)
	if err != nil {
		return nil
	}
	return c.Teammates
}

// SessionIntent is sessionIntent for the resource lane's team sync.
func SessionIntent(scope constraints.Scope) multiplayer.Intent { return sessionIntent(scope) }

// sessionIntent reads a session's goal, standing restrictions and claimed
// areas from its goal memory. With local goal memory off there is none.
func sessionIntent(scope constraints.Scope) multiplayer.Intent {
	if !localConstraintsOn() {
		return multiplayer.Intent{}
	}
	st, err := constraints.Load(scope)
	if err != nil {
		return multiplayer.Intent{}
	}
	return IntentOf(st)
}

// IntentOf is a goal memory state as Multiplayer shows it.
func IntentOf(st constraints.State) multiplayer.Intent {
	var in multiplayer.Intent
	g := st.EffectiveGoal()
	if g.Status != constraints.GoalReleased {
		in.Goal = g.Text
		in.Areas = g.CheckoutAreaPaths
		if len(in.Areas) == 0 {
			for _, a := range g.AreaPaths {
				if rel, err := filepath.Rel(constraints.ScopeOf(st).Checkout, a); err == nil && filepath.IsLocal(rel) {
					in.Areas = append(in.Areas, filepath.ToSlash(rel))
				}
			}
		}
	}
	for _, c := range st.AllConstraints() {
		if !c.Released {
			in.Restrictions = append(in.Restrictions, c.Text)
		}
	}
	// Only the open items: a finished one no longer says where the session works.
	for _, t := range st.AgentPlan {
		if !slices.Contains(st.AgentPlanDone, t) {
			in.Todo = append(in.Todo, t)
		}
	}
	return in
}

var errNoRead = errors.New("multiplayer reads no file contents")

// editedPaths are the absolute files a tool call changed, as the rule
// checks read the call (constraints.Normalise), without reading any file.
func editedPaths(tool string, input json.RawMessage, cwd, checkout string) []string {
	if tool == "" || len(input) == 0 {
		return nil
	}
	var out []string
	for _, c := range constraints.Normalise(tool, input, cwd, func(string) ([]byte, error) { return nil, errNoRead }) {
		// Retain a local spelling through a symlinked directory. Resolving
		// it first could discard a shared target outside this checkout.
		p := c.Path
		if rel, err := filepath.Rel(checkout, p); err != nil || !filepath.IsLocal(rel) {
			p = c.CanonicalPath
		}
		if p != "" && filepath.IsAbs(p) {
			out = append(out, p)
		}
	}
	return out
}
