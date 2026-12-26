package constraints

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Check labels. A developer's answer to a local check's question is the
// label that check most needs: "this warning is wrong" is a false positive,
// "keep the original scope" a real one. Each applied answer is traced once
// (trace.StageCheckLabel) with the label it implies, and `openbox checks
// report` reads them back to measure the checks. The trace is the record:
// it is local, owner-only and never egressed, and nothing else is stored.
//
// A label record is content-free by construction. It carries the check,
// the rule or signal, the tool when the answer knows it, the answer's form,
// the implied label, the finding's evidence grade when known, and the
// action's shape: a path rewritten to a placeholder root, or a remote
// server and tool. The developer's reply words, the prompt and any file
// content never reach it.

// Labels an answer implies: real means the check was right to ask, false
// that it should not have, and unclear that the answer does not say (the
// developer allowed the action, which a correct question also gets). The
// values match the evidence corpus's labels.
const (
	LabelReal    = "real"
	LabelFalse   = "false"
	LabelUnclear = "unclear"
	// LabelChatWrong is a Catalyst hold the developer called wrong in the
	// agent's chat ("Action N: Wrong"). Anything typed there can be typed by
	// a process the agent started, so it is not a corpus label: CheckLabelOf
	// rejects it, so no count, flag or export reads it, and it reaches no
	// measured mode. ChatWrongLabelOf reads it for its own column, and
	// `openbox checks wrong` turns one the developer confirms into a false
	// label. An older engine rejects the value too.
	LabelChatWrong = "chat_wrong"
	// LabelProbationReal is an action a rule in probation would have
	// stopped that the developer confirmed, out of band, should have been
	// stopped. It counts only toward offering to arm that rule, never
	// toward a corpus label, a check's mode or anything that enforces:
	// CheckLabelOf rejects it, and ProbationRealLabelOf reads it.
	LabelProbationReal = "probation_real"
)

// Checks a label names.
const (
	LabelCheckDrift  = "drift"
	LabelCheckJudged = "judged"
	// LabelCheckConstraint is an authored constraint's local denial,
	// answered with ack C-n wrong|exception.
	LabelCheckConstraint = "constraint"
	LabelCheckSafety     = "safety"
	// LabelCheckProbation is an authored rule in probation, named by its
	// rule_uid; the label's occurrence is the hook invocation of the call
	// the rule would have stopped.
	LabelCheckProbation = "probation"
)

// Safety allow answers (allow S-n once, allow S-n always <reason>).
const (
	AnswerAllowOnce   = "allow_once"
	AnswerAllowAlways = "allow_always"
	// AnswerCatalystWrong is "Action N: Wrong" typed in the agent's chat.
	AnswerCatalystWrong = "catalyst_wrong"
	// AnswerProbationReal is `openbox rules confirm-real`.
	AnswerProbationReal = "probation_real"
)

// LabelFor is the label an answer implies, or "" for a form that is not an
// answer. wrong is a false positive; decline ("no", "keep the original
// scope") confirms the question; every way of letting the action through,
// a task that grew included, is unclear: a human reviews it before it
// becomes a corpus label, even when an always reason says "not a secret".
func LabelFor(answer string) string {
	switch answer {
	case DriftAckWrong:
		return LabelFalse
	case DriftAckDecline:
		return LabelReal
	case DriftAckOnce, DriftAckException, DriftAckTask, AnswerAllowOnce, AnswerAllowAlways:
		return LabelUnclear
	case AnswerCatalystWrong:
		return LabelChatWrong
	case AnswerProbationReal:
		return LabelProbationReal
	}
	return ""
}

// LabelShape is the content-free shape of the answered action.
type LabelShape struct {
	// Path is the file the question named, as ShapePath projects it.
	Path string `json:"path,omitempty"`
	// Remote is a remote MCP write's "<server>: <tool>".
	Remote string `json:"remote,omitempty"`
}

// CheckLabel is one traced answer.
type CheckLabel struct {
	Provider  string
	SessionID string
	Check     string
	// OccurrenceID identifies the issued outcome, including its retries.
	OccurrenceID string
	// Rule is the rule id, drift signal or safety rule the answer is about.
	Rule string
	// Tool is the governed tool's name when the answer knows it.
	Tool   string
	Answer string
	// Label is LabelFor(Answer).
	Label string
	// Grade is the finding's evidence grade, "" when the answer cannot tell.
	Grade string
	Shape LabelShape
}

// Detail keys of a check.label record. Nothing else is written, and the
// privacy test pins this list.
const (
	labelKeyCheck      = "check"
	labelKeyRule       = "rule"
	labelKeyTool       = "tool"
	labelKeyAnswer     = "answer"
	labelKeyLabel      = "label"
	labelKeyGrade      = "grade"
	labelKeyShape      = "shape"
	labelKeyOccurrence = "occurrence_id"
)

