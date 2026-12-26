package celcheck

import (
	"context"
	"fmt"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// CompileDeadline bounds one compile request. Compiling happens when a rule
// is saved, never on a tool call, so it may take longer than a judgement.
const CompileDeadline = lms.CompilationRequestDeadline

// Model labels for an example.
const (
	modelBreaks = "breaks"
	modelOK     = "ok"
)

// HelperProposer asks the selected model (the helper's rule_compile
// schema) to compile a rule. prompts[0] is the text, prompts[1] the scope,
// prompts[2] the corrections; the model fills a bounded condition, never an
// expression.
func HelperProposer(cl *lms.Client, sess lms.Session) Proposer {
	return func(ctx context.Context, text string, scope []string, feedback []Feedback) (Proposal, error) {
		if cl == nil {
			return Proposal{}, fmt.Errorf("the selected inference provider is not available")
		}
		p := lms.ExtractPayload{Schema: lms.RuleCompileSchema, Revision: 1, Prompts: []string{text, scopePrompt(scope), feedbackPrompt(feedback)}}
		ctx, cancel := context.WithTimeout(ctx, CompileDeadline)
		defer cancel()
		res, err := cl.Do(ctx, sess, lms.OpExtract, p)
		if err != nil {
			return Proposal{}, err
		}
		var out lms.RuleCompileResult
		if err := res.Decode(&out); err != nil {
			return Proposal{}, fmt.Errorf("the selected inference provider answered in an unknown form: %w", err)
		}
		prop := Proposal{CannotExpress: out.CannotExpress, Explanation: out.Explanation, Subject: out.Subject, Applicability: out.Applicability, Triggers: out.CommandTriggers}
		for _, n := range out.Nodes {
			prop.Nodes = append(prop.Nodes, Node{Op: n.Op, Call: n.Call, Args: n.Args, Children: n.Children})
		}
		for _, e := range out.Examples {
			switch e.Expect {
			case modelBreaks:
				prop.Examples = append(prop.Examples, Example{Action: e.Action, Expect: ExpectBlock})
			case modelOK:
				prop.Examples = append(prop.Examples, Example{Action: e.Action, Expect: ExpectAllow})
			}
		}
		return prop, nil
	}
}

func scopePrompt(scope []string) string {
	if len(scope) == 0 || (len(scope) == 1 && scope[0] == "**") {
		return ""
	}
	return "The rule applies to: " + strings.Join(scope, ", ")
}

func feedbackPrompt(fb []Feedback) string {
	var problems, corrections strings.Builder
	for _, f := range fb {
		if f.Problem != "" {
			fmt.Fprintf(&problems, "\n- %s", f.Problem)
			continue
		}
		want := "break the rule"
		if f.Expected == ExpectAllow {
			want = "follow the rule"
		}
		fmt.Fprintf(&corrections, "\n- %q should %s", f.Example, want)
	}
	var parts []string
	if problems.Len() > 0 {
		parts = append(parts, "An earlier node list for this rule could not be used:"+problems.String()+
			"\nAnswer with a valid node list: node 0 is the root and every other node is the child of exactly one node.")
	}
	if corrections.Len() > 0 {
		parts = append(parts, "Corrections from the developer:"+corrections.String())
	}
	return strings.Join(parts, "\n")
}
