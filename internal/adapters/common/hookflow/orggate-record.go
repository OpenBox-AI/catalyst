package hookflow

import (
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// OrgPerCallOutcome is the outcome of the per-call record the organization
// gate writes; the Catalyst pass writes "catalyst" on the same stage.
const OrgPerCallOutcome = "org"

// record writes what the organization's own rules came to on this call: one
// content-free constraints.per_call record, joined to the call's Catalyst
// record by the hook invocation. Its rows are the organization- and
// group-scope rules of the pack that applied to the call, each named by
// rule and revision id only, with a result enum: "breaks" only where Core
// held or denied the call on that rule, "advisory" where Core noted it,
// "unsure" where the rule could not check the call and Core let it through,
// and "ok" otherwise. A rule that could not check the call also carries
// grade "unknown". verdict is the call's final answer.
//
// Organization mode only: the standalone gate checks the developer's own
// rule files, which the Catalyst record already covers. Nothing is written
// when no facts were prepared or Core did not decide the call (unreachable
// or timed out); the fail-closed answer is recorded elsewhere. The record
// holds no tool input, path, command, rule text or reason, so a private
// session gets the same record.
func (o *OrgGate) record(a TraceActivity, tool string, att *orgAttempt, core decision.Decision, res ApplyResult) {
	if o == nil || o.standalone() || att == nil || att.broken != "" || core.Source != SourceEvaluate {
		return
	}
	verdict := catalystAllow
	if res.Refused {
		verdict = catalystDeny
	}
	detail := map[string]any{"tool": structuralLabel(tool), "verdict": verdict, "coverage": structuralLabel(att.facts.Coverage),
		"considered": orgConsidered(att, core.Evaluation, res.Warned)}
	trace.Emit(a.Record(trace.Record{Provider: o.Scope.Provider, SessionID: o.Scope.SessionID, Stage: trace.StagePerCall,
		Outcome: OrgPerCallOutcome, Detail: detail}))
}

// orgConsidered is one row per organization- or group-scope pack rule the
// facts checked against the call (any result but not_applicable), in the
// facts' rule order; a judged rule, which Core alone checks, only when Core
// named it. warned is whether the call's answer carried a warning
// to the agent.
func orgConsidered(att *orgAttempt, e client.Evaluation, warned bool) []Considered {
	rows := []Considered{}
	if att.pack == nil {
		return rows
	}
	scopes := make(map[string]string, len(att.pack.Pack.Rules))
	for _, r := range att.pack.Pack.Rules {
		scopes[r.RuleUID] = ruleSource(r.ScopeType)
	}
	var unresolved, advisory []client.ConstraintFinding
	cd := e.ConstraintDecision
	held := false
	if cd != nil {
		unresolved, advisory = cd.Unresolved, cd.Advisory
		held = !cd.Retryable && (e.Verdict == client.VerdictRequireApproval || e.Verdict == client.VerdictBlock || e.Verdict == client.VerdictHalt)
	}
	for _, r := range att.facts.Results {
		source := scopes[r.RuleUID]
		if r.Result == orgconstraints.ResultNotApplicable || (source != constraints.SourceOrg && source != constraints.SourceGroup) {
			continue
		}
		inUnresolved := slices.ContainsFunc(unresolved, func(f client.ConstraintFinding) bool { return f.RuleUID == r.RuleUID })
		inAdvisory, shown := false, false
		for _, f := range advisory {
			if f.RuleUID == r.RuleUID {
				inAdvisory, shown = true, shown || advisoryFindingShown(f)
			}
		}
		c := Considered{RuleUID: structuralLabel(r.RuleUID), RevisionUID: structuralLabel(r.RuleRevisionUID), Source: source,
			Method: constraints.MethodExact, Result: "ok"}
		// A judged rule is never checked on this machine: the facts mark it
		// unavailable on every call, whatever its trigger, and Core judges
		// it. It is a row only when Core named it, and never undecided here.
		judged := r.ReasonCode == orgconstraints.ReasonJudgedNotEvaluated
		if judged {
			if !inUnresolved && !inAdvisory {
				continue
			}
			c.Method = constraints.MethodJudged
		}
		undecided := r.Result == orgconstraints.ResultUnavailable && !judged
		if undecided {
			c.Grade = check.GradeUnknown
		}
		switch {
		case inUnresolved && held:
			c.Result = outcomeBreaks
		case inUnresolved || inAdvisory:
			// Core noted the rule and let the call through; the agent was
			// told only when the answer carried the warning.
			c.Result, c.Quiet = "advisory", !(warned && (inUnresolved || shown))
		case undecided:
			c.Result = "unsure"
		}
		rows = append(rows, c)
	}
	return rows
}
