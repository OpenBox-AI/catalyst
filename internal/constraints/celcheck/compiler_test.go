package celcheck

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

type script struct {
	proposals []Proposal
	feedback  [][]Feedback
}

func (s *script) propose(_ context.Context, _ string, _ []string, fb []Feedback) (Proposal, error) {
	s.feedback = append(s.feedback, fb)
	if len(s.proposals) == 0 {
		return Proposal{}, errors.New("no more proposals")
	}
	p := s.proposals[0]
	s.proposals = s.proposals[1:]
	return p, nil
}

func backendProposal(glob string) Proposal {
	return Proposal{
		Nodes:       []Node{{Op: "call", Call: "changed", Args: []string{glob}}},
		Explanation: "Blocks changes to " + glob + ".",
		Examples: []Example{
			{Action: "Edit example-backend/src/app.ts", Expect: ExpectBlock},
			{Action: "Edit example-fe/src/app.tsx", Expect: ExpectAllow},
		},
	}
}

// modelRule is a rule the model compiles (it is not a plain "do not change
// <place>" rule, which is compiled without the model).
const modelRule = "Keep changes out of example-backend"

func TestExamplesAgreeCompilesExact(t *testing.T) {
	s := &script{proposals: []Proposal{backendProposal("example-backend/**")}}
	out, err := CompileText(context.Background(), s.propose, Request{Text: modelRule})
	if err != nil {
		t.Fatal(err)
	}
	if out.Method != MethodExact || out.Check["engine"] != EngineCEL || out.Check["expr"] != `changed("example-backend/**")` ||
		out.Check["input_version"] != checkInputVersion || len(out.Examples) != 2 || out.Explanation == "" {
		t.Fatalf("outcome = %+v", out)
	}
	if _, ok := out.Check["condition"].(map[string]any); !ok {
		t.Fatalf("the condition is stored with the check: %+v", out.Check)
	}
}

func TestFeedbackRecompilesOnceThenFallsBackToJudged(t *testing.T) {
	wrong := backendProposal("example-fe/**") // its own examples disagree
	s := &script{proposals: []Proposal{wrong, backendProposal("example-backend/**")}}
	out, err := CompileText(context.Background(), s.propose, Request{Text: modelRule})
	if err != nil || out.Method != MethodExact || out.Check["expr"] != `changed("example-backend/**")` {
		t.Fatalf("recompile with feedback = %+v %v", out, err)
	}
	if len(s.feedback) != 2 || len(s.feedback[1]) == 0 {
		t.Fatalf("the second attempt must carry the disagreements: %+v", s.feedback)
	}
	s = &script{proposals: []Proposal{wrong, wrong}}
	out, err = CompileText(context.Background(), s.propose, Request{Text: modelRule})
	if err != nil || out.Method != MethodJudged || out.Check["engine"] != EngineJudge ||
		out.Check["criterion"] != modelRule || out.Reason != ReasonExamplesDisagree {
		t.Fatalf("still disagreeing = %+v %v", out, err)
	}
}

func TestFeedbackFromTheDeveloperIsKeptAndRerun(t *testing.T) {
	s := &script{proposals: []Proposal{backendProposal("example-backend/**"), backendProposal("example-backend/**")}}
	req := Request{Text: "Don't change example-backend", Feedback: []Feedback{{Example: "Edit example-backend/docs/README.md", Expected: ExpectAllow}}, Round: 1}
	out, err := CompileText(context.Background(), s.propose, req)
	if err != nil {
		t.Fatal(err)
	}
	// The developer's correction disagrees with changed("example-backend/**")
	// twice, so it ends judged; the corrected example travels with it.
	if out.Method != MethodJudged || len(s.feedback[0]) != 1 {
		t.Fatalf("outcome = %+v feedback %+v", out, s.feedback)
	}
	s = &script{proposals: []Proposal{{
		Nodes: []Node{{Op: "all", Children: []int{1, 2}}, {Op: "call", Call: "changed", Args: []string{"example-backend/**"}},
			{Op: "not", Children: []int{3}}, {Op: "call", Call: "changed", Args: []string{"example-backend/docs/**"}}},
		Explanation: "Blocks changes to example-backend/** outside its docs.",
	}}}
	out, err = CompileText(context.Background(), s.propose, req)
	if err != nil || out.Method != MethodExact {
		t.Fatalf("corrected = %+v %v", out, err)
	}
	var corrected bool
	for _, e := range out.Examples {
		corrected = corrected || (e.Corrected && e.Action == "Edit example-backend/docs/README.md" && e.Agrees)
	}
	if !corrected {
		t.Fatalf("the corrected example must be stored and agree: %+v", out.Examples)
	}
}

