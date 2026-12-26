// Package constraints stores rule follow-through in the existing session
// envelope. Mutating these records requires the caller's session Update lock.
package constraints

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	ObligationUnverified    = "unverified"
	ObligationSatisfied     = "satisfied"
	ObligationViolation     = "violation"
	ObligationNotApplicable = "not_applicable"

	maxObligations  = 128
	observationLife = 24 * time.Hour
)

// Only rule identifiers, hashes and fixed outcomes are retained. Rule text,
// commands, stdout and file contents aren't part of the ledger.
type Obligation struct {
	Proposal      string    `json:"proposal_digest,omitempty"`
	Trigger       string    `json:"trigger,omitempty"`
	Hint          string    `json:"-"`
	RequiredFile  bool      `json:"-"`
	Label         string    `json:"-"` // Resolved for the current local review only.
	Ref           string    `json:"ref"`
	RuleUID       string    `json:"rule_uid"`
	Revision      string    `json:"revision"`
	Source        string    `json:"source"`
	Mode          string    `json:"mode"`
	Owner         string    `json:"owner_digest"`
	Definition    string    `json:"definition_digest"`
	Work          string    `json:"work,omitempty"`
	Outcome       string    `json:"outcome"`
	Delivered     bool      `json:"delivered,omitempty"`
	Acknowledged  bool      `json:"acknowledged,omitempty"`
	SuiteObserved bool      `json:"suite_observed,omitempty"`
	Prerequisite  bool      `json:"prerequisite,omitempty"`
	CheckedAt     time.Time `json:"checked_at,omitzero"`
	measured      string    // Present only in memory for this measurement pass.
}

// HandoffDismissal records a closed request without changing rule evidence.
type HandoffDismissal struct {
	Binding string    `json:"binding"`
	At      time.Time `json:"at"`
}

// A retired violation stays bound to its original task and definition.
// It is never an input to a new handoff, exception or rule receipt.
type retiredViolation struct {
	Task string `json:"task"`
	Obligation
}

type FollowThroughState struct {
	Retired       []retiredViolation `json:"retired,omitempty"`
	Dismissals    []HandoffDismissal `json:"dismissals,omitempty"`
	Snapshot      string             `json:"snapshot,omitempty"`
	Task          string             `json:"task,omitempty"`
	Items         []Obligation       `json:"items,omitempty"`
	Overflow      bool               `json:"overflow,omitempty"`
	Generation    string             `json:"generation,omitempty"`
	PendingRepair string             `json:"pending_repair,omitempty"`
	Pending       string             `json:"pending,omitempty"`
	Grant         *HandoffException  `json:"grant,omitempty"`
}

func ledgerHash(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	} // callers supply only bounded JSON data types
	return TextHash(string(b))
}

func obligationTask(s State) string {
	return ledgerHash([]any{sessionOf(s), s.Drift.Segment})
}

func validDigest(d string) bool {
	if len(d) != 64 || d != strings.ToLower(d) {
		return false
	}
	_, err := hex.DecodeString(d)
	return err == nil
}

// ObligationRef is scoped to the task, rule owner, mode, version and exact
// rule definition. Rule text can change even in a file with a stale version.
func ObligationRef(s State, r ActiveRule, owner, mode string) string {
	if r.UID == "" || r.Probation() || !boundedRuleID(r.UID) || !boundedRuleID(r.RevisionUID) || !boundedRuleID(r.Source) || !boundedRuleID(mode) {
		return ""
	}
	return (Obligation{RuleUID: r.UID, Revision: r.RevisionUID, Source: r.Source, Owner: TextHash(owner), Definition: ledgerHash(r), Mode: mode}).boundRef(obligationTask(s))
}

func boundedRuleID(id string) bool {
	return len(id) <= 256 && !strings.ContainsAny(id, "\x00\n\r\t")
}

func (o Obligation) boundRef(task string) string {
	return "R-" + ledgerHash([]string{task, o.RuleUID, o.Revision, o.Source, o.Owner, o.Definition, o.Mode})[:32]
}

