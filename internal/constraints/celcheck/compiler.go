package celcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// Methods and engines a compiled rule records.
const (
	MethodExact  = "exact"
	MethodJudged = "judged"
	EngineCEL    = "cel"
	EngineJudge  = "judge"
	// JudgeFamily is the judged family a rule's text is put to the judge
	// under.
	JudgeFamily = "text-criterion"
)

// Why a rule ended judged.
const (
	ReasonCannotExpress      = "cannot_express"
	ReasonInvalidCondition   = "invalid_condition"
	ReasonExamplesDisagree   = "examples_disagree"
	ReasonTooManyCorrections = "too_many_corrections"
)

// MaxCorrectionRounds bounds how often a developer may correct examples
// before OpenBox offers to let the configured model judge the rule instead.
const MaxCorrectionRounds = 3

// maxExamples bounds the examples stored with a check.
const maxExamples = 20

// checkInputVersion is the input version a rendered expression is written
// against, as stored in the check.
var checkInputVersion = 1

// Proposal is what the configured model answers for a rule.
type Proposal struct {
	CannotExpress bool
	Nodes         []Node
	Explanation   string
	Examples      []Example
	// Applicability and Triggers are the model's class for the rule and the
	// command prefixes of an action rule.
	Applicability string
	Subject       string
	Triggers      []string
}

// Feedback is a developer's (or a failed self-check's) correction: this
// example action should have this result. Problem, set only by OpenBox
// itself, is why the model's last condition could not be used; it is put
// to the model on the retry so it does not repeat the same answer.
type Feedback struct {
	Example  string `json:"example"`
	Expected string `json:"expected"`
	Problem  string `json:"-"`
}

// Proposer asks the configured model to compile a rule.
type Proposer func(ctx context.Context, text string, scope []string, feedback []Feedback) (Proposal, error)

// Request is one compile: the rule's text and scope, the developer's
// corrections, the examples corrected in earlier rounds, and which
// correction round this is (0 for a first compile).
type Request struct {
	Text      string
	Scope     []string
	Feedback  []Feedback
	Corrected []Example
	Round     int
}

// Outcome is a compiled rule: the method, the check to store, the
// one-sentence explanation shown as "How OpenBox checks this", and the
// examples as they ran.
type Outcome struct {
	ClassifierModel string `json:"-"`
	Model           string
	Method          string          `json:"method"`
	Check           map[string]any  `json:"check"`
	Explanation     string          `json:"explanation"`
	Examples        []ExampleResult `json:"examples"`
	Reason          string          `json:"reason,omitempty"`
	// Applicability is the rule's class (lms.Applicability*), set on every
	// answered compile, and Triggers the command prefixes an action rule is
	// limited to. They are stored on this machine, never in a check.
	Applicability string   `json:"-"`
	Subject       string   `json:"-"`
	Triggers      []string `json:"-"`
}

// CompileText compiles a rule's text. The Default model proposes a condition and
// examples; the condition is rendered to CEL and type-checked; every
// example, the developer's corrections included, must give its expected
// result. One disagreement earns one recompile with the disagreements as
// feedback; anything else that fails falls back to a judged check of the
// text. A helper that cannot answer is an error: the
// rule stays uncompiled rather than guessed.
func CompileText(ctx context.Context, propose Proposer, req Request) (Outcome, error) {
	ctx, cancel := lms.BeginCompilation(ctx)
	defer cancel()
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return Outcome{}, errors.New("the rule has no text")
	}
	if req.Round > MaxCorrectionRounds {
		out := judged(text, "", ReasonTooManyCorrections)
		out.Applicability = lms.ApplicabilityUnclear
		return out, nil
	}
	corrected := append([]Example(nil), req.Corrected...)
	for _, f := range req.Feedback {
		if err := validExpect(f.Expected); err != nil {
			return Outcome{}, err
		}
		corrected = upsertExample(corrected, Example{Action: f.Example, Expect: f.Expected, Corrected: true})
	}
	feedback := append([]Feedback(nil), req.Feedback...)
	var last Outcome
	for attempt := 0; attempt < 2; attempt++ {
		var p Proposal
		err := lms.CompilationProposal(ctx, func(attempt context.Context) error {
			var err error
			p, err = propose(attempt, text, req.Scope, feedback)
			return err
		})
		if err != nil {
			return Outcome{}, fmt.Errorf("the configured model could not compile the rule: %w", err)
		}
		class, triggers := applicability(text, p)
		subject := ""
		if class == lms.ApplicabilityWorkflow && p.Subject == "ui" {
			subject = p.Subject
		}
		if p.CannotExpress {
			// The model's sentence for a rule it cannot express tends to
			// describe a check that does not exist; say what really happens.
			out := judged(text, "", ReasonCannotExpress)
			out.Applicability, out.Triggers, out.Subject = class, triggers, subject
			return out, nil
		}
		cond, err := FromNodes(p.Nodes)
		var rendered Rendered
		if err == nil {
			rendered, err = Render(cond)
		}
		var chk *Checked
		if err == nil {
			chk, err = Compile(rendered.Expr)
		}
		if err != nil {
			last = judged(text, "", ReasonInvalidCondition)
			last.Applicability, last.Triggers, last.Subject = class, triggers, subject
			feedback = append(feedback, Feedback{Problem: err.Error()})
			continue
		}
		examples := corrected
		for _, e := range p.Examples {
			if validExpect(e.Expect) == nil {
				examples = addExample(examples, e)
			}
		}
		results := RunExamples(chk, examples)
		if Disagreements(results) == 0 {
			out, err := exact(rendered, cond, p.Explanation, results)
			out.Applicability, out.Triggers, out.Subject = class, triggers, subject
			return out, err
		}
		for _, r := range results {
			if !r.Agrees {
				feedback = append(feedback, Feedback{Example: r.Action, Expected: r.Expect})
			}
		}
		last = judged(text, "", ReasonExamplesDisagree)
		last.Examples = results
		last.Applicability, last.Triggers, last.Subject = class, triggers, subject
	}
	return last, nil
}

