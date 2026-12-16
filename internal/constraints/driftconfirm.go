package constraints

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// Scoped confirmations of drift questions. A reply resolves the open
// question at one explicit scope:
//
//   - once: every attempt whose action key equals the denied one (one exact
//     call: CallActionKey) under the same goal revision, for the rest of
//     the session; a call that differs in any way is asked again.
//   - exception: the signal kind (and outside_area's directory) until the
//     goal revision changes.
//   - task: the developer states the grown task (applyDriftTask), which
//     changes the goal and starts a new segment.
//   - decline: the action remains denied.
//   - wrong: exception scope, plus a label recorded on this Mac for the
//     evaluation's feedback rate.
//
// Every confirmation is signed for the session when OpenBox accepts the
// answer (a held pass when the hook holds the call), and only one whose
// signature checks confirms anything (grantsig.go).

// Confirmed reports whether every signal of r, and an unavailable result,
// is already confirmed for the action actionKey names.
func Confirmed(s State, r DriftResult, actionKey string) bool {
	return !Unconfirmed(s, r, actionKey).Asks()
}

// Unconfirmed is r without what the session's confirmations already cover.
// A once confirmation for actionKey covers the whole action.
func Unconfirmed(s State, r DriftResult, actionKey string) DriftResult {
	if actionKey != "" && onceIndex(s, actionKey) >= 0 {
		r.Signals, r.Unavailable, r.ReasonCode = nil, false, ""
		return r
	}
	var open []DriftSignal
	for _, sg := range r.Signals {
		if !signalConfirmed(s, sg) {
			open = append(open, sg)
		}
	}
	r.Signals = open
	return r
}

func signalConfirmed(s State, sg DriftSignal) bool {
	for _, c := range s.Drift.Confirmations {
		if c.Kind != sg.Kind {
			continue
		}
		if dirKeyed(sg.Kind) && !dirCovers(c.Dir, sg.Dir) {
			continue
		}
		switch {
		case c.Scope == ScopeException && c.GoalRevision == s.EffectiveGoal().Revision,
			c.Scope == ScopeTask && c.Segment == s.Drift.Segment:
			if c.valid(s) {
				return true
			}
		}
	}
	return false
}

// dirCovers reports whether a confirmation for directory confirmed covers a
// signal in dir: the same directory or one under it.
func dirCovers(confirmed, dir string) bool {
	if confirmed == "" || confirmed == "." {
		return dir == confirmed
	}
	return dir == confirmed || strings.HasPrefix(dir, strings.TrimSuffix(confirmed, "/")+"/")
}

func onceIndex(s State, actionKey string) int {
	for i, c := range s.Drift.Confirmations {
		if c.Scope == ScopeOnce && c.ActionKey == actionKey && c.GoalRevision == s.EffectiveGoal().Revision && c.valid(s) {
			return i
		}
	}
	return -1
}

// heldIndex is the held pass for exactly this call (action key and attempt
// fingerprint) under the current goal revision, or -1.
func heldIndex(s State, actionKey, attempt string) int {
	if actionKey == "" || attempt == "" {
		return -1
	}
	for i, c := range s.Drift.Confirmations {
		if c.Scope == ScopeHeld && c.ActionKey == actionKey && c.Attempt == attempt && c.GoalRevision == s.EffectiveGoal().Revision && c.valid(s) {
			return i
		}
	}
	return -1
}

// HasHeldPass reports whether exactly this call (action key and attempt
// fingerprint) has a held pass under the current goal revision.
func HasHeldPass(s State, actionKey, attempt string) bool {
	return heldIndex(s, actionKey, attempt) >= 0
}

