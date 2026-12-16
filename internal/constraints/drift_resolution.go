package constraints

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

const (
	DriftApplied        = "applied"
	DriftAlreadyApplied = "already_applied"
	DriftStale          = "stale"
	DriftConflicting    = "conflicting"
	DriftInvalid        = "invalid"
	DriftAmbiguous      = "ambiguous"
	DriftTooLong        = "too_long"
	// DriftNotSigned is an answer refused because its grant could not be
	// signed (the approval key is unavailable, or the developer declined
	// the confirmation): nothing was recorded.
	DriftNotSigned = "not_signed"
	// DriftNeedsConfirmation is an exception, wrong or task answer given
	// in a process that cannot confirm a lasting grant (a hook): nothing
	// was recorded, and Err wraps the *approvalsig.NeedsConfirmation to
	// hand to the developer's out-of-band confirmation.
	DriftNeedsConfirmation = "needs_confirmation"

	maxDriftQuestions = 16
	maxDriftReceipts  = 32
	maxDriftReplyData = 128 << 10
	// maxReceiptPaths bounds the paths a receipt keeps of its question.
	maxReceiptPaths = 8
)

// The forms of a receipt kept for a question dropped without an answer:
// the goal it was about changed or completed, or drift stopped asking
// (the alignment mode no longer holds an action for an answer).
const (
	DriftClosedGoalChanged  = "closed_goal_changed"
	DriftClosedGoalComplete = "closed_goal_complete"
	DriftClosedModeChanged  = "closed_mode_changed"
)

var driftQuestionID = regexp.MustCompile(`(?i)^D-[0-9A-F]{16}$`)

// DriftReceipt records how a question was resolved and any separately captured rationale.
// Question and Paths are the question's own already-bounded text and paths,
// so a resolved question can still be shown; receipts written before they
// were kept have neither.
type DriftReceipt struct {
	DecisionRationale
	QuestionID   string    `json:"question_id"`
	Sequence     uint64    `json:"sequence,omitempty"`
	GoalRevision int       `json:"goal_revision"`
	ActionKey    string    `json:"action_key"`
	Form         string    `json:"form"`
	EventDigest  string    `json:"event_digest,omitempty"`
	Fingerprint  string    `json:"fingerprint"`
	At           time.Time `json:"at"`
	Question     string    `json:"question,omitempty"`
	Paths        []string  `json:"paths,omitempty"`
	AskedAt      time.Time `json:"asked_at,omitzero"`
}

// Closed reports a receipt kept for a question nobody answered. It never
// recognizes a reply, so replay checks and approval history skip it.
func (r DriftReceipt) Closed() bool {
	switch r.Form {
	case DriftClosedGoalChanged, DriftClosedGoalComplete, DriftClosedModeChanged:
		return true
	}
	return false
}

// Paths are the distinct paths the question's signals name, in order.
func (p DriftPending) Paths() []string {
	var paths []string
	for _, signal := range p.Result.Signals {
		if signal.Path != "" && !slices.Contains(paths, signal.Path) {
			paths = append(paths, signal.Path)
		}
	}
	return paths
}

// receiptOf is the receipt that resolves p with form at at, keeping the
// question's text and its first paths.
func receiptOf(p DriftPending, form string, at time.Time) DriftReceipt {
	paths := p.Paths()
	if len(paths) > maxReceiptPaths {
		paths = paths[:maxReceiptPaths]
	}
	return DriftReceipt{
		Sequence: p.Sequence, QuestionID: p.ID, GoalRevision: p.Result.GoalRevision, ActionKey: p.Result.ActionKey,
		Form: form, At: at, Question: p.Question, Paths: paths, AskedAt: p.At,
	}
}

// DriftReply is a redacted answer scoped to a session and the observed goal
// revision. ExplicitID marks an ID literally present in the developer's reply.
type DriftReply struct {
	DecisionRationale
	SessionID    string
	QuestionID   string
	GoalRevision int
	ExplicitID   bool
	EventID      string
	Fingerprint  string
	Form         string
	Reason       string
	Patch        *DriftGoalPatch
}

// DriftResolution is the result of a local reply transition. A caller should
// publish an applied outcome only after the enclosing state write succeeds.
type DriftResolution struct {
	Status       string
	QuestionID   string
	Form         string
	GoalRevision int
	Line         string
	// Open names each open action (driftActionNames) when a reply that
	// named none could mean more than one.
	Open []string
	// Err is set with DriftNeedsConfirmation: the error wrapping the
	// *approvalsig.NeedsConfirmation for the answer.
	Err error
}

