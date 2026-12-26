package timeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func testDigest(name string) string { return digest(name)[:32] }

// decisionCall is one tool call as the hook records it.
type decisionCall struct {
	name, action string
	// described is set when only the description of the action differs.
	described string
	thread    string
	tool      string
	refused   bool
	asked     string
	corrected bool
	problem   string
	// older drops what an earlier version did not record.
	older, unguided, private, reply, unidentified bool
	reads                                         bool
	question                                      uint64
	answer                                        string // the developer's answer
	source                                        string
}

func decisionRecords(calls ...decisionCall) (records []trace.Record) {
	for i, c := range calls {
		at := time.Duration(i) * time.Minute
		tool := func(invocation string, after time.Duration) trace.Record {
			r := hookRecord("tool", "PreToolUse", invocation, "turn", at+after)
			r.Correlation.ToolCallID = "call-" + c.name
			r.Activity.Tool, r.Activity.Execution = "Bash", ""
			if c.tool != "" {
				r.Activity.Tool = c.tool
			}
			if c.thread != "" {
				r.Correlation.ThreadID = c.thread
			}
			return r
		}
		exact, action := testDigest(c.action+c.described), testDigest("held "+c.action)
		if c.unidentified {
			exact, action = "", ""
		}
		check := tool("inv-"+c.name, 0)
		check.Stage, check.Outcome = trace.StagePerCall, "catalyst"
		check.Detail = map[string]any{"verdict": "ALLOW", "action_digest": exact}
		check.Activity.Hold = &trace.HoldEvidence{Action: action, Acts: !c.reads && c.tool == ""}
		result := tool("inv-"+c.name, time.Second)
		result.Stage = "activity.governance"
		result.Activity.Governance = &trace.GovernanceEvidence{Verdict: "allow", Source: "catalyst", WriteState: "not_rendered"}
		var finding *trace.Record
		ref := fmt.Sprintf("F-%024x", i+1)
		if c.refused {
			source := "catalyst"
			if c.source != "" {
				source = c.source
			} else {
				check.Detail["verdict"] = "DENY"
				check.Activity.Hold = &trace.HoldEvidence{Action: action}
				h := &trace.HoldEvidence{Action: action, Asked: c.asked, Question: c.question, Guided: !c.unguided, Corrected: c.corrected, Private: c.private, Reply: c.reply}
				if c.problem != "" {
					h.Problems = []string{testDigest(c.problem)}
				}
				result.Activity.Hold = h
				if c.asked != "" {
					f := tool("inv-"+c.name, 0)
					f.Stage, f.Outcome = trace.StageDecisionFinding, "block"
					f.Detail = map[string]any{"finding_ref": ref, "category": "rule", "mode": "block", "source": "catalyst", "decision_required": true}
					finding = &f
				}
			}
			if c.older {
				check.Activity.Hold, result.Activity.Hold = nil, nil
			}
			result.Activity.Governance = &trace.GovernanceEvidence{Verdict: "deny", Source: source, Applied: "deny", Emitted: true, Refused: true, WriteState: "complete"}
			result.Activity.Execution = "prevented"
		}
		records = append(records, check, result)
		if finding != nil {
			records = append(records, *finding)
		}
		if c.answer != "" {
			r := hookRecord("prompt", "UserPromptSubmit", "answer-"+c.name, "turn-answer", at+2*time.Second)
			r.Stage, r.Outcome = trace.StageDecisionResponse, c.answer
			r.Correlation.ThreadID = cmpOr(c.thread, "thread")
			r.Detail = map[string]any{"finding_ref": ref}
			records = append(records, r)
		}
	}
	return records
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func summaryOf(t *testing.T, outcome string, records []trace.Record) Result {
	t.Helper()
	b, err := NewBuilder(testScope, Options{ListOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range records {
		if err := b.Add(fmt.Sprintf("e%03d", i), r); err != nil {
			t.Fatal(err)
		}
	}
	activities, err := b.Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out, err := Query(t.Context(), testScope, "snapshot", activities, Filters{Outcome: outcome}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func numbers(s *DecisionSummary) string {
	if s == nil {
		return "none"
	}
	var out []string
	for _, n := range []*int{s.Questions, s.Corrected, s.Stopped} {
		if n == nil {
			out = append(out, "-")
		} else {
			out = append(out, fmt.Sprint(*n))
		}
	}
	if s.Private {
		out = append(out, "private")
	}
	return strings.Join(out, " ")
}

// Each case lists questions, corrected problems and stopped actions. A dash is
// a number that was not recorded.
func TestDecisionSummary(t *testing.T) {
	const dev, agent, main = trace.AskedDeveloper, trace.AskedAgent, trace.AskedMainAgent
	held := func(name, action, asked string) decisionCall {
		return decisionCall{name: name, action: action, refused: true, asked: asked, problem: "p"}
	}
	fixed := decisionCall{name: "fixed", action: "delete all", refused: true, corrected: true, problem: "p"}
	next := decisionCall{name: "next", action: "delete one"}
	with := func(c decisionCall, change func(*decisionCall)) decisionCall {
		change(&c)
		return c
	}

	for _, tc := range []struct {
		name  string
		calls []decisionCall
		want  string
	}{
		{"nothing held", []decisionCall{next}, "none"},
		{"no activity", nil, "none"},
		{"asked and not answered", []decisionCall{held("a", "x", dev)}, "1 0 1"},
		{"the same question listed again", []decisionCall{held("a", "x", dev), held("b", "x", dev)}, "1 0 1"},
		{"only the description changed", []decisionCall{held("a", "x", dev), with(held("b", "x", dev), func(c *decisionCall) { c.described = "again" })}, "1 0 1"},
		{"two actions", []decisionCall{held("a", "x", dev), held("b", "y", dev)}, "2 0 2"},
		{"declined, then tried again with no new question", []decisionCall{with(held("a", "x", dev), func(c *decisionCall) { c.answer = "developer_declined" }), held("b", "x", "")}, "1 0 1"},
		{"allowed later", []decisionCall{with(held("a", "x", dev), func(c *decisionCall) { c.answer = "developer_allow_once" }), {name: "b", action: "x"}}, "1 0 0"},
		{"asked again after an answer", []decisionCall{with(held("a", "x", dev), func(c *decisionCall) { c.answer = "developer_allow_once" }), {name: "b", action: "x"}, held("c", "x", dev)}, "2 0 0"},
		{"the agent may settle it", []decisionCall{held("a", "x", agent)}, "0 0 1"},
		{"the agent settled it", []decisionCall{held("a", "x", agent), {name: "b", action: "x"}}, "0 0 0"},
		{"the agent could, the developer answered", []decisionCall{with(held("a", "x", agent), func(c *decisionCall) { c.answer = "developer_declined" })}, "1 0 1"},
		{"a sub-agent's hold", []decisionCall{with(held("a", "x", main), func(c *decisionCall) { c.thread = "sub" })}, "0 0 1"},
		{"a sub-agent's hold that the main agent asks about", []decisionCall{with(held("a", "x", main), func(c *decisionCall) { c.thread = "sub" }), held("b", "x", dev)}, "1 0 1"},

		{"corrected", []decisionCall{fixed, next}, "0 1 1"},
		{"the session ended", []decisionCall{fixed}, "0 0 1"},
		{"an exact retry was held again", []decisionCall{fixed, held("b", "delete all", "")}, "0 0 1"},
		{"an exact retry ran", []decisionCall{fixed, {name: "b", action: "delete all"}}, "0 0 0"},
		{"only looked around", []decisionCall{fixed, with(next, func(c *decisionCall) { c.tool = "Read" })}, "0 0 1"},
		{"only looked around in the shell", []decisionCall{fixed, with(next, func(c *decisionCall) { c.reads = true })}, "0 0 1"},
		{"the agent asked by itself, then went on", []decisionCall{fixed, with(next, func(c *decisionCall) { c.name, c.tool = "q", "AskUserQuestion" }), next}, "0 0 1"},
		{"the agent asked by itself between two refusals", []decisionCall{fixed, with(next, func(c *decisionCall) { c.name, c.tool = "q", "AskUserQuestion" }), held("b", "delete some", agent), next}, "0 0 2"},
		{"a number that is used again for another action", []decisionCall{with(held("a", "x", dev), func(c *decisionCall) { c.question = 1 }), with(held("b", "y", dev), func(c *decisionCall) { c.question = 1 })}, "2 0 2"},
		{"an older record of the same open question", []decisionCall{held("a", "x", dev), with(held("b", "x", dev), func(c *decisionCall) { c.question = 1 })}, "1 0 1"},
		{"the agent went on, then asked about something else", []decisionCall{fixed, next, with(next, func(c *decisionCall) { c.name, c.tool = "q", "request_user_input_async" })}, "0 1 1"},
		{"ran later with another description", []decisionCall{held("a", "x", dev), {name: "b", action: "x", described: "again"}}, "1 0 0"},
		{"asked again under a new number", []decisionCall{with(held("a", "x", dev), func(c *decisionCall) { c.question = 1 }), with(held("b", "x", dev), func(c *decisionCall) { c.question = 2 })}, "2 0 1"},
		{"shown again under the same number", []decisionCall{with(held("a", "x", dev), func(c *decisionCall) { c.question = 1 }), with(held("b", "x", dev), func(c *decisionCall) { c.question = 1 })}, "1 0 1"},
		{"the revised action was asked about", []decisionCall{fixed, held("b", "delete some", dev), next}, "1 0 2"},
		{"the revised action was held, then changed", []decisionCall{fixed, held("b", "delete some", ""), next}, "0 1 2"},
		{"held again after going on", []decisionCall{fixed, next, held("b", "delete some", "")}, "0 0 2"},
		{"the same problem twice", []decisionCall{fixed, with(fixed, func(c *decisionCall) { c.name, c.action = "b", "delete some" }), next}, "0 1 2"},
		{"another agent went on", []decisionCall{with(fixed, func(c *decisionCall) { c.thread = "sub" }), next}, "0 0 1"},
		{"a sub-agent corrected itself", []decisionCall{with(fixed, func(c *decisionCall) { c.thread = "sub" }), with(next, func(c *decisionCall) { c.thread = "sub" })}, "0 1 1"},
		{"the main agent asked about the sub-agent's action", []decisionCall{with(fixed, func(c *decisionCall) { c.thread = "sub" }), with(next, func(c *decisionCall) { c.thread = "sub" }),
			with(held("b", "delete all", dev), func(c *decisionCall) { c.problem = "main p" })}, "1 0 1"},
		{"corrections were off", []decisionCall{with(fixed, func(c *decisionCall) { c.unguided, c.corrected = true, false }), next}, "0 - 1"},
		{"corrections were off for a part", []decisionCall{fixed, next, with(held("b", "y", dev), func(c *decisionCall) { c.unguided = true })}, "1 - 2"},
		{"a correction with no problem on record", []decisionCall{with(fixed, func(c *decisionCall) { c.problem = "" }), next}, "0 - 1"},

		{"an older version", []decisionCall{with(held("a", "x", ""), func(c *decisionCall) { c.older = true })}, "none"},
		{"an older version for a part", []decisionCall{with(held("a", "x", ""), func(c *decisionCall) { c.older = true }), held("b", "y", dev)}, "none"},
		{"no saved session state", []decisionCall{with(held("a", "x", ""), func(c *decisionCall) { c.unidentified = true })}, "0 0 -"},
		{"stopped by another check", []decisionCall{{name: "a", action: "x", refused: true, source: "organization"}}, "- - 1"},
		{"a refused answer to a hold", []decisionCall{with(held("a", "x", ""), func(c *decisionCall) { c.reply = true })}, "none"},
		{"private", []decisionCall{with(held("a", "x", dev), func(c *decisionCall) { c.private = true })}, "1 0 1 private"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := decisionRecords(tc.calls...)
			all := summaryOf(t, "", records)
			if got := numbers(all.Session.Decisions); got != tc.want {
				t.Fatalf("numbers = %q, want %q", got, tc.want)
			}
			// Each number opens exactly the records that it counts.
			s := all.Session.Decisions
			if s == nil {
				s = &DecisionSummary{}
			}
			for outcome, n := range map[string]*int{OutcomeAsked: s.Questions, OutcomeCorrected: s.Corrected, OutcomeStopped: s.Stopped} {
				want := 0
				if n != nil {
					want = *n
				}
				list := summaryOf(t, outcome, records)
				if len(list.Items) != want || list.Page.Total != want || numbers(list.Session.Decisions) != tc.want {
					t.Errorf("%s: %d records of %d, want %d", outcome, len(list.Items), list.Page.Total, want)
				}
			}
			// The order in which the records are read changes nothing.
			slices.Reverse(records)
			if got := numbers(summaryOf(t, "", records).Session.Decisions); got != tc.want {
				t.Errorf("read backwards: %q", got)
			}
		})
	}
}

func TestDecisionSummaryIgnoresDamagedValues(t *testing.T) {
	records := decisionRecords(decisionCall{name: "a", action: "x", refused: true, corrected: true, problem: "p"}, decisionCall{name: "b", action: "y"})
	for _, r := range records {
		if h := r.Activity.Hold; h != nil {
			h.Action, h.Asked = "rm -rf /", "someone"
			if len(h.Problems) > 0 {
				h.Problems = []string{"not a digest"}
			}
		}
		if r.Detail["verdict"] == "DENY" {
			r.Detail["action_digest"] = 7
		}
	}
	if got := numbers(summaryOf(t, "", records).Session.Decisions); got != "0 - -" {
		t.Fatalf("numbers = %q", got)
	}
}

func TestOutcomeFilterIsValidated(t *testing.T) {
	if _, err := (Filters{Outcome: "other"}).Normalize(); err == nil {
		t.Fatal("an unknown outcome was accepted")
	}
}
