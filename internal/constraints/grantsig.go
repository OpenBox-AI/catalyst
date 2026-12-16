package constraints

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// The developer's answers that let a call through are signed when OpenBox
// accepts them (approvalsig): an acknowledgement's latch, suppression or
// override, a drift answer's confirmation, a continue answer to a
// question. A held pass is signed when the hook holds the call. Every
// reader counts a record only when its signature checks for this state's
// session, so a record written into the session file by anything else, an
// edited one, or one copied from another session, grants nothing: the call
// is asked or blocked as if it were not there.
//
// Every record an acknowledgement makes, a drift exception, wrong or task
// answer's confirmations, and a continue answer are lasting: they are
// signed only after the developer's out-of-band confirmation of what the
// answer grants (sealAnswer), so a reply typed in the agent's chat alone
// cannot make one. A drift once grant and a held pass are signed by the
// hook (one exact call, bounded by the goal revision); they can be forged
// by anything that can run the hook's signer. A record OpenBox moves (a
// confirmation rebound to a new goal revision) is signed again only when its
// current signature checks and the move raises its goal revision and
// changes nothing else (approvalsig.Reseal, resealDrift), never confirmed
// again. No grant moves to another session: an adoption after /clear
// carries none.

// The signed record kinds.
const (
	sigLatch       = "constraints.latch"
	sigSuppression = "constraints.suppression"
	sigOverride    = "constraints.override"
	// sigDrift is a drift once grant or held pass; sigDriftLasting an
	// exception or task confirmation. The kind follows the scope, which the
	// signature covers, so a hook-signed once grant cannot be read as an
	// exception.
	sigDrift        = "constraints.drift_confirmation"
	sigDriftLasting = "constraints.drift_confirmation.lasting"
	sigAskAnswer    = "constraints.ask_answer"
	// sigCatalystBypass is the developer's Allow once for a Catalyst hard
	// block (a hold that bypasses a protection). It releases one attempt, but
	// it is signed only after the out-of-band confirmation, as a lasting
	// grant is: a reply typed in the agent's chat cannot make one.
	sigCatalystBypass = "constraints.catalyst_bypass"
	// sigCatalystQuestion is a Catalyst hard block's question as the hook
	// asked it: the exact action and what the system prompt shows for it.
	// The hook signs it, as it signs a held pass; a question whose
	// signature does not check is never shown for confirmation.
	sigCatalystQuestion = "constraints.catalyst_question"
)

// Of the lasting kinds only a drift confirmation is ever resealed, by its
// rebinding to a refined goal (resealDrift); the others are never moved, so
// any change to one is a new grant the developer confirms. Each reads in a
// consent window from its own signed fields (grantdescribe.go).
func init() {
	approvalsig.DeclareLasting(sigLatch, sigSuppression, sigOverride, sigDriftLasting, sigAskAnswer, sigCatalystBypass)
	approvalsig.RegisterKind(sigLatch, nil, describeLatch)
	approvalsig.RegisterKind(sigSuppression, nil, describeSuppression)
	approvalsig.RegisterKind(sigOverride, nil, describeOverride)
	approvalsig.RegisterKind(sigDriftLasting, resealDrift, describeDrift)
	approvalsig.RegisterKind(sigAskAnswer, nil, describeAskAnswer)
	approvalsig.RegisterKind(sigCatalystBypass, nil, describeCatalystBypass)
}

// confirmDriftTask is what a drift task answer's goal change is confirmed
// as: it widens what the session's work may touch, which is not itself a
// signed record but weakens protection all the same.
const confirmDriftTask = "constraints.drift_task"

// maxAnswerSummary bounds what the developer is shown to confirm, in runes.
const maxAnswerSummary = 200

// answerSeal gathers the lasting records of one developer answer, which
// are signed together after one confirmation (seal).
type answerSeal struct {
	recs []approvalsig.LastingRecord
	set  []func(sig string)
}

// add queues a record of kind with fields; set stores its signature.
func (a *answerSeal) add(kind string, fields any, set func(sig string)) {
	a.recs = append(a.recs, approvalsig.LastingRecord{Kind: kind, Fields: fields})
	a.set = append(a.set, set)
}

