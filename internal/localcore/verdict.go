package localcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// Action is what a local decision needs beyond the facts, the part core
// derives from the event itself: the session a grant is scoped to (the wire
// run id), and the activity a once grant binds.
type Action struct {
	SessionID     string
	ActivityType  string
	ActivityInput json.RawMessage
	// Advisory keeps the evaluation as evidence without consuming a grant
	// or counting a policy review as a developer interruption.
	Advisory bool
}

// Evaluate decides one call's authored-rule facts against the local pack,
// the way core's constraint leg does, and returns the evaluation core would
// have answered: the copied decider makes the decision, st supplies the
// session's grants and the developer's suppressions, records every finding
// so it can be acknowledged, and spends the once grants the decision used,
// all under one lock.
//
// Standalone has no second person, so a rule that asks for an approval is
// decided as one the developer acknowledges. Malformed facts are a block,
// never an allow. The error return is a store failure; the caller must not
// treat it as an allow.
func Evaluate(facts orgconstraints.Facts, pack orgconstraints.Pack, st *AckStore, act Action, now time.Time) (client.Evaluation, error) {
	if st == nil {
		return client.Evaluation{}, errors.New("local verdict: no acknowledgement store")
	}
	wire, code := decide.ParseFacts(facts.Marshal())
	if code != "" {
		return client.Evaluation{Verdict: client.VerdictBlock, Reason: "constraint facts rejected: " + code}, nil
	}
	if pack.Readiness == decide.ReadinessReadyEmpty {
		return client.Evaluation{Verdict: client.VerdictAllow}, nil // no authored rules: nothing to add
	}

	ruleByUID := map[string]orgconstraints.Rule{}
	for _, r := range pack.Rules {
		ruleByUID[r.RuleUID] = r
	}
	in := decide.Input{
		Provider:    wire.HostProvider(),
		Snapshot:    decide.Snapshot{Readiness: pack.Readiness, Generation: pack.Generation, PolicyHash: pack.PolicyHash, Rules: applicableRules(pack.Rules, wire.Repo)},
		Facts:       wire.DeciderFacts(),
		InputDigest: decide.InputDigest(act.ActivityType, act.ActivityInput, wire),
		JudgedCap:   decide.DefaultJudgedCap,
		Now:         now,
	}
	decisionID := uuid.NewString()
	var d decide.Decision
	var recorded []storedFinding
	err := st.update(context.Background(), func(s *ackState) error {
		var at []int
		if pack.Readiness == decide.ReadinessReady && !act.Advisory {
			in.Grants, at = sessionGrants(s, act.SessionID, wire.Continuation, now)
			in.Suppressions = repoSuppressions(s, wire.Repo)
			in.JudgedInterruptions = judgedCount(s, act.SessionID)
		}
		d = decide.Decide(in)
		for _, i := range d.ConsumedOnce {
			s.Grants[at[i]].ConsumedAt = now
		}
		if d.JudgedInterruption && !act.Advisory {
			s.Judged = append(s.Judged, judgedAction{SessionID: act.SessionID, ActionID: wire.ActionID, At: now})
		}
		recorded = findingRecords(d, ruleByUID, decisionID, act.SessionID, wire.Repo, in.InputDigest, now)
		s.Findings = append(s.Findings, recorded...)
		return nil
	})
	if err != nil {
		return client.Evaluation{}, fmt.Errorf("local verdict: %w", err)
	}
	return evaluation(d, recorded, decisionID, wire.AttemptID, act.ActivityType), nil
}

// applicableRules is the pack's rules for the facts' repo (a repo rule only
// for its own repo, as core's leg filters), with an approval rule decided
// as the developer's own acknowledgement.
func applicableRules(rules []orgconstraints.Rule, repo string) []decide.Rule {
	out := make([]decide.Rule, 0, len(rules))
	for _, r := range rules {
		if r.ScopeType == "repo" && r.ScopeRef != repo {
			continue
		}
		onViolation := r.OnViolation
		if onViolation == decide.ActionApprove {
			onViolation = decide.ActionAcknowledge
		}
		out = append(out, decide.Rule{RuleUID: r.RuleUID, RuleRevisionUID: r.RuleRevisionUID, Label: r.Label,
			Instruction: r.Instruction, Owner: r.Owner, Status: r.Status, CheckKind: r.CheckKind,
			OnViolation: onViolation, OnTimeout: r.OnTimeout})
	}
	return out
}

func judgedCount(s *ackState, sessionID string) int {
	seen := map[string]bool{}
	for _, j := range s.Judged {
		if j.SessionID == sessionID {
			seen[j.ActionID] = true
		}
	}
	return len(seen)
}

// findingRecords gives every finding of a decision its identity and signs
// it, so a later acknowledgement reads exactly what the engine decided. A
// finding is unresolved when the verdict waits on it; Decide lists those in
// order as a subsequence of all findings. With the key unavailable a finding
// is kept unsigned (the failure goes to the trace through approvalsig's
// observer): the decision stands, and a reply to it is refused.
func findingRecords(d decide.Decision, rules map[string]orgconstraints.Rule, decisionID, sessionID, repo, inputDigest string, now time.Time) []storedFinding {
	out := make([]storedFinding, 0, len(d.Findings))
	j := 0
	for _, f := range d.Findings {
		unresolved := j < len(d.Unresolved) && sameFinding(f, d.Unresolved[j])
		if unresolved {
			j++
		}
		rule := rules[f.RuleUID]
		rec := storedFinding{FindingID: uuid.NewString(), DecisionID: decisionID, SessionID: sessionID,
			Repo: repo, RuleUID: f.RuleUID, RuleRevisionUID: f.RuleRevisionUID, Label: f.Label, Result: f.Result,
			Path: f.Path, Fingerprint: f.Fingerprint, CheckKind: f.CheckKind, InputDigest: inputDigest,
			Approver: f.Approver, OnViolation: rule.OnViolation, ReasonPolicy: rule.ReasonPolicy,
			ReasonCode: f.Reason, Unresolved: unresolved, At: now.UTC().Round(0)}
		rec.Sig, _ = approvalsig.Seal(sigFinding, rec.fields())
		out = append(out, rec)
	}
	return out
}

