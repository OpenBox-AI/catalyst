package constraints

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// The judged reuse check: a new component that duplicates an existing one
// is put to the on-device judge, and the answer is enforced (a deny with
// ack replies) only where eligibility evidence says enforce for this tier
// and OS; everywhere else it reaches the agent as advisory context.

// Results a judged finding may carry beyond phase 2's violation,
// unavailable and suppressed.
const (
	ResultPass     = "pass"
	ResultAdvisory = "advisory"
	ResultCapped   = "capped"
)

// Judged reason codes (Finding.Reason).
const (
	JudgedNoTrigger         = "no_trigger"
	JudgedNoIndex           = "no_index"
	JudgedNoCandidate       = "no_candidate"
	JudgedDeterministicOnly = "deterministic_only"
	JudgedCappedReason      = "capped"
	JudgedPass              = "judge_pass"
	JudgedFail              = "judge_fail"
	JudgedUnsure            = "unsure"
	JudgedNoHelper          = "no_helper"
	JudgedPeerUnverified    = "peer_unverified"
	JudgedUnparseable       = "unparseable"
)

// The built-in reuse rule.
const (
	ReuseUID       = "component-reuse"
	ReuseDisplayID = "reuse"
	ReuseRuleText  = "Reuse an existing component instead of creating a new one that duplicates it."
)

// Judged check bounds.
const (
	JudgeDeadline     = 1200 * time.Millisecond
	ReuseThreshold    = 0.5
	maxJudgeHunkLines = 40
	maxJudgeCands     = 5
)

var reExportComponent = regexp.MustCompile(`export (default )?(function|const) ([A-Z][A-Za-z0-9]*)`)

// JudgedCheck is one judged check to run: the rule, the repo the change is
// in (as RepoRoot returns it), and the session state the suppressions and
// the cap are read from.
type JudgedCheck struct {
	UID       string
	DisplayID string
	RuleText  string
	RepoRoot  string
	State     State
}

// ReuseCheck is the built-in component reuse check for a repo.
func ReuseCheck(s State, repoRoot string) JudgedCheck {
	return JudgedCheck{UID: ReuseUID, DisplayID: ReuseDisplayID, RuleText: ReuseRuleText, RepoRoot: repoRoot, State: s}
}

// JudgedState is the session's judged-check state: the eligibility the
// last judged check ran under (for `session show`), the open finding an
// `ack reuse` answers, advisory notes waiting for the agent, and the
// developer's wrong labels.
type JudgedState struct {
	Verdict  string          `json:"verdict,omitempty"`
	Evidence string          `json:"evidence,omitempty"`
	Reason   string          `json:"reason,omitempty"`
	Pending  *PendingFinding `json:"pending,omitempty"`
	Advisory []AdvisoryNote  `json:"advisory,omitempty"`
	Labels   []JudgedLabel   `json:"labels,omitempty"`
}

// AdvisoryNote is advisory context for the agent about one action, given
// after the action ran (PostToolUse). AttemptID is the tool_use_id (or the
// fingerprint), Attempt the fingerprint, either of which may match.
type AdvisoryNote struct {
	AttemptID string    `json:"attempt_id"`
	Attempt   string    `json:"attempt"`
	Text      string    `json:"text"`
	At        time.Time `json:"at"`
}

// JudgedLabel is a judged question the developer called wrong.
type JudgedLabel struct {
	Fingerprint string    `json:"fingerprint"`
	Reason      string    `json:"reason"`
	At          time.Time `json:"at"`
}

// maxAdvisoryNotes bounds the notes kept for actions whose PostToolUse
// never came (a denied or failed call).
const maxAdvisoryNotes = 5