// seal signs every queued record once the developer confirmed summary. In
// a process that cannot confirm it returns the *approvalsig.NeedsConfirmation
// unchanged, for the caller to hand to the out-of-band confirmation; any
// other failure (the key is unavailable, the developer declined) is
// notSigned. Either way no signature is set, and the caller records nothing.
func (a *answerSeal) seal(summary string) error {
	sigs, err := approvalsig.SealConfirmedAll(boundSummary(summary), a.recs...)
	if err != nil {
		return confirmationError(err)
	}
	for i, sig := range sigs {
		a.set[i](sig)
	}
	return nil
}

// sealChange is seal for an answer that weakens protection by itself (a
// task answer widens the goal), so the developer confirms summary once
// whether or not the answer also makes records: with records, the one
// SealConfirmedAll asks; without, approvalsig.RequireConfirmation does, as
// kind.
func (a *answerSeal) sealChange(kind, summary string) error {
	if len(a.recs) > 0 {
		return a.seal(summary)
	}
	if err := approvalsig.RequireConfirmation(kind, boundSummary(summary)); err != nil {
		return confirmationError(err)
	}
	return nil
}

// confirmationError is a failed confirmation as the answer reports it: a
// *approvalsig.NeedsConfirmation unchanged, anything else (the key is
// unavailable, the developer declined) notSigned.
func confirmationError(err error) error {
	if errors.Is(err, approvalsig.ErrNeedsConfirmation) {
		return err
	}
	return notSigned(err)
}

// boundSummary is s on one line, at most maxAnswerSummary runes.
func boundSummary(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxAnswerSummary {
		return string(r[:maxAnswerSummary-1]) + "…"
	}
	return s
}

// quoted is a constraint's or label's text in quotes, shortened to keep a
// summary within bounds.
func quoted(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > 60 {
		text = string(r[:59]) + "…"
	}
	return `"` + text + `"`
}

// grantSession is the session a grant was given in. Every signed record
// names it, so a record copied into another session's state does not check.
type grantSession struct {
	Provider string `json:"provider"`
	Agent    string `json:"agent"`
	Checkout string `json:"checkout"`
	Session  string `json:"session"`
}

func sessionOf(s State) grantSession {
	return grantSession{Provider: s.Tool, Agent: s.AgentID, Checkout: s.ProjectRoot, Session: s.SessionID}
}

// latchFields is what a latch's signature covers.
type latchFields struct {
	Session       grantSession `json:"session"`
	ConstraintUID string       `json:"constraint_uid"`
	Revision      int          `json:"revision"`
	Reason        string       `json:"reason"`
	At            time.Time    `json:"at"`
}

func (l Latch) fields(s State) latchFields {
	return latchFields{Session: sessionOf(s), ConstraintUID: l.ConstraintUID, Revision: l.Revision, Reason: l.Reason, At: l.At.UTC()}
}

func (l Latch) valid(s State) bool { return approvalsig.Valid(sigLatch, l.fields(s), l.Sig) }

// suppressionFields is what a suppression's signature covers.
type suppressionFields struct {
	Session       grantSession `json:"session"`
	ConstraintUID string       `json:"constraint_uid"`
	Revision      int          `json:"revision"`
	CheckKind     string       `json:"check_kind"`
	Path          string       `json:"path"`
	Fingerprint   string       `json:"fingerprint"`
	Reason        string       `json:"reason"`
	At            time.Time    `json:"at"`
}

func (x Suppression) fields(s State) suppressionFields {
	return suppressionFields{Session: sessionOf(s), ConstraintUID: x.ConstraintUID, Revision: x.Revision, CheckKind: x.CheckKind,
		Path: x.Path, Fingerprint: x.Fingerprint, Reason: x.Reason, At: x.At.UTC()}
}

func (x Suppression) valid(s State) bool {
	return approvalsig.Valid(sigSuppression, x.fields(s), x.Sig)
}

// overrideFields is what an override's signature covers.
type overrideFields struct {
	Session       grantSession `json:"session"`
	Attempt       string       `json:"attempt"`
	ConstraintUID string       `json:"constraint_uid"`
	Reason        string       `json:"reason"`
	At            time.Time    `json:"at"`
}

func (o Override) fields(s State) overrideFields {
	return overrideFields{Session: sessionOf(s), Attempt: o.Attempt, ConstraintUID: o.ConstraintUID, Reason: o.Reason, At: o.At.UTC()}
}

func (o Override) valid(s State) bool { return approvalsig.Valid(sigOverride, o.fields(s), o.Sig) }

