package check

import (
	"fmt"
	"testing"
)

// TestActTable walks every grade (and an empty one) through every mode,
// every on_unknown value (and none declared) and both postures. The expected
// action is written out per row, not recomputed.
func TestActTable(t *testing.T) {
	grades := []Grade{GradeProven, GradeInferred, GradeUnknown, ""}
	modes := []Action{ActNone, ActNote, ActAsk, ActBlock, ActRewrite}
	ons := []OnUnknown{OnUnknownFailClosed, OnUnknownPosture, OnUnknownAskOnce, ""}

	// unknown[mode][on_unknown/postureClosed] is what an unknown grade does.
	unknown := map[Action]map[string]Action{
		ActNone: {
			"fail_closed/true": ActNone, "fail_closed/false": ActNone,
			"posture/true": ActNone, "posture/false": ActNone,
			"ask_once/true": ActNone, "ask_once/false": ActNone,
			"/true": ActNone, "/false": ActNone,
		},
		ActNote: {
			"fail_closed/true": ActNote, "fail_closed/false": ActNote,
			"posture/true": ActNote, "posture/false": ActNote,
			"ask_once/true": ActNote, "ask_once/false": ActNote,
			"/true": ActNote, "/false": ActNote,
		},
		// A check that could not decide is a silent note unless it is
		// declared fail-closed (or its posture is closed).
		ActAsk: {
			"fail_closed/true": ActAsk, "fail_closed/false": ActAsk,
			"posture/true": ActAsk, "posture/false": ActNote,
			"ask_once/true": ActNote, "ask_once/false": ActNote,
			"/true": ActNote, "/false": ActNote,
		},
		ActBlock: {
			"fail_closed/true": ActBlock, "fail_closed/false": ActBlock,
			"posture/true": ActBlock, "posture/false": ActNote,
			"ask_once/true": ActNote, "ask_once/false": ActNote,
			"/true": ActNote, "/false": ActNote,
		},
		ActRewrite: {
			"fail_closed/true": ActNote, "fail_closed/false": ActNote,
			"posture/true": ActNote, "posture/false": ActNote,
			"ask_once/true": ActNote, "ask_once/false": ActNote,
			"/true": ActNote, "/false": ActNote,
		},
	}
	// graded[grade][mode] is what a proven, inferred or ungraded finding does,
	// whatever its on_unknown and posture.
	graded := map[Grade]map[Action]Action{
		GradeProven:   {ActNone: ActNone, ActNote: ActNote, ActAsk: ActAsk, ActBlock: ActBlock, ActRewrite: ActRewrite},
		GradeInferred: {ActNone: ActNone, ActNote: ActNote, ActAsk: ActNote, ActBlock: ActNote, ActRewrite: ActNote},
		"":            {ActNone: ActNone, ActNote: ActNote, ActAsk: ActNote, ActBlock: ActNote, ActRewrite: ActNote},
	}

	cases := 0
	for _, g := range grades {
		for _, mode := range modes {
			for _, on := range ons {
				for _, closed := range []bool{true, false} {
					var want Action
					if g == GradeUnknown {
						want = unknown[mode][fmt.Sprintf("%s/%t", on, closed)]
					} else {
						want = graded[g][mode]
					}
					if want == "" {
						t.Fatalf("no expectation for grade=%q mode=%q on=%q closed=%t", g, mode, on, closed)
					}
					if got := Act(mode, g, on, closed); got != want {
						t.Errorf("Act(%q, %q, %q, %t) = %q, want %q", mode, g, on, closed, got, want)
					}
					cases++
				}
			}
		}
	}
	if cases != 4*5*4*2 {
		t.Fatalf("walked %d cases, want %d", cases, 4*5*4*2)
	}
}

// TestActOutOfRange pins the two inputs no caller should pass: a mode Act
// does not know stays silent, and a grade it does not know is never proven.
func TestActOutOfRange(t *testing.T) {
	for _, mode := range []Action{"", "enforce", "monitor"} {
		if got := Act(mode, GradeProven, OnUnknownFailClosed, true); got != ActNone {
			t.Errorf("Act(%q, proven) = %q, want none", mode, got)
		}
	}
	if got := Act(ActBlock, Grade("bogus"), OnUnknownFailClosed, true); got != ActNote {
		t.Errorf("Act(block, bogus grade) = %q, want note", got)
	}
}
