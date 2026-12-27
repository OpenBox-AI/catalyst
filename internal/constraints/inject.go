package constraints

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Render budget: the block is re-told to the agent through a hook's
// additionalContext, so it stays well inside what a harness accepts there.
const (
	RenderMaxChars = 10000
	RenderMaxRunes = 7500
)

// AdoptWindow is how recently a state must have been sealed for a new
// session in the same project root to take it over after a /clear.
const AdoptWindow = 10 * time.Second

// adoptPollBound is how long Adopt waits for a seal that has not landed yet:
// the SessionEnd hook that seals the old session can still be running when
// the new session's SessionStart begins. It waits only while an unsealed
// state with something to carry exists in the same root.
const adoptPollBound = time.Second

// adoptClockSkew tolerates a seal stamped slightly after the adopter's clock
// reading (two processes, one wall clock read each).
const adoptClockSkew = 2 * time.Second

// nowFn is the clock Seal stamps with; tests pin it.
var nowFn = time.Now

const renderPointer = "The developer can review this session's memory with `openbox session show`."

// Render is the block re-told to the agent after a context reset: the goal
// (labelled by who stated it, GoalOrigin, or released),
// then one `C-n text` line per active constraint (marked when it is not
// checked yet), then one `Requirements:`
// line when the goal has any, then one pointer line. It is "" when there is
// nothing to tell. Over budget, texts are trimmed to their first sentence and
// then cut evenly; an id is never dropped.
// StateWarning names what this session's memory may be missing: state that
// was unreadable and set aside, or prompts that overflowed the pending bound
// before extraction. Empty when neither happened.
func StateWarning(s State) string {
	switch {
	case s.Recovery != nil:
		return "OpenBox: this session's saved goal and constraints could not be read and were set aside; " +
			"covered edits are paused until the developer restores them (openbox session show, then openbox session recover)."
	case s.HistoryGap != "":
		return "OpenBox: some earlier prompts were never processed (" + s.HistoryGap +
			"); the goal and constraints may be incomplete until the developer reviews them."
	}
	return ""
}

// ExtractionWarning tells the developer that the last extraction of this
// session's prompts failed, so its goal and constraints are not being kept.
// Empty when nothing is pending or the last attempt did not fail.
func ExtractionWarning(s State) string {
	p := s.PendingExtraction
	if p == nil || p.LastError == "" {
		return ""
	}
	return ModelUnavailableWarning(p.LastError)
}

// ModelUnavailableWarning explains a failed extraction or provider readiness check.
func ModelUnavailableWarning(code string) string {
	return "OpenBox: goals and constraints are not being extracted for this session (" + code +
		"). Extraction resumes when the selected provider is available. Run `openbox doctor` for details."
}

func Render(s State) string {
	return renderMemory(s, RenderMaxChars, RenderMaxRunes)
}

// RuleReminder is a repository or personal rule the agent is reminded of
// instead of having each action checked against it: compilation on this
// machine classed it as a workflow rule. Label is the rule's id in its file,
// Text its words, Paths the files it is scoped to.
type RuleReminder struct {
	UID, Moment string
	Ref         string
	Label, Text string
	Paths       []string
	Personal    bool
}

// reminderHeading opens the reminders section of the re-told block.
const reminderHeading = "Workflow reminders from this repository (follow them as you work; OpenBox does not check them against each action):"

// maxReminderLabelRunes bounds a label in the label-only line.
const maxReminderLabelRunes = 64

// RuleReminderFingerprint identifies a set of reminders: each rule's file
// scope and id with a hash of its words and files, in sorted order. Editing,
// adding, removing or reclassifying a workflow rule changes it. It is "" for
// none.
func RuleReminderFingerprint(rs []RuleReminder) string {
	if len(rs) == 0 {
		return ""
	}
	keys := make([]string, 0, len(rs))
	for _, r := range rs {
		scope := "repo"
		if r.Personal {
			scope = "user"
		}
		keys = append(keys, scope+":"+r.Label+"\x00"+TextHash(r.Text+"\x00"+strings.Join(r.Paths, "\x00")))
	}
	slices.Sort(keys)
	return TextHash("openbox-rule-reminders/v1\x00" + strings.Join(keys, "\n"))
}

// RenderWithReminders is Render followed by a "Workflow reminders from this
// repository" section, all inside Render's budget. The goal and constraints
// keep their room: the section first takes only what its labels need, then
// gives the words of as many reminders as still fit, in order; the others are
// listed by label only. A state with nothing to tell gives the section alone.
func RenderWithReminders(s State, reminders []RuleReminder) string {
	out, _ := RenderWithReminderReceipts(s, reminders)
	return out
}