func sameFinding(a, b decide.Finding) bool {
	return a.RuleUID == b.RuleUID && a.RuleRevisionUID == b.RuleRevisionUID && a.Result == b.Result &&
		a.Path == b.Path && a.Fingerprint == b.Fingerprint && a.Approver == b.Approver && a.Advisory == b.Advisory &&
		a.Reason == b.Reason && strings.Join(a.Replies, ",") == strings.Join(b.Replies, ",")
}

// repliesFor is what a recorded finding allows the developer to answer: a
// self violation takes an exception or a wrong label, an unperformed check
// only an exception for that action. Anything else takes feedback only.
func repliesFor(f storedFinding) []string {
	if !f.Unresolved || f.Approver != decide.ApproverSelf {
		return []string{}
	}
	if f.Result == decide.FindingUnavailable {
		return []string{decide.ReplyException}
	}
	return []string{decide.ReplyException, decide.ReplyWrong}
}

var verdicts = map[int]client.Verdict{
	decide.VerdictAllow:           client.VerdictAllow,
	decide.VerdictConstrain:       client.VerdictConstrain,
	decide.VerdictRequireApproval: client.VerdictRequireApproval,
	decide.VerdictBlock:           client.VerdictBlock,
	decide.VerdictHalt:            client.VerdictHalt,
}

// evaluation builds the response core's leg builds from a stored decision.
// tool is the call's tool name, which the reason names for a rule that could
// not be checked.
func evaluation(d decide.Decision, recorded []storedFinding, decisionID, attemptID, tool string) client.Evaluation {
	cd := client.ConstraintDecision{DecisionID: decisionID, AttemptID: attemptID, Readiness: d.Readiness,
		Retryable: d.Retryable, Reason: d.Reason, CoverageLost: d.CoverageLost, Unresolved: []client.ConstraintFinding{}}
	var waits []storedFinding
	for _, f := range recorded {
		cf := client.ConstraintFinding{FindingID: f.FindingID, RuleUID: f.RuleUID, RuleRevisionUID: f.RuleRevisionUID,
			Label: f.Label, Result: f.Result, CheckKind: f.CheckKind, Path: f.Path, Approver: f.Approver,
			Replies: repliesFor(f), Reason: f.ReasonCode}
		if f.Unresolved {
			cd.Unresolved = append(cd.Unresolved, cf)
			waits = append(waits, f)
		} else {
			cd.Advisory = append(cd.Advisory, cf)
		}
	}
	verdict, ok := verdicts[d.Verdict]
	if !ok {
		verdict = client.VerdictBlock // an unknown tier is never an allow
	}
	ev := client.Evaluation{Verdict: verdict, ConstraintDecision: &cd}
	if verdict == client.VerdictRequireApproval && d.Approver != "" {
		route := &client.ApprovalRoute{Approver: d.Approver}
		for _, f := range waits {
			if d.Approver == decide.ApproverSelf || f.Approver == decide.ApproverAdmin {
				route.RuleUID, route.RuleRevisionUID, route.FindingID = f.RuleUID, f.RuleRevisionUID, f.FindingID
				break
			}
		}
		ev.Approval = route
	}
	if verdict != client.VerdictAllow {
		ev.Reason = constraintReason(d, waits, tool)
	}
	return ev
}

// constraintReason is core's content-free reason text. A rule that could
// not be checked also says which tool and why, so the developer can tell a
// call OpenBox cannot read from a rule that was broken.
func constraintReason(d decide.Decision, waits []storedFinding, tool string) string {
	if d.Retryable {
		return fmt.Sprintf("authored constraints not current (%s) - refresh the pack and retry", d.Reason)
	}
	parts := make([]string, 0, len(waits))
	for i, f := range waits {
		if i == 3 {
			parts = append(parts, fmt.Sprintf("and %d more", len(waits)-3))
			break
		}
		where := ""
		if f.Path != "" {
			where = " at " + f.Path
		}
		part := fmt.Sprintf("%s %s%s", f.Label, f.Result, where)
		if f.Result == decide.FindingUnavailable {
			part += " (" + uncheckedWhy(tool, f.ReasonCode) + ")"
		}
		parts = append(parts, part)
	}
	if d.Verdict == decide.VerdictRequireApproval {
		if d.Approver == decide.ApproverSelf {
			return "authored constraint needs your acknowledgement: " + strings.Join(parts, "; ")
		}
		return "authored constraint needs an admin approval: " + strings.Join(parts, "; ")
	}
	return "authored constraint blocks this action: " + strings.Join(parts, "; ")
}

// uncheckedWhy says, in a few words, why a rule could not be checked on a
// call to tool: what its reason code means, or the code itself.
func uncheckedWhy(tool, code string) string {
	why := code
	switch code {
	case orgconstraints.ReasonChangeNotInspectable:
		why = "the files it changes could not be read"
		if strings.HasPrefix(tool, "mcp__") {
			why = "it is an MCP tool whose writes are not understood"
		}
	case orgconstraints.ReasonCheckUnsupported:
		why = "the rule's check is not supported here"
	case "":
		why = "no reason was recorded"
	}
	if tool == "" {
		return "could not check: " + why
	}
	return "could not check " + tool + ": " + why
}
