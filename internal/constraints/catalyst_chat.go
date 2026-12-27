package constraints

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// A Catalyst hold with autonomous judging off is a numbered question in the
// coding-agent chat, and the developer's typed answer is a receipt. The
// question shares the drift questions' "Action N" numbering
// (Drift.QuestionSequence), so one label never names two actions in a
// session. An Allow once receipt releases exactly one attempt of the exact
// action under the exact evaluation it was asked for, within
// CatalystReceiptLife; it is spent by that attempt. A No receipt keeps the
// exact action denied under the current goal.
//
// The list lives beside the drift questions rather than inside them: a
// drift answer can grant a lasting exception, and an older engine that read
// a Catalyst hold as a drift question could grant one for it. An older
// engine ignores catalyst_chat, and one that saves the state drops it, which
// only asks again.
//
// A hard block (a hold that bypasses a protection, CatalystQuestion.Bypass)
// is never released by the chat alone: anything that can run the prompt
// hook can type into it, including a coding-agent CLI the agent started
// itself. Its explicit Allow once is signed (sigCatalystBypass) only after
// the developer's out-of-band confirmation, and a receipt whose signature
// does not check for this session releases nothing. The signature covers a
// random nonce, and the spend records the nonce in the session's spent list
// until the receipt would have lapsed: a receipt copied beside itself, or one
// whose spent mark was cleared, does not release a second attempt. The state
// file is the agent account's own, so a writer who saved the file before the
// spend and restores all of it can still replay the receipt until it
// lapses; only a store the agent cannot write would close that.
//
// "Action N: Wrong" is the developer saying the hold itself was mistaken. It
// is a label, not an answer: it is kept beside the answers
// (CatalystChat.Wrong), never among the Receipts, so it neither consumes the
// question nor conflicts with its Allow once or No, in either order, and it
// releases nothing. It is traced as a check.label with LabelChatWrong, a
// value every count, flag and corpus export ignores (CheckLabelOf): anything
// typed in the chat can be typed by a process the agent started, so it counts
// toward nothing until the developer confirms it outside the chat with
// `openbox checks wrong`. No reply text is kept.

// Catalyst chat answer forms.
const (
	CatalystOnce    = "once"
	CatalystDecline = "decline"
)

// Catalyst chat resolution statuses.
const (
	CatalystApplied        = "applied"
	CatalystAlreadyApplied = "already_applied"
	CatalystConflicting    = "conflicting"
	CatalystStale          = "stale"
	CatalystInvalid        = "invalid"
	// CatalystNeedsExplicit is an Allow once for a hold that bypasses a
	// protection, given without the explicit "Action N: Allow once" form.
	CatalystNeedsExplicit = "needs_explicit"
	// CatalystNeedsConfirmation is an explicit Allow once for a hold that
	// bypasses a protection, in a process that cannot confirm it out of
	// band (a hook), or one the developer did not confirm. Nothing was
	// recorded; Err says why.
	CatalystNeedsConfirmation = "needs_confirmation"
	// CatalystUnverified is an Allow once for a hard block whose question's
	// signature does not check: what the system prompt would show cannot be
	// trusted, so nothing is shown or recorded.
	CatalystUnverified = "unverified"
)

const (
	// CatalystReceiptLife is how long an Allow once answer waits for its
	// retry.
	CatalystReceiptLife  = 10 * time.Minute
	maxCatalystQuestions = 16
	// maxCatalystReceipts bounds the Allow once answers kept; recorded
	// declines are not counted (pruneCatalystChat).
	maxCatalystReceipts = 32
	maxCatalystRefs     = 8
	// maxCatalystSpends bounds the spent hard-block nonces kept; each is
	// one out-of-band confirmation, and each lapses with its receipt.
	maxCatalystSpends     = 64
	maxCatalystSummary    = 600
	maxCatalystBypassText = 200
	// MaxCatalystSubject bounds a hard block's subject, in runes: the caller
	// fits the action within it, marking anything it cuts, so the stored
	// subject is never cut again here.
	MaxCatalystSubject = 130
	// MaxCatalystProtection bounds the short protection label the system
	// prompt names, in runes.
	MaxCatalystProtection = 44
	// MaxCatalystConfirmSummary bounds the system prompt's text, in runes:
	// the label, the subject and the protection label always fit, so the
	// action is never cut by the prompt's own limit.
	MaxCatalystConfirmSummary = 215
	// maxCatalystHeld bounds the checks a question names for its label.
	maxCatalystHeld = 8
	// maxCatalystHeldText bounds a held check's or rule's name, in runes.
	maxCatalystHeldText = 120
	// maxCatalystWrong bounds the chat labels kept, oldest dropped first:
	// they only tell a repeated label from a new one.
	maxCatalystWrong = 32
	// maxCatalystClosed bounds the closed questions kept until the developer
	// is told, and maxCatalystClosedText each one's summary, in runes.
	maxCatalystClosed     = 32
	maxCatalystClosedText = 200
	// MaxCatalystAct bounds the short form of a held action, in bytes.
	MaxCatalystAct = 120
)

// MaxCatalystQuestions is the most questions that wait at the same time.
const MaxCatalystQuestions = maxCatalystQuestions

