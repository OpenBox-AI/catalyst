package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"io"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// scriptJudge replaces the on-device judge with fixed answers per item id
// and counts the calls.
func scriptJudge(t *testing.T, answers map[string]string) *int {
	t.Helper()
	n := new(int)
	prev := perCallJudge
	t.Cleanup(func() { perCallJudge = prev })
	perCallJudge = func(_ context.Context, _ *lms.Client, _ constraints.State, req constraints.BatchRequest) constraints.BatchVerdicts {
		*n++
		out := constraints.BatchVerdicts{Items: []constraints.ItemVerdict{}}
		for _, it := range req.Items {
			r := answers[it.ID]
			if r == "" {
				r = constraints.TextOK
			}
			out.Items = append(out.Items, constraints.ItemVerdict{ID: it.ID, Result: r, Reason: "the model's reason for " + it.ID})
		}
		if req.Changing && req.Goal != "" {
			r := answers[constraints.GoalItemID]
			if r == "" {
				r = constraints.TextOK
			}
			out.Goal = &constraints.ItemVerdict{ID: constraints.GoalItemID, Result: r}
		}
		return out
	}
	return n
}

func rule(uid, label string, check map[string]any, trigger ...string) orgconstraints.Rule {
	if len(trigger) == 0 {
		trigger = []string{"**"}
	}
	c, _ := json.Marshal(check)
	tr, _ := json.Marshal(map[string]any{"paths": trigger})
	return orgconstraints.Rule{RuleUID: uid, RuleRevisionUID: uid + "-rev", Label: label, Status: "active", ScopeType: "repo",
		Trigger: tr, Check: c}
}

var (
	backendRule = rule("r-backend", "dont-change-example-backend", map[string]any{"engine": "cel", "input_version": 1,
		"expr": `changed("example-backend/**")`, "applies_to": map[string]any{"kinds": []any{"change"}, "paths": []any{"example-backend/**"}}})
	validationRule = rule("r-valid", "new-api-endpoints-need-validation", map[string]any{"engine": "judge", "family": "text-criterion",
		"criterion": "New API endpoints need input validation"}, "src/api/**")
	brokenRule = rule("r-broken", "broken-check", map[string]any{"engine": "cel", "input_version": 1,
		"expr": `added_matches("src/**", "(")`, "applies_to": map[string]any{"kinds": []any{"change"}, "paths": []any{"src/**"}}})
)

type perCallFixture struct {
	root  string
	scope constraints.Scope
}

func newPerCall(t *testing.T) perCallFixture {
	t.Helper()
	goalEnv(t, true)
	root := constraints.Canonical(t.TempDir())
	return perCallFixture{root: root, scope: testScope(t, "sess-percall", root)}
}

func (f perCallFixture) edit(t *testing.T, rel, content string) json.RawMessage {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"file_path": filepath.Join(f.root, rel), "content": content})
	return b
}

func (f perCallFixture) run(t *testing.T, tool string, input json.RawMessage, rules ...orgconstraints.Rule) (PerCallResult, string) {
	t.Helper()
	var out bytes.Buffer
	res := PerCallGate(context.Background(), &out, log.New(io.Discard, "", 0), PerCallInput{
		Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: tool, Input: input, Rules: rules,
	})
	return res, out.String()
}

// did is a call that ran: its PreToolUse, then its PostToolUse, which has
// the scripted judge judge it in process.
func (f perCallFixture) did(t *testing.T, tool string, input json.RawMessage, rules ...orgconstraints.Rule) (PerCallResult, string) {
	t.Helper()
	res, out := f.run(t, tool, input, rules...)
	queuePostJudgement(log.New(io.Discard, "", 0), f.scope, f.root, tool, input, "")
	return res, out
}

func TestPerCallExactBreaksIsLeftToTheRulesAction(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, nil)
	res, out := f.run(t, "Write", f.edit(t, "example-backend/src/app.ts", "x"), backendRule)
	if res.Handled || out != "" {
		t.Fatalf("an exact break is blocked by the rule's own action, not asked: %+v %s", res, out)
	}
	if len(res.Considered) != 1 || res.Considered[0].Method != constraints.MethodExact || res.Considered[0].Result != "breaks" {
		t.Fatalf("considered = %+v", res.Considered)
	}
}

func TestPerCallDecisionFollowsTheBrokenRulesAction(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, nil)
	res, _ := f.run(t, "Write", f.edit(t, "example-backend/a.ts", "x"), backendRule)
	if res.Decision != perCallRequireApproval {
		t.Fatalf("a break of an acknowledge rule needs acknowledgement, got %q", res.Decision)
	}
	blocking := backendRule
	blocking.OnViolation = "block"
	if res, _ := f.run(t, "Write", f.edit(t, "example-backend/a.ts", "x"), blocking); res.Decision != perCallBlock {
		t.Fatalf("a break of a block rule blocks, got %q", res.Decision)
	}
	if res, _ := f.run(t, "Write", f.edit(t, "example-fe/a.tsx", "x"), backendRule); res.Decision != perCallAllow {
		t.Fatalf("a call that breaks nothing is allowed, got %q", res.Decision)
	}
}

