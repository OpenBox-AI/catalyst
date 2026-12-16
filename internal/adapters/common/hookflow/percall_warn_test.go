package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// warnRule is r set to warn.
func warnRule(r orgconstraints.Rule) orgconstraints.Rule {
	r.OnViolation = decide.ActionWarn
	return r
}

// warnSink points the enforcement sink at a fresh file and returns a reader
// of the WARN records written to it.
func warnSink(t *testing.T) func() []EnforcementRecord {
	t.Helper()
	path := t.TempDir() + "/enforcements.jsonl"
	t.Setenv(devconfig.EnvEnforcementFile, path)
	return func() []EnforcementRecord {
		raw, err := ReadSegments(path)
		if err != nil {
			t.Fatal(err)
		}
		var out []EnforcementRecord
		for line := range bytes.SplitSeq(raw, []byte("\n")) {
			var rec EnforcementRecord
			if json.Unmarshal(line, &rec) == nil && rec.Verdict == EnforcementVerdictWarn {
				out = append(out, rec)
			}
		}
		return out
	}
}

// goesOn is the final answer of a call that went on with its note.
var goesOn = ApplyResult{WriteState: "complete"}

// An exact break of a warn rule lets the call go on: no answer is written,
// the agent's note names the rule, the decision is an allow, and the WARN
// record is written only once the answer is known to carry the note.
func TestPerCallExactWarnGoesOnAndTellsTheAgent(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, nil)
	warns := warnSink(t)
	res, out := f.run(t, "Write", f.edit(t, "example-backend/a.ts", "x"), warnRule(backendRule))
	if res.Handled || out != "" || res.Decision != perCallAllow {
		t.Fatalf("a warn rule's break = %+v %q; want an allow with no answer written", res, out)
	}
	for _, want := range []string{"OpenBox rule dont-change-example-backend", "example-backend/a.ts", "set to warn"} {
		if !strings.Contains(res.Notification, want) {
			t.Fatalf("note = %q; want it to contain %q", res.Notification, want)
		}
	}
	if res.Notice.Kind != NoticeWarn {
		t.Fatalf("notice = %+v; want a warning for the developer", res.Notice)
	}
	if got := len(warns()); got != 0 {
		t.Fatalf("%d WARN records before the answer was known", got)
	}

	// A refused answer never ran the call: nothing is recorded.
	res.SettleResponse(log.New(io.Discard, "", 0), ApplyResult{Refused: true, Decision: "deny", WriteState: "complete"}, res.Notification)
	if got := len(warns()); got != 0 {
		t.Fatalf("a refused call recorded %d warnings", got)
	}
	res.SettleResponse(log.New(io.Discard, "", 0), goesOn, res.Notification)
	recs := warns()
	if len(recs) != 1 || len(recs[0].Findings) != 1 {
		t.Fatalf("WARN records = %+v; want one with one finding", recs)
	}
	got := recs[0].Findings[0]
	if got.Source != WarnSourceRule || got.Label != "dont-change-example-backend" || got.Reason != "example-backend/a.ts" || got.Result != "violation" {
		t.Fatalf("WARN finding = %+v", got)
	}
}

// A provider that takes no note on a call that goes on is held once, the
// deny carrying the warning, and the same call made again goes on.
func TestPerCallExactWarnHoldsAContextFreeCallOnce(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, nil)
	warns := warnSink(t)
	in := f.edit(t, "example-backend/a.ts", "x")
	run := func() (PerCallResult, string) {
		var out bytes.Buffer
		res := PerCallGate(context.Background(), &out, log.New(io.Discard, "", 0), PerCallInput{
			Contract: heldContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: in, ToolUseID: "t1",
			Rules: []orgconstraints.Rule{warnRule(backendRule)}})
		return res, out.String()
	}
	res, out := run()
	if !res.Handled || res.Decision != perCallHold || !strings.Contains(out, "OpenBox rule dont-change-example-backend") ||
		!strings.Contains(out, goalHeldEnding) {
		t.Fatalf("first call = %+v %q; want it held once with the warning", res, out)
	}
	if strings.Contains(out, "this call goes on") {
		t.Fatalf("a held call's warning says it goes on: %q", out)
	}
	res, out = run()
	if res.Handled || out != "" || res.Decision != perCallAllow || len(res.warned) != 1 {
		t.Fatalf("the same call again = %+v %q; want it to go on, warned", res, out)
	}
	res.SettleResponse(log.New(io.Discard, "", 0), ApplyResult{WriteState: "empty"}, "")
	if got := len(warns()); got != 1 {
		t.Fatalf("WARN records = %d; want the call that went on recorded once", got)
	}
}

