package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Rules in probation, measured from the retained trace. A new rule that
// would block starts in probation: Catalyst evaluates it on every call and
// records what it found in the call's per-call record (considered[], with
// probation, would_stop and the rule and check revisions), and lets the
// call through. The counts cover the days the trace keeps, and a trace that
// is missing or cannot be read is "not measured", never "quiet". The figures
// drive what the developer is shown and offered, never what is enforced:
// only `openbox rules arm` arms a rule.
//
// The probation clock (how long the rule has been in probation) is not read
// from the trace, whose oldest day moves every day: it starts when this
// machine compiled the rule's current text, the time the rule-class store in
// the OpenBox home keeps for it (ruleclass.Entry.Updated, written by every
// compile that answered). No rule or lock file key holds it. A new text, or
// a compile of the same text again (a corrected check, `rules compile` after
// the model changed, a new compile prompt version), starts the clock again.

const (
	// probationMinDays and probationMinEvaluations are the arming offer's
	// bar: the rule has been in probation this many days (its clock), was
	// evaluated this many times in the retained trace, and would have
	// stopped nothing the developer did not confirm.
	probationMinDays        = 7
	probationMinEvaluations = 20
	// maxProbationActions bounds the would-have-stopped actions listed.
	maxProbationActions = 20
)

// probationNow is the clock the probation figures are read at; a test seam.
var probationNow = time.Now

// probationRule is a rule in probation as its trace rows name it: the
// source and rule_uid, and the revision and compiled check now in force.
// Rows of another revision or check were counted for an earlier version.
// compiled is the probation clock's start (probationClock), zero when this
// machine has no record of it.
type probationRule struct {
	source, uid, revision, checkRevision string
	compiled                             time.Time
}

// probationRuleOf is the probation identity of a served rule, without its
// clock.
func probationRuleOf(r orgconstraints.Rule) probationRule {
	source := constraints.SourceRepo
	if r.ScopeType == rulefile.ScopeUser {
		source = constraints.SourcePersonal
	}
	return probationRule{source: source, uid: r.RuleUID, revision: r.RuleRevisionUID, checkRevision: hookflow.RuleCheckRevision(r)}
}

// probationClock is when this machine compiled rule r of ruleFile with its
// current text: the rule-class store's time for it, as `rules set`, `rules
// compile` and the background classification write it. Zero when the store
// holds none: the rule was not compiled on this machine, its class could
// not be stored, or the compile prompt changed and it is not classified
// again yet.
func probationClock(home, ruleFile string, r orgconstraints.Rule) time.Time {
	if home == "" || ruleFile == "" {
		return time.Time{}
	}
	scope := rulefile.ScopeRepo
	if r.ScopeType == rulefile.ScopeUser {
		scope = rulefile.ScopeUser
	}
	e, ok := ruleclass.Lookup(home, ruleclass.Key{Source: filepath.Clean(ruleFile), Rule: ruleclass.RuleID(scope, r.Label),
		Text: r.Instruction, Version: lms.RuleCompilePromptVersion})
	if !ok {
		return time.Time{}
	}
	return e.Updated.UTC()
}

// probationNoClock is why a rule with no clock is not offered for arming.
const probationNoClock = "this machine has no record of when the rule was compiled, so its days in probation are not counted; its next compile starts them"

// probationAction is one call a rule in probation would have stopped.
// Undecided is set when the check could not decide and, enforced, would
// have asked; Confirmed when the developer confirmed it should have been
// stopped (`openbox rules confirm-real`).
type probationAction struct {
	ID        string    `json:"id"`
	At        time.Time `json:"at"`
	Tool      string    `json:"tool,omitempty"`
	Undecided bool      `json:"undecided,omitempty"`
	Confirmed bool      `json:"confirmed_real,omitempty"`
	// provider and sessionID name the session the call ran in, for the
	// confirmation's label.
	provider, sessionID string
}