// EmitCheckLabel traces one answer. An answer with no label, check or rule
// is not one the report can count, and is dropped.
func EmitCheckLabel(l CheckLabel) {
	l.Label = LabelFor(l.Answer)
	if l.Label == "" || l.Check == "" || l.Rule == "" {
		return
	}
	detail := map[string]any{labelKeyCheck: l.Check, labelKeyRule: l.Rule, labelKeyAnswer: l.Answer, labelKeyLabel: l.Label}
	if l.Tool != "" {
		detail[labelKeyTool] = l.Tool
	}
	if l.Grade != "" {
		detail[labelKeyGrade] = l.Grade
	}
	if l.OccurrenceID != "" {
		detail[labelKeyOccurrence] = l.OccurrenceID
	}
	shape := map[string]any{}
	if l.Shape.Path != "" {
		shape["path"] = l.Shape.Path
	}
	if l.Shape.Remote != "" {
		shape["remote"] = l.Shape.Remote
	}
	if len(shape) > 0 {
		detail[labelKeyShape] = shape
	}
	trace.Emit(trace.Record{Provider: l.Provider, SessionID: l.SessionID, Stage: trace.StageCheckLabel,
		Outcome: l.Label, Detail: detail})
}

// CheckLabelOf decodes a check.label record as read back from the trace;
// ok is false for any other record, one missing what the report counts, and
// a chat label (LabelChatWrong), which counts toward nothing.
func CheckLabelOf(r trace.Record) (CheckLabel, bool) {
	l, ok := decodeCheckLabel(r)
	switch {
	case !ok:
		return CheckLabel{}, false
	case l.Label == LabelReal, l.Label == LabelFalse, l.Label == LabelUnclear:
		return l, true
	}
	return CheckLabel{}, false
}

// ChatWrongLabelOf decodes a chat label ("Action N: Wrong"); ok is false for
// any other record, and for one with no label id to confirm it by.
func ChatWrongLabelOf(r trace.Record) (CheckLabel, bool) {
	l, ok := decodeCheckLabel(r)
	if !ok || l.Label != LabelChatWrong || l.Answer != AnswerCatalystWrong || l.OccurrenceID == "" {
		return CheckLabel{}, false
	}
	return l, true
}

// ProbationRealLabelOf decodes a confirmed would-have-stopped action of a
// rule in probation; ok is false for any other record, and for one that
// does not name the call it confirms.
func ProbationRealLabelOf(r trace.Record) (CheckLabel, bool) {
	l, ok := decodeCheckLabel(r)
	if !ok || l.Check != LabelCheckProbation || l.Label != LabelProbationReal || l.Answer != AnswerProbationReal || l.OccurrenceID == "" {
		return CheckLabel{}, false
	}
	return l, true
}

// EmitCatalystWrongLabels traces an applied "Action N: Wrong": one chat
// label per check that held the action, each with its own label id
// (CatalystWrong.IDs).
func EmitCatalystWrongLabels(provider, sessionID string, res CatalystWrongResolution) {
	for i, h := range res.Held {
		if i >= len(res.Wrong.IDs) {
			return
		}
		EmitCheckLabel(CheckLabel{Provider: provider, SessionID: sessionID, Check: h.Check, Rule: h.Rule, Tool: res.Tool,
			Answer: AnswerCatalystWrong, OccurrenceID: res.Wrong.IDs[i]})
	}
}

// decodeCheckLabel decodes any check.label record that names its check and
// rule, whatever its label.
func decodeCheckLabel(r trace.Record) (CheckLabel, bool) {
	if r.Stage != trace.StageCheckLabel {
		return CheckLabel{}, false
	}
	str := func(m map[string]any, k string) string {
		s, _ := m[k].(string)
		return s
	}
	l := CheckLabel{Provider: r.Provider, SessionID: r.SessionID,
		OccurrenceID: str(r.Detail, labelKeyOccurrence),
		Check:        str(r.Detail, labelKeyCheck), Rule: str(r.Detail, labelKeyRule), Tool: str(r.Detail, labelKeyTool),
		Answer: str(r.Detail, labelKeyAnswer), Label: str(r.Detail, labelKeyLabel), Grade: str(r.Detail, labelKeyGrade)}
	if shape, ok := r.Detail[labelKeyShape].(map[string]any); ok {
		l.Shape = LabelShape{Path: str(shape, "path"), Remote: str(shape, "remote")}
	}
	if l.Check == "" || l.Rule == "" {
		return CheckLabel{}, false
	}
	return l, true
}