func TestPerCallTellsTheAgentAboutConstraintsItCannotCheck(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, nil)
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		constraints.AddConstraint(s, "Do not make any changes on example-backend", constraints.SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	unchecked := rule("r-hand", "hand-written", nil)
	unchecked.Check = json.RawMessage("null")
	unchecked.Instruction = "Keep the API stable"
	res, out := f.run(t, "Write", f.edit(t, "example-backend/src/auth.ts", "x"), unchecked)
	if res.Handled || out != "" {
		t.Fatalf("an unchecked constraint does not ask: %+v %s", res, out)
	}
	for _, want := range []string{"could not check", "C-1: Do not make any changes on example-backend", "hand-written: Keep the API stable"} {
		if !strings.Contains(res.Notification, want) {
			t.Fatalf("notification %q lacks %q", res.Notification, want)
		}
	}
	if len(res.Considered) != 2 || res.Considered[0].Result != "not_checked" || res.Considered[1].Result != "not_checked" {
		t.Fatalf("considered = %+v", res.Considered)
	}
}

// A judged rule's break on a call is asked about before the next changing
// call, and counted for the session.
func TestPerCallJudgedAskIsCountedForTheSession(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	f.did(t, "Write", f.edit(t, "src/api/users.ts", "x"), validationRule)
	if res, _ := f.run(t, "Write", f.edit(t, "src/api/orders.ts", "y"), validationRule); !res.Handled || res.Decision != perCallAsk {
		t.Fatalf("judged break = %+v", res)
	}
	s, _ := constraints.Load(f.scope)
	if s.Interruptions.Judged != 1 || s.Interruptions.ByCause[constraints.CauseJudged] != 1 {
		t.Fatalf("interruptions = %+v", s.Interruptions)
	}
}

func TestPerCallJudgedAsksStopAtTheSessionCap(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		for range constraints.JudgedCap {
			constraints.CountInterruption(s, constraints.CauseJudged)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	first, _ := f.did(t, "Write", f.edit(t, "src/api/users.ts", "x"), validationRule)
	res, out := f.run(t, "Write", f.edit(t, "src/api/orders.ts", "y"), validationRule)
	capped := slices.ContainsFunc(res.Considered, func(c Considered) bool { return c.Result == "capped" })
	if res.Handled || out != "" || !capped || !strings.Contains(first.Notification+res.Notification, "stopped asking") {
		t.Fatalf("past the judged cap = %+v %s", res, out)
	}
}

// The question names the rule, the earlier call that broke it and the
// model's reason; a continue answer lets the asked call's retry go on.
func TestPerCallJudgedBreaksAsks(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	f := newPerCall(t)
	n := scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	f.did(t, "Write", f.edit(t, "src/api/users.ts", "app.post('/users', h)"), backendRule, validationRule)
	res, out := f.run(t, "Write", f.edit(t, "src/api/orders.ts", "x"), backendRule, validationRule)
	for _, want := range []string{"the model's reason for r-valid", "src/api/users.ts", "New API endpoints need input validation", "continue Q-1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("judged break lacks %q: %+v (judge calls %d) %s", want, res, *n, out)
		}
	}
	if !res.Handled || *n != 1 {
		t.Fatalf("judged break = %+v (judge calls %d)", res, *n)
	}
	s, _ := constraints.Load(f.scope)
	if len(s.Asks.Records) != 1 || s.Asks.Records[0].RuleUID != "r-valid" || s.Asks.Records[0].Method != constraints.MethodJudged {
		t.Fatalf("asks = %+v", s.Asks)
	}
	// The developer continues; the agent's retry of the same call goes through once.
	if _, err := AnswerQuestion(f.scope, "Q-1", AnswerContinue, time.Now()); err != nil {
		t.Fatal(err)
	}
	res, out = f.run(t, "Write", f.edit(t, "src/api/orders.ts", "x"), backendRule, validationRule)
	if res.Handled || out != "" || res.Considered[len(res.Considered)-1].Result != "continued" {
		t.Fatalf("after continue = %+v %s", res, out)
	}
}

// One verdict is asked about once: a later call is not asked again about
// the same earlier change, and another change's verdict is asked on its own.
// A verdict is asked about per exact call: a different call held by the
// same verdict is asked again, as is another change's verdict.
func TestPerCallAsksPerExactCall(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	f.did(t, "Write", f.edit(t, "src/api/users.ts", "a"), validationRule)
	if res, _ := f.run(t, "Write", f.edit(t, "src/api/orders.ts", "b"), validationRule); !res.Handled {
		t.Fatal("first ask missing")
	}
	if res, out := f.run(t, "Write", f.edit(t, "src/api/carts.ts", "c"), validationRule); !res.Handled || res.Decision != perCallAsk {
		t.Fatalf("a different call was not asked: %+v %s", res, out)
	}
	f.did(t, "Write", f.edit(t, "src/api/items.ts", "d"), validationRule)
	if res, _ := f.run(t, "Write", f.edit(t, "src/api/tags.ts", "e"), validationRule); !res.Handled {
		t.Fatal("another change's verdict must be asked about")
	}
}

// The goal check judges a changing call after it runs; its break is asked
// about before the next changing call. A read is never held.
func TestPerCallGoalAsksOnChangingCallsOnly(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks})
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error { constraints.SetGoal(s, "Fix the login page"); return nil }); err != nil {
		t.Fatal(err)
	}
	remindedAlready(t, f.scope)
	if res, out := f.did(t, "Write", f.edit(t, "billing/invoice.go", "x")); res.Handled || res.Notification != "" {
		t.Fatalf("the call was held before it was judged: %+v %s", res, out)
	}
	read, _ := json.Marshal(map[string]string{"file_path": filepath.Join(f.root, "billing/x.go")})
	if res, out := f.run(t, "Read", read); res.Handled {
		t.Fatalf("a read was held: %s", out)
	}
	res, out := f.run(t, "Write", f.edit(t, "billing/total.go", "x"))
	if !res.Handled || !strings.Contains(out, "You asked: Fix the login page") || !strings.Contains(out, "billing/invoice.go") {
		t.Fatalf("goal ask = %+v %s", res, out)
	}
}