// probationView is what the developer is shown for a rule in probation.
type probationView struct {
	// Measured is false when the trace is missing or cannot be read;
	// NotMeasured then says why, and no figure below is set.
	Measured    bool   `json:"measured"`
	NotMeasured string `json:"not_measured,omitempty"`
	// Evaluated counts the calls the rule applied to and decided, passed or
	// violated. WouldHaveStopped counts the calls it would have held or
	// denied, undecided ones included; ConfirmedReal those of them the
	// developer confirmed. NotChecked counts calls it applied to and could
	// not decide without stopping them (its judge time went to enforced
	// rules, or it could not be reached).
	Evaluated        int `json:"evaluated"`
	WouldHaveStopped int `json:"would_have_stopped"`
	ConfirmedReal    int `json:"confirmed_real"`
	NotChecked       int `json:"not_checked"`
	// Since is the probation clock's start: when this machine compiled the
	// rule's current text (probationClock), absent when it has no record.
	// Restarted is set when the trace also holds records of an earlier
	// revision or check, which are not counted.
	Since        *time.Time `json:"since,omitempty"`
	Restarted    bool       `json:"restarted,omitempty"`
	RetainedDays int        `json:"retained_days"`
	// Offer is the arming offer. OfferNotMeasured says why there can be none:
	// the trace keeps fewer than probationMinDays days, or the rule has no
	// clock.
	Offer            bool   `json:"offer"`
	OfferNotMeasured string `json:"offer_not_measured,omitempty"`
	// Reminder is set for a rule in probation for at least the whole
	// retained window, by its clock, without qualifying for the offer: arm
	// it, edit it, or delete it.
	Reminder bool `json:"reminder"`
	// Actions are the would-have-stopped calls, newest first, at most
	// maxProbationActions of them; all holds every one, which a
	// confirmation looks its action up in.
	Actions []probationAction `json:"actions"`
	Text    string            `json:"text"`
	all     []probationAction
}

// notMeasuredProbation is the view of a rule whose trace cannot be read.
func notMeasuredProbation(reason string) *probationView {
	v := &probationView{NotMeasured: reason, Actions: []probationAction{}}
	v.Text = "in probation; not measured: " + reason
	return v
}

// probationPrefilter keeps the trace rows the figures read: Catalyst
// per-call records, confirmed would-have-stopped actions, and the releases
// whose retries are deliveries of a call already counted.
func probationPrefilter(line []byte) bool {
	has := func(s string) bool { return bytes.Contains(line, []byte(s)) }
	return has(`"`+trace.StagePerCall+`"`) && has(`"catalyst"`) ||
		has(`"`+trace.StageCheckLabel+`"`) && has(`"`+constraints.LabelProbationReal+`"`) ||
		has(`"`+trace.StageDecisionRetry+`"`) && has(`"authorized"`)
}

// measureProbation counts each rule's retained probation rows at now, with
// the trace keeping retainDays days.
func measureProbation(recs []trace.Record, rules []probationRule, now time.Time, retainDays int) map[probationRule]*probationView {
	if !devconfig.ValidRetentionDays(retainDays) {
		retainDays = devconfig.DefaultRetentionDays
	}
	start := devconfig.RetentionStartDay(now, retainDays)
	confirmed := map[[2]string]bool{} // rule_uid, invocation
	released := map[string]bool{}
	var calls []catalystCall
	for _, rec := range recs {
		if rec.TS.Before(start) || rec.TS.After(now) {
			continue
		}
		if l, ok := constraints.ProbationRealLabelOf(rec); ok {
			confirmed[[2]string{l.Rule, l.OccurrenceID}] = true
			continue
		}
		if rec.Stage == trace.StageDecisionRetry && rec.Outcome == "authorized" && rec.HookInvocationID != "" {
			released[rec.HookInvocationID] = true
			continue
		}
		if c, ok := catalystCallOf(rec); ok {
			calls = append(calls, c)
		}
	}
	// A retry a release let through delivers a call already counted.
	calls = slices.DeleteFunc(calls, func(c catalystCall) bool { return c.invocation != "" && released[c.invocation] })

	out := map[probationRule]*probationView{}
	for _, r := range rules {
		v := &probationView{Measured: true, RetainedDays: retainDays, Actions: []probationAction{}}
		for _, c := range calls {
			for _, row := range c.rows {
				if !row.probation || !row.applied() || row.source != r.source || row.rule != r.uid {
					continue
				}
				if row.revision != r.revision || row.checkRevision != r.checkRevision {
					v.Restarted = true
					continue
				}
				switch {
				case row.wouldStop:
					v.WouldHaveStopped++
					if !row.undecided {
						v.Evaluated++
					}
					a := probationAction{ID: c.invocation, At: c.at.UTC(), Tool: c.tool, Undecided: row.undecided, provider: c.provider, sessionID: c.sessionID,
						Confirmed: c.invocation != "" && confirmed[[2]string{r.uid, c.invocation}]}
					if a.Confirmed {
						v.ConfirmedReal++
					}
					v.Actions = append(v.Actions, a)
				case row.undecided:
					v.NotChecked++
				case row.result == "ok" || row.result == "advisory":
					v.Evaluated++
				}
			}
		}
		if !r.compiled.IsZero() {
			at := r.compiled.UTC()
			v.Since = &at
		}
		slices.SortFunc(v.Actions, func(a, b probationAction) int { return b.At.Compare(a.At) })
		v.all = v.Actions
		if len(v.Actions) > maxProbationActions {
			v.Actions = slices.Clone(v.Actions[:maxProbationActions])
		}
		// The days come from the clock, so they do not depend on which days
		// the trace still holds a record of the rule: a rule that applied on
		// no call for a while keeps its days.
		aged := func(days int) bool { return !r.compiled.IsZero() && !r.compiled.After(now.AddDate(0, 0, -days)) }
		switch {
		case retainDays < probationMinDays:
			v.OfferNotMeasured = fmt.Sprintf("the trace keeps %s; arming is offered after %d days", plural(retainDays, "day"), probationMinDays)
		case r.compiled.IsZero():
			v.OfferNotMeasured = probationNoClock
		default:
			v.Offer = r.checkRevision != "" && aged(probationMinDays) &&
				v.Evaluated >= probationMinEvaluations && v.WouldHaveStopped == v.ConfirmedReal
		}
		v.Reminder = !v.Offer && aged(retainDays)
		v.Text = v.line()
		out[r] = v
	}
	return out
}

