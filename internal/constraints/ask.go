package constraints

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Answers a developer gives to an ask (the hook's Ask verb).
const (
	AskContinue   = "continue"
	AskStop       = "stop"
	AskKeepAsking = "keep-asking"
)

// MethodAlignmentGoal identifies a blocking semantic goal question.
const MethodAlignmentGoal = "alignment_goal"

// MaxAskRecords bounds the asks a session keeps; the oldest go first.
const MaxAskRecords = 200

// AskRecord is one question put to the developer about one call: which rule
// (or the goal) it concerns, why, and the developer's answer. A continue
// answer is a once-grant bound to the exact call (input digest, path,
// fingerprint and rule revision) for the rest of the session: the same call
// is never asked again, and a call that differs in any way is asked again.
// ReservedBy marks the grant while a call it lets through is in flight.
type AskRecord struct {
	DecisionRationale
	ID              string    `json:"id"` // Q-n, never reused in a session
	RuleUID         string    `json:"rule_uid,omitempty"`
	RuleRevisionUID string    `json:"rule_revision_uid,omitempty"`
	Label           string    `json:"label,omitempty"`
	Method          string    `json:"method,omitempty"` // exact | judged | goal
	Path            string    `json:"path,omitempty"`
	Fingerprint     string    `json:"fingerprint,omitempty"`
	InputDigest     string    `json:"input_digest,omitempty"`
	Reason          string    `json:"reason"`
	AskedAt         time.Time `json:"asked_at"`
	Answer          string    `json:"answer,omitempty"`
	AnsweredAt      time.Time `json:"answered_at,omitzero"`
	ReservedBy      string    `json:"reserved_by,omitempty"`
	// AnsweredVia is where the answer was given (AnsweredInChat, AnsweredInApp), when known. It is a
	// label for the developer, not part of the signed answer.
	AnsweredVia string `json:"answered_via,omitempty"`
	Superseded  bool   `json:"superseded,omitempty"`
	// AnswerSig signs a continue answer for its session when OpenBox
	// accepted it (grantsig.go); a continue answer whose signature does
	// not check is no answer.
	AnswerSig string `json:"answer_sig,omitempty"`
}

// DecisionRationale is local decision evidence. It does not grant permission.
type DecisionRationale struct {
	DecisionReason      string `json:"decision_reason,omitempty"`
	DecisionReasonState string `json:"decision_reason_state,omitempty"`
}

// AskState is the session's asks: the records, the last id handed out, and
// the rules the developer asked to keep being asked about.
type AskState struct {
	Records    []AskRecord `json:"records,omitempty"`
	LastID     int         `json:"last_id,omitempty"`
	KeepAsking []string    `json:"keep_asking,omitempty"`
	// CapNoted is set once the developer was told OpenBox stopped asking.
	CapNoted bool `json:"cap_noted,omitempty"`
}

// OpenAsk records a new question with the next Q-n id and returns it.
func OpenAsk(s *State, a AskRecord, now time.Time) AskRecord {
	s.Asks.LastID++
	a.ID = "Q-" + strconv.Itoa(s.Asks.LastID)
	a.AskedAt, a.Answer, a.AnsweredAt, a.ReservedBy, a.AnswerSig = now, "", time.Time{}, "", ""
	a.DecisionRationale = DecisionRationale{}
	s.Asks.Records = append(s.Asks.Records, a)
	if n := len(s.Asks.Records); n > MaxAskRecords {
		s.Asks.Records = slices.Clone(s.Asks.Records[n-MaxAskRecords:])
	}
	return a
}

// AnswerAsk records the developer's answer to an open ask. continue writes
// the grant, which is lasting: it is signed for this session after the
// developer's out-of-band confirmation, and in a process that cannot
// confirm (a hook) the error wraps *approvalsig.NeedsConfirmation and
// nothing is recorded; stop keeps the call denied;
// keep-asking clears the once-per-file limit for the ask's rule and leaves
// the call unanswered. A continue answer that cannot be signed is refused
// and nothing is recorded. A continue answer that does not check (written
// by anything but OpenBox) is no answer, so the question can be answered.
func AnswerAsk(s *State, id, answer string, now time.Time, rationale ...DecisionRationale) (AskRecord, error) {
	return AnswerAskVia(s, id, answer, "", now, rationale...)
}

// Where an answer was given.
const (
	// AnsweredInChat is a reply in the agent's own chat.
	AnsweredInChat = "agent_chat"
	// AnsweredInApp is `openbox session answer`: the desktop app or a terminal.
	AnsweredInApp = "app"
)

// AlreadyResolvedError is an answer to a question that is no longer open: it was answered already,
// or a newer goal replaced it. Answer is the answer it has ("superseded" for a replaced goal
// question), At and Via when and where it was given, where known.
type AlreadyResolvedError struct {
	ID     string
	Answer string
	At     time.Time
	Via    string
}

func (e *AlreadyResolvedError) Error() string {
	if e.Answer == AnswerSuperseded {
		return fmt.Sprintf("%s is no longer an active goal question", e.ID)
	}
	return fmt.Sprintf("%s was already answered: %s", e.ID, e.Answer)
}

// AnswerSuperseded is AlreadyResolvedError's answer for a goal question a newer goal replaced.
const AnswerSuperseded = "superseded"

// AnswerAskVia is AnswerAsk, recording where the answer was given (AnsweredInChat, AnsweredInApp).
func AnswerAskVia(s *State, id, answer, via string, now time.Time, rationale ...DecisionRationale) (AskRecord, error) {
	id = strings.ToUpper(strings.TrimSpace(id))
	if answer != AskContinue && answer != AskStop && answer != AskKeepAsking {
		return AskRecord{}, fmt.Errorf("answer must be %s, %s or %s", AskContinue, AskStop, AskKeepAsking)
	}
	for i := range s.Asks.Records {
		r := &s.Asks.Records[i]
		if r.ID != id {
			continue
		}
		if r.Method == MethodAlignmentGoal && (r.Superseded || r.RuleRevisionUID != strconv.Itoa(s.EffectiveGoal().Revision)) {
			return AskRecord{}, &AlreadyResolvedError{ID: id, Answer: AnswerSuperseded}
		}
		if answer == AskKeepAsking {
			if r.RuleUID != "" && !slices.Contains(s.Asks.KeepAsking, r.RuleUID) {
				s.Asks.KeepAsking = append(s.Asks.KeepAsking, r.RuleUID)
			}
			return *r, nil
		}
		if prior := askAnswer(*s, *r); prior != "" {
			return AskRecord{}, &AlreadyResolvedError{ID: id, Answer: prior, At: r.AnsweredAt, Via: r.AnsweredVia}
		}
		answered := *r
		if len(rationale) == 1 {
			answered.DecisionRationale = rationale[0]
		}
		answered.Answer, answered.AnsweredAt, answered.AnswerSig, answered.AnsweredVia = answer, now.UTC().Round(0), "", via
		if answer == AskContinue {
			var seal answerSeal
			seal.add(sigAskAnswer, answered.answerFields(*s), func(sig string) { answered.AnswerSig = sig })
			if err := seal.seal(askSummary(answered)); err != nil {
				return AskRecord{}, fmt.Errorf("%s was not answered: %w", id, err)
			}
		}
		*r = answered
		return *r, nil
	}
	return AskRecord{}, fmt.Errorf("no open question %s in this session", id)
}

// askSummary is what a continue answer to r grants, as the developer
// confirms it.
func askSummary(r AskRecord) string {
	subject := r.Label
	if subject == "" {
		subject = r.Path
	}
	if subject == "" {
		subject = "the asked call"
	}
	return "Continue " + r.ID + ": let the agent retry the call it asked about (" + quoted(subject) + ") in this session"
}

// AskOpen omits a semantic goal question after its goal has changed. A
// continue answer that does not check leaves the question open.
func AskOpen(s State, q AskRecord) bool {
	return !q.Superseded && askAnswer(s, q) == "" && (q.Method != MethodAlignmentGoal || q.RuleRevisionUID == strconv.Itoa(s.EffectiveGoal().Revision))
}

// FindAskGrant returns the signed continue answer for exactly this call, or
// whether one is held by a call still in flight. The answer is never spent.
func FindAskGrant(s State, ruleUID, ruleRevisionUID, inputDigest, path, fingerprint string) (id string, pending bool) {
	for _, r := range s.Asks.Records {
		if r.Answer == AskContinue && !r.Superseded && r.RuleUID == ruleUID && r.RuleRevisionUID == ruleRevisionUID &&
			r.InputDigest != "" && r.InputDigest == inputDigest && r.Path == path && r.Fingerprint == fingerprint && AskContinued(s, r) {
			if r.ReservedBy == "" {
				return r.ID, pending
			}
			pending = true
		}
	}
	return "", pending
}

// ReserveAskGrant marks the signed continue answer id as held by the call
// key is about to let through; settling the call releases it again.
func ReserveAskGrant(s *State, key string, a *ToolAttempt, id string) bool {
	for i := range s.Asks.Records {
		r := &s.Asks.Records[i]
		if r.ID == id && r.Answer == AskContinue && !r.Superseded && r.ReservedBy == "" && AskContinued(*s, *r) {
			r.ReservedBy = key
			a.AskGrants = append(a.AskGrants, id)
			return true
		}
	}
	return false
}

// AskedAbout returns the question that still stands for this exact call
// (rule, revision and call fingerprint): one not answered yet, or answered
// stop. The developer is asked once per exact call; a call that differs in
// any way has no standing question and is asked again. A continue answer
// is the call's grant (FindAskGrant), and keep-asking for the rule lifts
// its standing questions.
func AskedAbout(s State, ruleUID, ruleRevisionUID, fingerprint string) (AskRecord, bool) {
	if slices.Contains(s.Asks.KeepAsking, ruleUID) {
		return AskRecord{}, false
	}
	for i := len(s.Asks.Records) - 1; i >= 0; i-- {
		r := s.Asks.Records[i]
		if r.Superseded || r.RuleUID != ruleUID || r.RuleRevisionUID != ruleRevisionUID || r.Fingerprint != fingerprint {
			continue
		}
		answer := askAnswer(s, r)
		return r, answer == "" || answer == AskStop
	}
	return AskRecord{}, false
}

// HasAskReservation checks the privacy-minimal form used in a session that
// persists authored rule decisions only.
func HasAskReservation(s State, key, fingerprint string) bool {
	return slices.ContainsFunc(s.Asks.Records, func(q AskRecord) bool {
		return q.ReservedBy == key && q.Fingerprint == fingerprint
	})
}

// SettleAskReservation releases the answers the call key held, whatever
// became of it: an answer is kept for the session.
func SettleAskReservation(s *State, key, fingerprint string) {
	for i := range s.Asks.Records {
		q := &s.Asks.Records[i]
		if q.ReservedBy == key && q.Fingerprint == fingerprint {
			q.ReservedBy = ""
		}
	}
}