func TestPerCallGoalWarnSteersWithoutAsking(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks, validationRule.RuleUID: constraints.TextBreaks})
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "Fix the login page")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	logger := log.New(io.Discard, "", 0)
	call := func(id, file string, rules ...orgconstraints.Rule) (PerCallResult, string) {
		var out bytes.Buffer
		in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, file, "x"),
			ToolUseID: id, AlignmentPolicy: "notify", Rules: rules}
		res := PerCallGate(context.Background(), &out, logger, in)
		res.Settle(logger, true) // the answer carried the note
		queuePostJudgement(logger, f.scope, f.root, "Write", in.Input, id)
		return res, out.String()
	}
	call("first", "src/api/invoice.ts")
	res, out := call("second", "src/login/form.ts")
	for _, want := range []string{"Fix the login page", "src/api/invoice.ts", "the model gave no reason", "If it is needed, say why; otherwise undo it."} {
		if res.Handled || out != "" || !strings.Contains(res.Notification, want) {
			t.Fatalf("goal should only steer in Warn, with %q: %+v %s", want, res, out)
		}
	}
	state, err := constraints.Load(f.scope)
	if err != nil || state.Interruptions.Total != 0 || len(state.Asks.Records) != 0 {
		t.Fatalf("Warn opened a permission question: %+v, %v", state.Asks, err)
	}
	// The second call's own verdict is told once, on the next call.
	if res, _ := call("third", "src/login/view.ts"); !strings.Contains(res.Notification, "src/login/form.ts") || strings.Contains(res.Notification, "invoice.ts") {
		t.Fatalf("duplicate or missing warning: %+v", res)
	}
	// An authored judged rule still asks in Warn.
	call("rule-1", "src/api/users.ts", validationRule)
	if res, out := call("rule-2", "src/api/orders.ts", validationRule); !res.Handled || !strings.Contains(out, "New API endpoints need input validation") {
		t.Fatalf("an authored rule's break must still be asked: %+v %s", res, out)
	}
}

func TestGoalAssessmentInWarningHistory(t *testing.T) {
	const reason = "Changing invoices does not help fix the login page."
	for _, tc := range []struct {
		name, state, assessment string
		private                 bool
	}{
		{"warning", "captured", reason, false},
		{"warning without model wording", "captured", "", false},
		{"capture off", "capture_disabled", reason, false},
		{"private action", "not_recorded", reason, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPerCall(t)
			dir := withTraceDir(t)
			t.Setenv(devconfig.EnvContentCapture, fmt.Sprint(tc.state != "capture_disabled"))
			t.Cleanup(SetPerCallJudge(func(context.Context, *lms.Client, constraints.State, constraints.BatchRequest) constraints.BatchVerdicts {
				return constraints.BatchVerdicts{Goal: &constraints.ItemVerdict{ID: constraints.GoalItemID, Result: constraints.TextBreaks, Reason: tc.assessment}}
			}))
			if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
				constraints.SetGoal(s, "Fix the login page")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			logger := log.New(io.Discard, "", 0)
			first := f.edit(t, "invoices.go", "x")
			PerCallGate(context.Background(), io.Discard, logger, PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Write", Input: first,
				ToolUseID: "edit-invoices", Contract: denyContract{}, AlignmentPolicy: "notify"})
			queuePostJudgement(logger, f.scope, f.root, "Write", first, "edit-invoices")
			activity := NewTraceActivity(f.scope.Provider, "PreToolUse").WithScope(f.scope)
			activity.ContentPrivate = tc.private
			r := PerCallGate(context.Background(), io.Discard, logger, PerCallInput{
				Activity: activity, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "login.go", "y"),
				ToolUseID: "edit-login", Contract: denyContract{}, AlignmentPolicy: "notify",
			})
			if r.Decision != perCallAllow || r.Handled || r.Notification == "" {
				t.Fatalf("goal warning changed the action's disposition: %+v", r)
			}
			rows, _, err := trace.Read(dir, func(r trace.Record) bool {
				return r.Stage == "activity.governance" && r.HookInvocationID == activity.InvocationID
			})
			if err != nil || len(rows) != 1 {
				t.Fatalf("governance records: %d, %v", len(rows), err)
			}
			row := rows[0]
			raw, _ := json.Marshal(row.Detail["content"])
			var content map[string]trace.ContentField
			if err := json.Unmarshal(raw, &content); err != nil {
				t.Fatal(err)
			}
			field := content["reason"]
			if row.Activity.Governance.Verdict != "notify" || field.State != tc.state || (field.Value != nil) != (tc.state == "captured") {
				t.Fatalf("governance %v, content %s", row.Activity.Governance, raw)
			}
			if field.Value != nil {
				if tc.assessment != "" && *field.Value != tc.assessment || tc.assessment == "" && !strings.Contains(*field.Value, "invoices.go") {
					t.Fatalf("reason = %q, expected the assessment or the flagged action", *field.Value)
				}
			}
		})
	}
}

