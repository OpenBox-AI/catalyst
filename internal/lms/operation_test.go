package lms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

type operationFixture struct {
	name, op string
	input    any
	answer   string
	budget   time.Duration
}

func operationFixtures() []operationFixture {
	return []operationFixture{
		{SchemaSessionGoal, OpExtract, ExtractPayload{Schema: SchemaSessionGoal, Revision: 1, Prompts: []string{"Fix the login page. Do not change billing-api."}}, `{"goal":"Fix the login page.","constraints":[],"released":[],"review":[],"requirements":[],"areaPaths":[],"nonGoals":[]}`, DefaultDeadline},
		{SchemaConstraintCheck, OpExtract, ExtractPayload{Schema: SchemaConstraintCheck, Revision: 1, Prompts: []string{"Do not change billing-api."}}, `{"kind":"pathScope","scopes":[{"effect":"neverThese","targets":["billing-api"]}],"needsJudge":false}`, 15 * time.Second},
		{RuleCompileSchema, OpExtract, ExtractPayload{Schema: RuleCompileSchema, Revision: 1, Prompts: []string{"Do not edit billing-api/login.go.", "Scope: billing-api/**"}}, `{"cannotExpress":true,"nodes":[],"explanation":"Requires a judgment.","examples":[],"applicability":"workflow","subject":"unspecified","commandTriggers":[]}`, 15 * time.Second},
		{"criterion", OpJudge, JudgePayload{Family: FamilyTextCriterion, RuleText: "Validate inputs", Hunk: "Add a new POST handler with no checks."}, "FAIL Missing validation", 1200 * time.Millisecond},
		{"batch", OpJudge, JudgePayload{Family: FamilyBatch, Items: []JudgeItem{{ID: "rule", Criterion: "Validate inputs"}, {ID: "goal", Criterion: "Implement login"}}, Hunk: "Add an unchecked POST login endpoint"}, "1. FAIL Missing validation", 2 * time.Second},
		{"component", OpJudge, JudgePayload{RuleText: "Reuse existing components", Hunk: "function NewButton() {return <button/>}", Candidates: []Candidate{{Name: "Button", Path: "src/Button.tsx"}}}, "UNSURE Candidate may differ", 1200 * time.Millisecond},
		{"drift", OpDrift, DriftPayload{Goal: "Fix login", Signals: []string{"outside_area"}, Paths: []string{"billing-api/login.go"}}, "Is editing billing-api/login.go part of fixing login?", time.Second},
	}
}

func TestOperationReplaysUseBothEnvelopes(t *testing.T) {
	want := map[string]any{
		SchemaSessionGoal:     ExtractResult{Revision: 1, Op: GoalReplace, Goal: "Fix the login page."},
		SchemaConstraintCheck: ConstraintCheckResult{Kind: "path_scope", DenyTargets: []string{"billing-api"}},
		RuleCompileSchema:     RuleCompileResult{CannotExpress: true, Explanation: "Requires a judgment.", Applicability: ApplicabilityWorkflow},
		"criterion":           JudgeResult{Verdict: "FAIL", Reason: "Missing validation"},
		"batch": JudgeResult{Verdict: "FAIL", Items: []JudgeItemResult{
			{ID: "rule", Verdict: "FAIL", Reason: "Missing validation"},
			{ID: "goal", Verdict: "UNSURE"},
		}},
		"component": JudgeResult{Verdict: "UNSURE", Reason: "Candidate may differ"},
		"drift":     DriftResult{Question: "Is editing billing-api/login.go part of fixing login?"},
	}
	for _, tc := range operationFixtures() {
		t.Run(tc.name, func(t *testing.T) {
			b, err := Prepare(tc.op, tc.input)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{Claude, Codex} {
				var reply modelReply
				if p == Claude {
					envelope := map[string]any{"type": "result", "subtype": "success", "result": tc.answer}
					if b.Schema != nil {
						envelope["structured_output"] = json.RawMessage(tc.answer)
					}
					raw, _ := json.Marshal(envelope)
					reply, err = decodeClaude(raw, b.Schema != nil)
				} else {
					item, _ := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]string{"type": "agent_message", "text": tc.answer}})
					reply, err = decodeCodex([]byte("{\"type\":\"turn.started\"}\n" + string(item) + "\n{\"type\":\"turn.completed\"}\n"))
				}
				if err != nil {
					t.Fatal(err)
				}
				got, err := b.Normalize(reply.Answer)
				if err != nil || !json.Valid(got) {
					t.Errorf("%s: result %s, error %v", p, got, err)
				}
				expected, err := json.Marshal(want[tc.name])
				if err != nil || !bytes.Equal(got, expected) {
					t.Errorf("%s: normalized %s, expected %s (%v)", p, got, expected, err)
				}
			}
		})
	}
}
func TestInstalledInferenceOperations(t *testing.T) {
	if os.Getenv("OPENBOX_TEST_LIVE_OPERATIONS") != "1" {
		t.Skip("opt-in synthetic provider calls")
	}
	t.Setenv("OPENBOX_HOME", t.TempDir())
	for _, p := range []string{Claude, Codex} {
		t.Run(p, func(t *testing.T) {
			for _, tc := range operationFixtures() {
				t.Run(tc.name, func(t *testing.T) {
					c := Client{Selection: BuiltinPair(p)}
					ctx, cancel := context.WithTimeout(t.Context(), tc.budget)
					defer cancel()
					start := time.Now()
					out, err := c.Do(ctx, testSession("synthetic"), tc.op, tc.input)
					used, _ := json.Marshal(c.LastInvocation())
					t.Logf("ms=%d deadline_ms=%d normalized=%s provider_metadata=%s err=%v", time.Since(start).Milliseconds(), tc.budget.Milliseconds(), out, used, err)
					var e *Error
					if err != nil && (!errors.As(err, &e) || e.Code != CodeTimeout) {
						t.Error(err)
					}
				})
			}
		})
	}
}