// StageCheckOccurrence is the trace stage for issued outcomes and coverage.
const StageCheckOccurrence = "check.occurrence"

// CheckGoalCoverage records missing semantic evaluation of an eligible goal call.
const CheckGoalCoverage = "goal_coverage"

const (
	RuleScannerCoverage         = "openbox.scanner.coverage"
	CheckpointScannerSettlement = "scanner_settlement"
)

// CheckOccurrence is local evidence for an action issued by a check. A row
// with no action records internal coverage or a finding without a notice.
// Retries retain the original identifier. Multiple rules can share the same
// identifier when they contributed to one issued outcome.
type CheckOccurrence struct {
	Provider, SessionID, SessionRef string
	ID, Check, Rule                 string
	Action, Grade, Coverage, Stage  string
	// Tool is the governed tool the interruption was about, when known.
	Tool                      string
	BuildVersion, RuleVersion string
	// Scanner coverage links an admission observation to a content-free
	// terminal record from the worker. Repeated hook calls have distinct IDs.
	CoverageRef, CoverageState, Admission string
}

// NewCheckOccurrenceID allocates a local identifier independent of request,
// tool, content, scanner deduplication and session identity.
func NewCheckOccurrenceID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func EmitCheckOccurrence(o CheckOccurrence) {
	if o.ID == "" || o.Check == "" || o.Rule == "" || o.Stage == "" {
		return
	}
	if o.BuildVersion == "" {
		o.BuildVersion = devconfig.BuildCommit()
	}
	detail := map[string]any{labelKeyOccurrence: o.ID, labelKeyCheck: o.Check, labelKeyRule: o.Rule, labelKeyGrade: o.Grade,
		"coverage": o.Coverage, "checkpoint": o.Stage, "build_version": o.BuildVersion, "rule_version": o.RuleVersion}
	if o.Tool != "" {
		detail[labelKeyTool] = o.Tool
	}
	if o.CoverageRef != "" {
		detail["coverage_ref"] = o.CoverageRef
	}
	if o.CoverageState != "" {
		detail["coverage_state"] = o.CoverageState
	}
	if o.Admission != "" {
		detail["admission"] = o.Admission
	}
	trace.Emit(trace.Record{Provider: o.Provider, SessionID: o.SessionID, SessionRef: o.SessionRef, Stage: StageCheckOccurrence, Outcome: o.Action, Detail: detail})
}

func CheckOccurrenceOf(r trace.Record) (CheckOccurrence, bool) {
	if r.Stage != StageCheckOccurrence {
		return CheckOccurrence{}, false
	}
	str := func(k string) string {
		s, _ := r.Detail[k].(string)
		return s
	}
	o := CheckOccurrence{Provider: r.Provider, SessionID: r.SessionID, SessionRef: r.SessionRef, ID: str(labelKeyOccurrence),
		Check: str(labelKeyCheck), Rule: str(labelKeyRule), Action: r.Outcome, Grade: str(labelKeyGrade),
		Tool: str(labelKeyTool), Coverage: str("coverage"), Stage: str("checkpoint"), BuildVersion: str("build_version"), RuleVersion: str("rule_version"),
		CoverageRef: str("coverage_ref"), CoverageState: str("coverage_state"), Admission: str("admission")}
	return o, o.ID != "" && o.Check != "" && o.Rule != "" && o.Stage != ""
}

// actionSaltBytes is the length of a session's action-digest key.
const actionSaltBytes = 32

// errNoActionSalt ends a salt transaction that must not write.
var errNoActionSalt = errors.New("session state cannot take an action salt")

// SessionActionDigest is the content-free identity of one governed action
// within one session: HMAC-SHA256 keyed by the session's secret salt
// (State.ActionSalt) over action, the hash the hook already computes for the
// action (the one a Catalyst chat question binds). The same action in one
// session gives the same digest, so a report can tell that a rule held it
// twice; the same action in two sessions gives unrelated digests, and a
// reader holding the trace alone cannot confirm a guessed command by hashing
// it. A session with no stored state yet, an unreadable one, or a salt that
// cannot be written in time gives "": the record then carries no digest.
//
// The salt is made on the session's first digest, one locked write per
// session; every later call reads it from s.
func SessionActionDigest(ctx context.Context, scope Scope, s State, action string) string {
	return SessionActionDigests(ctx, scope, s, action)[0]
}