func TestAlignmentApprovedRetrySkipsOnlyTheSameGoalQuestion(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks, validationRule.RuleUID: constraints.TextBreaks})
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{
		LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		s.Extracted.Goal = constraints.Goal{Source: constraints.SourceCLI, Text: "Fix the login page", Status: constraints.GoalActive,
			Revision: 1, AreaPaths: []string{"login/**"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seedUsedFileBudget(t, f.scope, f.root)
	input := f.edit(t, "src/api/invoice.ts", "x")
	logger := log.New(io.Discard, "", 0)
	runLocal := func(id string) LocalGateResult {
		return LocalGate(context.Background(), io.Discard, logger, denyContract{}, f.scope, f.root, "Write", input, id)
	}
	if !runLocal("initial").Handled {
		t.Fatal("initial action passed without confirmation")
	}
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		q := constraints.PendingDriftQuestions(*s)[0]
		r := constraints.ResolveDrift(s, constraints.DriftReply{
			SessionID: f.scope.SessionID, QuestionID: q.ID, ExplicitID: true, GoalRevision: q.Result.GoalRevision,
			Fingerprint: constraints.DriftReplyFingerprint("allow this edit once"), Form: constraints.DriftAckOnce,
		})
		if r.Status != constraints.DriftApplied {
			t.Fatalf("drift reply: %+v", r)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	local := runLocal("retry")
	if local.Handled {
		t.Fatal("approved action blocked locally")
	}
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: input,
		ToolUseID: "retry", AlignmentPolicy: local.AlignmentPolicy, GoalApproval: local.GoalApproval}
	var out bytes.Buffer
	if got := PerCallGate(context.Background(), &out, logger, in); got.Handled || out.Len() != 0 {
		t.Fatalf("same goal asked twice after approval: %+v %s", got, &out)
	}
	// An authored judged rule is judged after the approved call ran, and
	// its break is asked about before the next change.
	in.Rules = []orgconstraints.Rule{validationRule}
	PerCallGate(context.Background(), &out, logger, in)
	queuePostJudgement(logger, f.scope, f.root, "Write", input, "retry")
	next := in
	next.ToolUseID, next.Input = "after-retry", f.edit(t, "src/api/orders.ts", "y")
	if got := PerCallGate(context.Background(), &out, logger, next); !got.Handled || !strings.Contains(out.String(), "New API endpoints need input validation") {
		t.Fatalf("independent authored rule bypassed: %+v %s", got, &out)
	}
	// The once answer holds for this exact call for the rest of the
	// session; one changed argument is a different call and is asked again.
	if runLocal("second-retry").Handled {
		t.Fatal("the identical call was asked again after a once approval")
	}
	changed := f.edit(t, "src/api/unapproved.ts", "changed")
	out.Reset()
	if !LocalGate(context.Background(), &out, logger, denyContract{}, f.scope, f.root, "Write", changed, "changed").Handled ||
		!strings.Contains(out.String(), "past the number of files") {
		t.Fatalf("a changed call reused the once approval: %s", &out)
	}
}

// In block mode a goal break holds the next changing call with the drift
// question until the developer answers; the question stays the one
// question while unanswered, a once answer releases the held call, and a
// decline is told once.
func TestPerCallBlockHoldsSemanticDriftUntilExactAnswer(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks})
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "Fix the login page")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	remindedAlready(t, f.scope)
	logger := log.New(io.Discard, "", 0)
	run := func(file, content string, ran bool) string {
		var out bytes.Buffer
		input := f.edit(t, file, content)
		PerCallGate(context.Background(), &out, logger, PerCallInput{
			Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write",
			Input: input, AlignmentPolicy: devconfig.LocalActionBlock,
		})
		if ran {
			queuePostJudgement(logger, f.scope, f.root, "Write", input, "")
		}
		return out.String()
	}
	if got := run("billing/invoice.go", "change flow", true); got != "" {
		t.Fatalf("the call was held before it was judged: %s", got)
	}
	first, repeated := run("login/form.ts", "a", false), run("login/form.ts", "a", false)
	state, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	pending := constraints.PendingDriftQuestions(state)
	if len(pending) != 1 || first != repeated || !asksTheDeveloper(first) || pending[0].Sequence == 0 || !strings.Contains(first, "billing/invoice.go") {
		t.Fatalf("expected one stable blocking question naming the earlier change: %s", first)
	}
	answer := func(id, action string) {
		t.Helper()
		if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
			result := constraints.ResolveDrift(s, constraints.DriftReply{SessionID: s.SessionID, QuestionID: id, ExplicitID: true,
				GoalRevision: s.EffectiveGoal().Revision, Form: action, Reason: "developer decision"})
			if result.Status != constraints.DriftApplied {
				t.Fatalf("reply status: %s", result.Status)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	answer(pending[0].ID, constraints.DriftAckOnce)
	if got := run("login/form.ts", "a", false); got != "" {
		t.Fatalf("the confirmed call did not pass: %s", got)
	}
	if got := run("login/view.ts", "b", false); got != "" {
		t.Fatalf("an answered verdict held another call: %s", got)
	}
	// A later break is asked about on its own; a decline is told once.
	run("billing/total.go", "c", true)
	if got := run("login/form.ts", "d", false); !strings.Contains(got, "Question title:") {
		t.Fatalf("the later break was not asked: %s", got)
	}
	state, err = constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	pending = constraints.PendingDriftQuestions(state)
	answer(pending[len(pending)-1].ID, constraints.DriftAckDecline)
	if got := run("login/form.ts", "d", false); !strings.Contains(got, "kept the original scope") {
		t.Fatalf("the declined verdict was not told: %s", got)
	}
	if got := run("login/form.ts", "e", false); got != "" {
		t.Fatalf("a declined verdict kept holding calls: %s", got)
	}
}

// An exact check that could not read the call is a silent note: recorded
// with its reason, never asked.
func TestPerCallCheckErrorIsASilentNote(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, nil)
	res, out := f.run(t, "Write", f.edit(t, "src/a.ts", "x"), brokenRule)
	if res.Handled || out != "" || len(res.Considered) == 0 || res.Considered[0].Result != "noted" || res.Considered[0].Reason == "" {
		t.Fatalf("error = %+v %s", res, out)
	}
}