// RenderWithReminderReceipts returns only the reminders whose complete instructions fit.
func RenderWithReminderReceipts(s State, reminders []RuleReminder) (string, []RuleReminder) {
	if len(reminders) == 0 {
		return Render(s), nil
	}
	labelsOnly := reminderSection(reminders, 0, len(reminders))
	// The labels never take more than a quarter of the budget.
	reserveChars := min(len(labelsOnly)+1, RenderMaxChars/4)
	reserveRunes := min(utf8.RuneCountInString(labelsOnly)+1, RenderMaxRunes/4)
	memory := renderMemory(s, RenderMaxChars-reserveChars, RenderMaxRunes-reserveRunes)
	join := func(section string) string {
		if memory == "" {
			return section
		}
		return memory + "\n" + section
	}
	fits := func(out string) bool {
		return len(out) <= RenderMaxChars && utf8.RuneCountInString(out) <= RenderMaxRunes
	}
	for told := len(reminders); told > 0; told-- {
		if out := join(reminderSection(reminders, told, len(reminders))); fits(out) {
			return out, reminders[:told]
		}
	}
	for listed := len(reminders); listed > 0; listed-- {
		if out := join(reminderSection(reminders, 0, listed)); fits(out) {
			return out, nil
		}
	}
	return join(reminderSection(reminders, 0, 0)), nil
}

// reminderSection is the reminders section with the words of the first
// told reminders and the labels of the rest up to listed; the ones past
// listed are counted.
func reminderSection(reminders []RuleReminder, told, listed int) string {
	var b strings.Builder
	b.WriteString(reminderHeading)
	for _, r := range reminders[:told] {
		b.WriteString("\n- " + cutRunes(r.Label, maxReminderLabelRunes))
		if r.Personal {
			b.WriteString(" (your personal rule)")
		}
		b.WriteString(": " + Quoted(r.Text))
		if len(r.Paths) > 0 {
			b.WriteString(" (files: " + Quoted(strings.Join(r.Paths, ", ")) + ")")
		}
	}
	if told < listed {
		labels := make([]string, 0, listed-told)
		for _, r := range reminders[told:listed] {
			labels = append(labels, cutRunes(r.Label, maxReminderLabelRunes))
		}
		b.WriteString("\nAlso follow: " + strings.Join(labels, ", "))
	}
	if more := len(reminders) - max(told, listed); more > 0 {
		b.WriteString("\nAnd " + strconv.Itoa(more) + " more workflow rules.")
	}
	if told < len(reminders) {
		b.WriteString("\nThe developer can list every rule's words with `openbox rules show --local`.")
	}
	if slices.ContainsFunc(reminders[:told], func(r RuleReminder) bool { return r.Ref != "" }) {
		b.WriteString("\nInspect receipts with openbox session show. Only mark a final handoff, never a request for input, with [Catalyst handoff].")
	}
	return b.String()
}

func renderMemory(s State, maxChars, maxRunes int) string {
	goal := s.EffectiveGoal()
	act := active(s)
	acceptedCount := 0
	for _, c := range s.Accepted.Constraints {
		if !c.Released {
			acceptedCount++
		}
	}
	reqs := goal.Requirements
	warn := StateWarning(s)
	if s.CarriedFrom != "" {
		if warn != "" {
			warn += "\n"
		}
		warn += "OpenBox continued the previous session’s goal and temporary constraints after clear. Approvals did not transfer."
	}
	if n := ActiveProtectionCount(s); n > 0 {
		if warn != "" {
			warn += "\n"
		}
		warn += "OpenBox session file protection: " + strconv.Itoa(n) + " active presets until recorded session end or clear; review with `openbox session show`."
	}
	if goal.Text == "" && goal.Status != GoalReleased && len(act) == 0 && len(reqs) == 0 {
		return warn
	}
	texts := make([]string, 0, len(act)+len(reqs)+1)
	texts = append(texts, goal.Text)
	for _, c := range act {
		texts = append(texts, c.Text)
	}
	texts = append(texts, reqs...)
	build := func(texts []string) string {
		// Developer and model text is quoted; OpenBox's markers stay outside.
		quoted := make([]string, len(texts))
		for i, t := range texts {
			quoted[i] = Quoted(t)
		}
		texts = quoted
		var b strings.Builder
		b.WriteString("OpenBox session goal")
		switch {
		case goal.Status == GoalReleased:
			b.WriteString(": none (released by the developer)")
		case goal.Text == "":
			b.WriteString(": none recorded")
		case goal.Status == GoalComplete:
			b.WriteString(" (rev " + strconv.Itoa(goal.Revision) + ", complete): " + texts[0])
		default:
			b.WriteString(" (rev " + strconv.Itoa(goal.Revision) + "): " + texts[0])
		}
		if goal.Text != "" {
			b.WriteString(" (" + GoalOrigin(goal) + ")")
		}
		for i, c := range act {
			if i == 0 || i == acceptedCount {
				if i < acceptedCount {
					b.WriteString("\nAccepted constraints:")
				} else {
					b.WriteString("\nExtracted constraints (accepted instructions take priority):")
				}
			}
			b.WriteString("\n" + c.ID + " " + texts[i+1])
			if c.Check == nil {
				b.WriteString(" [not checked yet]")
			}
		}
		if len(reqs) > 0 {
			b.WriteString("\nRequirements: " + strings.Join(texts[len(act)+1:], "; "))
		}
		if warn != "" {
			b.WriteString("\n" + warn)
		}
		b.WriteString("\n" + renderPointer)
		return b.String()
	}
	fits := func(out string) bool {
		return len(out) <= maxChars && utf8.RuneCountInString(out) <= maxRunes
	}
	if out := build(texts); fits(out) {
		return out
	}
	trimmed := make([]string, len(texts))
	for i, t := range texts {
		trimmed[i] = firstSentence(t)
	}
	if out := build(trimmed); fits(out) {
		return out
	}
	cut := make([]string, len(trimmed))
	for per := MaxConstraintRunes; ; {
		for i, t := range trimmed {
			cut[i] = cutRunes(t, per)
		}
		if out := build(cut); fits(out) || per == 0 {
			return out
		}
		per = max(0, min(per-1, per*9/10))
	}
}

