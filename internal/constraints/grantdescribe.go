package constraints

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// How each lasting record reads in a consent window, and the one change a
// drift confirmation may take without a new confirmation. A describer reads
// only the record's signed fields (approvalsig.Describer): the window that
// signs a record shows what the record itself grants, whatever the program
// asking said about it.

// maxShownText bounds a free-text value (a reason, a label) in a
// description, in runes; what a record matches on is never cut.
const maxShownText = 160

func (g grantSession) shown() string {
	return fmt.Sprintf("session %s of %s in %s (%s)", approvalsig.Quote(g.Session, 0), approvalsig.Quote(g.Agent, 0),
		approvalsig.Quote(g.Checkout, 0), approvalsig.Quote(g.Provider, 0))
}

func describeLatch(body []byte) (string, error) {
	var f latchFields
	if err := approvalsig.DecodeBody(body, &f); err != nil {
		return "", err
	}
	return fmt.Sprintf("Exception: constraint %s, revision %d, stops blocking for the rest of %s\n  reason: %s",
		approvalsig.Quote(f.ConstraintUID, 0), f.Revision, f.Session.shown(), approvalsig.Quote(f.Reason, maxShownText)), nil
}

func describeSuppression(body []byte) (string, error) {
	var f suppressionFields
	if err := approvalsig.DecodeBody(body, &f); err != nil {
		return "", err
	}
	return fmt.Sprintf("Wrong finding: constraint %s, revision %d, check %s: the match %s in %s passes for the rest of %s\n  reason: %s",
		approvalsig.Quote(f.ConstraintUID, 0), f.Revision, approvalsig.Quote(f.CheckKind, 0), approvalsig.Quote(f.Fingerprint, 0),
		approvalsig.Quote(f.Path, 0), f.Session.shown(), approvalsig.Quote(f.Reason, maxShownText)), nil
}

func describeOverride(body []byte) (string, error) {
	var f overrideFields
	if err := approvalsig.DecodeBody(body, &f); err != nil {
		return "", err
	}
	return fmt.Sprintf("Exception for a call that could not be checked: constraint %s lets the call %s through for the rest of %s\n  reason: %s",
		approvalsig.Quote(f.ConstraintUID, 0), approvalsig.Quote(f.Attempt, 0), f.Session.shown(), approvalsig.Quote(f.Reason, maxShownText)), nil
}

func describeDrift(body []byte) (string, error) {
	var f driftFields
	if err := approvalsig.DecodeBody(body, &f); err != nil {
		return "", err
	}
	var b strings.Builder
	signal := "every drift signal of the action"
	if f.Kind != "" {
		signal = "the drift signal " + approvalsig.Quote(f.Kind, 0)
	}
	fmt.Fprintf(&b, "Drift %s: confirms %s (directory %s, action %s) for goal revision %d, segment %d, of %s",
		approvalsig.Quote(f.Scope, 0), signal, approvalsig.Quote(f.Dir, 0), approvalsig.Quote(f.ActionKey, 0),
		f.GoalRevision, f.Segment, f.Session.shown())
	if len(f.Signals) > 0 {
		b.WriteString("\n  signals:")
		for i, sg := range f.Signals {
			if i > 0 {
				b.WriteString(";")
			}
			fmt.Fprintf(&b, " %s", approvalsig.Quote(sg.Kind, 0))
			if sg.Path != "" {
				fmt.Fprintf(&b, " path %s", approvalsig.Quote(sg.Path, 0))
			}
			if sg.Dir != "" {
				fmt.Fprintf(&b, " directory %s", approvalsig.Quote(sg.Dir, 0))
			}
		}
	}
	if f.Unavailable {
		b.WriteString("\n  drift could not be checked for this call")
	}
	if f.Attempt != "" {
		fmt.Fprintf(&b, "\n  call: %s", approvalsig.Quote(f.Attempt, 0))
	}
	fmt.Fprintf(&b, "\n  label: %s; reason: %s", approvalsig.Quote(f.Label, maxShownText), approvalsig.Quote(f.Reason, maxShownText))
	return b.String(), nil
}

func describeAskAnswer(body []byte) (string, error) {
	var f askAnswerFields
	if err := approvalsig.DecodeBody(body, &f); err != nil {
		return "", err
	}
	return fmt.Sprintf("Answer %s to question %s (rule %s, revision %s): the agent may retry the %s check of %s (match %s, input %s) in %s",
		approvalsig.Quote(f.Answer, 0), approvalsig.Quote(f.ID, 0), approvalsig.Quote(f.RuleUID, 0), approvalsig.Quote(f.RuleRevisionUID, 0),
		approvalsig.Quote(f.Method, 0), approvalsig.Quote(f.Path, 0), approvalsig.Quote(f.Fingerprint, 0), approvalsig.Quote(f.InputDigest, 0),
		f.Session.shown()), nil
}

func describeCatalystBypass(body []byte) (string, error) {
	var f catalystBypassFields
	if err := approvalsig.DecodeBody(body, &f); err != nil {
		return "", err
	}
	return fmt.Sprintf("Allow once: Action %d: %s\n  may run one time, bypassing %s (%s), in %s (question %s)\n  action %s, evaluation %s, findings %s, goal revision %d; lapses at %s",
		f.Sequence, approvalsig.Quote(f.Subject, 0), approvalsig.Quote(f.Protection, 0), approvalsig.Quote(f.Bypass, maxShownText),
		f.Session.shown(), approvalsig.Quote(f.QuestionID, 0),
		approvalsig.Quote(f.Action, 0), approvalsig.Quote(f.Basis, 0), approvalsig.Quote(f.Findings, 0), f.GoalRevision,
		f.Expires.UTC().Format(time.RFC3339)), nil
}

// resealDrift is the one change a lasting drift confirmation takes without
// a new confirmation: its rebinding to a refined goal (rebindConfirmations)
// raises its goal revision and keeps every other field, the segment
// included.
func resealDrift(oldBody, newBody []byte) error {
	if err := approvalsig.SameExcept(oldBody, newBody, "goal_revision"); err != nil {
		return err
	}
	var o, n struct {
		GoalRevision *int `json:"goal_revision"`
	}
	if json.Unmarshal(oldBody, &o) != nil || json.Unmarshal(newBody, &n) != nil || o.GoalRevision == nil || n.GoalRevision == nil {
		return errors.New("goal_revision is missing")
	}
	if *n.GoalRevision <= *o.GoalRevision {
		return fmt.Errorf("goal_revision may only rise (%d to %d)", *o.GoalRevision, *n.GoalRevision)
	}
	return nil
}