// reuseTarget finds the change that triggers the reuse check: a Write
// creating a component file under components/**, or an added line that
// exports a PascalCase function or const, in a .tsx or .jsx file of the
// repo. It returns the change, its repo-relative path, the new
// component's name and props, and its source.
func reuseTarget(ch []FileChange, root string) (fc FileChange, rel, name string, props []string, src string, ok bool) {
	for _, c := range ch {
		p := c.CanonicalPath
		if p == "" {
			p = c.Path
		}
		if c.Coverage == CoverageUnavailable || p == "" || root == "" {
			continue
		}
		r := relativeTo(p, Canonical(root))
		if r == "" || !IsComponentSource(r) {
			continue
		}
		created := c.Op == OpWrite && len(c.Removed) == 0 && Match("**/components/**", r)
		var exportName string
		for _, l := range c.Added {
			if m := reExportComponent.FindStringSubmatch(l); m != nil {
				exportName = m[3]
				break
			}
		}
		if !created && exportName == "" {
			continue
		}
		src = strings.Join(c.Added, "\n")
		comps := parseComponents(r, []byte(src))
		switch {
		case len(comps) > 0:
			name, props = comps[0].Name, comps[0].Props
		case exportName != "":
			name = exportName
		default:
			name = strings.TrimSuffix(path.Base(r), path.Ext(r))
		}
		return c, r, name, props, src, true
	}
	return FileChange{}, "", "", nil, "", false
}

// JudgedFingerprint is 64 lowercase hex of sha256(uid | canonical path |
// lower(name) | sorted candidate names | sha256(normalised source)): the
// same component re-judged against the same candidates is the same
// finding; changed content is a new one.
func JudgedFingerprint(uid, canonicalPath, name string, candidates []string, source string) string {
	names := append([]string(nil), candidates...)
	sort.Strings(names)
	src := sha256.Sum256([]byte(normaliseSource(source)))
	sum := sha256.Sum256([]byte(uid + "|" + canonicalPath + "|" + strings.ToLower(name) + "|" +
		strings.Join(names, ",") + "|" + hex.EncodeToString(src[:])))
	return hex.EncodeToString(sum[:])
}