// HoldForReminder records, inside the Update that held a call once to show
// the agent a drift reminder, that the agent was reminded of r's signals,
// and a pass that lets the identical retry (attempt is its fingerprint)
// through once. The change is flagged for the run's review only when the
// retry runs (SpendHeld): a change the agent drops is never reviewed. No
// question is opened and the developer is not interrupted. The pass is
// signed for the session; when it cannot be signed none is recorded, and
// the retry is asked like any reminded signal.
func HoldForReminder(s *State, r DriftResult, attempt, pending string, now time.Time) {
	recordReminders(s, r, pending, now)
	d := &s.Drift
	if i := heldIndex(*s, r.ActionKey, attempt); i >= 0 {
		d.Confirmations = slices.Delete(d.Confirmations, i, i+1)
	}
	c, err := DriftConfirmation{Scope: ScopeHeld, ActionKey: r.ActionKey, Attempt: attempt,
		GoalRevision: s.EffectiveGoal().Revision, Segment: d.Segment, Reason: "held once to remind the agent",
		Signals: slices.Clone(r.Signals), Unavailable: r.Unavailable, Pending: pending, At: now.UTC().Round(0)}.sealed(*s)
	if err != nil {
		logf("drift: no held pass for the reminded call: %v", err)
		return
	}
	d.Confirmations = append(d.Confirmations, c)
}

// SpendHeld spends the held pass r used, if any, inside the Update that let
// the retry through, and flags what the held call was reminded of (pending
// as for FlagDrift).
func SpendHeld(s *State, r DriftResult, toolUseID, pending string, now time.Time) {
	if r.HeldAttempt == "" {
		return
	}
	i := heldIndex(*s, r.ActionKey, r.HeldAttempt)
	if i < 0 {
		return
	}
	c := s.Drift.Confirmations[i]
	s.Drift.Confirmations = slices.Delete(s.Drift.Confirmations, i, i+1)
	if len(s.Drift.Confirmations) == 0 {
		s.Drift.Confirmations = nil
	}
	FlagDrift(s, DriftResult{Signals: c.Signals, Unavailable: c.Unavailable}, toolUseID, pending, now)
}

// dropHeld removes every held pass: a new run starts without them.
func dropHeld(s *State) {
	s.Drift.Confirmations = slices.DeleteFunc(s.Drift.Confirmations, func(c DriftConfirmation) bool { return c.Scope == ScopeHeld })
	if len(s.Drift.Confirmations) == 0 {
		s.Drift.Confirmations = nil
	}
}

// HasDriftOnce reports whether this exact call has a once grant under the
// current goal revision. The grant is never spent.
func HasDriftOnce(s State, actionKey string) bool { return onceIndex(s, actionKey) >= 0 }

// ApplyDriftAck applies a legacy typed answer to an already matched drift
// result. Provider hooks should use ResolveDrift to match identity and persist
// replay protection under the same lock. An answer whose grant cannot be
// signed changes nothing. An exception, wrong or task answer in a process
// that cannot confirm it changes nothing and returns the error wrapping
// *approvalsig.NeedsConfirmation; every other outcome is the line.
func ApplyDriftAck(s *State, form, reason string, pending DriftResult) (string, error) {
	reason = truncateRunes(strings.TrimSpace(reason), MaxAckReason)
	switch form {
	case DriftAckTask, DriftAckOnce, DriftAckException, DriftAckWrong, DriftAckDecline:
	default:
		return "OpenBox: `ack drift` takes once, exception, task, wrong or decline; nothing was recorded", nil
	}
	var line string
	err := answerAtomically(s, func() error {
		var err error
		if form == DriftAckTask {
			line, err = applyDriftTask(s, reason, nil, pending)
			return err
		}
		if line, err = applyDriftConfirmation(s, form, reason, pending); err != nil {
			return err
		}
		retireDriftQuestion(s, pending.ActionKey)
		s.Drift.DecisionRevision++
		return nil
	})
	switch {
	case errors.Is(err, approvalsig.ErrNeedsConfirmation):
		return "", err
	case errors.Is(err, errNotSigned):
		return notSignedDriftLine(err), nil
	case err != nil:
		return "OpenBox: " + err.Error(), nil
	case form == DriftAckDecline:
		return line, nil
	}
	return line + "; ask the agent to retry", nil
}