// SessionActionDigests is SessionActionDigest for several forms of one
// action, with at most one write.
func SessionActionDigests(ctx context.Context, scope Scope, s State, actions ...string) []string {
	out := make([]string, len(actions))
	if actions[0] == "" || s.Recovery != nil || s.CreatedAt.IsZero() {
		return out
	}
	salt := s.ActionSalt
	if salt == "" {
		uctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		defer cancel()
		got, err := UpdateCtx(uctx, scope, func(st *State) error {
			if st.Recovery != nil {
				return errNoActionSalt
			}
			if st.ActionSalt == "" {
				var key [actionSaltBytes]byte
				if _, err := rand.Read(key[:]); err != nil {
					return err
				}
				st.ActionSalt = hex.EncodeToString(key[:])
			}
			return nil
		})
		if err != nil {
			logf("action salt for %s: %v", scope.SessionID, err)
			return out
		}
		salt = got.ActionSalt
	}
	for i, action := range actions {
		if action != "" {
			out[i] = actionDigest(salt, action)
		}
	}
	return out
}

// actionDigest is HMAC-SHA256(salt, action), cut to 128 bits, or "" for a
// salt that is not a 32-byte hex key.
func actionDigest(salt, action string) string {
	key, err := hex.DecodeString(salt)
	if err != nil || len(key) != actionSaltBytes {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(action))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// ShapePath projects a path onto the placeholder roots the evidence corpus
// uses, so a label never records where a developer's checkout or home is:
// a path relative to its repository stays as it is, one under the session's
// project root becomes <CHECKOUT>/..., under the home <HOME>/..., under the
// temp directory <TMP>/..., and any other absolute path keeps only its
// file name under <OTHER>/.
func ShapePath(p, projectRoot string) string {
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) {
		return filepath.ToSlash(p)
	}
	p = filepath.Clean(p)
	home, _ := os.UserHomeDir()
	for _, root := range []struct{ dir, placeholder string }{
		{projectRoot, "<CHECKOUT>"},
		{os.TempDir(), "<TMP>"},
		{"/tmp", "<TMP>"},
		{"/private/tmp", "<TMP>"},
		{home, "<HOME>"},
	} {
		if root.dir == "" {
			continue
		}
		dir := filepath.Clean(root.dir)
		if dir == string(filepath.Separator) {
			continue // a root of "/" would project every path
		}
		for _, d := range []string{dir, Canonical(dir)} {
			if rel, err := filepath.Rel(d, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				if rel == "." {
					return root.placeholder
				}
				return root.placeholder + "/" + filepath.ToSlash(rel)
			}
		}
	}
	return "<OTHER>/" + filepath.Base(p)
}

// emitDriftLabels traces a drift answer: one label per signal the question
// asked about, and one for an action drift could not check. A signal is a
// parsed path fact (proven); an unchecked action is unknown.
func emitDriftLabels(s State, form string, pending DriftResult) {
	base := CheckLabel{Provider: s.Tool, SessionID: s.SessionID, Check: LabelCheckDrift, Answer: form, OccurrenceID: pending.OccurrenceID}
	if pending.Remote != "" {
		base.Shape.Remote = pending.Remote
	}
	for _, sg := range pending.Signals {
		l := base
		l.Rule, l.Grade = sg.Kind, string(check.GradeProven)
		l.Shape.Path = ShapePath(sg.Path, s.ProjectRoot)
		EmitCheckLabel(l)
	}
	if pending.Unavailable {
		l := base
		l.Rule, l.Grade = SignalUnavailable, string(check.GradeUnknown)
		EmitCheckLabel(l)
	}
}

// emitJudgedLabel traces an applied answer to the judged question. A result
// the check could not reach is unknown; a judge's match carries no grade.
func emitJudgedLabel(s State, p PendingFinding, kind string) {
	emitFindingLabel(s, LabelCheckJudged, p, kind)
}

// emitConstraintLabel traces an applied ack to an authored constraint's
// denial: a violation is a fact the check found (proven), an unavailable
// result one it could not read (unknown).
func emitConstraintLabel(s State, p PendingFinding, kind string) {
	emitFindingLabel(s, LabelCheckConstraint, p, kind)
}

func emitFindingLabel(s State, checkName string, p PendingFinding, kind string) {
	l := CheckLabel{Provider: s.Tool, SessionID: s.SessionID, Check: checkName, Rule: p.ConstraintUID, Answer: kind, OccurrenceID: p.OccurrenceID}
	if checkName == LabelCheckConstraint && p.Result == ResultViolation {
		l.Grade = string(check.GradeProven)
	}
	if p.Result == ResultUnavailable {
		l.Grade = string(check.GradeUnknown)
	}
	if len(p.Matches) > 0 {
		l.Shape.Path = ShapePath(p.Matches[0].Path, s.ProjectRoot)
	}
	EmitCheckLabel(l)
}