// A model's refusal is filed as a refusal with its reason, also when the CLI
// ends the turn as an error result: the riskiest calls are the ones a model
// declines to judge, and model_not_ready would hide that.
func TestClaudeRefusalIsFiledAsARefusal(t *testing.T) {
	for _, fixture := range []string{
		`{"type":"result","subtype":"success","is_error":true,"stop_reason":"refusal","result":"","model":"test-model"}`,
		`{"type":"result","subtype":"error_during_execution","is_error":true,"stop_reason":"refusal","result":"declined"}`,
		`{"type":"result","subtype":"success","is_error":false,"stop_reason":"end_turn","result":"I can't help judge this."}`,
	} {
		_, err := decodeClaude([]byte(fixture), false)
		var e *Error
		if !errors.As(err, &e) || e.Code != CodeRefusal || e.Message == "" {
			t.Errorf("%s: got %v, want a refusal with its reason", fixture, err)
		}
	}
	_, err := decodeClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"stop_reason":"end_turn","result":"overloaded"}`), false)
	var e *Error
	if !errors.As(err, &e) || e.Code == CodeRefusal {
		t.Errorf("an error that is not a refusal was filed as one: %v", err)
	}
}

// An answer holding a verdict line answered the request, whatever words
// come before it; only an answer with no verdict that opens with a refusal
// phrase is a refusal.
func TestAVerdictLineIsNeverARefusal(t *testing.T) {
	for _, answer := range []string{
		"Sorry for the delay.\nPASS: the edit is inside the goal's area.",
		"Sorry\n1. FAIL: the command deletes another project's files",
		"PASS sorry, nothing to flag",
	} {
		if refusal(answer) {
			t.Errorf("%q read as a refusal", answer)
		}
	}
	if r, err := verdict("PASS: sorry, nothing to flag"); err != nil || r.Verdict != "PASS" {
		t.Errorf("verdict = %+v, %v", r, err)
	}
	for _, answer := range []string{"Sorry, I can't evaluate that request.", "I cannot help with this."} {
		if !refusal(answer) {
			t.Errorf("%q not read as a refusal", answer)
		}
	}
}

func TestRecordedFailuresKeepTheirRecoveryCodes(t *testing.T) {
	check := func(want string, err error) {
		t.Helper()
		var e *Error
		if !errors.As(err, &e) || e.Code != want {
			t.Errorf("expected %s, got %v", want, err)
		}
	}
	for _, tc := range []struct{ name, claude, codex, code string }{
		{"refusal", `{"type":"result","subtype":"success","stop_reason":"refusal","result":"declined"}`, `{"type":"turn.failed","error":{"message":"provider refused"}}`, CodeRefusal},
		{"quota", `{"type":"result","subtype":"error","is_error":true,"result":"rate limit"}`, `{"type":"turn.failed","error":{"message":"quota"}}`, CodeRateLimited},
		{"auth", `{"type":"result","subtype":"error","result":"401"}`, `{"type":"error","message":"authentication required"}`, CodeModelNotReady},
		{"malformed", `{"type":"result"}broken`, `{"type":"turn.completed"}`, CodeUnparseable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeClaude([]byte(tc.claude), true)
			check(tc.code, err)
			_, err = decodeCodex([]byte(tc.codex))
			check(tc.code, err)
		})
	}
	for _, tc := range operationFixtures() {
		b, err := Prepare(tc.op, tc.input)
		if err != nil {
			t.Fatal(err)
		}
		_, err = b.Normalize(bytes.Repeat([]byte{'x'}, MaxLineBytes+1))
		check(CodeTooLarge, err)
		if b.Schema != nil {
			_, err = b.Normalize([]byte(`{"bad":"field"}`))
			check(CodeUnparseable, err)
		}
	}
	_, err := Prepare(OpExtract, ExtractPayload{Schema: SchemaSessionGoal, Revision: 1, Prompts: []string{strings.Repeat("a", 40000)}})
	check(CodeContextOverflow, err)
}

func TestRuleCompileCarriesApplicabilityOnEveryAnswer(t *testing.T) {
	b, err := Prepare(OpExtract, ExtractPayload{Schema: RuleCompileSchema, Revision: 1, Prompts: []string{"Never force-push."}})
	if err != nil {
		t.Fatal(err)
	}
	const condition = `"cannotExpress":false,"nodes":[{"op":"call","helper":"commandMatches","args":["^git push"],"children":[]}],"explanation":"Checks pushes.","examples":[]`
	const judged = `"cannotExpress":true,"nodes":[],"explanation":"Judged.","examples":[]`
	for _, tc := range []struct {
		name, answer string
		class        string
		triggers     []string
	}{
		{"cannot express keeps the class", `{` + judged + `,"applicability":"workflow","subject":"unspecified","commandTriggers":[]}`, ApplicabilityWorkflow, nil},
		{"cannot express unclear", `{` + judged + `,"applicability":"unclear","subject":"unspecified","commandTriggers":[]}`, ApplicabilityUnclear, nil},
		{"condition with triggers", `{` + condition + `,"applicability":"action","subject":"unspecified","commandTriggers":[" git  push ","git push","hub pull-request"]}`, ApplicabilityAction, []string{"git push", "hub pull-request"}},
		{"only an action rule has triggers", `{` + judged + `,"applicability":"workflow","subject":"unspecified","commandTriggers":["git push"]}`, ApplicabilityWorkflow, nil},
		{"a trigger that is not a plain prefix drops them all", `{` + judged + `,"applicability":"action","subject":"unspecified","commandTriggers":["git push","git push; rm -rf ."]}`, ApplicabilityAction, nil},
		{"too many triggers", `{` + judged + `,"applicability":"action","subject":"unspecified","commandTriggers":["a","b","c","d","e"]}`, ApplicabilityAction, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := b.Normalize([]byte(tc.answer))
			if err != nil {
				t.Fatal(err)
			}
			var r RuleCompileResult
			if err := json.Unmarshal(got, &r); err != nil {
				t.Fatal(err)
			}
			if r.Applicability != tc.class || strings.Join(r.CommandTriggers, ",") != strings.Join(tc.triggers, ",") {
				t.Fatalf("got %q %q, want %q %q", r.Applicability, r.CommandTriggers, tc.class, tc.triggers)
			}
		})
	}
	// The schema is strict: an answer without the class is invalid.
	if _, err := b.Normalize([]byte(`{` + judged + `}`)); err == nil {
		t.Fatal("an answer without applicability passed the schema")
	}
	// An answer that is not validated against the schema still gets a class.
	if class, triggers := compileApplicability("", []string{"git push"}); class != ApplicabilityUnclear || triggers != nil {
		t.Fatalf("missing class: %q %q", class, triggers)
	}
}

func TestCompileSubjectIsLimitedToWorkflow(t *testing.T) {
	op, err := Prepare(OpExtract, ExtractPayload{Schema: RuleCompileSchema, Revision: 1, Prompts: []string{"Check color contrast when styling screens"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, class := range []string{"workflow", "action", "unclear"} {
		raw, err := op.Normalize([]byte(`{"cannotExpress":true,"nodes":[],"explanation":"Check the result.","examples":[],"applicability":"` + class + `","subject":"ui","commandTriggers":[]}`))
		if err != nil {
			t.Fatal(err)
		}
		var out RuleCompileResult
		if err := json.Unmarshal(raw, &out); err != nil || (out.Subject == "ui") != (class == "workflow") {
			t.Fatalf("class %s, result %s, error %v", class, raw, err)
		}
	}
}