// A missed approval has historical timing only when the complete instruction
// says so. Examples, conditional prose and post-edit review duties do not
// qualify. This classification alone is never evidence of a missed approval.
const (
	approvalNoun     = "(?:explicit )?(?:(?:my|developer|human|user) )?(?:approval|permission)"
	editTarget       = "(?: files| any files| code| `[a-z0-9_./-]+`)?"
	editing          = "(?:editing" + editTarget + "|making (?:any )?(?:edits|changes))"
	approvalEditVerb = "(?:edit" + editTarget + "|make (?:any )?(?:edits|changes))"
)

var approvalBeforeEdit = regexp.MustCompile("^(?:(?:ask for|get|obtain|receive|require) " + approvalNoun + " before " + editing + "|(?:do not|never) " + approvalEditVerb + " (?:without|before (?:getting|obtaining|receiving)) " + approvalNoun + ")[.]?$")

// For judged file rules, Text may be a compiled criterion rather than the
// original instruction. Only classify it when the owner supplies the source.
func TrackObligation(s *State, r ActiveRule, owner, mode string, authoredText ...string) string {
	if r.Probation() {
		return ""
	}
	f := &s.FollowThrough
	task := obligationTask(*s)
	if f.Task != task {
		*f = FollowThroughState{Task: task, Generation: NewUID(), Retired: f.Retired, Dismissals: f.Dismissals}
	}
	ref := ObligationRef(*s, r, owner, mode)
	if ref == "" {
		f.Overflow = true
		return ""
	}
	text := r.Text
	if len(authoredText) == 1 {
		text = authoredText[0]
	} else if r.Method == MethodJudged && r.Source != SourceSession {
		text = ""
	}
	prerequisite := len(text) <= 512 && approvalBeforeEdit.MatchString(strings.ToLower(strings.Join(strings.Fields(text), " ")))
	item := Obligation{Label: r.Label, Ref: ref, RuleUID: r.UID, Revision: r.RevisionUID, Source: r.Source, Mode: mode, Owner: TextHash(owner), Definition: ledgerHash(r), Outcome: ObligationUnverified, Prerequisite: prerequisite}
	for i, o := range f.Items {
		if o.Ref == ref {
			f.Items[i].Label = r.Label
			if o.boundRef(task) != ref {
				f.Items[i] = item
			} else if prerequisite && !o.Prerequisite {
				f.Items[i].Prerequisite = true
				if o.Outcome != ObligationViolation {
					f.Items[i].Outcome = ObligationUnverified
					f.Items[i].measured = ""
					f.Items[i].CheckedAt = time.Time{}
				}
			}
			return ref
		}
		if o.RuleUID == r.UID && o.Source == r.Source && o.Owner == item.Owner {
			f.RetireViolation(o)
			f.Grant = nil
			f.Generation = NewUID()
			f.Items[i] = item
			return ref
		}
	}
	if len(f.Items) >= maxObligations {
		f.Overflow = true
		return ""
	}
	f.Items = append(f.Items, item)
	return ref
}

func obligation(s *State, ref string) *Obligation {
	f := &s.FollowThrough
	if ref == "" || f.Task != obligationTask(*s) {
		return nil
	}
	for i := range f.Items {
		o := &f.Items[i]
		if o.Ref == ref && o.Ref == o.boundRef(f.Task) {
			return o
		}
	}
	return nil
}

func DeliverObligation(s *State, ref string) bool {
	o := obligation(s, ref)
	if o == nil || o.Delivered {
		return false
	}
	o.Delivered = true
	return true
}

// Acknowledgment requires an explicit reference from the current session.
// It is valid even if native notice delivery could not be confirmed.
func AcknowledgeObligation(s *State, ref string) error {
	o := obligation(s, ref)
	if o == nil {
		return errors.New("unknown or stale rule reference for this task")
	}
	o.Acknowledged = true
	return nil
}