// firstSentence is s up to its first sentence end, or s.
func firstSentence(s string) string {
	for i := 0; i+1 < len(s); i++ {
		switch s[i] {
		case '.', '!', '?':
			if s[i+1] == ' ' {
				return s[:i+1]
			}
		}
	}
	return s
}

// cutRunes cuts s to at most n runes, marking a cut with an ellipsis.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	if n <= 1 {
		return ""
	}
	return string([]rune(s)[:n-1]) + "…"
}

func hasContent(s State) bool {
	return s.Protection != nil || s.EffectiveGoal().Text != "" || len(s.Accepted.Constraints)+len(s.Extracted.Constraints) > 0
}

// Seal records that the session ended, and why. A session with nothing to
// carry is left without a state file.
func Seal(scope Scope, reason string) error {
	s, err := Load(scope)
	if err != nil {
		return err
	}
	if !hasContent(s) {
		return endActions(scope, s)
	}
	_, err = Update(scope, func(s *State) error {
		s.clearActions()
		s.SealedAt = nowFn().UTC()
		expireProtection(s, s.SealedAt)
		s.SealedReason = cleanText(reason, 40)
		return nil
	})
	return err
}

// endActions clears the action history of a session that has nothing else to
// record at its end.
func endActions(scope Scope, s State) error {
	if s.Actions.empty() && !s.Calls.Recording() {
		return nil
	}
	_, err := Update(scope, func(s *State) error { s.clearActions(); return nil })
	return err
}

// A continuation request is short-lived and only carries descriptive memory.
// The session file is unsigned. Nothing in it can authorize a grant on clear.
func continuationRequested(s State, at time.Time) bool {
	age := at.Sub(s.ContinueRequestedAt)
	return !s.ContinueRequestedAt.IsZero() && age >= -adoptClockSkew && age <= 2*time.Minute
}

// Adopt handles a clear on hosts that report the end reason. A reused ID
// is also a new session. Preserve protection history and recovery warnings,
// and advance the prompt revision so late extractions cannot apply.
func Adopt(scope Scope, now time.Time) (State, bool) {
	return adopt(scope, now, true)
}

func carryMemory(dst *State, src State) {
	dst.Accepted, dst.Extracted = src.Accepted, src.Extracted
	dst.CarriedFrom = src.SessionID
	carryDriftLedger(dst, src)
}

func resetOnClear(s *State, now time.Time, carry bool) {
	old := *s
	expireProtection(s, now.UTC())
	*s = fill(State{CreatedAt: now.UTC(), Recovery: s.Recovery, Protection: s.Protection,
		PromptRevision: old.PromptRevision + 1}, ScopeOf(old))
	// The receiver still needs to reconcile a spent request after clear.
	// Keep its evidence in this scope without carrying any approval.
	if r := old.TransferReview; r != nil && (r.Status == "consumed" || r.Status == "uncertain") {
		s.TransferReview = &TransferReview{Binding: r.Binding, Status: r.Status}
	}
	if carry {
		carryMemory(s, old)
	}
}

// ClearTemporary also drops per-session grants when local memory is disabled.
func ClearTemporary(scope Scope) error {
	own, err := Load(scope)
	if err != nil || (own.CreatedAt.IsZero() && !scope.RuleDecisionsOnly) {
		return err
	}
	_, err = Update(scope, func(s *State) error {
		resetOnClear(s, nowFn(), false)
		return nil
	})
	return err
}