// driftFields is what a drift confirmation's signature covers: its scope
// and what it matches, and for a held pass the exact call and what that
// call is flagged for. Pending, a marker the hook clears when the held
// call's answer is final, is not covered.
type driftFields struct {
	Session      grantSession  `json:"session"`
	Scope        string        `json:"scope"`
	Kind         string        `json:"kind"`
	Dir          string        `json:"dir"`
	ActionKey    string        `json:"action_key"`
	GoalRevision int           `json:"goal_revision"`
	Segment      int           `json:"segment"`
	Reason       string        `json:"reason"`
	Label        string        `json:"label"`
	At           time.Time     `json:"at"`
	Attempt      string        `json:"attempt"`
	Signals      []DriftSignal `json:"signals"`
	Unavailable  bool          `json:"unavailable"`
}

func (c DriftConfirmation) fields(s State) driftFields {
	return driftFields{Session: sessionOf(s), Scope: c.Scope, Kind: c.Kind, Dir: c.Dir, ActionKey: c.ActionKey,
		GoalRevision: c.GoalRevision, Segment: c.Segment, Reason: c.Reason, Label: c.Label, At: c.At.UTC(),
		Attempt: c.Attempt, Signals: c.Signals, Unavailable: c.Unavailable}
}

// kind is the confirmation's record kind: an exception or task
// confirmation is lasting, a once grant or held pass is not.
func (c DriftConfirmation) kind() string {
	if c.Scope == ScopeException || c.Scope == ScopeTask {
		return sigDriftLasting
	}
	return sigDrift
}

func (c DriftConfirmation) valid(s State) bool {
	return approvalsig.Valid(c.kind(), c.fields(s), c.Sig)
}

// sealed is a once grant or held pass signed for s's session. A lasting
// confirmation is signed only through an answerSeal.
func (c DriftConfirmation) sealed(s State) (DriftConfirmation, error) {
	sig, err := approvalsig.Seal(c.kind(), c.fields(s))
	c.Sig = sig
	return c, err
}

// askAnswerFields is what a continue answer's signature covers: the exact
// call the question was about and the answer. ReservedBy and Superseded,
// which the hook sets after the answer, are not covered.
type askAnswerFields struct {
	Session         grantSession `json:"session"`
	ID              string       `json:"id"`
	RuleUID         string       `json:"rule_uid"`
	RuleRevisionUID string       `json:"rule_revision_uid"`
	Method          string       `json:"method"`
	Path            string       `json:"path"`
	Fingerprint     string       `json:"fingerprint"`
	InputDigest     string       `json:"input_digest"`
	Answer          string       `json:"answer"`
	AnsweredAt      time.Time    `json:"answered_at"`
}

func (r AskRecord) answerFields(s State) askAnswerFields {
	return askAnswerFields{Session: sessionOf(s), ID: r.ID, RuleUID: r.RuleUID, RuleRevisionUID: r.RuleRevisionUID,
		Method: r.Method, Path: r.Path, Fingerprint: r.Fingerprint, InputDigest: r.InputDigest,
		Answer: r.Answer, AnsweredAt: r.AnsweredAt.UTC()}
}

// AskContinued reports whether r carries the developer's continue answer,
// signed for s's session: the only answer that lets a call through.
func AskContinued(s State, r AskRecord) bool {
	return r.Answer == AskContinue && approvalsig.Valid(sigAskAnswer, r.answerFields(s), r.AnswerSig)
}

// askAnswer is r's answer as it counts: a continue answer whose signature
// does not check is no answer at all. A stop answer grants nothing and is
// never signed.
func askAnswer(s State, r AskRecord) string {
	if r.Answer == AskContinue && !AskContinued(s, r) {
		return ""
	}
	return r.Answer
}

// catalystBypassFields is what the signature on the developer's Allow once
// for a Catalyst hard block covers: the session, the question, the exact
// action, evaluation and findings it releases, the protection it bypasses
// (cut, its digest and its short label), what the developer was shown the
// action as (the subject), when it lapses, and the nonce its spend is
// recorded by. Refs, Thread, Tool and the event digest, which only link the
// answer on the timeline, are not covered; neither is Spent, which the retry
// sets and the spent list (CatalystChat.Spent) backs.
type catalystBypassFields struct {
	Session      grantSession `json:"session"`
	QuestionID   string       `json:"question_id"`
	Sequence     uint64       `json:"sequence"`
	Action       string       `json:"action"`
	Basis        string       `json:"basis"`
	Findings     string       `json:"findings"`
	GoalRevision int          `json:"goal_revision"`
	Bypass       string       `json:"bypass"`
	BypassDigest string       `json:"bypass_digest"`
	Protection   string       `json:"protection"`
	Subject      string       `json:"subject"`
	At           time.Time    `json:"at"`
	Expires      time.Time    `json:"expires"`
	// Nonce is drawn afresh where the receipt is made, so the confirmation
	// is not matched on it.
	Nonce string `json:"nonce" approval:"fresh"`
}

