package check

// Grade is how strong a finding's evidence is. The producer sets it where
// the finding is made; Act turns it into what the finding does.
type Grade string

const (
	// GradeProven is a finding recognised from a fact: a credential by its
	// format, a parsed command or path, an exact listing.
	GradeProven Grade = "proven"
	// GradeInferred is a finding guessed from a name, a keyword, entropy or a
	// text shape.
	GradeInferred Grade = "inferred"
	// GradeUnknown is a check that could not look: an over-size or unreadable
	// input, a failed fingerprint, an engine that did not answer.
	GradeUnknown Grade = "unknown"
)

// OnUnknown is what a check declares an unknown finding does.
type OnUnknown string

const (
	// OnUnknownFailClosed denies what could not be read: the invariants.
	OnUnknownFailClosed OnUnknown = "fail_closed"
	// OnUnknownPosture follows the rule's own fail-closed posture: deny when
	// it is closed, a silent note otherwise.
	OnUnknownPosture OnUnknown = "posture"
	// OnUnknownAskOnce is a silent note: what a check that declares nothing
	// gets. (The name is the catalogue's; nothing that could not decide asks.)
	OnUnknownAskOnce OnUnknown = "ask_once"
)

// Action is what a local finding does.
type Action string

const (
	ActNone    Action = "none"
	ActNote    Action = "note"
	ActAsk     Action = "ask"
	ActBlock   Action = "block"
	ActRewrite Action = "rewrite"
)

// actionRank orders the actions a mode caps: none < note < ask < block.
// Rewrite is its own action and has no rank.
var actionRank = map[Action]int{ActNone: 0, ActNote: 1, ActAsk: 2, ActBlock: 3}

// Act is the one choice of what a local finding does. mode is what the rule
// does on proven evidence (a safety check: none, note or block; an authored
// rule: ask or block; the redactor: rewrite):
//   - a rule in mode none stays silent, whatever the grade;
//   - a proven finding does what its mode says;
//   - an inferred finding, or one whose producer set no grade, notes at most:
//     it never blocks, asks or rewrites;
//   - an unknown finding blocks under fail_closed and under posture when
//     postureClosed; otherwise it is a silent note: a check that could not
//     decide never asks or interrupts, it is recorded with its reason. A
//     block is capped at mode, so a check that only notes still only notes.
//     A rewrite cannot be made of what was not read, so an unknown finding
//     on a rewrite notes.
//
// A mode Act does not know is treated as none.
func Act(mode Action, g Grade, on OnUnknown, postureClosed bool) Action {
	if _, ranked := actionRank[mode]; !ranked && mode != ActRewrite {
		return ActNone
	}
	if mode == ActNone {
		return ActNone
	}
	switch g {
	case GradeProven:
		return mode
	case GradeUnknown:
		if mode == ActRewrite {
			return ActNote
		}
		want := ActNote
		switch on {
		case OnUnknownFailClosed:
			want = ActBlock
		case OnUnknownPosture:
			if postureClosed {
				want = ActBlock
			}
		}
		if actionRank[want] > actionRank[mode] {
			return mode
		}
		return want
	}
	return ActNote
}