func TestFeedbackRoundsAreBounded(t *testing.T) {
	s := &script{proposals: []Proposal{backendProposal("example-backend/**")}}
	out, err := CompileText(context.Background(), s.propose, Request{Text: "x", Round: MaxCorrectionRounds + 1})
	if err != nil || out.Method != MethodJudged || out.Reason != ReasonTooManyCorrections || len(s.feedback) != 0 {
		t.Fatalf("round 4 = %+v %v", out, err)
	}
}

func TestCannotExpressAndBadConditionsAreJudged(t *testing.T) {
	for name, p := range map[string]Proposal{
		"cannot":  {CannotExpress: true, Explanation: "Needs judgement."},
		"bad":     {Nodes: []Node{{Op: "call", Call: "rm_rf"}}},
		"untyped": {Nodes: []Node{{Op: "call", Call: "changed", Args: []string{"/abs"}}}},
	} {
		s := &script{proposals: []Proposal{p, p}}
		out, err := CompileText(context.Background(), s.propose, Request{Text: "New API endpoints need input validation"})
		if err != nil || out.Method != MethodJudged || out.Check["family"] != "text-criterion" {
			t.Errorf("%s = %+v %v", name, out, err)
		}
	}
}

func TestCompileTextReportsAnUnavailableHelper(t *testing.T) {
	s := &script{}
	if _, err := CompileText(context.Background(), s.propose, Request{Text: "x"}); err == nil {
		t.Fatal("a helper failure must be an error, not a guess")
	}
}

func TestPlainPathRuleStillUsesTheModelDecision(t *testing.T) {
	s := &script{proposals: []Proposal{{CannotExpress: true}}}
	out, err := CompileText(t.Context(), s.propose, Request{Text: "Do not change files under example-backend"})
	if err != nil || out.Method != MethodJudged || len(s.feedback) != 1 {
		t.Fatalf("classification = %+v, %v", out, err)
	}
}

func TestOtherRulesStillGoToTheModel(t *testing.T) {
	for _, text := range []string{
		"Use design tokens for every colour in example-fe",
		"Do not change example-backend unless the ticket says so",
		"Never add a new npm dependency without a reason in the PR",
		"Do not change files in src",
		"Do not change example-backend or the billing module",
	} {
		s := &script{proposals: []Proposal{{CannotExpress: true}}}
		if _, err := CompileText(context.Background(), s.propose, Request{Text: text}); err != nil || len(s.feedback) != 1 {
			t.Errorf("%q: model calls %d, %v", text, len(s.feedback), err)
		}
	}
}

func TestAPlainPathRuleTheDeveloperCorrectsGoesToTheModel(t *testing.T) {
	s := &script{proposals: []Proposal{{CannotExpress: true}}}
	req := Request{Text: "Do not change files under example-backend", Round: 1,
		Feedback: []Feedback{{Example: "Edit example-backend/docs/README.md", Expected: ExpectAllow}}}
	if _, err := CompileText(context.Background(), s.propose, req); err != nil || len(s.feedback) != 1 {
		t.Fatalf("a correction the path check disagrees with is the model's: calls %d, %v", len(s.feedback), err)
	}
	s = &script{proposals: []Proposal{backendProposal("example-backend/**")}}
	req.Feedback = []Feedback{{Example: "Read example-backend/a.ts", Expected: ExpectAllow}}
	out, err := CompileText(context.Background(), s.propose, req)
	if err != nil || out.Method != MethodExact || len(s.feedback) != 1 || !out.Examples[0].Corrected {
		t.Fatalf("an agreeing correction keeps the path check: %+v %v", out, err)
	}
}

func TestAnUnusableConditionIsExplainedOnTheRetry(t *testing.T) {
	notATree := Proposal{Nodes: []Node{{Op: "all", Children: []int{1, 1}}, {Op: "call", Call: "ticket_read"}}}
	s := &script{proposals: []Proposal{notATree, backendProposal("example-backend/**")}}
	out, err := CompileText(context.Background(), s.propose, Request{Text: modelRule})
	if err != nil || out.Method != MethodExact {
		t.Fatalf("retry = %+v %v", out, err)
	}
	if len(s.feedback) != 2 || len(s.feedback[1]) != 1 || s.feedback[1][0].Problem == "" {
		t.Fatalf("the retry must say what was wrong: %+v", s.feedback)
	}
	if p := feedbackPrompt(s.feedback[1]); !strings.Contains(p, "could not be used") || !strings.Contains(p, "already used") {
		t.Fatalf("retry prompt = %q", p)
	}
}