// A judged warn rule that an earlier change broke is told to the agent with
// the next call's answer and never asked about, and the warning is recorded
// as a WARN about the earlier change.
func TestPerCallJudgedWarnIsToldNeverAsked(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	warns := warnSink(t)
	rules := []orgconstraints.Rule{warnRule(validationRule)}
	f.did(t, "Write", f.edit(t, "src/api/users.ts", "app.post('/users', h)"), rules...)
	res, out := f.run(t, "Write", f.edit(t, "src/api/orders.ts", "x"), rules...)
	if res.Handled || out != "" || res.Decision != perCallAllow {
		t.Fatalf("judged warn = %+v %q; want the call to go on", res, out)
	}
	for _, want := range []string{"OpenBox rule new-api-endpoints-need-validation", "src/api/users.ts", "the model's reason for r-valid"} {
		if !strings.Contains(res.Notification, want) {
			t.Fatalf("note = %q; want it to contain %q", res.Notification, want)
		}
	}
	if s, _ := constraints.Load(f.scope); len(s.Asks.Records) != 0 {
		t.Fatalf("a warn rule asked: %+v", s.Asks.Records)
	}
	res.SettleResponse(log.New(io.Discard, "", 0), goesOn, res.Notification)
	recs := warns()
	if len(recs) != 1 || len(recs[0].Findings) != 1 || recs[0].Findings[0].Reason != "src/api/users.ts" ||
		recs[0].Findings[0].Label != "new-api-endpoints-need-validation" {
		t.Fatalf("WARN records = %+v; want the judged break of src/api/users.ts", recs)
	}
	// Delivered once: the next call carries nothing more.
	if next, _ := f.run(t, "Write", f.edit(t, "src/api/carts.ts", "y"), rules...); strings.Contains(next.Notification, "src/api/users.ts") {
		t.Fatalf("the warning was told twice: %q", next.Notification)
	}
}

// Goal drift told in notify mode is recorded as a WARN from the goal, with a
// content-free reason.
func TestPerCallGoalNotifyRecordsAWarning(t *testing.T) {
	f := newPerCall(t)
	setGoal(t, f)
	scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks})
	warns := warnSink(t)
	f.did(t, "Write", f.edit(t, "docs/notes.md", "x"))
	var out bytes.Buffer
	res := PerCallGate(context.Background(), &out, log.New(io.Discard, "", 0), PerCallInput{
		Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "src/login/form.ts", "y"),
		AlignmentPolicy: devconfig.LocalActionNotify})
	if res.Handled || !strings.Contains(res.Notification, "OpenBox goal check") {
		t.Fatalf("notify-mode goal flag = %+v %q", res, out.String())
	}
	res.SettleResponse(log.New(io.Discard, "", 0), goesOn, res.Notification)
	recs := warns()
	if len(recs) != 1 || len(recs[0].Findings) != 1 {
		t.Fatalf("WARN records = %+v; want one goal warning", recs)
	}
	g := recs[0].Findings[0]
	if g.Source != WarnSourceGoal || g.Result != FindingResultDrift || g.Reason != "docs/notes.md may not serve the session goal" {
		t.Fatalf("goal WARN = %+v", g)
	}
}