// CatalystChat is the session's Catalyst chat questions and their answers.
// PromptAt is when the main session's last typed prompt arrived while a
// question was open (MarkCatalystPrompt): a reply that names no action
// answers only a question asked after it (CatalystBareAnswerable).
type CatalystChat struct {
	Questions []CatalystQuestion `json:"questions,omitempty"`
	Receipts  []CatalystReceipt  `json:"receipts,omitempty"`
	PromptAt  time.Time          `json:"prompt_at,omitzero"`
	// Spent are the nonces of the hard-block releases already spent, kept
	// until their receipts would have lapsed, apart from the receipts so
	// pruning or editing a receipt does not forget its spend.
	Spent []CatalystSpend `json:"spent,omitempty"`
	// Wrong are the developer's "Action N: Wrong" labels, apart from the
	// answers: a label consumes no question and conflicts with no answer.
	Wrong []CatalystWrong `json:"wrong,omitempty"`
	// Closed are the questions that closed with no answer and that the
	// developer was not told about yet, and ClosedMore counts those past the bound.
	Closed     []CatalystClosed `json:"closed,omitempty"`
	ClosedMore int              `json:"closed_more,omitempty"`
	// Unasked is set when an action was blocked without a question because
	// the most questions were already waiting, until the developer is told.
	Unasked bool `json:"unasked,omitempty"`
}