// notSignedDriftLine is the line for a drift answer refused because its
// grant could not be signed.
func notSignedDriftLine(err error) string {
	return "OpenBox: " + err.Error() + ". Nothing was recorded; the action stays blocked."
}

// addDriftConfirmations signs cs for the session and appends them, or, when
// one cannot be signed, appends none and returns the error. The lasting
// ones (exception and task scope) are signed together after the developer
// confirms summary, what the answer grants; in a process that cannot
// confirm, the error is the *approvalsig.NeedsConfirmation.
func addDriftConfirmations(s *State, summary string, cs ...DriftConfirmation) error {
	return addDrift(s, summary, false, cs)
}

// addDriftTaskConfirmations is addDriftConfirmations for a task answer,
// which the developer confirms (summary, once) even when it makes no
// lasting record: the goal change itself weakens protection. The caller
// has changed s's goal in memory only; it restores s when this fails
// (answerAtomically), so nothing is recorded before the confirmation.
func addDriftTaskConfirmations(s *State, summary string, cs ...DriftConfirmation) error {
	return addDrift(s, summary, true, cs)
}

func addDrift(s *State, summary string, change bool, cs []DriftConfirmation) error {
	var seal answerSeal
	for i := range cs {
		if cs[i].kind() == sigDriftLasting {
			seal.add(sigDriftLasting, cs[i].fields(*s), func(sig string) { cs[i].Sig = sig })
			continue
		}
		c, err := cs[i].sealed(*s)
		if err != nil {
			return notSigned(err)
		}
		cs[i] = c
	}
	confirm := seal.seal
	if change {
		confirm = func(summary string) error { return seal.sealChange(confirmDriftTask, summary) }
	}
	if err := confirm(summary); err != nil {
		return err
	}
	s.Drift.Confirmations = append(s.Drift.Confirmations, cs...)
	return nil
}

// applyDriftTask applies a task answer: the developer says the task has
// grown. A scope clause ("include src/api/ in this task", with optional path
// restrictions) widens the goal's area (DriftGoalPatch). A plain direction
// with no scope clause is one more statement of the developer's intent: it
// becomes the session goal, as a goal the developer set, and the next prompt
// can refine or replace it. A scope clause that cannot be verified is
// refused, never read as a plain direction, which would drop the goal's
// area and grant more than the clause asked for.
func applyDriftTask(s *State, reason string, patch *DriftGoalPatch, pending DriftResult) (line string, err error) {
	defer func() {
		if err == nil {
			emitDriftLabels(*s, DriftAckTask, pending)
		}
	}()
	if patch == nil {
		p, err := ParseDriftGoalPatch(reason)
		switch {
		case err == nil:
			patch = p
		case errors.Is(err, errUnrecognizedDriftGoal):
			return applyDriftDirection(s, reason, pending)
		default:
			return "", err
		}
	}
	return applyDriftGoalPatch(s, *patch, pending)
}

// applyDriftDirection makes the developer's direction the session goal
// (an empty one keeps the goal's words), starts a new task segment, and
// confirms the question's signals for it. It changes s before signing: the
// caller restores s when it fails (answerAtomically).
func applyDriftDirection(s *State, reason string, pending DriftResult) (string, error) {
	now := time.Now().UTC().Round(0)
	direction := cleanText(reason, MaxGoalRunes)
	if direction == "" {
		direction = s.EffectiveGoal().Text
	}
	setDeveloperGoal(s, Goal{Text: direction, Source: SourceCLI, Status: GoalActive}, lms.GoalRefine)
	d := &s.Drift
	d.Segment++
	d.FilesInSegment = nil
	d.DecisionRevision++
	var add []DriftConfirmation
	for _, sg := range pending.Signals {
		c := DriftConfirmation{Scope: ScopeTask, Kind: sg.Kind, GoalRevision: s.EffectiveGoal().Revision, Segment: d.Segment, Reason: direction, At: now}
		if dirKeyed(sg.Kind) {
			c.Dir = sg.Dir
		}
		add = append(add, c)
	}
	summary := "Start a new task " + quoted(direction)
	if len(add) > 0 {
		summary += "; drift (" + describeSignals(pending) + ") is not asked again in it"
	}
	if err := addDriftTaskConfirmations(s, summary, add...); err != nil {
		return "", err
	}
	if pending.Unavailable {
		if err := recordDriftOnce(s, pending.ActionKey, direction, now); err != nil {
			return "", err
		}
	}
	ClearDriftQuestions(s)
	return fmt.Sprintf("OpenBox: new task segment started (goal rev %d: %s)", s.EffectiveGoal().Revision, s.EffectiveGoal().Text), nil
}