// driftActionLabel is the readable label the developer answers an action
// by ("Action 3").
func driftActionLabel(p DriftPending) string {
	if p.Sequence == 0 {
		return "the action paused at " + p.At.UTC().Format(time.RFC3339)
	}
	return "Action " + strconv.FormatUint(p.Sequence, 10)
}

// driftActionNames names each open action by its label and what it does:
// its tool and the file or remote action it touches.
func driftActionNames(open []DriftPending) []string {
	out := make([]string, 0, len(open))
	for _, p := range open {
		what := p.Result.Tool
		switch {
		case p.Result.Remote != "":
			what = strings.TrimSpace(what + " " + p.Result.Remote)
		case len(p.Result.Files) > 0:
			what = strings.TrimSpace(what + " " + p.Result.Files[0])
		default:
			for _, sg := range p.Result.Signals {
				if sg.Path != "" {
					what = strings.TrimSpace(what + " " + sg.Path)
					break
				}
			}
		}
		if what == "" {
			out = append(out, driftActionLabel(p))
			continue
		}
		out = append(out, driftActionLabel(p)+" ("+what+")")
	}
	return out
}

// DriftReplyFingerprint fingerprints normalized, already redacted reply text.
func DriftReplyFingerprint(prompt string) string {
	return driftDigest(strings.ToLower(strings.Join(strings.Fields(prompt), " ")))
}

func driftDigest(s string) string {
	d := sha256.Sum256([]byte(s))
	return hex.EncodeToString(d[:])
}

// PendingDriftQuestions returns the current questions in opening order, or
// projects a legacy single question to its deterministic ID before migration.
func PendingDriftQuestions(s State) []DriftPending {
	revision := s.EffectiveGoal().Revision
	if s.EffectiveGoal().Status == GoalComplete {
		return nil
	}
	var pending []DriftPending
	for _, p := range s.Drift.PendingQuestions {
		if p.Result.GoalRevision == revision && p.Result.ActionKey != "" && p.Result.Asks() && driftQuestionID.MatchString(p.ID) {
			pending = append(pending, p)
		}
	}
	if len(s.Drift.PendingQuestions) == 0 {
		p := s.Drift.PendingQuestion
		if p != nil && p.Result.GoalRevision == revision && p.Result.ActionKey != "" && p.Result.Asks() {
			legacy := *p
			if !driftQuestionID.MatchString(legacy.ID) {
				// Old unavailable records omit the input fingerprint needed
				// to distinguish opaque mutations from one another.
				if p.Result.ReasonCode == ReasonUnsupportedMutation {
					return nil
				}
				key := fmt.Sprintf("%s\x00%s\x00%d\x00%s", s.SessionID, p.Result.ActionKey, revision, p.At.UTC().Format(time.RFC3339Nano))
				legacy.ID = "D-" + strings.ToUpper(driftDigest(key)[:16])
			}
			pending = append(pending, legacy)
		}
	}
	d := Drift{PendingQuestions: pending}
	boundDriftReplies(&d)
	return d.PendingQuestions
}

// InRunDriftQuestions are the open questions asked during the current run,
// in opening order (all of them in a state without a run start).
func InRunDriftQuestions(s State) []DriftPending {
	return slices.DeleteFunc(PendingDriftQuestions(s), func(p DriftPending) bool { return p.At.Before(s.Run.StartedAt) })
}

func recordDriftQuestion(s *State, r DriftResult, question string, now time.Time) *DriftPending {
	if DriftDeclined(*s, r) {
		return nil
	}
	d := &s.Drift
	d.PendingQuestions = PendingDriftQuestions(*s)
	for i, p := range d.PendingQuestions {
		if p.Result.ActionKey == r.ActionKey {
			if p.Result.OccurrenceID == "" {
				p.Result.OccurrenceID = NewCheckOccurrenceID()
				d.PendingQuestions[i] = p
			}
			if p.Sequence == 0 {
				d.QuestionSequence = max(d.QuestionSequence, d.DecisionRevision) + 1
				p.Sequence = d.QuestionSequence
				d.PendingQuestions[i] = p
				d.DecisionRevision++
			}
			syncDriftQuestion(d)
			return &p
		}
	}
	// DecisionRevision also survives older readers that do not retain the
	// presentation counter, preventing a later action from reusing its label.
	d.QuestionSequence = max(d.QuestionSequence, d.DecisionRevision) + 1
	if r.OccurrenceID == "" {
		r.OccurrenceID = NewCheckOccurrenceID()
	}
	p := DriftPending{
		Sequence: d.QuestionSequence,
		ID:       "D-" + strings.ToUpper(NewUID()[:16]), Result: r,
		Question: cleanText(question, maxQuestionRunes), At: now.UTC().Round(0),
	}
	if single := (Drift{PendingQuestions: []DriftPending{p}, PendingQuestion: &p}); driftReplyBytes(single) > maxDriftReplyData {
		syncDriftQuestion(d)
		return nil
	}
	d.PendingQuestions = append(d.PendingQuestions, p)
	d.DecisionRevision++
	boundDriftReplies(d)
	if d.PendingQuestion != nil && d.PendingQuestion.ID == p.ID {
		return d.PendingQuestion
	}
	return nil
}