// applicability is the class a compile stores for the rule: the model's
// answer, or unclear for anything else. A rule that forbids something is
// never only a workflow reminder, whatever the model said, and only an action
// rule is narrowed to command prefixes.
func applicability(text string, p Proposal) (string, []string) {
	class := p.Applicability
	switch class {
	case lms.ApplicabilityAction, lms.ApplicabilityWorkflow, lms.ApplicabilityUnclear:
	default:
		class = lms.ApplicabilityUnclear
	}
	if class == lms.ApplicabilityWorkflow && constraints.StatesProhibition(text) {
		class = lms.ApplicabilityUnclear
	}
	if class != lms.ApplicabilityAction {
		return class, nil
	}
	return class, slices.Clone(p.Triggers)
}

// CompileSessionRules uses the same checked CEL grammar and model proposer as
// repository and personal rules. Classification is persisted once per rule.
func CompileSessionRules(ctx context.Context, client *lms.Client, scope constraints.Scope, revision int) error {
	defaultModel := lms.ResolveDefault(ctx)
	return compileSessionRules(ctx, func(sess lms.Session) Proposer {
		sess.Selection = defaultModel
		return HelperProposer(client, sess)
	}, scope, revision)
}

// compileSessionRules stores each pending session rule's check with the class
// and command prefixes its compile returned.
func compileSessionRules(ctx context.Context, proposer func(lms.Session) Proposer, scope constraints.Scope, revision int) error {
	return constraints.CompilePending(ctx, scope, func(ctx context.Context, sess lms.Session, rule constraints.Constraint, root string) (constraints.Check, error) {
		out, err := CompileText(ctx, proposer(sess), Request{Text: rule.Text})
		if err != nil {
			return constraints.Check{}, err
		}
		check := constraints.Check{Kind: constraints.KindJudged, Status: constraints.CheckProposed, Root: root, NeedsJudge: true,
			Subject: out.Subject, Applicability: out.Applicability, CommandTriggers: out.Triggers}
		if out.Method == MethodExact {
			check.Kind, check.NeedsJudge = constraints.KindCEL, false
			check.Expr = out.Check["expr"].(string)
			scope := out.Check["applies_to"].(map[string]any)
			check.AppliesTo = constraints.CheckApplicability{Kinds: strs(scope["kinds"]), Paths: strs(scope["paths"])}
		}
		return check, nil
	}, revision)
}

func exact(r Rendered, cond Condition, explanation string, results []ExampleResult) (Outcome, error) {
	condMap, err := toMap(cond)
	if err != nil {
		return Outcome{}, err
	}
	examples := make([]any, 0, len(results))
	for _, res := range results {
		e := map[string]any{"action": res.Action, "expect": res.Expect}
		if res.Corrected {
			e["corrected"] = true
		}
		examples = append(examples, e)
	}
	kinds := make([]any, 0, len(r.AppliesTo.Kinds))
	for _, k := range r.AppliesTo.Kinds {
		kinds = append(kinds, k)
	}
	paths := make([]any, 0, len(r.AppliesTo.Paths))
	for _, p := range r.AppliesTo.Paths {
		paths = append(paths, p)
	}
	return Outcome{
		Method: MethodExact,
		Check: map[string]any{
			"engine": EngineCEL, "input_version": checkInputVersion, "expr": r.Expr, "condition": condMap,
			"examples": examples, "applies_to": map[string]any{"kinds": kinds, "paths": paths},
		},
		Explanation: strings.TrimSpace(explanation),
		Examples:    results,
	}, nil
}

func judged(text, explanation, reason string) Outcome {
	if explanation == "" {
		explanation = "Jev checks each proposed action against this rule."
	}
	return Outcome{
		Method:      MethodJudged,
		Check:       map[string]any{"engine": EngineJudge, "family": JudgeFamily, "criterion": text},
		Explanation: explanation,
		Reason:      reason,
	}
}

// toMap is a condition as plain JSON values, the form a lockfile stores.
func toMap(c Condition) (map[string]any, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// upsertExample replaces an example with the same action or appends it.
func upsertExample(list []Example, e Example) []Example {
	for i := range list {
		if list[i].Action == e.Action {
			list[i] = e
			return list
		}
	}
	return append(list, e)
}

// addExample appends a model example unless the action is already there (a
// developer's correction of it wins) or the list is full.
func addExample(list []Example, e Example) []Example {
	for _, x := range list {
		if x.Action == e.Action {
			return list
		}
	}
	if len(list) >= maxExamples {
		return list
	}
	return append(list, e)
}