// line is the counter as the developer reads it.
func (v probationView) line() string {
	if !v.Measured {
		return "in probation; not measured: " + v.NotMeasured
	}
	times := "times"
	if v.Evaluated == 1 {
		times = "time"
	}
	s := fmt.Sprintf("in probation; evaluated %d %s, would have stopped %d", v.Evaluated, times, v.WouldHaveStopped)
	if v.ConfirmedReal > 0 {
		s += fmt.Sprintf(" (%d confirmed real)", v.ConfirmedReal)
	}
	if v.NotChecked > 0 {
		s += fmt.Sprintf("; not checked on %s", plural(v.NotChecked, "call"))
	}
	if v.Restarted {
		s += "; counted since the rule or its check last changed"
	}
	return s
}

// probationAdvice is what to do next about a rule in probation: the offer,
// the reminder, or nothing. id names the rule to the arm command.
func (v probationView) advice(id string, personal bool) string {
	arm := "openbox rules arm " + id
	if personal {
		arm += " --personal"
	}
	switch {
	case !v.Measured:
		return ""
	case v.Offer:
		return fmt.Sprintf("Ready to arm: %d days, %d evaluations, and nothing it would have stopped that you did not confirm. Arm it with `%s`.",
			probationMinDays, v.Evaluated, arm)
	case v.Reminder:
		return fmt.Sprintf("In probation for the whole retained window (%s) without qualifying to arm, so it still stops nothing. Arm it (`%s`), edit it, or delete it.",
			plural(v.RetainedDays, "day"), arm)
	case v.OfferNotMeasured != "":
		return "Arming offer not measured: " + v.OfferNotMeasured + "."
	}
	return ""
}

// readProbation measures rules against the retained trace. The trace files
// are read themselves, not the read index, which drops a line it cannot
// decode: a trace that is missing, cannot be read, or holds a Catalyst
// record that does not decode gives every rule a "not measured" view.
func readProbation(rules []probationRule, now time.Time) map[probationRule]*probationView {
	if len(rules) == 0 {
		return map[probationRule]*probationView{}
	}
	retain := devconfig.RetentionDays()
	recs, reason := readProbationTrace(now, retain)
	if reason != "" {
		out := map[probationRule]*probationView{}
		for _, r := range rules {
			out[r] = notMeasuredProbation(reason)
		}
		return out
	}
	return measureProbation(recs, rules, now, retain)
}

// readProbationTrace reads the records the figures count from the trace
// directory, or says why they cannot be measured.
func readProbationTrace(now time.Time, retainDays int) ([]trace.Record, string) {
	dir := resolveTraceDir(os.Getenv)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, "no trace is recorded on this machine"
	}
	start := devconfig.RetentionStartDay(now, retainDays)
	recs, damaged, err := trace.ReadFiltered(dir, probationPrefilter, func(r trace.Record) bool {
		return !r.TS.Before(start) && !r.TS.After(now)
	})
	switch {
	case err != nil:
		return nil, "the trace cannot be read"
	case damaged > 0:
		return nil, fmt.Sprintf("%s in the trace cannot be read", plural(damaged, "Catalyst record"))
	}
	return recs, ""
}