func TestPerCallAskCapStopsAsking(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	asked, notes := 0, 0
	for i := 0; i < MaxAsksPerSession+4; i++ {
		res, _ := f.did(t, "Write", f.edit(t, "src/api/f"+string(rune('a'+i))+".ts", "x"), validationRule)
		if res.Handled {
			asked++
		}
		if strings.Contains(res.Notification, "stopped asking") {
			notes++
		}
	}
	if asked != MaxAsksPerSession {
		t.Fatalf("asked %d times, cap %d", asked, MaxAsksPerSession)
	}
	if notes != 1 {
		t.Fatalf("the cap is summarised exactly once, got %d", notes)
	}
}

func TestPerCallSkipsTheModelWhenNothingJudgedApplies(t *testing.T) {
	f := newPerCall(t)
	n := scriptJudge(t, nil)
	if res, _ := f.did(t, "Write", f.edit(t, "web/a.tsx", "x"), backendRule, validationRule); res.Handled || *n != 0 {
		t.Fatalf("no judged rule applies and no goal: %+v (calls %d)", res, *n)
	}
}

func TestPerCallVerdictCacheAvoidsASecondJudgement(t *testing.T) {
	f := newPerCall(t)
	n := scriptJudge(t, nil)
	in := f.edit(t, "src/api/users.ts", "x")
	f.did(t, "Write", in, validationRule)
	f.did(t, "Write", in, validationRule)
	if *n != 1 {
		t.Fatalf("judge calls = %d, want 1 (cached)", *n)
	}
}