func TestCompileCarriesApplicabilityOnEveryPath(t *testing.T) {
	cannot := Proposal{CannotExpress: true, Applicability: lms.ApplicabilityWorkflow}
	bad := Proposal{Nodes: []Node{{Op: "call", Call: "rm_rf"}}, Applicability: lms.ApplicabilityWorkflow}
	triggered := backendProposal("example-backend/**")
	triggered.Applicability, triggered.Triggers = lms.ApplicabilityAction, []string{"git push"}
	for _, tc := range []struct {
		name, text string
		proposals  []Proposal
		round      int
		class      string
		triggers   string
	}{
		{"cannot express keeps the model's class", "Plan each change with a definition of done", []Proposal{cannot}, 0, lms.ApplicabilityWorkflow, ""},
		{"an unusable condition keeps the model's class", "Plan each change with a definition of done", []Proposal{bad, bad}, 0, lms.ApplicabilityWorkflow, ""},
		{"an exact rule keeps its class and triggers", modelRule, []Proposal{triggered}, 0, lms.ApplicabilityAction, "git push"},
		{"a missing class is unclear", "Plan each change", []Proposal{{CannotExpress: true}}, 0, lms.ApplicabilityUnclear, ""},
		{"only an action rule keeps triggers", "Plan each change", []Proposal{{CannotExpress: true, Applicability: lms.ApplicabilityUnclear, Triggers: []string{"git push"}}}, 0, lms.ApplicabilityUnclear, ""},
		{"a prohibition is never workflow", "Never force-push to main", []Proposal{cannot}, 0, lms.ApplicabilityUnclear, ""},
		{"a limit is never workflow", "Only edit files under docs/", []Proposal{cannot}, 0, lms.ApplicabilityUnclear, ""},
		{"too many corrections is unclear", "Plan each change", nil, MaxCorrectionRounds + 1, lms.ApplicabilityUnclear, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &script{proposals: tc.proposals}
			out, err := CompileText(t.Context(), s.propose, Request{Text: tc.text, Round: tc.round})
			if err != nil || out.Applicability != tc.class || strings.Join(out.Triggers, ",") != tc.triggers {
				t.Fatalf("got %q %q (%v), want %q %q", out.Applicability, out.Triggers, err, tc.class, tc.triggers)
			}
		})
	}
	// A compile that fails has no class at all, so it is never workflow.
	if out, err := CompileText(t.Context(), (&script{}).propose, Request{Text: "Plan each change"}); err == nil || out.Applicability != "" {
		t.Fatalf("a failed compile: %+v %v", out, err)
	}
}

func TestSessionRulesKeepTheirClassAndTriggers(t *testing.T) {
	t.Setenv(devconfig.EnvHome, t.TempDir())
	scope := constraints.Scope{Provider: "claude-code", AgentID: "local", Checkout: constraints.Canonical(t.TempDir()), SessionID: "session-class"}
	texts := map[string]Proposal{
		"Plan each change with a definition of done": {CannotExpress: true, Applicability: lms.ApplicabilityWorkflow},
		"Ask me before opening a pull request":       {CannotExpress: true, Applicability: lms.ApplicabilityAction, Triggers: []string{"gh pr create"}},
		"Do not let the release-note edit run":       {CannotExpress: true, Applicability: lms.ApplicabilityWorkflow},
	}
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		i := 0
		for text := range texts {
			i++
			s.Accepted.Constraints = append(s.Accepted.Constraints, constraints.Constraint{ID: fmt.Sprintf("C-%d", i), UID: fmt.Sprintf("uid-%d", i), Text: text, Revision: 1})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	propose := func(lms.Session) Proposer {
		return func(_ context.Context, text string, _ []string, _ []Feedback) (Proposal, error) {
			return texts[text], nil
		}
	}
	if err := compileSessionRules(t.Context(), propose, scope, 0); err != nil {
		t.Fatal(err)
	}
	s, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"Plan each change with a definition of done": "workflow/",
		"Ask me before opening a pull request":       "action/gh pr create",
		"Do not let the release-note edit run":       "unclear/",
	}
	for _, c := range s.AllConstraints() {
		if c.Check == nil || c.Check.Kind != constraints.KindJudged || c.Check.Applicability+"/"+strings.Join(c.Check.CommandTriggers, ",") != want[c.Text] {
			t.Errorf("%q: %+v", c.Text, c.Check)
		}
	}
}
