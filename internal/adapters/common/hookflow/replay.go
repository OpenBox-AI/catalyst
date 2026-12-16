package hookflow

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// Replay evaluates one authored rule against one recorded tool call the way
// the Catalyst pre-action pass evaluates it (EvaluateCatalystAction): the
// same call classification, rule scope and exact CEL check. It reads no
// session state, emits no trace record and writes nothing; a judged rule
// reaches the judge only through ReplayJudged.

// ReplayCall is one recorded tool call as a replay evaluates it.
type ReplayCall struct {
	Provider string
	// Root is the checkout the rule's paths are relative to.
	Root  string
	Cwd   string
	Tool  string
	Input json.RawMessage
}

// ReplayResult is what the rule did with the call.
type ReplayResult struct {
	// Applies is false for a call outside the rule's scope or kinds.
	Applies bool
	// Judged is set for a judged rule; its Matched is decided only by
	// ReplayJudged, and Undecided says the judge could not decide.
	Judged    bool
	Undecided bool
	// Matched is set when the check found the rule broken, or (exactly as
	// the pre-action pass does) could not evaluate an exact check.
	Matched bool
	// Err is why an exact check could not evaluate the call.
	Err error
	// Action is a one-line summary of the call, built from its recorded
	// input (already redacted by the trace).
	Action string
	in     PerCallInput
	frame  perCallFrame
	rule   constraints.ActiveRule
}

// ErrReplayUnsupported is a rule with no check the replay can run: one not
// compiled yet, or a check of a kind the pre-action pass skips.
var ErrReplayUnsupported = errors.New("the rule has no check to replay")

// replayRule is rule as the pre-action pass checks it, whatever its status.
func replayRule(rule orgconstraints.Rule, legacyCommand bool) (constraints.ActiveRule, error) {
	rule.Status = "active"
	rules := effectiveActiveRules([]orgconstraints.Rule{rule}, constraints.State{}, legacyCommand)
	if len(rules) != 1 || rules[0].Method == constraints.MethodUncompiled {
		return constraints.ActiveRule{}, ErrReplayUnsupported
	}
	return rules[0], nil
}

// ReplayMethod is how the replay checks rule: constraints.MethodExact or
// MethodJudged, or ErrReplayUnsupported.
func ReplayMethod(rule orgconstraints.Rule) (string, error) {
	r, err := replayRule(rule, false)
	return r.Method, err
}

// ReplayRule evaluates rule against c. An exact rule is decided here; a
// judged one only has its scope checked.
func ReplayRule(rule orgconstraints.Rule, c ReplayCall, setting RuleSetting) (ReplayResult, error) {
	in := PerCallInput{Scope: constraints.Scope{Provider: c.Provider, Checkout: c.Root}, Cwd: c.Cwd, Tool: c.Tool,
		Input: c.Input, ruleCheckout: c.Root, CheckReads: true}
	in.Reservation.autonomous = true
	effect := classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)
	frame := perCallFrameForState(in, constraints.State{}, perCallChangeForEffect(in.Cwd, in.Tool, in.Input, effect))
	active, err := replayRule(rule, frame.kind == constraints.CallCommand && len(frame.call.Changes) > 0)
	if err != nil {
		return ReplayResult{}, err
	}
	res := ReplayResult{Judged: active.Method != constraints.MethodExact, Action: replayAction(frame), in: in, frame: frame, rule: active}
	inspection := catalystInspectionEvidence(frame, in)
	if res.Judged {
		class := catalystClass{class: setting.Class, scope: setting.Scope, triggers: setting.Commands}
		classes := catalystClasses{in: in}
		if class.skip(in, frame, inspection, classes.runStateWrite) != "" {
			return res, nil
		}
	}
	e := &CatalystActionEvaluation{describe: true}
	baseShape, readPaths := e.ruleShape(context.Background(), frame, in, []constraints.ActiveRule{active})
	shape := literalReadRuleShape(baseShape, active, len(readPaths) > 0)
	applicable, _ := constraints.Applicable([]constraints.ActiveRule{active}, shape)
	if len(applicable) == 0 && frame.shape.Kind == constraints.CallCommand {
		effectShape := shape
		switch {
		case len(frame.call.Changes) > 0:
			effectShape.Kind = constraints.CallChange
		case inspection != "" && active.Method != constraints.MethodExact:
			effectShape.Kind = constraints.CallRead
		}
		applicable, _ = constraints.Applicable([]constraints.ActiveRule{active}, effectShape)
	}
	if len(applicable) == 0 || (res.Judged && addedLineOutsideScope(in, frame, inspection, nativeShellCommand(in), readPaths, active.Text)) {
		return res, nil
	}
	res.Applies = true
	if res.Judged {
		return res, nil
	}
	checked := frame.evalExact(active)
	// The pre-action pass denies a call its CEL check cannot evaluate.
	res.Err, res.Matched = checked.Err, checked.Err != nil || checked.Breaks
	return res, nil
}

// NewReplayJudge is the judge a judged rule's replay asks: the on-device
// evaluator the pre-action pass uses for provider, or nil when none is
// available.
func NewReplayJudge(provider string, logger *log.Logger) lms.ActionJudge {
	return lms.NewActionJudge(lms.ResolveActionJudge(provider), logger)
}

// ReplayJudged asks judge about a judged rule's call that ReplayRule found
// in scope, as one judge call. Anything else is returned unchanged.
func ReplayJudged(ctx context.Context, judge lms.ActionJudge, res ReplayResult) ReplayResult {
	if !res.Judged || !res.Applies || judge == nil {
		return res
	}
	evidence := catalystInspectionEvidence(res.frame, res.in)
	if evidence == "" {
		evidence = addedLineEvidence(res.frame, res.rule)
	}
	item := catalystJudgeItem(res.rule, "contextual", evidence)
	state := constraints.State{Tool: res.in.Scope.Provider, ProjectRoot: res.frame.call.Root}
	attempt := constraints.Attempt{Fingerprint: constraints.NewUID()}
	outcomes, _ := runAdjudication(ctx, state, judge, attempt, proposedEffect(res.frame), []adjudicationItem{item})
	switch result, _ := catalystJudgedResult(outcomes[0]); result {
	case judgedViolating:
		res.Matched = true
	case judgedCompliant:
	default:
		res.Undecided = true
	}
	return res
}

// replayAction is the call on one line: actionSummary with its lines
// joined, cut to 200 characters.
func replayAction(f perCallFrame) string {
	s := strings.Join(strings.Fields(f.action()), " ")
	if utf8.RuneCountInString(s) > 200 {
		s = string([]rune(s)[:199]) + "…"
	}
	return s
}