func TestPerCallTraceRecordsEveryConstraintConsidered(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	dir := t.TempDir()
	restore := trace.SetDefault(&trace.Writer{Dir: dir})
	defer restore()
	f.did(t, "Write", f.edit(t, "src/api/users.ts", "x"), backendRule, validationRule, brokenRule)
	f.run(t, "Write", f.edit(t, "src/api/orders.ts", "x"), backendRule, validationRule, brokenRule)
	recs, _, err := trace.Read(dir, func(trace.Record) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	var found map[string]any
	for _, r := range recs {
		if r.Stage == trace.StagePerCall {
			found = r.Detail
		}
	}
	b, _ := json.Marshal(found)
	for _, want := range []string{`"decision":"ask"`, `"method":"judged"`, `"method":"exact"`, `"rule_uid":"r-valid"`, `"rule_uid":"r-broken"`, `"result":"judged_after"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("per-call trace %s lacks %s", b, want)
		}
	}
}

// With check_reads on, a read gets the same per-call evaluation: judged
// rules whose scope covers the file are judged after it runs, the goal is
// never checked, and a break is asked about before the next changing call
// (a read is never held).
func TestReadPathChecksReadsWhenOn(t *testing.T) {
	f := newPerCall(t)
	calls := 0
	t.Cleanup(SetPerCallJudge(func(_ context.Context, _ *lms.Client, _ constraints.State, req constraints.BatchRequest) constraints.BatchVerdicts {
		calls++
		return constraints.BatchVerdicts{Items: []constraints.ItemVerdict{{ID: "r-valid", Result: constraints.TextBreaks, Reason: "reads a secret"}}}
	}))
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error { constraints.SetGoal(s, "Fix the login page"); return nil }); err != nil {
		t.Fatal(err)
	}
	logger := log.New(io.Discard, "", 0)
	read, _ := json.Marshal(map[string]string{"file_path": filepath.Join(f.root, "src/api/users.ts")})
	run := func(on bool, id string) (PerCallResult, string) {
		var out bytes.Buffer
		res := PerCallGate(context.Background(), &out, logger, PerCallInput{
			Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Read", Input: read, ToolUseID: id,
			Rules: []orgconstraints.Rule{validationRule, backendRule}, CheckReads: on,
		})
		queuePostJudgement(logger, f.scope, f.root, "Read", read, id)
		return res, out.String()
	}
	if res, out := run(false, "off"); res.Handled || calls != 0 {
		t.Fatalf("reads are not checked while check_reads is off: %+v %s", res, out)
	}
	run(true, "on")
	got := staged(t, f)
	if calls != 1 || got.ID != "" {
		t.Fatalf("the read was not judged after it ran (calls %d, still staged %+v)", calls, got)
	}
	s, _ := constraints.Load(f.scope)
	req := s.PostJudgements[len(s.PostJudgements)-1].Request
	if req.Changing || req.Goal != "" || len(req.Items) != 1 {
		t.Fatalf("read request = %+v", req)
	}
	if res, out := run(true, "again"); res.Handled {
		t.Fatalf("a read was held: %s", out)
	}
	res, out := f.run(t, "Write", f.edit(t, "src/api/orders.ts", "x"), validationRule)
	if !res.Handled || !strings.Contains(out, "reads a secret") {
		t.Fatalf("the read's break was not asked before the next change: %+v %s", res, out)
	}
	for _, c := range res.Considered {
		if c.RuleUID == "r-backend" {
			t.Fatalf("an exact change check does not apply here: %+v", res.Considered)
		}
	}
}

func TestPerCallFolderScopedJudgedRuleSkipsCallsOutsideIt(t *testing.T) {
	f := newPerCall(t)
	n := scriptJudge(t, map[string]string{"r-tokens": constraints.TextBreaks})
	tokens := rule("r-tokens", "use-design-tokens", map[string]any{"engine": "judge", "family": "text-criterion",
		"criterion": "Use design tokens for every colour in example-fe"}, "example-fe/**")
	cmd, _ := json.Marshal(map[string]string{"command": "openbox safety show | head -3"})
	if res, out := f.did(t, "Bash", cmd, tokens); res.Handled || *n != 0 || len(res.Considered) != 0 {
		t.Fatalf("a command that changes nothing in example-fe was judged: %+v (judge calls %d) %s", res, *n, out)
	}
	if res, _ := f.did(t, "Write", f.edit(t, "example-backend/a.ts", "color: #fff"), tokens); res.Handled || *n != 0 {
		t.Fatalf("a change outside example-fe was judged: %+v", res)
	}
	if f.did(t, "Write", f.edit(t, "example-fe/src/Login.tsx", "color: #3366ff"), tokens); *n != 1 {
		t.Fatalf("a change in example-fe must be judged (judge calls %d)", *n)
	}
}

// A write an exact rule stops is not turned into a question about an earlier
// call's judged break: the stopping gate answers, and the judged break is
// handed to it to name, so the answer names both rules.
func TestPerCallExactStopNamesTheJudgedBreakInsteadOfAsking(t *testing.T) {
	f := newPerCall(t)
	tokens := rule("r-tokens", "use-design-tokens", map[string]any{"engine": "judge", "family": "text-criterion",
		"criterion": "Use design tokens for every colour in example-fe"})
	tokens.Instruction = "Use design tokens for every colour in example-fe"
	scriptJudge(t, map[string]string{"r-tokens": constraints.TextBreaks})
	blocking := backendRule
	blocking.OnViolation = "block"
	blocking.Instruction = "Do not change files under example-backend"
	f.did(t, "Write", f.edit(t, "example-fe/x.ts", "color: #fff"), tokens)
	res, out := f.run(t, "Write", f.edit(t, "example-backend/x.ts", "export const x = 1;\n"), blocking, tokens)
	if res.Handled || out != "" {
		t.Fatalf("the judged rule was asked about although an exact rule stops the call: %+v %s", res, out)
	}
	if res.Decision != perCallBlock {
		t.Fatalf("decision = %q, want block", res.Decision)
	}
	if len(res.AlsoBreaks) != 1 || !strings.Contains(res.AlsoBreaks[0], "use-design-tokens") {
		t.Fatalf("also breaks = %q", res.AlsoBreaks)
	}
	if s, _ := constraints.Load(f.scope); len(s.Asks.Records) != 0 {
		t.Errorf("a question was opened: %+v", s.Asks.Records)
	}
	line, _ := WithAlsoBreaks(denyContract{}, Breaks(res.AlsoBreaks)).Render(DecisionDeny,
		`OpenBox blocked this change: dont-change-example-backend "Do not change files under example-backend"`, nil)
	for _, want := range []string{"dont-change-example-backend", "This call also breaks", "use-design-tokens"} {
		if !strings.Contains(string(line), want) {
			t.Errorf("deny %s lacks %q", line, want)
		}
	}
}

// Two judged breaks on one call: one question, naming the other too.
func TestPerCallQuestionNamesEveryJudgedBreak(t *testing.T) {
	f := newPerCall(t)
	a := rule("r-a", "rule-a", map[string]any{"engine": "judge", "family": "text-criterion", "criterion": "Keep the login form accessible"})
	a.Instruction = "Keep the login form accessible"
	b := rule("r-b", "rule-b", map[string]any{"engine": "judge", "family": "text-criterion", "criterion": "Use design tokens for colours"})
	b.Instruction = "Use design tokens for colours"
	scriptJudge(t, map[string]string{"r-a": constraints.TextBreaks, "r-b": constraints.TextBreaks})
	f.did(t, "Write", f.edit(t, "example-fe/login.tsx", "<div style={{color:'#f00'}}/>"), a, b)
	res, out := f.run(t, "Write", f.edit(t, "example-fe/other.tsx", "x"), a, b)
	if !res.Handled {
		t.Fatalf("no question: %+v", res)
	}
	for _, want := range []string{"Keep the login form accessible", "This call also breaks", "Use design tokens for colours"} {
		if !strings.Contains(out, want) {
			t.Errorf("question %s lacks %q", out, want)
		}
	}
}

// The authored rules a call breaks exactly are named for the session's own
// gate, which answers first; a rule whose action lets the call through and a
// rule the call does not break are not.
func TestAuthoredExactBreaksNamesOnlyStoppingBreaks(t *testing.T) {
	f := newPerCall(t)
	allowing := rule("r-allow", "only-noted", map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("example-backend/**")`})
	allowing.OnViolation = "allow"
	frontend := rule("r-fe", "no-fe", map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("example-fe/**")`})
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write",
		Input: f.edit(t, "example-backend/src/auth.ts", "x"), Rules: []orgconstraints.Rule{backendRule, allowing, frontend}}
	got := AuthoredExactBreaks(in)
	if len(got) != 1 || !strings.HasPrefix(got[0], "dont-change-example-backend") {
		t.Fatalf("breaks = %q", got)
	}
	line, _ := WithAlsoBreaks(denyContract{}, func() []string { return got }).Render(DecisionDeny, "OpenBox blocked this change locally:\nC-1 ...", nil)
	if !strings.Contains(string(line), "This call also breaks") || !strings.Contains(string(line), "dont-change-example-backend") {
		t.Errorf("deny = %s", line)
	}
	if line, _ := WithAlsoBreaks(denyContract{}, func() []string { return got }).Render("allow", "", nil); strings.Contains(string(line), "also breaks") {
		t.Errorf("an allow carried the breaks: %s", line)
	}
}

// A goal question answered with continue lets the held call go on once, and
// the end-of-run review still names the change: the developer let a judged
// break through.
func TestPerCallGrantedGoalQuestionIsFlaggedForTheReview(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks})
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "Fix the login page")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	remindedAlready(t, f.scope)
	logger := log.New(io.Discard, "", 0)
	run := func(file string, ran bool) (PerCallResult, string) {
		var out bytes.Buffer
		input := f.edit(t, file, "change flow")
		res := PerCallGate(context.Background(), &out, logger, PerCallInput{
			Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write",
			Input: input, AlignmentPolicy: devconfig.LocalActionBlock,
		})
		if ran {
			queuePostJudgement(logger, f.scope, f.root, "Write", input, "")
		}
		return res, out.String()
	}
	run("billing/invoice.go", true)
	if _, out := run("login/index.ts", false); !strings.Contains(out, "Question title:") {
		t.Fatalf("goal break was not asked: %s", out)
	}
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		pending := constraints.PendingDriftQuestions(*s)
		if len(pending) != 1 {
			t.Fatal("expected one goal question")
		}
		result := constraints.ResolveDrift(s, constraints.DriftReply{SessionID: s.SessionID, QuestionID: pending[0].ID, ExplicitID: true,
			GoalRevision: s.EffectiveGoal().Revision, Form: constraints.DriftAckOnce, Reason: "developer approval"})
		if result.Status != constraints.DriftApplied {
			t.Fatalf("reply status: %s", result.Status)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	res, out := run("login/index.ts", false)
	if res.Handled || out != "" {
		t.Fatalf("the answered call did not go on: %s", out)
	}
	res.Settle(logger, true)
	s, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(s.Run.Flagged, func(fc constraints.FlaggedChange) bool {
		return fc.Kind == constraints.FlagJudgedAllowed && fc.Rule == constraints.GoalItemID && fc.Pending == ""
	}) {
		t.Fatalf("flagged = %+v", s.Run.Flagged)
	}
}

// The agent is told a rule is not checked yet once per rule revision per
// session: 20 more calls while it stays unchecked carry no notice, and a
// rule added later is told about on its own.
func TestPerCallTellsAboutAnUncheckedRuleOncePerRevision(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, nil)
	unchecked := rule("r-hand", "hand-written", nil)
	unchecked.Check = json.RawMessage("null")
	unchecked.Instruction = "Keep the API stable"
	if res, _ := f.run(t, "Write", f.edit(t, "src/a.ts", "x"), unchecked); !strings.Contains(res.Notification, "hand-written: Keep the API stable") {
		t.Fatalf("first call notification = %q", res.Notification)
	}
	notices := 0
	for i := range 20 {
		res, _ := f.run(t, "Write", f.edit(t, fmt.Sprintf("src/b%d.ts", i), "x"), unchecked)
		if strings.Contains(res.Notification, "could not check") {
			notices++
		}
		if len(res.Considered) != 1 || res.Considered[0].Result != "not_checked" {
			t.Fatalf("call %d considered = %+v", i, res.Considered)
		}
	}
	if notices != 0 {
		t.Fatalf("%d more notices for the same rule revision", notices)
	}
	later := rule("r-later", "added-later", nil)
	later.Check = json.RawMessage("null")
	later.Instruction = "Keep the docs current"
	res, _ := f.run(t, "Write", f.edit(t, "src/c.ts", "x"), unchecked, later)
	if !strings.Contains(res.Notification, "added-later") || strings.Contains(res.Notification, "hand-written") {
		t.Fatalf("notification after a new rule = %q", res.Notification)
	}
	revised := unchecked
	revised.RuleRevisionUID = "r-hand-rev2"
	if res, _ := f.run(t, "Write", f.edit(t, "src/d.ts", "x"), revised, later); !strings.Contains(res.Notification, "hand-written") {
		t.Fatalf("a new revision was not told about: %q", res.Notification)
	}
}

// An exact check that could not read the call is never asked about, on the
// first call or any later one: graded unknown, a note action.
func TestPerCallNeverAsksAboutACheckThatCannotRun(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, nil)
	broken := rule("r-broken", "broken-check", map[string]any{"engine": "cel", "input_version": 1,
		"expr": `int("x") == 1`, "applies_to": map[string]any{"kinds": []any{"change"}}})
	for i := range 3 {
		res, out := f.run(t, "Write", f.edit(t, fmt.Sprintf("src/n%d.ts", i), "x"), broken)
		c := res.Considered[0]
		if res.Handled || out != "" || c.Result != "noted" || c.Grade != check.GradeUnknown || c.Action != check.ActNote {
			t.Fatalf("call %d: %+v handled=%v out=%q", i, c, res.Handled, out)
		}
	}
}

// A verdict on a rule revision that has since changed is stale wherever it
// is delivered: also on a call the rule does not apply to.
func TestPerCallStaleRuleVerdictIsNotActedOnByAnUnrelatedCall(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-tokens": constraints.TextBreaks})
	tokens := rule("r-tokens", "use-design-tokens", map[string]any{"engine": "judge", "family": "text-criterion",
		"criterion": "Use design tokens for every colour in example-fe"}, "example-fe/**")
	f.did(t, "Write", f.edit(t, "example-fe/src/Login.tsx", "color: #3366ff"), tokens)
	changed := tokens
	changed.RuleRevisionUID = "r-tokens-rev-2"
	res, out := f.run(t, "Write", f.edit(t, "example-backend/a.ts", "export const a = 1;\n"), changed)
	if res.Handled || out != "" {
		t.Fatalf("a verdict on the rule's old revision was acted on: %+v %s", res, out)
	}
	if s, _ := constraints.Load(f.scope); len(s.Asks.Records) != 0 {
		t.Fatalf("asked about a stale verdict: %+v", s.Asks.Records)
	}
}

// A judged rule's question is asked once per exact call (phase 8): the
// identical call is refused again with the reason and no new question, an
// answered stop keeps it refused, and a call that differs is asked again.
func TestPerCallJudgedQuestionHoldsForTheExactCall(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	f.did(t, "Write", f.edit(t, "src/api/users.ts", "a"), validationRule)
	orders := f.edit(t, "src/api/orders.ts", "b")
	if res, _ := f.run(t, "Write", orders, validationRule); !res.Handled || res.Decision != perCallAsk {
		t.Fatalf("first ask = %+v", res)
	}
	asks := func() []constraints.AskRecord { s, _ := constraints.Load(f.scope); return s.Asks.Records }
	if res, out := f.run(t, "Write", orders, validationRule); !res.Handled || res.Decision != perCallBlock || len(asks()) != 1 {
		t.Fatalf("the unanswered identical call = %+v (%d questions) %s", res, len(asks()), out)
	}
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		_, err := constraints.AnswerAsk(s, asks()[0].ID, constraints.AskStop, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if res, out := f.run(t, "Write", orders, validationRule); !res.Handled || res.Decision != perCallBlock || len(asks()) != 1 || !strings.Contains(out, "stop") {
		t.Fatalf("the identical call after stop = %+v (%d questions) %s", res, len(asks()), out)
	}
	if res, _ := f.run(t, "Write", f.edit(t, "src/api/carts.ts", "c"), validationRule); !res.Handled || res.Decision != perCallAsk || len(asks()) != 2 {
		t.Fatalf("a changed call = %+v (%d questions), want a new question", res, len(asks()))
	}
}

// A call's staged judgement keeps no secret: the call content is redacted
// before it is stored.
func TestPerCallStagedJudgementIsRedacted(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	token := "ghp_" + strings.Repeat("A1b2C3d4E5", 3) + "f6G7h8"
	f.run(t, "Write", f.edit(t, "src/api/users.ts", "const token = \""+token+"\";\n"), validationRule)
	s, _ := constraints.Load(f.scope)
	if len(s.PostJudgements) != 1 {
		t.Fatalf("staged = %+v", s.PostJudgements)
	}
	if strings.Contains(s.PostJudgements[0].Request.Action, token) {
		t.Fatal("the staged judgement holds the raw secret")
	}
}

// A warning about an earlier call's verdict is delivered only once the
// final answer is known to carry it: a later gate's deny leaves it to be
// told again on the next call.
func TestPerCallNotifyWarningIsDeliveredOnlyWhenTheAnswerCarriesIt(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks})
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error { constraints.SetGoal(s, "Fix the login page"); return nil }); err != nil {
		t.Fatal(err)
	}
	logger := log.New(io.Discard, "", 0)
	call := func(id, file string, carried bool) PerCallResult {
		in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, file, "x"),
			ToolUseID: id, AlignmentPolicy: "notify"}
		res := PerCallGate(context.Background(), io.Discard, logger, in)
		res.Settle(logger, carried)
		if carried {
			queuePostJudgement(logger, f.scope, f.root, "Write", in.Input, id)
		}
		return res
	}
	call("first", "src/api/invoice.ts", true)
	if res := call("denied", "src/login/form.ts", false); !strings.Contains(res.Notification, "invoice.ts") {
		t.Fatalf("no warning about the earlier call: %+v", res)
	}
	if res := call("next", "src/login/view.ts", true); !strings.Contains(res.Notification, "invoice.ts") {
		t.Fatalf("a warning a deny never carried was lost: %+v", res)
	}
	if res := call("after", "src/login/other.ts", true); strings.Contains(res.Notification, "invoice.ts") {
		t.Fatalf("a carried warning was told again: %+v", res)
	}
}

// A call the hook refused never runs: its own staged judgement is dropped,
// whichever gate refused it.
func TestPerCallRefusedCallDropsItsStagedJudgement(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	logger := log.New(io.Discard, "", 0)
	staged := func(id string) bool {
		s, _ := constraints.Load(f.scope)
		return slices.ContainsFunc(s.PostJudgements, func(j constraints.PostJudgement) bool {
			return j.ID == id && j.Status == constraints.PostJudgeStaged
		})
	}
	// Refused by a later gate.
	res, _ := f.run(t, "Write", f.edit(t, "src/api/users.ts", "a"), validationRule)
	if res.Handled || !staged(res.staged) {
		t.Fatalf("the first call was not staged: %+v", res)
	}
	res.SettleResponse(logger, ApplyResult{Refused: true, Decision: DecisionDeny, WriteState: "complete"}, "")
	if staged(res.staged) {
		t.Fatal("a call a later gate refused kept its staged judgement")
	}
	// Refused by the per-call check itself (its question).
	f.did(t, "Write", f.edit(t, "src/api/users.ts", "b"), validationRule)
	res, _ = f.run(t, "Write", f.edit(t, "src/api/orders.ts", "c"), validationRule)
	if !res.Handled || !staged(res.staged) {
		t.Fatalf("the asked call = %+v", res)
	}
	LocalGateResult{}.SettleBeforeDispatch(logger, res)
	if staged(res.staged) {
		t.Fatal("a call the per-call check refused kept its staged judgement")
	}
}