// CatalystClosed is a question that closed with no answer, because the goal
// changed or, with Setting, because "Let my agent decide" changed.
type CatalystClosed struct {
	Sequence uint64 `json:"sequence"`
	Summary  string `json:"summary,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Act      string `json:"act,omitempty"`
	Setting  bool   `json:"setting,omitempty"`
}

// Label is how the question was named in chat.
func (c CatalystClosed) Label() string { return "Action " + strconv.FormatUint(c.Sequence, 10) }

// CatalystHeldCheck names one check that held the action: its group (the
// rule's source, the goal or security) and its rule or method, as the
// trace names them. A "Wrong" label is traced once for each.
type CatalystHeldCheck struct {
	Check string `json:"check"`
	Rule  string `json:"rule"`
}

// CatalystWrong is one recorded "Action N: Wrong" label. IDs are the label
// ids traced, one per held check in the question's order: `openbox checks
// wrong <id>` confirms one outside the chat. EventDigest makes a redelivered
// prompt label once. Nothing the developer typed is kept.
type CatalystWrong struct {
	Sequence    uint64    `json:"sequence"`
	QuestionID  string    `json:"question_id"`
	IDs         []string  `json:"ids"`
	EventDigest string    `json:"event_digest,omitempty"`
	At          time.Time `json:"at"`
}

// CatalystSpend is one spent hard-block release: its signed nonce and when
// its receipt lapses.
type CatalystSpend struct {
	Nonce   string    `json:"nonce"`
	Expires time.Time `json:"expires"`
}

// CatalystQuestion is one held action waiting for the developer's answer.
// Action is TextHash of the tool name and its exact native input, Basis the
// evaluation basis and Findings a digest of the denying checks: an answer
// releases only an attempt with all three unchanged. Bypass names, in plain
// words, the protection a release bypasses; it is set for a hard block, which
// only the explicit "Action N: Allow once" form releases. Refs and Thread
// link the hold, the answer and the retry on the timeline.
type CatalystQuestion struct {
	ID           string `json:"id"`
	Sequence     uint64 `json:"sequence"`
	Action       string `json:"action"`
	Basis        string `json:"basis"`
	Findings     string `json:"findings"`
	GoalRevision int    `json:"goal_revision"`
	Bypass       string `json:"bypass,omitempty"`
	Tool         string `json:"tool,omitempty"`
	Summary      string `json:"summary,omitempty"`
	// Reason says what is held and why, in fixed text. It is a field of its
	// own because Summary also names the folder, whose name the agent can
	// choose. A question saved by an earlier version has none.
	Reason string `json:"reason,omitempty"`
	// Subject is what the developer confirms a hard block's release for:
	// the tool, its redacted command (cut in the middle, marked, when long)
	// or every file it changes, and the directory; for a private session,
	// structural labels only.
	Subject string `json:"subject,omitempty"`
	// Protection is the short label of the protection a hard block's
	// release bypasses, as the system prompt names it.
	Protection string `json:"protection,omitempty"`
	// BypassDigest is TextHash of the full protection text, which Bypass
	// keeps only cut: a release is matched to the hold on it.
	BypassDigest string `json:"bypass_digest,omitempty"`
	// SubjectSig signs a hard block's question as the hook asked it
	// (catalystQuestionFields): the action, its subject and the protection.
	// Only a question whose signature checks is shown in the system prompt,
	// so an edit to the session file cannot change what the developer reads.
	SubjectSig string `json:"subject_sig,omitempty"`
	// Held are the checks that held the action, for a "Wrong" label.
	Held   []CatalystHeldCheck `json:"held,omitempty"`
	Refs   []string            `json:"refs,omitempty"`
	Thread string              `json:"thread,omitempty"`
	// Origin is the tool call that first held the action under this
	// question: each later hold of the same action reports the same finding
	// references, derived from it, until the question is answered.
	Origin string    `json:"origin,omitempty"`
	At     time.Time `json:"at"`
	// Autonomous marks a question asked while autonomous judging was ON,
	// beside the acting agent's own review. The agent may never have shown
	// it to the developer, so only the explicit "Action N: ..." form answers
	// it.
	Autonomous bool `json:"autonomous,omitempty"`
	// Same joins questions about one action whose description changed. It
	// is empty when they are not joined, and it never releases anything.
	Same string `json:"same,omitempty"`
	// Act is a short, redacted form of the held command or edit, which tells
	// the developer apart questions with the same Summary. It is empty for a
	// private action. It stays in this file and in the chat. No record of the
	// question has it, and a Stop message that a tool returns as a prompt is
	// not sent to Core as one (IsReviewText). OpenBox's own local trace of the
	// hook's input and output holds the message, as it holds the command. It
	// decides nothing.
	Act string `json:"act,omitempty"`
	// ListedAt is when a Stop message last showed the question.
	ListedAt time.Time `json:"listed_at,omitzero"`
	// AgentMay is set when the agent may settle the hold itself. Such a
	// question only gives the developer a way to answer first: a Stop does
	// not list it, and it takes no place from one that waits for a person.
	AgentMay bool `json:"agent_may,omitempty"`
}

// Label is how the developer names the question in chat.
func (q CatalystQuestion) Label() string { return "Action " + strconv.FormatUint(q.Sequence, 10) }

// CatalystReceipt is the developer's recorded answer to a question.
type CatalystReceipt struct {
	QuestionID   string `json:"question_id"`
	Sequence     uint64 `json:"sequence"`
	Action       string `json:"action"`
	Basis        string `json:"basis"`
	Findings     string `json:"findings"`
	GoalRevision int    `json:"goal_revision"`
	Form         string `json:"form"`
	Bypass       string `json:"bypass,omitempty"`
	BypassDigest string `json:"bypass_digest,omitempty"`
	Subject      string `json:"subject,omitempty"`
	Protection   string `json:"protection,omitempty"`
	Tool         string `json:"tool,omitempty"`
	// Held are the answered question's held checks: a "Wrong" label given
	// after the answer names them.
	Held        []CatalystHeldCheck `json:"held,omitempty"`
	Refs        []string            `json:"refs,omitempty"`
	Thread      string              `json:"thread,omitempty"`
	EventDigest string              `json:"event_digest,omitempty"`
	At          time.Time           `json:"at"`
	Expires     time.Time           `json:"expires,omitzero"`
	Spent       time.Time           `json:"spent,omitzero"`
	// Sig signs an Allow once for a hard block (catalystBypassFields), made
	// only after the developer's out-of-band confirmation. Nonce, which it
	// covers, tells this release from a copy of it once it is spent.
	Sig   string `json:"sig,omitempty"`
	Nonce string `json:"nonce,omitempty"`
}

// CatalystAnswer is a developer's typed answer. Explicit marks the
// "Action N: ..." form (or a bound dialog answer); EventID is the provider's
// identity of the prompt, which makes a redelivered prompt answer once.
type CatalystAnswer struct {
	SessionID  string
	QuestionID string
	Explicit   bool
	Form       string
	EventID    string
}

// CatalystResolution is AnswerCatalyst's outcome. Question is the question
// answered, or the one the answer was refused for. Err is set with
// CatalystNeedsConfirmation: the *approvalsig.NeedsConfirmation a hook gets,
// for the caller to hand to the out-of-band confirmation, or why the
// confirmation or the signature failed.
type CatalystResolution struct {
	Status   string
	Question CatalystQuestion
	Receipt  CatalystReceipt
	Err      error
}

// OpenCatalystQuestions are the questions still waiting for an answer under
// the current goal, oldest first.
func OpenCatalystQuestions(s State) []CatalystQuestion {
	revision := s.EffectiveGoal().Revision
	var open []CatalystQuestion
	for _, q := range s.CatalystChat.Questions {
		if q.GoalRevision == revision && q.Sequence > 0 && driftQuestionID.MatchString(q.ID) {
			open = append(open, q)
		}
	}
	return open
}

// InRunCatalystQuestions are the open questions asked during the current
// run that a reply naming no action may answer. A question asked beside the
// acting agent's own review is never among them: only its explicit label
// answers it.
func InRunCatalystQuestions(s State) []CatalystQuestion {
	return slices.DeleteFunc(OpenCatalystQuestions(s), func(q CatalystQuestion) bool { return q.Autonomous || q.At.Before(s.Run.StartedAt) })
}

// OpenCatalystQuestionFor is the open question already asked for exactly
// this action, basis and findings in the given review mode, if any.
func OpenCatalystQuestionFor(s State, action, basis, findings string, autonomous bool) (CatalystQuestion, bool) {
	for _, q := range OpenCatalystQuestions(s) {
		if q.Action == action && q.Basis == basis && q.Findings == findings && q.Autonomous == autonomous {
			return q, true
		}
	}
	return CatalystQuestion{}, false
}

// CloseCatalystQuestions drops the open questions for an action, and spends
// any unspent Allow once given for it, inside the caller's UpdateCtx: the
// acting agent decided it, so a later answer must not release a second
// attempt.
func CloseCatalystQuestions(s *State, action string, now time.Time) {
	c := &s.CatalystChat
	c.Questions = slices.DeleteFunc(c.Questions, func(q CatalystQuestion) bool {
		return q.Action == action
	})
	for i, r := range c.Receipts {
		if r.Action == action && r.Form == CatalystOnce && r.Spent.IsZero() {
			c.Receipts[i].Spent = now.UTC().Round(0)
		}
	}
}

// MarkCatalystPrompt records that a main-session prompt arrived while a
// question was open, inside the caller's UpdateCtx, whether or not the
// prompt answers anything.
func MarkCatalystPrompt(s *State, now time.Time) {
	s.CatalystChat.PromptAt = now.UTC().Round(0)
}

// CatalystBareAnswerable reports whether a reply that names no action may
// answer q: it is the first prompt since q was asked (no prompt marked after
// q.At, and q is in the current run), and no other question, Catalyst or
// drift, was numbered after it. The developer then has just been shown q and
// nothing else OpenBox asked; anything later needs the "Action N: ..." form.
// s is the state before the reply's own MarkCatalystPrompt.
func CatalystBareAnswerable(s State, q CatalystQuestion) bool {
	return q.At.After(s.CatalystChat.PromptAt) && !q.At.Before(s.Run.StartedAt) && q.Sequence == s.Drift.QuestionSequence
}

// AskCatalyst records q as an open question, or returns the open question
// already asked for the same action, basis and findings. An open question
// for the same action under another basis or findings is replaced, with a
// new number: its answer could not release this attempt. It reports false,
// asking nothing, when the developer already declined the action. With guided
// routing it also reports false when the most questions already wait: those
// stay, and Unasked records that this action has none.
func AskCatalyst(s *State, q CatalystQuestion, now time.Time) (CatalystQuestion, bool) {
	if q.Action == "" || CatalystDeclined(*s, q.Action) {
		return CatalystQuestion{}, false
	}
	pruneCatalystChat(s, now)
	q.BypassDigest = CatalystBypassDigest(q.Bypass)
	q.Summary = cleanText(q.Summary, maxCatalystSummary)
	q.Reason = cleanText(q.Reason, maxCatalystSummary)
	q.Act = cleanText(q.Act, MaxCatalystAct)
	q.Bypass = cleanText(q.Bypass, maxCatalystBypassText)
	q.Subject = cleanText(q.Subject, MaxCatalystSubject)
	q.Protection = cleanText(q.Protection, MaxCatalystProtection)
	q.Held = cleanHeldChecks(q.Held)
	c := &s.CatalystChat
	for i, open := range c.Questions {
		// A hard block's open question is asked again, under a new number,
		// when what the system prompt would show changed or its signature
		// no longer checks.
		same := open.GoalRevision == s.EffectiveGoal().Revision && open.Action == q.Action && open.Basis == q.Basis && open.Findings == q.Findings &&
			open.BypassDigest == q.BypassDigest && open.Subject == q.Subject && open.Protection == q.Protection && open.Autonomous == q.Autonomous
		if same && (q.Bypass == "" || open.subjectSigned(*s)) {
			// Each hold of the action links to the one answer.
			for _, ref := range q.Refs {
				if !slices.Contains(open.Refs, ref) {
					open.Refs = append(open.Refs, ref)
				}
			}
			if n := len(open.Refs); n > maxCatalystRefs {
				open.Refs = open.Refs[n-maxCatalystRefs:]
			}
			open.AgentMay = q.AgentMay
			c.Questions[i] = open
			return open, true
		}
	}
	c.Questions = slices.DeleteFunc(c.Questions, func(open CatalystQuestion) bool {
		return open.Action == q.Action || q.Same != "" && open.Same == q.Same && open.Thread == q.Thread
	})
	if devconfig.GuidedRouting() && !c.makeRoom(q.AgentMay) {
		return CatalystQuestion{}, false
	}
	d := &s.Drift
	d.QuestionSequence = max(d.QuestionSequence, d.DecisionRevision) + 1
	q.Sequence = d.QuestionSequence
	q.ID = "D-" + strings.ToUpper(NewUID()[:16])
	q.GoalRevision = s.EffectiveGoal().Revision
	if len(q.Refs) > maxCatalystRefs {
		q.Refs = q.Refs[:maxCatalystRefs]
	}
	q.At = now.UTC().Round(0)
	q.SubjectSig = ""
	if q.Bypass != "" {
		// Signed by the hook that derived the subject from the action. A
		// failure leaves it unsigned, and then the release cannot be
		// confirmed (CatalystUnverified): the hard block stays.
		q.SubjectSig, _ = approvalsig.Seal(sigCatalystQuestion, q.questionFields(*s))
	}
	c.Questions = append(c.Questions, q)
	if n := len(c.Questions); n > maxCatalystQuestions {
		c.Questions = c.Questions[n-maxCatalystQuestions:]
	}
	return q, true
}

// makeRoom reports whether one more question can be recorded. A question that
// waits for the developer is never dropped: when only such questions are left,
// the action gets none, and Unasked records it. A question that the agent may
// settle itself gives way.
func (c *CatalystChat) makeRoom(agentMay bool) bool {
	if len(c.Questions) < maxCatalystQuestions {
		return true
	}
	if i := slices.IndexFunc(c.Questions, func(q CatalystQuestion) bool { return q.AgentMay }); i >= 0 {
		c.Questions = slices.Delete(c.Questions, i, i+1)
		return true
	}
	c.Unasked = c.Unasked || !agentMay
	return false
}

// answerEvent identifies the prompt that gave an answer. A reply that is typed
// while the agent works carries the running turn's identity, so one identity
// can bring several replies. An answer that names its question is therefore
// bound to the question too. A bare answer names none and is bound to the
// prompt alone: the same prompt delivered again must not answer the next
// question.
func answerEvent(eventID, questionID string, explicit bool) string {
	switch {
	case eventID == "":
		return ""
	case explicit:
		return driftDigest(eventID + "\x00" + questionID)
	}
	return driftDigest(eventID)
}

// AnswerCatalyst records the developer's answer inside the caller's
// UpdateCtx. Only an applied answer changes the state.
func AnswerCatalyst(s *State, a CatalystAnswer, now time.Time) CatalystResolution {
	a.QuestionID = strings.ToUpper(a.QuestionID)
	out := CatalystResolution{Status: CatalystInvalid}
	if s.SessionID == "" || a.SessionID != s.SessionID || (a.Form != CatalystOnce && a.Form != CatalystDecline) || !driftQuestionID.MatchString(a.QuestionID) {
		return out
	}
	event := answerEvent(a.EventID, a.QuestionID, a.Explicit)
	for _, prior := range s.CatalystChat.Receipts {
		if prior.QuestionID != a.QuestionID && (event == "" || prior.EventDigest != event) {
			continue
		}
		out.Receipt = prior
		if prior.Form != a.Form || prior.QuestionID != a.QuestionID {
			out.Status = CatalystConflicting
			return out
		}
		out.Status = CatalystAlreadyApplied
		return out
	}
	open := OpenCatalystQuestions(*s)
	i := slices.IndexFunc(open, func(q CatalystQuestion) bool { return q.ID == a.QuestionID })
	if i < 0 {
		out.Status = CatalystStale
		return out
	}
	q := open[i]
	out.Question = q
	if a.Form == CatalystOnce && (q.Bypass != "" || q.Autonomous) && !a.Explicit {
		out.Status = CatalystNeedsExplicit
		return out
	}
	if a.Form == CatalystOnce && q.Bypass != "" && (q.Subject == "" || !q.subjectSigned(*s)) {
		// The question is not the one the hook asked, or it does not say what
		// the action is: what the system prompt would show cannot be trusted
		// (the summary is the agent-facing text, outside the signature), so
		// it is not shown at all.
		out.Status, out.Err = CatalystUnverified, errCatalystQuestionUnverified
		return out
	}
	now = now.UTC().Round(0)
	r := CatalystReceipt{QuestionID: q.ID, Sequence: q.Sequence, Action: q.Action, Basis: q.Basis, Findings: q.Findings,
		GoalRevision: q.GoalRevision, Form: a.Form, Bypass: q.Bypass, Tool: q.Tool, Held: q.Held, Refs: q.Refs, Thread: q.Thread,
		EventDigest: event, At: now}
	if q.Bypass != "" {
		r.BypassDigest, r.Subject, r.Protection = q.BypassDigest, q.Subject, q.Protection
	}
	if a.Form == CatalystOnce {
		r.Expires = now.Add(CatalystReceiptLife)
	}
	if a.Form == CatalystOnce && q.Bypass != "" {
		// A hard block: the developer confirms out of band what the answer
		// releases before it is recorded. A hook cannot confirm, so it gets
		// the request to hand on and records nothing.
		r.Nonce = NewUID()
		sig, err := approvalsig.SealConfirmed(sigCatalystBypass, r.bypassFields(*s), catalystBypassSummary(q))
		if err != nil {
			out.Status, out.Err = CatalystNeedsConfirmation, confirmationError(err)
			return out
		}
		r.Sig = sig
	}
	c := &s.CatalystChat
	c.Questions = slices.DeleteFunc(c.Questions, func(open CatalystQuestion) bool { return open.ID == q.ID })
	c.Receipts = append(c.Receipts, r)
	pruneCatalystChat(s, now)
	out.Status, out.Receipt = CatalystApplied, r
	return out
}

// TakeCatalystRelease spends the developer's unspent, unexpired Allow once
// for exactly this action, basis and findings under the current goal, inside
// the caller's UpdateCtx. bypass is the full text of the protection the
// current hold would bypass ("" for an ordinary hold): an answer given for
// another protection, or for an ordinary hold that has since become a hard
// block, releases nothing. The receipt keeps that text cut, so it is matched
// on the cut text and on the digest of the whole. It reports false when
// there is none. An Allow once for a hard block counts only with its
// signature from the out-of-band confirmation, and only once
// (catalystBypassUnspent). The developer's answer counts whichever way "Let
// my agent decide" changed since the question. It waits while a message that
// the developer wrote after it is unread, since that one may take it back.
func TakeCatalystRelease(s *State, action, basis, findings, bypass string, now time.Time) (CatalystReceipt, bool) {
	revision := s.EffectiveGoal().Revision
	shown, digest := cleanText(bypass, maxCatalystBypassText), CatalystBypassDigest(bypass)
	for i, r := range s.CatalystChat.Receipts {
		if r.Form != CatalystOnce || !r.Spent.IsZero() || !now.Before(r.Expires) || r.GoalRevision != revision ||
			r.Action != action || r.Basis != basis || r.Findings != findings || r.Bypass != shown || r.BypassDigest != digest {
			continue
		}
		if unreadSince(*s, r.At) {
			continue
		}
		if r.Bypass != "" && (!r.bypassConfirmed(*s) || !catalystBypassUnspent(*s, r)) {
			continue
		}
		r.Spent = now.UTC().Round(0)
		s.CatalystChat.Receipts[i] = r
		if r.Bypass != "" {
			s.CatalystChat.Spent = append(s.CatalystChat.Spent, CatalystSpend{Nonce: r.Nonce, Expires: r.Expires})
			pruneCatalystSpends(s, now)
		}
		return r, true
	}
	return CatalystReceipt{}, false
}

// catalystBypassUnspent reports a signed hard-block release whose nonce no
// spend recorded and no other receipt carries: a copy of the receipt shares
// its nonce and its signature, so neither copy releases anything.
func catalystBypassUnspent(s State, r CatalystReceipt) bool {
	if r.Nonce == "" || slices.ContainsFunc(s.CatalystChat.Spent, func(sp CatalystSpend) bool { return sp.Nonce == r.Nonce }) {
		return false
	}
	return countFunc(s.CatalystChat.Receipts, func(o CatalystReceipt) bool { return o.Nonce == r.Nonce }) == 1
}

// pruneCatalystSpends drops the spends whose receipts have lapsed, and
// bounds the rest to maxCatalystSpends, oldest first.
func pruneCatalystSpends(s *State, now time.Time) {
	c := &s.CatalystChat
	c.Spent = slices.DeleteFunc(c.Spent, func(sp CatalystSpend) bool { return !now.Before(sp.Expires) })
	if n := len(c.Spent); n > maxCatalystSpends {
		c.Spent = c.Spent[n-maxCatalystSpends:]
	}
}

// HasCatalystRelease reports an Allow once TakeCatalystRelease would spend,
// without spending it.
func HasCatalystRelease(s State, action, basis, findings, bypass string, now time.Time) bool {
	s.CatalystChat.Receipts = slices.Clone(s.CatalystChat.Receipts)
	s.CatalystChat.Spent = slices.Clone(s.CatalystChat.Spent)
	_, ok := TakeCatalystRelease(&s, action, basis, findings, bypass, now)
	return ok
}

// unreadSince reports a developer's message queued after at whose goal and
// rules were not read yet.
func unreadSince(s State, at time.Time) bool {
	return s.PendingExtraction != nil && s.PendingExtraction.QueuedAt.After(at)
}

// CatalystReleaseWaits reports an Allow once that TakeCatalystRelease would
// spend as soon as the developer's later message is read. It is false when
// that message cannot be read: the action is then asked about again.
func CatalystReleaseWaits(s State, action, basis, findings, bypass string, now time.Time) bool {
	if s.PendingExtraction == nil || extractionFailed(s) {
		return false
	}
	read := s
	read.PendingExtraction = nil
	return !HasCatalystRelease(s, action, basis, findings, bypass, now) && HasCatalystRelease(read, action, basis, findings, bypass, now)
}

// withdrawalCue matches the words that can take an approval back.
var withdrawalCue = regexp.MustCompile(`(?i)\b(stop|wait|cancel\w*|withdr\w*|revok\w*|undo|never ?mind|hold|not|pause|instead|different|rather|skip|abort|nope)\b`)

// WithdrawCatalystReleases drops the unspent Allow once answers when a later
// message of the developer's may take them back, inside the caller's
// UpdateCtx. A message in words that the cues do not cover counts as one that
// may: the cost is one more question.
func WithdrawCatalystReleases(s *State, prompt string) bool {
	unclear := strings.IndexFunc(prompt, func(r rune) bool { return r > unicode.MaxASCII && unicode.IsLetter(r) }) >= 0
	if !unclear && !withdrawalCue.MatchString(prompt) && !restrictionCue.MatchString(prompt) {
		return false
	}
	before := len(s.CatalystChat.Receipts)
	s.CatalystChat.Receipts = slices.DeleteFunc(s.CatalystChat.Receipts, func(r CatalystReceipt) bool { return r.Form == CatalystOnce && r.Spent.IsZero() })
	return len(s.CatalystChat.Receipts) != before
}

// CatalystDeclined reports that the developer answered No for this exact
// action under the current goal.
func CatalystDeclined(s State, action string) bool {
	revision := s.EffectiveGoal().Revision
	return slices.ContainsFunc(s.CatalystChat.Receipts, func(r CatalystReceipt) bool {
		return r.Form == CatalystDecline && r.Action == action && r.GoalRevision == revision
	})
}

// CatalystReceiptForSequence is the recorded answer to the question with
// this label, if any: a repeated reply is told it was already recorded.
func CatalystReceiptForSequence(s State, sequence uint64) (CatalystReceipt, bool) {
	for _, r := range slices.Backward(s.CatalystChat.Receipts) {
		if r.Sequence == sequence {
			return r, true
		}
	}
	return CatalystReceipt{}, false
}

// CatalystWrongResolution is LabelCatalystWrong's outcome. Label names the
// question ("Action N"); Open is set while the question still waits for its
// Allow once or No. Tool and Held are what the label is traced for.
type CatalystWrongResolution struct {
	Status string
	Label  string
	Open   bool
	Tool   string
	Held   []CatalystHeldCheck
	Wrong  CatalystWrong
}

// LabelCatalystWrong records the developer's "Action N: Wrong" for the
// question numbered sequence inside the caller's UpdateCtx: an open question
// under the current goal, or one already answered under it (its receipt). It
// never touches the questions or the receipts, so the question stays open
// for its answer and an answer already given stands. A label already given
// for the question, or by the same prompt, is CatalystAlreadyApplied; an
// expired or unknown number, or a question that names no check, is
// CatalystStale. Only an applied label changes the state.
func LabelCatalystWrong(s *State, sessionID string, sequence uint64, eventID string, now time.Time) CatalystWrongResolution {
	out := CatalystWrongResolution{Status: CatalystInvalid, Label: "Action " + strconv.FormatUint(sequence, 10)}
	if s.SessionID == "" || sessionID != s.SessionID || sequence == 0 {
		return out
	}
	event := ""
	if eventID != "" {
		event = driftDigest(eventID)
	}
	revision := s.EffectiveGoal().Revision
	var questionID string
	open := OpenCatalystQuestions(*s)
	if i := slices.IndexFunc(open, func(q CatalystQuestion) bool { return q.Sequence == sequence }); i >= 0 {
		questionID, out.Open, out.Tool, out.Held = open[i].ID, true, open[i].Tool, open[i].Held
	} else if r, ok := CatalystReceiptForSequence(*s, sequence); ok && r.GoalRevision == revision {
		questionID, out.Tool, out.Held = r.QuestionID, r.Tool, r.Held
	}
	for _, prior := range s.CatalystChat.Wrong {
		if prior.Sequence == sequence {
			out.Status, out.Wrong = CatalystAlreadyApplied, prior
			return out
		}
	}
	if questionID == "" || len(out.Held) == 0 {
		out.Status = CatalystStale
		return out
	}
	w := CatalystWrong{Sequence: sequence, QuestionID: questionID, EventDigest: event, At: now.UTC().Round(0)}
	for range out.Held {
		w.IDs = append(w.IDs, NewCheckOccurrenceID())
	}
	c := &s.CatalystChat
	c.Wrong = append(c.Wrong, w)
	if n := len(c.Wrong); n > maxCatalystWrong {
		c.Wrong = c.Wrong[n-maxCatalystWrong:]
	}
	out.Status, out.Wrong = CatalystApplied, w
	return out
}

// cleanHeldChecks keeps the named checks, each once, cleaned and bounded.
func cleanHeldChecks(held []CatalystHeldCheck) []CatalystHeldCheck {
	var out []CatalystHeldCheck
	for _, h := range held {
		h = CatalystHeldCheck{Check: cleanText(h.Check, maxCatalystHeldText), Rule: cleanText(h.Rule, maxCatalystHeldText)}
		if h.Check == "" || h.Rule == "" || slices.Contains(out, h) {
			continue
		}
		if out = append(out, h); len(out) == maxCatalystHeld {
			break
		}
	}
	return out
}

// ClearCatalystChat drops the open questions of the other review mode than
// autonomous, after the mode changed: the action is asked about again under
// the present mode. The developer's recorded answers stay.
func ClearCatalystChat(s *State, autonomous bool) bool {
	c := &s.CatalystChat
	before := len(c.Questions)
	if devconfig.GuidedRouting() {
		c.keepClosed(true, func(q CatalystQuestion) bool { return q.Autonomous != autonomous })
	}
	c.Questions = slices.DeleteFunc(c.Questions, func(q CatalystQuestion) bool { return q.Autonomous != autonomous })
	return len(c.Questions) != before
}

// HasOtherModeQuestions reports open questions of the other review mode than
// autonomous.
func HasOtherModeQuestions(s State, autonomous bool) bool {
	return slices.ContainsFunc(s.CatalystChat.Questions, func(q CatalystQuestion) bool { return q.Autonomous != autonomous })
}

// pruneCatalystChat drops questions and answers about an earlier goal and
// bounds the Allow once answers to maxCatalystReceipts: spent or expired ones
// go first, then the oldest unspent one, so the answer just recorded is never
// the one dropped. A recorded No is never pruned while its goal is current
// and does not count against the bound: it is what keeps that exact action
// denied (CatalystDeclined), and dropping it would ask the developer again.
// Each No is one typed reply of the developer's, so they stay few; a new goal
// clears them.
func pruneCatalystChat(s *State, now time.Time) {
	c := &s.CatalystChat
	revision := s.EffectiveGoal().Revision
	if devconfig.GuidedRouting() {
		c.keepClosed(false, func(q CatalystQuestion) bool { return q.GoalRevision != revision })
	}
	c.Questions = slices.DeleteFunc(c.Questions, func(q CatalystQuestion) bool { return q.GoalRevision != revision })
	c.Receipts = slices.DeleteFunc(c.Receipts, func(r CatalystReceipt) bool { return r.GoalRevision != revision })
	pruneCatalystSpends(s, now)
	once := func(r CatalystReceipt) bool { return r.Form == CatalystOnce }
	for countFunc(c.Receipts, once) > maxCatalystReceipts {
		i := slices.IndexFunc(c.Receipts, func(r CatalystReceipt) bool {
			return r.Form == CatalystOnce && (!r.Spent.IsZero() || !now.Before(r.Expires))
		})
		if i < 0 {
			i = slices.IndexFunc(c.Receipts, once)
		}
		c.Receipts = slices.Delete(c.Receipts, i, i+1)
	}
}

// keepClosed remembers the questions that are about to close with no answer.
// setting says that the review setting closes them, and not a goal change.
func (c *CatalystChat) keepClosed(setting bool, closes func(CatalystQuestion) bool) {
	for _, q := range c.Questions {
		if closes(q) && !q.AgentMay {
			c.Closed = append(c.Closed, CatalystClosed{Sequence: q.Sequence, Summary: cleanText(q.Summary, maxCatalystClosedText),
				Reason: cleanText(q.Reason, maxCatalystClosedText), Act: q.Act, Setting: setting})
		}
	}
	if n := len(c.Closed) - maxCatalystClosed; n > 0 {
		c.Closed, c.ClosedMore = slices.Clone(c.Closed[n:]), c.ClosedMore+n
	}
}

// CatalystStopList is what the agent's Stop tells the developer about the
// questions. Waiting has the questions that no Stop showed yet, and then those
// last shown in an earlier run. Shown has those already shown in this run.
type CatalystStopList struct {
	Waiting, Shown []CatalystQuestion
	Closed         []CatalystClosed
	ClosedMore     int
	Unasked        bool
}

// Due reports whether the list has something that the developer was never told.
func (l CatalystStopList) Due() bool {
	return len(l.Closed) > 0 || l.Unasked || slices.ContainsFunc(l.Waiting, func(q CatalystQuestion) bool { return q.ListedAt.IsZero() })
}

// CatalystQuestionsForStop reads the list from the saved questions, inside the
// caller's UpdateCtx. It closes the questions of an earlier goal first. A
// question of the other review mode than autonomous is left out, because it
// closes with the change (ClearCatalystChat). So is one that the agent may settle itself.
func CatalystQuestionsForStop(s *State, autonomous bool, now time.Time) CatalystStopList {
	pruneCatalystChat(s, now)
	c := s.CatalystChat
	l := CatalystStopList{Closed: c.Closed, ClosedMore: c.ClosedMore, Unasked: c.Unasked}
	var again []CatalystQuestion
	for _, q := range OpenCatalystQuestions(*s) {
		switch {
		case q.Autonomous != autonomous || q.AgentMay:
		case q.ListedAt.IsZero():
			l.Waiting = append(l.Waiting, q)
		case q.ListedAt.Before(s.Run.StartedAt):
			again = append(again, q)
		default:
			l.Shown = append(l.Shown, q)
		}
	}
	l.Waiting = append(l.Waiting, again...)
	return l
}

// MarkCatalystListed records that a Stop message showed the first shown
// waiting questions of l and the rest of its news, inside the caller's
// UpdateCtx. After a list, only the explicit "Action N: ..." form answers a
// question: a plain yes could be about any part of the message, and an agent
// that sends the message back as a prompt must not answer it.
func MarkCatalystListed(s *State, l CatalystStopList, shown int, now time.Time) {
	c := &s.CatalystChat
	now = now.UTC().Round(0)
	for _, listed := range l.Waiting[:shown] {
		for i := range c.Questions {
			if c.Questions[i].ID == listed.ID {
				c.Questions[i].ListedAt = now
			}
		}
	}
	c.Closed, c.ClosedMore, c.Unasked = nil, 0, false
	if shown > 0 {
		MarkCatalystPrompt(s, now)
	}
}

// UnmarkCatalystListed undoes MarkCatalystListed for a message that was not
// delivered, so that the next Stop shows the same list.
func UnmarkCatalystListed(s *State, l CatalystStopList, shown int) {
	c := &s.CatalystChat
	for _, listed := range l.Waiting[:shown] {
		for i := range c.Questions {
			if c.Questions[i].ID == listed.ID {
				c.Questions[i].ListedAt = listed.ListedAt
			}
		}
	}
	c.Closed = append(slices.Clone(l.Closed), c.Closed...)
	c.ClosedMore += l.ClosedMore
	c.Unasked = c.Unasked || l.Unasked
}

func countFunc[T any](s []T, f func(T) bool) int {
	n := 0
	for _, v := range s {
		if f(v) {
			n++
		}
	}
	return n
}

// ShellRunDir is the directory a shell tool call's command starts in, as
// self-protection resolves it (shellCwd): the tool's own workdir (Muse's
// bash) when its input names one, else cwd. A hard block's subject names it,
// so the developer confirms the folder the command runs in. When the named
// workdir cannot be resolved, ok is false and dir is the workdir as written.
func ShellRunDir(tool string, input json.RawMessage, cwd string) (dir string, ok bool) {
	var in map[string]any
	if !isShellTool(tool) || json.Unmarshal(input, &in) != nil {
		return cwd, true
	}
	wd, _ := in["workdir"].(string)
	if dir = shellCwd(in, cwd); dir == "" && wd != "" {
		return wd, false
	}
	return dir, true
}

// CatalystBypassDigest is the digest a hard block's release is matched on:
// TextHash of the full protection text, "" for an ordinary hold.
func CatalystBypassDigest(bypass string) string {
	if bypass == "" {
		return ""
	}
	return TextHash(bypass)
}

// catalystBypassSummary is what the developer confirms for an Allow once
// that bypasses a protection, on one bounded line: the action's label and
// what the action is (its subject) first, so the developer need not rely on
// the agent's description of it, then the short label of the protection. The
// subject and the label are bounded so the line always fits
// MaxCatalystConfirmSummary. Both come from the signed question: a question
// with no subject is refused before this (CatalystUnverified), never shown
// with the unsigned summary instead. A question with no short label shows
// the protection text, which is signed too.
func catalystBypassSummary(q CatalystQuestion) string {
	what, protection := q.Subject, q.Protection
	if protection == "" {
		protection = q.Bypass
	}
	text := strings.Join(strings.Fields(q.Label()+": "+strings.TrimSuffix(what, ".")+". Bypasses "+protection+"."), " ")
	if r := []rune(text); len(r) > MaxCatalystConfirmSummary {
		return string(r[:MaxCatalystConfirmSummary-1]) + "…"
	}
	return text
}