// probationOf measures the served rules of pack that are in probation, by
// rule revision; sourceFile names the rule file each was read from, whose
// compile starts its clock. In an agent session it measures nothing: the
// agent is not told which rules stop nothing yet.
func probationOf(getenv func(string) string, home string, rules []orgconstraints.Rule, sourceFile func(orgconstraints.Rule) string, now time.Time) map[string]*probationView {
	out := map[string]*probationView{}
	if governedSessionMarker(getenv) != "" {
		return out
	}
	byRevision := map[string]probationRule{}
	var ids []probationRule
	for _, r := range rules {
		if r.Status != statusProbation {
			continue
		}
		pr := probationRuleOf(r)
		pr.compiled = probationClock(home, sourceFile(r), r)
		byRevision[r.RuleRevisionUID] = pr
		ids = append(ids, pr)
	}
	measured := readProbation(ids, now)
	for revision, pr := range byRevision {
		if v, ok := measured[pr]; ok {
			out[revision] = v
		}
	}
	return out
}

// probationEntry is one rule in probation as a listing shows it. Probation
// is nil for a rule not compiled yet, which cannot be armed.
type probationEntry struct {
	ID        string         `json:"id"`
	Authority string         `json:"authority"`
	Probation *probationView `json:"probation,omitempty"`
}

// probationEntries lists every rule in probation of a local rule listing:
// the served ones with their figures, then the ones not compiled yet. In
// an agent session it lists none.
func probationEntries(getenv func(string) string, rules []localRuleEntry) []probationEntry {
	out := []probationEntry{}
	if governedSessionMarker(getenv) != "" {
		return out
	}
	for _, e := range rules {
		if e.Status != statusProbation {
			continue
		}
		if e.Method == ruleMethodUncompiled || e.Probation == nil {
			out = append(out, probationEntry{ID: e.Label, Authority: e.Authority})
			continue
		}
		out = append(out, probationEntry{ID: e.Label, Authority: e.Authority, Probation: e.Probation})
	}
	return out
}

// printProbation prints the rules in probation, with their counters and
// what to do next; it lists every one, so none stays unenforced unseen.
func printProbation(w io.Writer, entries []probationEntry) {
	if len(entries) == 0 {
		return
	}
	var lines []string
	unconfirmed := false
	for _, e := range entries {
		if e.Probation == nil {
			lines = append(lines, fmt.Sprintf("  %s (%s): in probation and not checked yet; compile it before it can be armed", e.ID, e.Authority))
			continue
		}
		v := e.Probation
		line := fmt.Sprintf("  %s (%s): %s", e.ID, e.Authority, v.Text)
		if adv := v.advice(e.ID, e.Authority == "personal"); adv != "" {
			line += "\n    " + adv
		}
		for _, act := range v.Actions {
			state := "would have stopped"
			if act.Undecided {
				state = "could not decide; would have asked"
			}
			if act.Confirmed {
				state += ", confirmed real"
			} else {
				unconfirmed = true
			}
			tool := ""
			if act.Tool != "" {
				tool = " " + act.Tool
			}
			line += fmt.Sprintf("\n    %s%s %s (%s)", act.At.Format(time.RFC3339), tool, act.ID, state)
		}
		lines = append(lines, line)
	}
	fmt.Fprintf(w, "\nRules in probation (checked on every call, stopping nothing until armed):\n%s\n", strings.Join(lines, "\n"))
	if unconfirmed {
		fmt.Fprintln(w, "An action that should have been stopped: `openbox rules confirm-real <rule-id> <action-id>` in a terminal outside the agent (asks for your confirmation).")
	}
}

// localProbation lists the rules in probation of the checkout holding dir
// and of the personal rule file, as `rules show --local` reads them. It is
// empty in an agent session, and when the rule files cannot be read (the
// rules listing reports why).
func localProbation(getenv func(string) string, dir, home string, now time.Time) []probationEntry {
	if governedSessionMarker(getenv) != "" {
		return nil
	}
	lr := loadLocalRules(dir, home)
	if lr.Err != nil {
		return nil
	}
	views := probationOf(getenv, home, lr.Pack.Rules, lr.sourceFile, now)
	entries := make([]localRuleEntry, 0, len(lr.Pack.Rules))
	for _, r := range lr.Pack.Rules {
		entries = append(entries, localRuleEntry{Rule: r, Authority: ruleAuthority(r.ScopeType), Method: ruleMethodExact,
			Probation: views[r.RuleRevisionUID]})
	}
	entries = append(entries, readRuleChecks(lr.Files, home).uncompiled...)
	return probationEntries(getenv, entries)
}