func syncDriftQuestion(d *Drift) {
	d.PendingQuestion = nil
	if n := len(d.PendingQuestions); n > 0 {
		d.PendingQuestion = &d.PendingQuestions[n-1]
	}
}

func retireDriftQuestion(s *State, actionKey string) {
	d := &s.Drift
	d.PendingQuestions = slices.DeleteFunc(PendingDriftQuestions(*s), func(p DriftPending) bool {
		return p.Result.ActionKey == actionKey
	})
	syncDriftQuestion(d)
}

// ClearDriftQuestions retires every question after the underlying goal or
// enforcement mode changes, keeping a closing receipt for each. Receipts
// still recognize a submitted reply.
func ClearDriftQuestions(s *State) {
	d := &s.Drift
	if d.PendingQuestion != nil || len(d.PendingQuestions) != 0 {
		d.DecisionRevision++
	}
	closeDriftQuestions(s, func(DriftPending) bool { return false })
	d.PendingQuestion, d.PendingQuestions = nil, nil
}

// closeDriftQuestions drops every stored question keep rejects, keeping a
// receipt for each one the developer was asked, whose form says why it
// closed: the goal completed, the goal moved past its revision, or neither
// (drift stopped asking).
func closeDriftQuestions(s *State, keep func(DriftPending) bool) {
	d := &s.Drift
	goal := s.EffectiveGoal()
	now := nowFn().UTC().Round(0)
	var kept []DriftPending
	closed := false
	for _, p := range d.PendingQuestions {
		if keep(p) {
			kept = append(kept, p)
			continue
		}
		if !driftQuestionID.MatchString(p.ID) || p.Result.ActionKey == "" || !p.Result.Asks() {
			continue
		}
		form := DriftClosedModeChanged
		switch {
		case goal.Status == GoalComplete:
			form = DriftClosedGoalComplete
		case p.Result.GoalRevision != goal.Revision:
			form = DriftClosedGoalChanged
		}
		d.Receipts = append(d.Receipts, receiptOf(p, form, now))
		closed = true
	}
	if !closed && len(kept) == len(d.PendingQuestions) {
		return
	}
	d.PendingQuestions = kept
	boundDriftReplies(d)
}

// closeStaleDriftQuestions closes the questions about a goal revision the
// session has moved past, or about a goal it completed: they can no longer
// be answered, and the next rewrite would drop them without a trace.
func closeStaleDriftQuestions(s *State) {
	goal := s.EffectiveGoal()
	closeDriftQuestions(s, func(p DriftPending) bool {
		return goal.Status != GoalComplete && p.Result.GoalRevision == goal.Revision
	})
}

func driftReplyBytes(d Drift) int {
	data, _ := json.Marshal(struct {
		Legacy   *DriftPending  `json:"pending_question,omitempty"`
		Pending  []DriftPending `json:"pending_questions,omitempty"`
		Receipts []DriftReceipt `json:"receipts,omitempty"`
	}{d.PendingQuestion, d.PendingQuestions, d.Receipts})
	return len(data)
}

func boundDriftReplies(d *Drift) {
	if n := len(d.PendingQuestions); n > maxDriftQuestions {
		d.PendingQuestions = d.PendingQuestions[n-maxDriftQuestions:]
	}
	if n := len(d.Receipts); n > maxDriftReceipts {
		retireDriftReceipts(d, n-maxDriftReceipts)
	}
	for {
		syncDriftQuestion(d)
		if driftReplyBytes(*d) <= maxDriftReplyData {
			return
		}
		// A closing receipt is history only, so it goes before a question
		// still waiting; an answer keeps today's oldest-first order.
		if len(d.Receipts) > 0 && (slices.ContainsFunc(d.Receipts, DriftReceipt.Closed) || len(d.PendingQuestions) == 0 || d.Receipts[0].At.Before(d.PendingQuestions[0].At)) {
			retireDriftReceipts(d, 1)
		} else {
			d.PendingQuestions = d.PendingQuestions[1:]
		}
	}
}