// governanceVerdict runs one PerCallGate with a trace activity and returns
// the governance verdict it recorded for the call.
func governanceVerdict(t *testing.T, dir string, f perCallFixture, in PerCallInput) (PerCallResult, string) {
	t.Helper()
	activity := NewTraceActivity(f.scope.Provider, "PreToolUse").WithScope(f.scope)
	in.Activity, in.Scope, in.Cwd = activity, f.scope, f.root
	res := PerCallGate(context.Background(), io.Discard, log.New(io.Discard, "", 0), in)
	rows, _, err := trace.Read(dir, func(r trace.Record) bool {
		return r.Stage == "activity.governance" && r.HookInvocationID == activity.InvocationID
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("governance records: %d, %v", len(rows), err)
	}
	return res, rows[0].Activity.Governance.Verdict
}

// The call that tells the agent about a judged warn rule's break shows as
// warned, as an exact break's call does.
func TestPerCallJudgedWarnShowsTheDeliveringCallWarned(t *testing.T) {
	f := newPerCall(t)
	dir := withTraceDir(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	warnSink(t)
	rules := []orgconstraints.Rule{warnRule(validationRule)}
	f.did(t, "Write", f.edit(t, "src/api/users.ts", "a"), rules...)
	res, verdict := governanceVerdict(t, dir, f, PerCallInput{Contract: denyContract{}, Tool: "Write",
		Input: f.edit(t, "src/api/orders.ts", "b"), ToolUseID: "t2", Rules: rules})
	if res.Decision != perCallAllow || verdict != decide.ActionWarn {
		t.Fatalf("delivering call = %q with verdict %q; want an allow recorded as warn", res.Decision, verdict)
	}
}

// On a provider that takes no note, an earlier judged warn break never
// replaces another rule's block with a hold: the block answers, and the
// warning waits for a call that goes on.
func TestPerCallJudgedWarnNeverReplacesABlock(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	warnSink(t)
	blocking := backendRule
	blocking.OnViolation = decide.ActionBlock
	rules := []orgconstraints.Rule{warnRule(validationRule), blocking}
	f.did(t, "Write", f.edit(t, "src/api/users.ts", "a"), rules...)
	run := func(rel string) (PerCallResult, string) {
		var out bytes.Buffer
		res := PerCallGate(context.Background(), &out, log.New(io.Discard, "", 0), PerCallInput{Contract: heldContract{},
			Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, rel, "b"), ToolUseID: "t-" + rel, Rules: rules})
		return res, out.String()
	}
	res, out := run("example-backend/a.ts")
	if res.Handled || out != "" || res.Decision != perCallBlock {
		t.Fatalf("blocked call = %+v %q; want the block left to its gate, no hold", res, out)
	}
	res, out = run("src/api/orders.ts")
	if !res.Handled || res.Decision != perCallHold || !strings.Contains(out, "src/api/users.ts") {
		t.Fatalf("next call = %+v %q; want the deferred warning told by a hold", res, out)
	}
}

// A call another question handles is not held for its warn break, and the
// break is not marked told: the same call made again is still held once.
func TestPerCallExactWarnIsMarkedToldOnlyByAWrittenHold(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	warnSink(t)
	warnSecrets := warnRule(rule("r-api", "no-api-edits", map[string]any{"engine": "cel", "input_version": 1,
		"expr": `changed("src/api/**")`, "applies_to": map[string]any{"kinds": []any{"change"}, "paths": []any{"src/api/**"}}}))
	asking := []orgconstraints.Rule{warnSecrets, validationRule}
	f.did(t, "Write", f.edit(t, "src/api/users.ts", "a"), asking...)
	in := f.edit(t, "src/api/orders.ts", "b")
	var out bytes.Buffer
	res := PerCallGate(context.Background(), &out, log.New(io.Discard, "", 0), PerCallInput{Contract: heldContract{},
		Scope: f.scope, Cwd: f.root, Tool: "Write", Input: in, ToolUseID: "t2", Rules: asking})
	if !res.Handled || res.Decision != perCallAsk {
		t.Fatalf("call = %+v %q; want the judged rule's question", res, out.String())
	}
	s, _ := constraints.Load(f.scope)
	for _, e := range s.Shown {
		if e.Kind == constraints.ShownRuleWarned {
			t.Fatalf("a call a question handled marked its warn break told: %+v", e)
		}
	}
	for _, c := range res.Considered {
		if c.RuleUID == "r-api" && c.Result != "deferred" {
			t.Fatalf("an untold warn break traced as %q, want deferred", c.Result)
		}
	}
}

// A warn break on a call another rule stops is named in that rule's answer,
// not told apart, and the trace says so.
func TestPerCallExactWarnOnAStoppedCallIsNamed(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, nil)
	warnSink(t)
	blocking := backendRule
	blocking.OnViolation = decide.ActionBlock
	alsoWarn := warnRule(rule("r-ts", "no-ts-edits", map[string]any{"engine": "cel", "input_version": 1,
		"expr": `changed("**/*.ts")`, "applies_to": map[string]any{"kinds": []any{"change"}}}))
	res, _ := f.run(t, "Write", f.edit(t, "example-backend/a.ts", "x"), blocking, alsoWarn)
	if res.Decision != perCallBlock || len(res.warned) != 0 || strings.Contains(res.Notification, "OpenBox rule no-ts-edits") {
		t.Fatalf("stopped call = %+v; want the block, with no separate warning", res)
	}
	if len(res.AlsoBreaks) != 1 || !strings.Contains(res.AlsoBreaks[0], "no-ts-edits") {
		t.Fatalf("also breaks = %q; want the warn rule named", res.AlsoBreaks)
	}
	for _, c := range res.Considered {
		if c.RuleUID == "r-ts" && c.Result != "named" {
			t.Fatalf("warn break traced as %q, want named", c.Result)
		}
	}
}