func (r CatalystReceipt) bypassFields(s State) catalystBypassFields {
	return catalystBypassFields{Session: sessionOf(s), QuestionID: r.QuestionID, Sequence: r.Sequence, Action: r.Action, Basis: r.Basis,
		Findings: r.Findings, GoalRevision: r.GoalRevision, Bypass: r.Bypass, BypassDigest: r.BypassDigest, Protection: r.Protection,
		Subject: r.Subject, At: r.At.UTC(), Expires: r.Expires.UTC(), Nonce: r.Nonce}
}

// catalystQuestionFields is what the hook's signature on a hard block's
// question covers: the session, the question, the exact action, evaluation
// and findings, the protection, and the subject the system prompt shows for
// them. Summary, Tool, Refs and Thread, which the system prompt does not
// show, are not covered.
type catalystQuestionFields struct {
	Session      grantSession `json:"session"`
	ID           string       `json:"id"`
	Sequence     uint64       `json:"sequence"`
	Action       string       `json:"action"`
	Basis        string       `json:"basis"`
	Findings     string       `json:"findings"`
	GoalRevision int          `json:"goal_revision"`
	Bypass       string       `json:"bypass"`
	BypassDigest string       `json:"bypass_digest"`
	Protection   string       `json:"protection"`
	Subject      string       `json:"subject"`
	At           time.Time    `json:"at"`
}

func (q CatalystQuestion) questionFields(s State) catalystQuestionFields {
	return catalystQuestionFields{Session: sessionOf(s), ID: q.ID, Sequence: q.Sequence, Action: q.Action, Basis: q.Basis, Findings: q.Findings,
		GoalRevision: q.GoalRevision, Bypass: q.Bypass, BypassDigest: q.BypassDigest, Protection: q.Protection, Subject: q.Subject, At: q.At.UTC()}
}

// subjectSigned reports a hard block's question signed, as the hook asked
// it, for s's session.
func (q CatalystQuestion) subjectSigned(s State) bool {
	return q.Bypass != "" && approvalsig.Valid(sigCatalystQuestion, q.questionFields(s), q.SubjectSig)
}

// errCatalystQuestionUnverified is a hard block's Allow once refused because
// its question's signature does not check.
var errCatalystQuestionUnverified = errors.New("the held action's question does not match what OpenBox asked, so it cannot be confirmed; retry the action to be asked again")

// bypassConfirmed reports an Allow once for a hard block signed, after the
// developer's out-of-band confirmation, for s's session.
func (r CatalystReceipt) bypassConfirmed(s State) bool {
	return r.Bypass != "" && approvalsig.Valid(sigCatalystBypass, r.bypassFields(s), r.Sig)
}

// errNotSigned wraps a signing failure: the answer was not recorded.
var errNotSigned = errors.New("the answer could not be signed")

// notSigned is the one-line error for an answer refused because its grant
// could not be signed (the key is unavailable).
func notSigned(err error) error {
	return fmt.Errorf("%w: %w", errNotSigned, err)
}

// answerAtomically runs apply on s and, when it fails, puts s back exactly
// as it was (its stored encoding), so a signing failure part-way through an
// answer leaves no goal, question or grant changed.
func answerAtomically(s *State, apply func() error) error {
	saved, err := json.Marshal(s)
	if err != nil {
		return err
	}
	applyErr := apply()
	if applyErr == nil {
		return nil
	}
	var back State
	if err := json.Unmarshal(saved, &back); err != nil {
		return errors.Join(applyErr, err)
	}
	back.SessionID, back.Tool, back.AgentID, back.ProjectRoot, back.UpdatedAt = s.SessionID, s.Tool, s.AgentID, s.ProjectRoot, s.UpdatedAt
	*s = back
	return applyErr
}
