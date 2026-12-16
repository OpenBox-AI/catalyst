package hookflow

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
)

// A malformed operation selector must never become an unscoped rule or a
// verified mismatch. The rule file reader also validates before activation.
type ruleTrigger struct {
	Paths    []string                 `json:"paths"`
	Selector *constraints.MCPSelector `json:"selector"`
}

func decodeRuleTrigger(raw json.RawMessage) ruleTrigger {
	if len(raw) == 0 {
		return ruleTrigger{}
	}
	var trigger ruleTrigger
	invalid := ruleTrigger{Selector: &constraints.MCPSelector{}}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, &trigger) != nil {
		return invalid
	}
	for key := range fields {
		if strings.EqualFold(key, "selector") && key != "selector" {
			return invalid
		}
	}
	if selector, ok := fields["selector"]; ok {
		if trigger.Selector == nil || !unambiguousToolInput(raw) {
			return invalid
		}
		var keys map[string]json.RawMessage
		if json.Unmarshal(selector, &keys) != nil {
			return invalid
		}
		for key := range keys {
			switch key {
			case "server", "operation", "version":
			case "review_above_pence":
				if trigger.Selector.Version != 2 {
					return invalid
				}
			default:
				return invalid
			}
		}
	}
	return trigger
}

// Do not let an earlier scope decision authorize a command after its
// provider configuration or trusted operation definition changes.
func (e *CatalystActionEvaluation) bindOperation(in PerCallInput, facts *constraints.MCPInvocation) {
	if facts == nil || !facts.Verified || facts.BindingDigest == "" {
		return
	}
	digest := func(m *constraints.MCPInvocation) string {
		if m == nil || !m.Verified {
			return ""
		}
		return constraints.TextHash(strings.Join([]string{m.Server, m.Operation, m.ExecutionCWD, m.BindingDigest}, "\x00"))
	}
	e.facts = append(e.facts, catalystFact{digest(facts), func(context.Context) string {
		if in.MCP != nil {
			return digest(in.MCP)
		}
		return digest(NativeMCPInvocation(in.Scope.Provider, in.Tool, in.Cwd, in.Scope.Checkout))
	}})
}

// The native command and its observed file or inspection effects are
// alternative routes into the same rule, both with the same operation facts.
func (f perCallFrame) selectAction(rule constraints.ActiveRule, base constraints.CallShape, reads bool, inspection string) constraints.Selection {
	selected := f.selectProjected(rule, base, reads, inspection)
	if f.native != nil && selected.State == constraints.SelectionMismatch {
		return constraints.SelectRule(rule, f.native.shape)
	}
	if f.commandGap {
		for _, kind := range []string{constraints.CallCommand, constraints.CallChange} {
			possible := constraints.CallShape{Kind: kind, UnknownPath: true, MCP: base.MCP}
			if constraints.SelectRule(rule, possible).State != constraints.SelectionMismatch {
				return constraints.Selection{State: constraints.SelectionUnknown, Reason: "the connected command or working directory could not be verified"}
			}
		}
	}
	return selected
}

func (f perCallFrame) selectProjected(rule constraints.ActiveRule, base constraints.CallShape, reads bool, inspection string) constraints.Selection {
	shape := literalReadRuleShape(base, rule, reads)
	selected := constraints.SelectRule(rule, shape)
	if selected.State != constraints.SelectionMismatch || f.shape.Kind != constraints.CallCommand {
		return selected
	}
	switch {
	case len(f.call.Changes) > 0:
		shape.Kind = constraints.CallChange
	case inspection != "" && rule.Method != constraints.MethodExact:
		shape.Kind = constraints.CallRead
	default:
		return selected
	}
	return constraints.SelectRule(rule, shape)
}

func (f perCallFrame) operationHold() string {
	if f.transferHold != "" {
		return f.transferHold
	}
	for _, r := range f.unresolved {
		if breakDecision(r.Action) != perCallAllow {
			return ruleReason(r, "The operation identity could not be verified.")
		}
	}
	return ""
}

func (f perCallFrame) operationGaps() []Considered {
	gaps := f.transferChecks
	for _, r := range f.unresolved {
		gaps = append(gaps, Considered{RuleUID: r.UID, Label: structuralLabel(r.Label), Source: r.Source, Method: "scope", Result: "not_checked", Reason: "operation_unverified"})
	}
	return gaps
}

func typedTransfer(rule constraints.ActiveRule) bool {
	return rule.Selector != nil && rule.Selector.Version == 2
}

// A transfer is a deterministic predicate. None of its fields is an input
// to the semantic judge or to a trace reason.
func (e *CatalystActionEvaluation) checkTransfer(in PerCallInput, f perCallFrame, rule constraints.ActiveRule) {
	evaluate := func() checkinput.TransferDecision {
		return checkinput.EvaluateTransfer(*rule.Selector, f.shape.MCP, in.Input, in.TransferEvidence, time.Now())
	}
	d := evaluate()
	verdict := catalystAllow
	if d.State != checkinput.TransferPermit {
		verdict = catalystDeny
	}
	e.add(rule.Source, rule.UID, "transfer", verdict, ruleReason(rule, d.Reason))
	c := &e.Checks[len(e.Checks)-1]
	c.unevaluated = d.State == checkinput.TransferUnknown
	c.privateReason = d.Reason
	if rule.Probation() {
		return
	}
	if d.State == checkinput.TransferReview {
		// A confirmation binds one review. Never replace the first hold
		// with a second rule's summary and release both on one answer.
		if e.transfer != nil {
			c.final = true
			c.privateReason = "Multiple transfer rules require separate approvals."
			c.Reason = ruleReason(rule, c.privateReason)
			e.NonOverridable = true
			return
		}
		details := in.TransferEvidence.ReviewDetails(in.Input)
		details.Summary += " (" + ruleReason(rule, d.Reason) + ")"
		e.transfer = &details
	}
	if d.State == checkinput.TransferUnknown || d.State == checkinput.TransferInvalid {
		c.final = true
		e.NonOverridable = true
	}
	e.facts = append(e.facts, catalystFact{string(d.State), func(context.Context) string { return string(evaluate().State) }})
}

func (f *perCallFrame) checkTransfer(in PerCallInput, rule constraints.ActiveRule) {
	d := checkinput.EvaluateTransfer(*rule.Selector, f.shape.MCP, in.Input, in.TransferEvidence, time.Now())
	if d.State != checkinput.TransferPermit && f.transferHold == "" {
		f.transferHold = ruleReason(rule, d.Reason)
	}
	f.transferChecks = append(f.transferChecks, Considered{RuleUID: rule.UID, Label: structuralLabel(rule.Label), Source: rule.Source, Method: "transfer", Result: string(d.State), Reason: d.Reason})
}