// ReviseObligationWork invalidates only the rule whose relevant inputs the
// observer has remeasured. A missed prerequisite cannot be repaired later.
func ReviseObligationWork(s *State, ref, work string) bool {
	o := obligation(s, ref)
	if o == nil || !validDigest(work) || o.Work == work {
		return false
	}
	if o.Prerequisite && o.Outcome == ObligationViolation {
		// Preserve the work and timestamp of the missed approval. The handoff
		// snapshot separately binds a developer decision to current work.
		return false
	}
	o.Work = work
	o.SuiteObserved = false
	o.Outcome = ObligationUnverified
	o.measured = ""
	o.CheckedAt = time.Time{}
	return true
}

// BeginHandoffMeasurement discards any earlier positive measurements on a
// reused state. Stored outcomes and timestamps remain historical metadata.
func BeginHandoffMeasurement(s *State) {
	for i := range s.FollowThrough.Items {
		s.FollowThrough.Items[i].measured = ""
	}
}

func (o Obligation) measurementDigest() string {
	return ledgerHash([]any{o.Ref, o.Work, o.Outcome, o.CheckedAt.UTC(), o.Prerequisite})
}

// ObserveObligation accepts results from the hook's evidence owner only.
// It intentionally has no corresponding user-input or command-line verb.
// The owner must first remeasure relevant inputs under the session lock.
func ObserveObligation(s *State, ref, work, outcome string) bool {
	o := obligation(s, ref)
	if o == nil || !validDigest(work) || o.Work != work {
		return false
	}
	if o.Prerequisite && outcome == ObligationSatisfied {
		// A later successful action cannot establish prior consent. A future
		// positive observer must verify an authenticated, earlier approval.
		return false
	}
	switch outcome {
	case ObligationSatisfied, ObligationNotApplicable, ObligationViolation, ObligationUnverified:
	default:
		return false
	}
	if o.Outcome == ObligationViolation && outcome != ObligationViolation {
		return false
	}
	if o.Outcome == outcome && (outcome == ObligationViolation || outcome == ObligationUnverified || o.proven(nowFn())) {
		return true
	}
	o.Outcome, o.CheckedAt, o.measured = outcome, nowFn().UTC().Round(0), ""
	if outcome == ObligationSatisfied || outcome == ObligationNotApplicable {
		o.measured = o.measurementDigest()
	}
	return true
}

// HasRecentObservation is for historical display only. It cannot authorize a handoff.
func (o Obligation) HasRecentObservation() bool { return o.recent(nowFn()) }
func (o Obligation) recent(now time.Time) bool {
	return (o.Outcome == ObligationSatisfied || o.Outcome == ObligationNotApplicable) && validDigest(o.Work) &&
		!o.CheckedAt.IsZero() && !now.Before(o.CheckedAt) && now.Sub(o.CheckedAt) < observationLife
}
func (o Obligation) proven(now time.Time) bool {
	return o.recent(now) && o.measured != "" && o.measured == o.measurementDigest()
}

func OutstandingObligations(s State) []Obligation {
	f := s.FollowThrough
	var gaps []Obligation
	if s.Recovery != nil || f.Overflow || (len(f.Items) > 0 && (f.Task != obligationTask(s) || f.Generation == "" || len(f.Items) > maxObligations)) {
		gaps = append(gaps, Obligation{Ref: "tracking-gap", RuleUID: "tracking-gap", Outcome: ObligationUnverified})
	}
	now := nowFn()
	for _, o := range f.Items {
		if !validTrigger(o.Trigger) || o.Proposal != "" && !validDigest(o.Proposal) || o.Ref != o.boundRef(f.Task) {
			gaps = append(gaps, Obligation{Ref: "tracking-gap", RuleUID: "tracking-gap", Outcome: ObligationUnverified})
			continue
		}
		if o.proven(now) {
			continue
		}
		if o.Outcome != ObligationViolation {
			o.Outcome = ObligationUnverified
		}
		gaps = append(gaps, o)
	}
	slices.SortFunc(gaps, func(a, b Obligation) int { return strings.Compare(a.Ref, b.Ref) })
	return gaps
}

func validTrigger(t string) bool {
	switch t {
	case "", "intent", "ui_intent", "completion", "proposed", "observed", "command", "uncertain":
		return true
	}
	return false
}