// applyDriftConfirmation records a once, exception, wrong or decline
// answer. Its grants are signed before anything is recorded: when one
// cannot be signed it returns the error and s is unchanged.
func applyDriftConfirmation(s *State, form, reason string, pending DriftResult) (string, error) {
	now := time.Now().UTC().Round(0)
	d := &s.Drift
	if form == DriftAckDecline {
		emitDriftLabels(*s, form, pending)
		return "OpenBox: this edit is still blocked. Continue within the current goal.", nil
	}
	var add []DriftConfirmation
	if form != DriftAckOnce {
		for _, sg := range pending.Signals {
			c := DriftConfirmation{Scope: ScopeException, Kind: sg.Kind, GoalRevision: s.EffectiveGoal().Revision, Segment: d.Segment, Reason: reason, At: now}
			if dirKeyed(sg.Kind) {
				c.Dir = sg.Dir
			}
			if form == DriftAckWrong {
				c.Label = DriftAckWrong
			}
			add = append(add, c)
		}
	}
	if form == DriftAckOnce || pending.Unavailable {
		if once, ok := driftOnce(*s, pending.ActionKey, reason, now); ok {
			add = append(add, once)
		}
	}
	summary := "Acknowledge drift (" + describeSignals(pending) + ") as an exception until the goal changes"
	if form == DriftAckWrong {
		summary = "Mark the drift question wrong (" + describeSignals(pending) + "): not asked again until the goal changes"
	}
	if err := addDriftConfirmations(s, summary, add...); err != nil {
		return "", err
	}
	emitDriftLabels(*s, form, pending)
	switch form {
	case DriftAckOnce:
		return "OpenBox: drift acknowledged for that exact call, for the rest of this session", nil
	case DriftAckWrong:
		d.Labels = append(d.Labels, DriftLabel{Signals: pending.Kinds(), GoalRevision: s.EffectiveGoal().Revision, Reason: reason, At: now})
		return "OpenBox: drift question marked wrong (" + describeSignals(pending) + "); not asked again until the goal changes", nil
	}
	return "OpenBox: drift acknowledged (" + describeSignals(pending) + ") until the goal changes", nil
}

// driftOnce is the once grant for the call key names under the current
// goal revision, unless key is empty or the call already has one.
func driftOnce(s State, key, reason string, now time.Time) (DriftConfirmation, bool) {
	if key == "" || onceIndex(s, key) >= 0 {
		return DriftConfirmation{}, false
	}
	return DriftConfirmation{Scope: ScopeOnce, ActionKey: key, GoalRevision: s.EffectiveGoal().Revision,
		Segment: s.Drift.Segment, Reason: reason, At: now}, true
}

// recordDriftOnce signs and records the once grant for the call key names.
func recordDriftOnce(s *State, key, reason string, now time.Time) error {
	if c, ok := driftOnce(*s, key, reason, now); ok {
		return addDriftConfirmations(s, "", c)
	}
	return nil
}

func describeSignals(r DriftResult) string {
	var parts []string
	for _, sg := range r.Signals {
		switch {
		case sg.Kind == SignalOutsideArea && sg.Dir != "":
			parts = append(parts, sg.Kind+" "+sg.Dir+"/")
		default:
			parts = append(parts, sg.Kind)
		}
	}
	if r.Unavailable {
		parts = append(parts, "this action, which could not be checked")
	}
	return strings.Join(parts, ", ")
}