func normaliseSource(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// RunJudged runs one judged check on a tool call's changes. In order: no
// trigger → pass (no_trigger); deterministic-only evidence → pass, judge not
// run; no candidate scoring ReuseThreshold (the judged file itself
// excluded) → pass (no_candidate); a suppression of the fingerprint →
// suppressed; the cap reached → capped (no model call); then the judge,
// deadline JudgeDeadline: FAIL → violation, PASS → pass, UNSURE, a refusal,
// a timeout, queue pressure, an unverified peer or a missing helper →
// unavailable with that reason code. Under advise evidence a violation is
// advisory and an unavailable result is advisory too: neither denies. The
// finding's Match is the question, "Reuse `Button` (src/components/Button.tsx)?".
func RunJudged(ctx context.Context, c JudgedCheck, ch []FileChange, idx Index, cl *lms.Client, elig Eligibility) Finding {
	return runJudged(ctx, c, ch, idx, cl, elig, false)
}

func runJudged(ctx context.Context, c JudgedCheck, ch []FileChange, idx Index, cl *lms.Client, elig Eligibility, advisory bool) Finding {
	f := Finding{ConstraintUID: c.UID, DisplayID: c.DisplayID, Kind: KindJudged, Result: ResultPass}
	fc, rel, name, props, src, ok := reuseTarget(ch, c.RepoRoot)
	if !ok {
		f.Reason = JudgedNoTrigger
		return f
	}
	f.Path = fc.CanonicalPath
	if f.Path == "" {
		f.Path = fc.Path
	}
	if elig.Verdict == VerdictDeterministicOnly {
		f.Reason = JudgedDeterministicOnly
		return f
	}
	if len(idx.Components) == 0 {
		f.Reason = JudgedNoIndex
		return f
	}
	var cands []Candidate
	for _, cand := range TopK(idx, name, props, maxJudgeCands+1) {
		if cand.Path == rel {
			continue // the new component itself, indexed after a refresh
		}
		cands = append(cands, cand)
	}
	if len(cands) > maxJudgeCands {
		cands = cands[:maxJudgeCands]
	}
	if len(cands) == 0 || cands[0].Score < ReuseThreshold {
		f.Reason = JudgedNoCandidate
		return f
	}
	var names []string
	for _, cand := range cands {
		names = append(names, cand.Name)
	}
	f.Fingerprint = JudgedFingerprint(c.UID, f.Path, name, names, src)
	f.Match = fmt.Sprintf("Reuse `%s` (%s)?", cands[0].Name, cands[0].Path)
	if suppressed(c.State, c.UID, judgedRevision(c.State, c.UID), KindJudged, f.Path, f.Fingerprint) {
		f.Result = ResultSuppressed
		return f
	}
	if !advisory && JudgedCapped(c.State) {
		f.Result, f.Reason = ResultCapped, JudgedCappedReason
		return f
	}
	f.Result, f.Reason = judge(ctx, cl, c, name, src, cands)
	if !advisory && !elig.Enforces() && (f.Result == ResultViolation || f.Result == ResultUnavailable) {
		f.Result = ResultAdvisory
	}
	return f
}

// PostReuse retains only the redacted, bounded addition needed by the detached judge.
type PostReuse struct {
	Root   string     `json:"root"`
	Change FileChange `json:"change"`
}

func PreparePostReuse(changes []FileChange, sanitize func(string) string) *PostReuse {
	root := ReuseRepoRoot(changes)
	if root == "" {
		return nil
	}
	fc, _, _, _, source, ok := reuseTarget(changes, root)
	if !ok {
		return nil
	}
	// The trigger uses whether an existing body was replaced, not its text.
	if len(fc.Removed) != 0 {
		fc.Removed = []string{""}
	}
	fc.Added = strings.Split(sanitize(source), "\n")
	return &PostReuse{Root: root, Change: fc}
}

func evaluatePostReuse(ctx context.Context, scope Scope, snapshot State, reuse PostReuse) (Finding, Eligibility) {
	if snapshot.Selection == (lms.Selection{}) {
		snapshot.Selection = lms.ResolveChecker(ctx, scope.Provider)
	}
	elig := ForSelection(RuleFamilyComponentReuse, snapshot.Selection, CurrentVersions())
	index, _ := LoadIndex(reuse.Root)
	finding := runJudged(ctx, ReuseCheck(snapshot, reuse.Root), []FileChange{reuse.Change}, index, &lms.Client{}, elig, true)
	return finding, elig
}

// judge asks the helper and maps its answer.
func judge(ctx context.Context, cl *lms.Client, c JudgedCheck, name, src string, cands []Candidate) (result, reason string) {
	if cl == nil {
		return ResultUnavailable, JudgedNoHelper
	}
	lines := strings.Split(src, "\n")
	if len(lines) > maxJudgeHunkLines {
		lines = lines[:maxJudgeHunkLines]
	}
	p := lms.JudgePayload{RuleText: c.RuleText, Hunk: "component " + name + "\n" + strings.Join(lines, "\n")}
	for _, cand := range cands {
		p.Candidates = append(p.Candidates, lms.Candidate{Name: cand.Name, Path: cand.Path, Props: cand.Props})
	}
	ctx, cancel := context.WithTimeout(ctx, JudgeDeadline)
	defer cancel()
	res, err := cl.Do(ctx, LMSSession(c.State), lms.OpJudge, p)
	if err != nil {
		return ResultUnavailable, judgeErrorCode(err)
	}
	var out lms.JudgeResult
	if err := res.Decode(&out); err != nil {
		return ResultUnavailable, JudgedUnparseable
	}
	switch out.Verdict {
	case "FAIL":
		return ResultViolation, JudgedFail
	case "PASS":
		return ResultPass, JudgedPass
	case "UNSURE":
		return ResultUnavailable, JudgedUnsure
	}
	return ResultUnavailable, JudgedUnparseable
}

// judgeErrorCode maps a helper failure to a reason code, never a verdict.
func judgeErrorCode(err error) string {
	var le *lms.Error
	if errors.As(err, &le) && le.Code != "" {
		switch le.Code {
		case lms.CodeGuardrail:
			return lms.CodeRefusal
		}
		return le.Code
	}
	if u, ok := lms.AsUnavailable(err); ok {
		switch u.Code {
		case lms.UnavailableNoHelper, lms.UnavailableUnsupportedOS:
			return JudgedNoHelper
		case lms.UnavailablePeerRejected:
			return JudgedPeerUnverified
		case lms.UnavailableDeadline:
			return lms.CodeTimeout
		}
		return u.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return lms.CodeTimeout
	}
	return JudgedUnparseable
}

// judgedRevision is the revision of the session constraint a judged
// finding belongs to, or 0 for the built-in reuse rule, which has none.
func judgedRevision(s State, uid string) int {
	for _, c := range s.AllConstraints() {
		if c.UID == uid {
			return c.Revision
		}
	}
	return 0
}

// RecordJudged records a judged finding in the session, inside the Update
// that decides the action, and reports whether it denies. It re-reads the
// suppressions and the cap under the lock: two hooks asking at once are
// serialised, so a fifth interruption cannot be counted twice. An enforcing
// unavailable result passes when the developer overrode this exact action
// (spent only when pass is true and the caller commits) or on_timeout is
// allow. A denying finding becomes the pending finding `ack reuse` answers;
// the caller counts the interruption (CountInterruption, cause judged). An
// advisory or capped finding leaves a note for the agent.
func RecordJudged(s *State, f Finding, elig Eligibility, a Attempt, now time.Time) (Finding, bool) {
	return recordJudged(s, f, elig, a, now, false)
}

// RecordJudgedAdvisory records reuse evidence without creating a pending answer.
func RecordJudgedAdvisory(s *State, f Finding, elig Eligibility, a Attempt, now time.Time) Finding {
	f, _ = recordJudged(s, f, elig, a, now, true)
	return f
}

func recordJudged(s *State, f Finding, elig Eligibility, a Attempt, now time.Time, advisory bool) (Finding, bool) {
	js := s.Judged
	if js == nil {
		js = &JudgedState{}
	}
	if f.Reason != JudgedNoTrigger {
		js.Verdict, js.Evidence, js.Reason = elig.Verdict, elig.Evidence, elig.Reason
	}
	deny := false
	switch f.Result {
	case ResultViolation, ResultUnavailable:
		switch {
		case suppressed(*s, f.ConstraintUID, judgedRevision(*s, f.ConstraintUID), KindJudged, f.Path, f.Fingerprint):
			f.Result = ResultSuppressed
		case advisory:
			js.Verdict, js.Evidence, js.Reason = elig.Verdict, elig.Evidence, f.Reason
		case f.Result == ResultUnavailable && overrideFor(*s, a.Fingerprint, f.ConstraintUID) >= 0:
			f.Reason = OverriddenPrefix + f.Reason
			f.Result = ResultPass
		case f.Result == ResultUnavailable:
			// A check that could not decide is a silent note (check.Act).
			f.Reason = "not checked: " + f.Reason
			f.Result = ResultPass
		case JudgedCapped(*s):
			f.Result, f.Reason = ResultCapped, JudgedCappedReason
		default:
			deny = true
			f.ID = FindingID(a.ID, f.ConstraintUID, 0)
			occurrence := NewCheckOccurrenceID()
			if p := js.Pending; p != nil && p.OccurrenceID != "" && p.Attempt == a.Fingerprint && p.Result == f.Result && p.ConstraintUID == f.ConstraintUID {
				occurrence = p.OccurrenceID
			}
			js.Pending = &PendingFinding{ID: f.ID, OccurrenceID: occurrence, ConstraintUID: f.ConstraintUID, Result: f.Result, Attempt: a.Fingerprint,
				Matches: []PendingMatch{{Path: f.Path, Fingerprint: f.Fingerprint, Match: f.Match}}, At: now}
		}
	}
	if note := advisoryText(f); note != "" {
		js.Advisory = append(js.Advisory, AdvisoryNote{AttemptID: a.ID, Attempt: a.Fingerprint, Text: note, At: now})
		if len(js.Advisory) > maxAdvisoryNotes {
			js.Advisory = js.Advisory[len(js.Advisory)-maxAdvisoryNotes:]
		}
	}
	if js.Verdict != "" || js.Pending != nil || len(js.Advisory) > 0 || len(js.Labels) > 0 {
		s.Judged = js
	}
	return f, deny
}

// JudgedAllowed reports whether a passing judged finding passed because the
// developer let it through after the check asked: an override of a check
// that could not run, or an exception to a break (a suppression). A match
// the developer called wrong is not a break they allowed.
func JudgedAllowed(s State, f Finding) bool {
	switch {
	case strings.HasPrefix(f.Reason, OverriddenPrefix):
		return true
	case f.Result == ResultSuppressed:
		return s.Judged == nil || !slices.ContainsFunc(s.Judged.Labels, func(l JudgedLabel) bool { return l.Fingerprint == f.Fingerprint })
	}
	return false
}

// advisoryText is what the agent is told about an advisory or capped
// finding: a FAIL under advise evidence, or a capped check that found a
// candidate. Nothing is said about an advisory unavailable result.
func advisoryText(f Finding) string {
	switch {
	case f.Result == ResultAdvisory && f.Reason == JudgedFail, f.Result == ResultCapped && f.Match != "":
		return "OpenBox (advisory, nothing was blocked): " + f.Match + " The new component in " +
			filepath.Base(f.Path) + " may duplicate an existing one; prefer reusing it."
	}
	return ""
}

// TakeAdvisory removes and returns the advisory notes for an action that
// ran (matched by its tool_use_id or its fingerprint).
func TakeAdvisory(s *State, a Attempt) []string {
	if s.Judged == nil {
		return nil
	}
	var out []string
	keep := s.Judged.Advisory[:0]
	for _, n := range s.Judged.Advisory {
		if (a.ID != "" && n.AttemptID == a.ID) || (a.Fingerprint != "" && n.Attempt == a.Fingerprint) {
			out = append(out, n.Text)
			continue
		}
		keep = append(keep, n)
	}
	s.Judged.Advisory = keep
	if len(s.Judged.Advisory) == 0 {
		s.Judged.Advisory = nil
	}
	return out
}

// Ack forms for the reuse question.
const (
	ReuseAckException = AckException
	ReuseAckWrong     = AckWrong
)

// ApplyReuseAck applies the developer's answer to the pending judged
// finding (reason already redacted) and returns the line shown. exception
// on a violation passes that component (its fingerprint) for the session;
// wrong does the same and records a wrong label; exception on an
// unavailable result lets that one action through once; wrong on an
// unavailable result is refused (nothing was judged). Its grants are
// lasting: they are signed for this session after the developer's
// out-of-band confirmation. In a process that cannot confirm (a hook) the
// error wraps *approvalsig.NeedsConfirmation and nothing is recorded; when
// they cannot be signed (the key is unavailable, the developer declined)
// nothing is recorded and the line says so.
func ApplyReuseAck(s *State, kind, reason string) (string, error) {
	reason = truncateRunes(strings.TrimSpace(reason), MaxAckReason)
	if s.Judged == nil || s.Judged.Pending == nil {
		return "OpenBox: no reuse question is pending; nothing was recorded", nil
	}
	p := s.Judged.Pending
	now := time.Now().UTC().Round(0)
	// sealed signs the answer's grants; ok is false when the answer stops
	// there with nothing recorded, with line or err saying why.
	sealed := func(a *answerSeal, summary string) (line string, ok bool, err error) {
		err = a.seal(summary)
		switch {
		case err == nil:
			return "", true, nil
		case errors.Is(err, approvalsig.ErrNeedsConfirmation):
			return "", false, err
		}
		return "OpenBox: reuse not acknowledged: " + err.Error() + "; nothing was recorded", false, nil
	}
	var line string
	switch {
	case p.Result == ResultViolation:
		// Every suppression is signed before anything is recorded, so a
		// signing failure leaves the question pending and unanswered.
		rev := judgedRevision(*s, p.ConstraintUID)
		var (
			add   []Suppression
			seal  answerSeal
			paths []string
		)
		for _, m := range p.Matches {
			if suppressed(*s, p.ConstraintUID, rev, KindJudged, m.Path, m.Fingerprint) ||
				slices.ContainsFunc(add, func(x Suppression) bool { return x.Path == m.Path && x.Fingerprint == m.Fingerprint }) {
				continue
			}
			x := Suppression{ConstraintUID: p.ConstraintUID, Revision: rev,
				CheckKind: KindJudged, Path: m.Path, Fingerprint: m.Fingerprint, Reason: reason, At: now}
			i := len(add)
			add = append(add, x)
			seal.add(sigSuppression, x.fields(*s), func(sig string) { add[i].Sig = sig })
			paths = append(paths, m.Path)
		}
		verb := "Acknowledge the reuse finding"
		if kind == ReuseAckWrong {
			verb = "Mark the reuse finding wrong"
		}
		if l, ok, err := sealed(&seal, verb+": "+strings.Join(paths, ", ")+" is not asked about again in this session"); !ok {
			return l, err
		}
		s.Suppressions = append(s.Suppressions, add...)
		if kind == ReuseAckWrong {
			for _, m := range p.Matches {
				s.Judged.Labels = append(s.Judged.Labels, JudgedLabel{Fingerprint: m.Fingerprint, Reason: reason, At: now})
			}
		}
		line = "OpenBox: reuse acknowledged (this component is not asked again)"
		if kind == ReuseAckWrong {
			line = "OpenBox: reuse question marked wrong (this component is not asked again)"
		}
	case kind == ReuseAckException:
		if overrideFor(*s, p.Attempt, p.ConstraintUID) < 0 {
			o := Override{Attempt: p.Attempt, ConstraintUID: p.ConstraintUID, Reason: reason, At: now}
			var seal answerSeal
			seal.add(sigOverride, o.fields(*s), func(sig string) { o.Sig = sig })
			if l, ok, err := sealed(&seal, "Acknowledge the reuse finding: let the call the reuse check could not check through for this session"); !ok {
				return l, err
			}
			s.Overrides = append(s.Overrides, o)
		}
		line = "OpenBox: reuse acknowledged for that exact call, which could not be checked, for the rest of this session"
	default:
		return "OpenBox: not acknowledged: the reuse check could not run, so nothing was judged; reply exception for this action", nil
	}
	emitJudgedLabel(*s, *p, kind)
	s.Judged.Pending = nil
	return line + "; ask the agent to retry", nil
}

// ReuseRepoRoot is the repo root of the change that triggers the reuse
// check (see reuseTarget), or "" when no change does. It reads only
// directory entries and the change itself, never runs git, so a call that
// cannot trigger costs nothing; the index is loaded only after a trigger.
func ReuseRepoRoot(ch []FileChange) string {
	for _, c := range ch {
		p := c.CanonicalPath
		if p == "" {
			p = c.Path
		}
		if c.Coverage == CoverageUnavailable || p == "" || !IsComponentSource(p) {
			continue
		}
		root := repoDirOf(p)
		if root == "" {
			continue
		}
		root = Canonical(root)
		if _, _, _, _, _, ok := reuseTarget([]FileChange{c}, root); ok {
			return root
		}
	}
	return ""
}