// MarkTrigger changes provenance without changing the stable rule reference.
// An actual operation cannot be downgraded by a later reminder.
func MarkTrigger(s *State, ref, trigger string) {
	o := obligation(s, ref)
	if o == nil || !validTrigger(trigger) || trigger == "" || o.Trigger == trigger || o.Trigger == "observed" || o.Outcome == ObligationViolation && trigger != "observed" {
		return
	}
	if (o.Trigger == "command" || o.Trigger == "proposed") && trigger != "observed" && trigger != "command" {
		return
	}
	o.Trigger = trigger
	o.Proposal = ""
	s.FollowThrough.Grant = nil
	s.FollowThrough.Generation = NewUID()
}

// advanceObligations is called only by an authenticated goal transition.
// Rebind incurred duties to the new segment. A receipt, positive result or
// approval for the preceding task cannot establish anything about this one.
func advanceObligations(s *State, oldTask string) {
	f := &s.FollowThrough
	if len(f.Items) == 0 && !f.Overflow {
		return
	}
	next := FollowThroughState{Task: obligationTask(*s), Generation: NewUID(), Retired: f.Retired, Dismissals: f.Dismissals, Overflow: f.Overflow}
	if f.Task != oldTask || f.Generation == "" || len(f.Items) > maxObligations {
		next.Overflow = true
	}
	for _, o := range f.Items {
		if o.Ref != o.boundRef(oldTask) || !validTrigger(o.Trigger) || o.Proposal != "" && !validDigest(o.Proposal) || len(next.Items) >= maxObligations {
			next.Overflow = true
			continue
		}
		if o.Outcome != ObligationViolation {
			switch o.Trigger {
			case "intent", "ui_intent", "completion":
				continue
			case "":
				o.Trigger = "uncertain"
			}
			o.Outcome = ObligationUnverified
			o.CheckedAt = time.Time{}
			o.SuiteObserved = false
			o.Work = ""
		}
		o.measured = ""
		o.Delivered = false
		o.Acknowledged = false
		o.Ref = o.boundRef(next.Task)
		next.Items = append(next.Items, o)
	}
	*f = next
}

// RetireViolation keeps only the most recent finding per original reference.
// Repeated scans and receipt changes do not create additional history.
func (f *FollowThroughState) RetireViolation(o Obligation) {
	if o.Outcome != ObligationViolation || o.Ref != o.boundRef(f.Task) || !validDigest(f.Task) {
		return
	}
	o.Trigger = "retired"
	o.Label, o.Hint, o.Proposal, o.measured = "", "", "", ""
	o.Delivered, o.Acknowledged, o.SuiteObserved, o.RequiredFile = false, false, false, false
	f.Retired = slices.DeleteFunc(f.Retired, func(v retiredViolation) bool { return v.Ref == o.Ref })
	if len(f.Retired) >= maxObligations {
		f.Retired = slices.Clone(f.Retired[len(f.Retired)-maxObligations+1:])
	}
	f.Retired = append(f.Retired, retiredViolation{Task: f.Task, Obligation: o})
}

// RetiredViolations returns display-only history. Exclude unbound records
// and any definition restored to the current inventory.
func RetiredViolations(s State) []Obligation {
	f := s.FollowThrough
	if len(f.Retired) > maxObligations {
		return nil
	}
	var out []Obligation
	for _, v := range f.Retired {
		if v.Trigger != "retired" || v.Outcome != ObligationViolation || !validDigest(v.Task) || v.Ref != v.boundRef(v.Task) || !validDigest(v.Owner) || !validDigest(v.Definition) || v.Work != "" && !validDigest(v.Work) || !boundedRuleID(v.RuleUID) || !boundedRuleID(v.Revision) || !boundedRuleID(v.Mode) || !boundedRuleID(v.Source) {
			continue
		}
		if !slices.ContainsFunc(f.Items, func(o Obligation) bool { return o.Ref == v.Ref }) {
			out = append(out, v.Obligation)
		}
	}
	return out
}