// retireDriftReceipts drops n receipts: closing receipts first, oldest first,
// because they recognized no reply, and only then the oldest answers. Only a
// retired answer leaves a gap in the replay guard and the approval history,
// so closing receipts never push an answer out while any of them remain.
func retireDriftReceipts(d *Drift, n int) {
	closing := 0
	for _, receipt := range d.Receipts {
		if receipt.Closed() {
			closing++
		}
	}
	closing = min(n, closing)
	answers := n - closing
	kept := make([]DriftReceipt, 0, len(d.Receipts)-n)
	for _, receipt := range d.Receipts {
		switch {
		case receipt.Closed() && closing > 0:
			closing--
		case !receipt.Closed() && answers > 0:
			answers--
			if receipt.At.After(d.ReceiptHistoryGapAt) {
				d.ReceiptHistoryGapAt = receipt.At
			}
			d.ReceiptsRetired = true
		default:
			kept = append(kept, receipt)
		}
	}
	d.Receipts = kept
}

// DriftDeclined reports whether the developer declined this action at its
// current goal revision. A retry can deny without reopening the question.
func DriftDeclined(s State, r DriftResult) bool {
	for _, receipt := range s.Drift.Receipts {
		if receipt.Form == DriftAckDecline && receipt.ActionKey == r.ActionKey && receipt.GoalRevision == r.GoalRevision {
			return true
		}
	}
	return false
}

