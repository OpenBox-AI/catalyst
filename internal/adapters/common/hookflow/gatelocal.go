package hookflow

import (
	"context"
	"errors"
	"io"
	"log"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

type personalApprovalKey struct{}

type personalApproval struct {
	required   bool
	autonomous bool
	resolved   map[string]string
}

// WithPersonalApproval carries an explicit preflight approval requirement to
// the local gate. Advisory findings never set this requirement.
func WithPersonalApproval(ctx context.Context) context.Context {
	return context.WithValue(ctx, personalApprovalKey{}, new(personalApproval))
}

// runLocal is Run in standalone mode: the verdict is decided on this
// machine from the developer's own rule files by the copied decider, and is
// final. It never builds a client, drains, spools, escalates or waits for an
// approval, and the decision is never fail-open: there is no server whose
// absence could make it so. With no org gate (org constraints off, or no
// usable session scope) there is nothing authored to decide, and the call is
// allowed.
func (g EnforceGate) runLocal(ctx context.Context, logger *log.Logger, stdout io.Writer, t EnforceTarget) ApplyResult {
	sessionID := t.SessionID()
	localRedaction := devconfig.ResolveSecretDetection() || devconfig.ResolveContentCapture()
	req := t.DecisionRequest(localRedaction)
	local := NewDecider().Decide(ctx, req)
	before := ""
	if req.Content != nil {
		before = req.Content.FileText
	}
	traceLocalRedaction(sessionID, req.EventType, before, local.RedactedContent, local.RedactionCategories, TraceActivityFrom(ctx))

	guard, _ := ctx.Value(personalApprovalKey{}).(*personalApproval)
	dec := EvaluationDecision(client.Evaluation{Verdict: client.VerdictAllow})
	if g.catalyst == nil && g.Org != nil {
		if org := g.Org.prepare(ctx, logger, nil, t.ToolName(), t.ToolInput(), false); org != nil {
			dec = g.localVerdict(logger, t, org, guard)
		}
	}
	dec.RedactedContent = local.RedactedContent
	dec.RedactionCategories = local.RedactionCategories
	dec.InFile = local.InFile

	if g.catalyst != nil {
		dec = g.validateProceed(ctx, dec, localRedaction, t.ToolInput())
		res := g.apply(ctx, stdout, logger, t, dec, localRedaction)
		if g.Record != nil {
			g.Record(dec, res)
		}
		return res
	}

	if guard != nil {
		if guard.autonomous {
			validated := g.validateProceed(ctx, dec, localRedaction, t.ToolInput())
			if validated.Evaluation.Verdict == client.VerdictBlock && validated.Evaluation.Reason == localGateFailedText {
				res := ApplyDecision(stdout, validated, false, t.ToolInput(), g.Contract)
				if !res.Refused || res.WriteState != "complete" {
					panic(Fault{Cause: errors.New("could not deliver the changed rule denial")})
				}
				if output, ok := stdout.(*sessionWarningOutput); ok {
					output.required = true
				}
				if g.Record != nil {
					g.Record(validated, res)
				}
				return res
			}
		}
		if res, held := g.applyPersonalApproval(logger, stdout, t, dec, guard.required); held {
			return res
		}
	}
	return g.applyPersonalAdvisory(TraceActivityFrom(ctx), dec, t)
}

const personalApprovalReason = "OpenBox held this action for its required human approval."

func (g EnforceGate) applyPersonalApproval(logger *log.Logger, stdout io.Writer, t EnforceTarget, dec decision.Decision, required bool) (ApplyResult, bool) {
	if dec.Evaluation.Verdict != client.VerdictRequireApproval {
		if !required && !hasLocalApprover(dec.Evaluation.ConstraintDecision) {
			return ApplyResult{}, false
		}
		dec = EvaluationDecision(client.Evaluation{Verdict: client.VerdictBlock, Reason: personalApprovalReason})
	}
	res := ApplyDecision(stdout, dec, false, t.ToolInput(), g.Contract)
	if g.Record != nil {
		g.Record(dec, res)
	}
	if !res.Refused || !res.Emitted {
		err := errors.New("could not deliver the human approval requirement")
		logger.Print(err)
		panic(Fault{Cause: err})
	}
	if output, ok := stdout.(*sessionWarningOutput); ok {
		output.required = true
	}
	return res, true
}

func hasLocalApprover(findings *client.ConstraintDecision) bool {
	if findings == nil {
		return false
	}
	for _, group := range [][]client.ConstraintFinding{findings.Unresolved, findings.Advisory} {
		for _, finding := range group {
			if finding.Approver != "" && finding.Approver != decide.ApproverNone {
				return true
			}
		}
	}
	return false
}

// localVerdict decides one prepared attempt. A rule file that does not
// parse, or a store that cannot be read or written, denies the call: an
// authored rule is never skipped because its file or its bookkeeping failed.
func (g EnforceGate) localVerdict(logger *log.Logger, t EnforceTarget, org *orgAttempt, guard *personalApproval) decision.Decision {
	if org.broken != "" {
		return EvaluationDecision(client.Evaluation{Verdict: client.VerdictBlock, Reason: org.broken})
	}
	st, _ := g.Org.Ack.(*localcore.AckStore)
	if org.pack == nil || st == nil {
		logger.Printf("org constraints: local pack or store unavailable for %s", org.facts.Repo)
		return EvaluationDecision(client.Evaluation{Verdict: client.VerdictBlock,
			Reason: "your rule files could not be checked on this machine; retry the action"})
	}
	act := localcore.Action{SessionID: g.runID(t), ActivityType: t.ToolName(), ActivityInput: t.ToolInput(), Advisory: true}
	pack := org.pack.Pack
	if guard != nil && len(guard.resolved) > 0 {
		pack.Rules = slices.DeleteFunc(slices.Clone(pack.Rules), func(rule orgconstraints.Rule) bool {
			revision, ok := guard.resolved[rule.RuleUID]
			return ok && revision == rule.RuleRevisionUID
		})
	}
	eval, err := localcore.Evaluate(org.facts, pack, st, act, g.Org.now())
	if err != nil {
		logger.Printf("org constraints: local verdict: %v", err)
		return EvaluationDecision(client.Evaluation{Verdict: client.VerdictBlock,
			Reason: "The rule decision could not be recorded on this machine."})
	}
	return EvaluationDecision(eval)
}