func adopt(scope Scope, now time.Time, clearOnly bool) (State, bool) {
	own, err := Load(scope)
	if err != nil {
		return State{}, false
	}
	if scope.RuleDecisionsOnly || !own.CreatedAt.IsZero() || own.Recovery != nil {
		s, err := Update(scope, func(s *State) error {
			carry := !scope.RuleDecisionsOnly && hasContent(*s) && s.AdoptedBy == "" && continuationRequested(*s, now) &&
				(s.SealedAt.IsZero() || sealedWithin(*s, now, clearOnly))
			resetOnClear(s, now, carry)
			return nil
		})
		if err != nil {
			logf("clear: %v", err)
			return State{}, false
		}
		return s, s.CarriedFrom != ""
	}
	start := time.Now()
	for {
		at := now.Add(time.Since(start))
		cands, unsealedPeers := adoptCandidates(scope, at, clearOnly)
		switch {
		case len(cands) == 1 && !unsealedPeers && continuationRequested(cands[0], at):
			return take(scope, cands[0], at, clearOnly)
		case len(cands) == 0 && unsealedPeers && time.Since(start) < adoptPollBound:
			time.Sleep(50 * time.Millisecond)
		default:
			return State{}, false
		}
	}
}

func sealedWithin(s State, at time.Time, clearOnly bool) bool {
	if s.SealedAt.IsZero() || (clearOnly && s.SealedReason != SealReasonClear) {
		return false
	}
	d := at.Sub(s.SealedAt)
	return d >= -adoptClockSkew && d <= AdoptWindow
}

// adoptCandidates lists the adoptable states of the scope's provider, agent
// and checkout, and whether an unsealed state with something to carry is
// also there (its seal may be on its way).
func adoptCandidates(scope Scope, at time.Time, clearOnly bool) (cands []State, unsealedPeers bool) {
	all, err := List(scope.Provider)
	if err != nil {
		logf("adopt: %v", err)
		return nil, false
	}
	for _, s := range all {
		if s.SessionID == scope.SessionID || s.AgentID != scope.AgentID || s.ProjectRoot != scope.Checkout ||
			s.AdoptedBy != "" || !hasContent(s) {
			continue
		}
		switch {
		case sealedWithin(s, at, clearOnly):
			cands = append(cands, s)
		case s.SealedAt.IsZero() && continuationRequested(s, at):
			unsealedPeers = true
		}
	}
	return cands, unsealedPeers
}

// ScopeOf is the scope a loaded or listed state was stored under.
func ScopeOf(s State) Scope {
	return Scope{Provider: s.Tool, AgentID: s.AgentID, Checkout: s.ProjectRoot, SessionID: s.SessionID}
}

// take marks cand adopted by the scope's session (re-checked under its
// lock, so two sessions racing for one state cannot both win) and copies
// its goal and constraints into the scope's state.
func take(scope Scope, cand State, at time.Time, clearOnly bool) (State, bool) {
	from := ScopeOf(cand)
	var won State
	_, err := Update(from, func(s *State) error {
		if !continuationRequested(*s, at) || s.AdoptedBy != "" || !sealedWithin(*s, at, clearOnly) || !hasContent(*s) {
			return errStale
		}
		s.AdoptedBy = scope.SessionID
		won = *s
		return nil
	})
	if err != nil {
		if !errors.Is(err, errStale) {
			logf("adopt %s: %v", cand.SessionID, err)
		}
		return State{}, false
	}
	s, err := Update(scope, func(s *State) error {
		if hasContent(*s) || s.PromptRevision != 0 {
			return errStale
		}
		resetOnClear(s, at, false)
		carryMemory(s, won)
		return nil
	})
	if err != nil {
		logf("adopt into %s: %v", scope.SessionID, err)
		// Give the old state back, so a later /clear can still adopt it.
		if _, rerr := Update(from, func(s *State) error {
			if s.AdoptedBy != scope.SessionID {
				return errStale
			}
			s.AdoptedBy = ""
			return nil
		}); rerr != nil && !errors.Is(rerr, errStale) {
			logf("adopt %s: release after a failed adoption: %v", cand.SessionID, rerr)
		}
		return State{}, false
	}
	return s, true
}

// SealReasonClear is the SessionEnd reason Claude Code sends just before a
// /clear starts the new session.
const SealReasonClear = "clear"

// AdoptAnySeal is Adopt for a harness whose SessionEnd does not say why the
// session ended (Codex sends only "other"): any seal in the window is a
// candidate, under the same exactly-one rule. The residual risk is that a
// session in the same repo that simply exited within AdoptWindow of a
// /clear is taken for the cleared one; the window and the exactly-one rule
// are what bound it.
func AdoptAnySeal(scope Scope, now time.Time) (State, bool) {
	return adopt(scope, now, false)
}