// ResolveDrift matches and applies a reply inside the caller's UpdateCtx.
// Every other outcome leaves approvals, questions and goals unchanged.
func ResolveDrift(s *State, req DriftReply) DriftResolution {
	req.QuestionID = strings.ToUpper(req.QuestionID)
	req.Form = strings.ToLower(req.Form)
	req.Reason = strings.TrimSpace(req.Reason)
	out := DriftResolution{QuestionID: req.QuestionID, Form: req.Form, GoalRevision: req.GoalRevision}
	reject := func(status, line string) DriftResolution {
		out.Status, out.Line = status, line
		return out
	}
	switch req.Form {
	case DriftAckOnce, DriftAckException, DriftAckWrong, DriftAckTask, DriftAckDecline:
	default:
		return reject(DriftInvalid, "OpenBox: choose once, exception, wrong, task or decline.")
	}
	if s.SessionID == "" || req.SessionID != s.SessionID ||
		(req.QuestionID != "" && !driftQuestionID.MatchString(req.QuestionID)) ||
		(req.ExplicitID && req.QuestionID == "") {
		return reject(DriftInvalid, "OpenBox: reply to a question in this session.")
	}
	if utf8.RuneCountInString(req.Reason) > MaxAckReason {
		return reject(DriftTooLong, "OpenBox: keep the reply reason within 500 characters.")
	}
	if req.Fingerprint == "" {
		req.Fingerprint = DriftReplyFingerprint(req.Form + " " + req.Reason)
	}
	// The caller's fingerprint is an opaque discriminator, never stored raw.
	fingerprint := driftDigest(req.Fingerprint)
	event := ""
	if req.EventID != "" {
		event = driftDigest(req.EventID)
	}
	for _, prior := range s.Drift.Receipts {
		if prior.Closed() {
			continue
		}
		sameID := req.ExplicitID && req.QuestionID == prior.QuestionID
		sameEvent := event != "" && event == prior.EventDigest
		sameReply := fingerprint == prior.Fingerprint
		unboundReplay := sameReply && !req.ExplicitID && (event == "" || prior.EventDigest == "")
		if !sameID && !sameEvent && !unboundReplay {
			continue
		}
		if prior.Form != req.Form || !sameReply || (req.ExplicitID && !sameID) {
			return reject(DriftConflicting, "OpenBox: that reply conflicts with an answer already recorded.")
		}
		out.QuestionID, out.GoalRevision = prior.QuestionID, prior.GoalRevision
		return reject(DriftAlreadyApplied, "OpenBox: that answer was already recorded for "+prior.QuestionID+".")
	}
	if req.GoalRevision != s.EffectiveGoal().Revision {
		return reject(DriftStale, "OpenBox: the session goal changed. Reply to a current drift question.")
	}
	pending := PendingDriftQuestions(*s)
	if !req.ExplicitID {
		// A reply that names no question answers a pause the developer is
		// looking at: one asked in this run. An older question stays open
		// until a reply names it, so an answer meant for the latest pause, or
		// a later unrelated "reply Allow once", never approves an earlier,
		// unseen action. An interpreter's pick is not the developer naming
		// it: it is held to the same line.
		inRun := InRunDriftQuestions(*s)
		if len(inRun) == 0 && len(pending) > 0 {
			out.Open = driftActionNames(pending)
			return reject(DriftAmbiguous, "OpenBox: that drift question was asked before your last message; name the action your reply is for: "+
				strings.Join(out.Open, "; ")+".")
		}
		pending = inRun
	}
	if req.QuestionID == "" {
		// With more than one open in this run a reply that names none could
		// mean any of them, so it answers none and the developer is shown
		// each one's label.
		if len(pending) > 1 {
			out.Open = driftActionNames(pending)
			return reject(DriftAmbiguous, "OpenBox: "+strconv.Itoa(len(pending))+" actions are waiting for an answer: "+
				strings.Join(out.Open, "; ")+". Name the action your reply is for, for example \""+
				driftActionLabel(pending[len(pending)-1])+": Allow once\".")
		}
		if len(pending) == 1 {
			req.QuestionID = pending[0].ID
		}
	}
	i := slices.IndexFunc(pending, func(p DriftPending) bool { return p.ID == req.QuestionID })
	if i < 0 {
		return reject(DriftStale, "OpenBox: that drift question is no longer open.")
	}
	if s.Drift.ReceiptsRetired && !req.ExplicitID {
		return reject(DriftAmbiguous, "OpenBox: include the current question ID so an earlier reply cannot be reused.")
	}
	p := pending[i]
	out.QuestionID = p.ID
	// An exception for another pending question can supersede this one.
	if req.Form != DriftAckTask && req.Form != DriftAckDecline && !Unconfirmed(*s, p.Result, p.Result.ActionKey).Asks() {
		return reject(DriftStale, "OpenBox: that action already has an approval. Ask the agent to retry.")
	}
	var line string
	// The answer's grants are signed as they are made; a failure part-way
	// (the key is unavailable) restores s, so nothing is recorded.
	err := answerAtomically(s, func() error {
		var err error
		if req.Form != DriftAckTask {
			line, err = applyDriftConfirmation(s, req.Form, cleanText(req.Reason, MaxAckReason), p.Result)
			if err == nil {
				retireDriftQuestion(s, p.Result.ActionKey)
			}
			return err
		}
		if line, err = applyDriftTask(s, req.Reason, req.Patch, p.Result); err != nil {
			return err
		}
		// This answer moved the goal, which closed every open question;
		// its own receipt below records this one, not a closing one.
		s.Drift.Receipts = slices.DeleteFunc(s.Drift.Receipts, func(r DriftReceipt) bool {
			return r.Closed() && r.QuestionID == p.ID
		})
		return nil
	})
	switch {
	case errors.Is(err, approvalsig.ErrNeedsConfirmation):
		out.Err = err
		return reject(DriftNeedsConfirmation, "OpenBox: this answer needs your confirmation outside the agent chat; nothing was recorded yet.")
	case errors.Is(err, errNotSigned):
		return reject(DriftNotSigned, notSignedDriftLine(err))
	case err != nil:
		return reject(DriftInvalid, "OpenBox: "+strings.TrimSuffix(err.Error(), ".")+".")
	}
	receipt := receiptOf(p, req.Form, time.Now().UTC().Round(0))
	receipt.GoalRevision, receipt.EventDigest, receipt.Fingerprint = req.GoalRevision, event, fingerprint
	receipt.DecisionRationale = req.DecisionRationale
	s.Drift.Receipts = append(s.Drift.Receipts, receipt)
	s.Drift.DecisionRevision++
	boundDriftReplies(&s.Drift)
	out.Status, out.Line = DriftApplied, line
	return out
}

// RecordAuthorizedDriftOnce retires a question after its external one-use
// approval has been consumed. The receipt does not create another grant.
func RecordAuthorizedDriftOnce(s *State, used DriftReceipt, now time.Time) bool {
	for _, question := range PendingDriftQuestions(*s) {
		if question.ID != used.QuestionID || question.Result.GoalRevision != used.GoalRevision ||
			question.Result.ActionKey != used.ActionKey {
			continue
		}
		retireDriftQuestion(s, question.Result.ActionKey)
		s.Drift.Receipts = append(s.Drift.Receipts, receiptOf(question, DriftAckOnce, now.UTC().Round(0)))
		s.Drift.DecisionRevision++
		boundDriftReplies(&s.Drift)
		return true
	}
	return false
}
