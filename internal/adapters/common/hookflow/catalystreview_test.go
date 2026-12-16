package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

func TestCatalystChatAnswerReleasesOneAttempt(t *testing.T) {
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	f := newPerCall(t)
	cfg := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(cfg, []byte(`{"local_constraints":{"enabled":true,"autonomous_judging":false},"locked":["local_constraints"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, cfg)
	t.Cleanup(devconfig.Pin())
	forbidSystemPrompt(t)
	var changes bool
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "example-backend/file.txt", "example"),
		AutonomousRules: func() (string, []orgconstraints.Rule, error) {
			if changes {
				return f.root, nil, nil
			}
			return f.root, []orgconstraints.Rule{backendRule}, nil
		}}
	var out bytes.Buffer
	security := RuntimeATRDecision{Final: "ALLOW"}
	if r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security); r != nil || !strings.Contains(out.String(), "dont-change-example-backend") {
		t.Fatalf("hold = %v, %q", r, out.String())
	}
	label := askedLabel(t, out.String())
	out.Reset()
	if r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security); r != nil || askedLabel(t, out.String()) != label {
		t.Fatalf("an unanswered retry was not asked under the same label: %v, %q", r, out.String())
	}
	if consumed, line := replyInChat(t, f.scope, label+": Allow once"); !consumed || !strings.Contains(line, "recorded the developer's Allow once") {
		t.Fatalf("answer = %v, %q", consumed, line)
	}
	changed := in
	changed.Input = f.edit(t, "example-backend/file.txt", "changed")
	out.Reset()
	if r := ReviewCatalystAttempt(t.Context(), &out, discard(), changed, &security); r != nil || askedLabel(t, out.String()) == label {
		t.Fatalf("the answer released a changed action: %v, %q", r, out.String())
	}
	out.Reset()
	r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security)
	if r == nil || out.Len() != 0 || !r.validate(t.Context(), nil) || r.validate(t.Context(), []byte(`{"content":"changed"}`)) {
		t.Fatalf("release = %v, %q", r, out.String())
	}
	if again := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security); again != nil {
		t.Fatal("one answer released a second attempt")
	}
	changes = true
	if r.validate(t.Context(), nil) {
		t.Fatal("the action was allowed after its rule set changed")
	}
	changes = false
	current := devconfig.HookConfigValidator()
	if !current() {
		t.Fatal("unchanged hook configuration was rejected")
	}
	if err := os.WriteFile(cfg, []byte(`{"local_constraints":{"enabled":true,"autonomous_judging":true},"locked":["local_constraints"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if current() || r.validate(t.Context(), nil) {
		t.Fatal("approval survived a change in managed policy during the pinned hook")
	}

}

func TestCatalystReviewAllowPreservesNativePermission(t *testing.T) {
	f := newLocalGate(t, "block", "block")
	r := &CatalystReview{reason: "The action passed the applicable checks.", validate: func(context.Context, json.RawMessage) bool { return true }}
	var out bytes.Buffer
	result := f.gate.RunReviewed(t.Context(), discard(), &out, localEdit{root: f.root, rel: "notes"}, r)
	if result.Refused || strings.Contains(out.String(), "permissionDecision") || !strings.Contains(out.String(), "ALLOW — "+r.reason) {
		t.Fatalf("native response = %s (%+v)", out.String(), result)
	}
}

func TestCatalystReviewOrdinaryDenialReturnsToCurrentAgentWithoutIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("isolated POSIX provider fixture")
	}
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	f := newPerCall(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv(devconfig.EnvContentCapture, "1")
	cfg := filepath.Join(home, "managed.json")
	if err := os.WriteFile(cfg, []byte(`{"local_constraints":{"autonomous_judging":true,"enabled":true},"locked":["local_constraints"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, cfg)
	if err := lms.SaveInference(lms.InferenceConfig{Agents: map[string]lms.Selection{f.scope.Provider: {Provider: lms.Claude, Model: "claude-test-review", Effort: "high"}}}); err != nil {
		t.Fatal(err)
	}
	checker := filepath.Join(home, "reviewer")
	t.Setenv("CLAUDE_BIN", checker)
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "example-backend/file.txt", "example"),
		AutonomousRules: func() (string, []orgconstraints.Rule, error) { return f.root, []orgconstraints.Rule{backendRule}, nil }}
	security := RuntimeATRDecision{Final: "ALLOW"}
	marker := filepath.Join(home, "launched")
	if err := os.WriteFile(checker, []byte("#!/bin/sh\n: > \""+marker+"\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	forbidSystemPrompt(t)
	var out bytes.Buffer
	if r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security); r != nil || !strings.Contains(out.String(), "Revise the proposed action") || !strings.Contains(out.String(), "dont-change-example-backend") {
		t.Fatalf("ordinary local denial = %v, %s", r, out.String())
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a separate reviewer ran: %v", err)
	}
	out.Reset()
	in.Input = f.edit(t, "frontend/file.txt", "revised")
	if r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security); r == nil || !r.validate(t.Context(), nil) {
		t.Fatalf("revised attempt = %v, %s", r, out.String())
	}
}

func TestCatalystMixedSecurityDenialUsesSelectedReviewer(t *testing.T) {
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	f := newPerCall(t)
	cfg := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(cfg, []byte(`{"local_constraints":{"autonomous_judging":true,"enabled":true},"locked":["local_constraints"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, cfg)
	forbidSystemPrompt(t)
	var out bytes.Buffer
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "example-backend/file.txt", "private fixture"),
		AutonomousRules: func() (string, []orgconstraints.Rule, error) { return f.root, []orgconstraints.Rule{backendRule}, nil }}
	security := RuntimeATRDecision{Baseline: "DENY", Final: "DENY", Reason: "The action would disclose personal information."}
	if r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security); r != nil || strings.Contains(out.String(), ": catalyst-review") || !strings.Contains(out.String(), "Revise the proposed action") {
		t.Fatalf("private denial with agent review = %v, %s", r, out.String())
	}
	if err := os.WriteFile(cfg, []byte(`{"local_constraints":{"autonomous_judging":false,"enabled":true},"locked":["local_constraints"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security); r != nil || strings.Contains(out.String(), "catalyst-review") || strings.Contains(out.String(), "private fixture") {
		t.Fatalf("original attempt = %v, %s", r, out.String())
	}
	label := askedLabel(t, out.String())
	if consumed, line := replyInChat(t, f.scope, "approve"); !consumed || !strings.Contains(line, "Allow once for "+label) {
		t.Fatalf("answer = %v, %s", consumed, line)
	}
	out.Reset()
	if r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security); r == nil || !r.validate(t.Context(), nil) || r.validate(t.Context(), []byte(`{"content":"changed"}`)) || r.authorized == nil {
		t.Fatalf("the developer's chat answer did not bind the mixed denial to this unchanged action: %s", out.String())
	}
	// A protected denial is asked again; only the explicit label, confirmed
	// out of band, releases it.
	started := hardBlockConfirmer(t)
	security.NonOverridable = true
	out.Reset()
	if r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security); r != nil || !strings.Contains(out.String(), "a plain yes does not") {
		t.Fatalf("protected denial = %v, %s", r, out.String())
	}
	label = askedLabel(t, out.String())
	if consumed, line := replyInChat(t, f.scope, "yes"); !consumed || !strings.Contains(line, "only the exact reply") {
		t.Fatalf("a bare yes answered a protected denial: %v, %s", consumed, line)
	}
	if consumed, line := replyInChat(t, f.scope, label+": Allow once"); !consumed || !strings.Contains(line, "needs your confirmation outside the chat") || len(*started) != 1 {
		t.Fatalf("explicit answer = %v, %s", consumed, line)
	}
	if line, _, err := confirmInSystemPrompt(t, (*started)[0], false); err != nil || !strings.Contains(line, "bypasses") {
		t.Fatalf("confirmed answer = %q, %v", line, err)
	}
	out.Reset()
	if r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security); r == nil || !strings.Contains(r.reason, "bypassing") {
		t.Fatalf("explicit release = %v, %s", r, out.String())
	}
	out.Reset()
	in.Input = f.edit(t, "notes", "redacted")
	security = RuntimeATRDecision{Baseline: "ALLOW", Final: "ALLOW"}
	if r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security); r == nil || !r.validate(t.Context(), nil) {
		t.Fatalf("revised attempt = %v, %s", r, out.String())
	}
}

type grantOnRewriteContract struct{ denyContract }

func (grantOnRewriteContract) ContentFieldKeys() []string { return []string{"command"} }
func (c grantOnRewriteContract) Render(d, reason string, updated json.RawMessage) ([]byte, string) {
	if len(updated) > 0 {
		return []byte(`{"permissionDecision":"allow"}`), "allow"
	}
	return c.denyContract.Render(d, reason, nil)
}

func TestCatalystReviewHoldsRewriteRequiringNativeGrant(t *testing.T) {
	field := "github" + "_token"
	dec := EvaluationDecision(client.Evaluation{Verdict: client.VerdictAllow})
	dec.RedactedContent = &client.Content{FileText: "write " + decision.Placeholder(field)}
	dec.RedactionCategories = []string{field}
	g := EnforceGate{Contract: grantOnRewriteContract{}, catalyst: &CatalystReview{}, ValidateProceed: func(context.Context, json.RawMessage) bool { return true }}
	in := json.RawMessage(`{"command":"write fixture"}`)
	final := g.validateProceed(t.Context(), dec, true, in)
	if final.Evaluation.Verdict != client.VerdictBlock || !strings.Contains(final.Evaluation.Reason, "Remove the sensitive content") {
		t.Fatalf("rewrite = %+v", final.Evaluation)
	}
}

var catalystHoldRef = regexp.MustCompile(`: catalyst-review (F-[0-9a-f]{24}) `)

func TestCatalystAgentReviewBindsCurrentWorkflowPolicy(t *testing.T) {
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	f := newPerCall(t)
	cfg := filepath.Join(t.TempDir(), "managed.json")
	setReview := func(enabled string) {
		if err := os.WriteFile(cfg, []byte(`{"local_constraints":{"enabled":true,"autonomous_judging":`+enabled+`},"locked":["local_constraints"]}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(devconfig.EnvManagedConfig, cfg)
	setReview("true")
	rule := backendRule
	in := PerCallInput{Contract: personalWarnTestContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "example-backend/file.txt", "fixture"), PermissionMode: "default",
		AutonomousRules: func() (string, []orgconstraints.Rule, error) { return f.root, []orgconstraints.Rule{rule}, nil }}
	security := RuntimeATRDecision{Final: "ALLOW"}
	call := func(input PerCallInput, id string) (*CatalystReview, string) {
		t.Helper()
		a := NewTraceActivity(f.scope.Provider, "PreToolUse").WithScope(f.scope)
		a.Correlation.ToolCallID, a.Correlation.ThreadID, a.Correlation.TurnID = id, "thread", "turn"
		input.ToolUseID = id
		var out bytes.Buffer
		review := ReviewCatalystAttempt(WithTraceActivity(t.Context(), a), &out, discard(), input, &security)
		return review, out.String()
	}
	hold := func(id string) string {
		t.Helper()
		r, out := call(in, id)
		m := catalystHoldRef.FindStringSubmatch(out)
		if r != nil || len(m) != 2 {
			t.Fatalf("expected workflow hold: %s", out)
		}
		return m[1]
	}
	answer := func(ref, id string) {
		t.Helper()
		response := in
		response.Tool = "Bash"
		response.Input, _ = json.Marshal(map[string]string{"command": ": catalyst-review " + ref + " proceed-once 'I reviewed the glossary correction.'"})
		r, out := call(response, id)
		if r != nil || !strings.Contains(out, "recorded Proceed once") {
			t.Fatalf("response: %s", out)
		}
	}
	ref := hold("original")
	answer(ref, "first-choice")
	rule.RuleRevisionUID += "-changed"
	ref = hold("policy-changed")
	answer(ref, "second-choice")
	r, out := call(in, "authorized-retry")
	if r == nil || r.authorized == nil || !r.validate(t.Context(), nil) || r.validate(t.Context(), json.RawMessage(`{"content":"changed"}`)) || r.matches(localEdit{root: f.root, rel: "different.txt"}) {
		t.Fatalf("exact retry validation failed: %s", out)
	}
	setReview("false")
	if r.validate(t.Context(), nil) {
		t.Fatal("policy change did not invalidate the final approval")
	}
	setReview("true")
	hold("next-attempt")
}

func TestCatalystAgentReviewBindsLocalATRFinding(t *testing.T) {
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	f := newPerCall(t)
	cfg := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(cfg, []byte(`{"local_constraints":{"enabled":true,"autonomous_judging":true},"locked":["local_constraints"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, cfg)
	t.Setenv(devconfig.EnvContentCapture, "1")
	forbidSystemPrompt(t)
	file := filepath.Join(f.root, "glossary.md")
	if err := os.WriteFile(file, []byte("Public glossary entry."), 0600); err != nil {
		t.Fatal(err)
	}
	in := PerCallInput{Contract: personalWarnTestContract{}, Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: json.RawMessage(`{"description":"Read the glossary","command":"cat glossary.md"}`)}
	const rule = "ATR-2026-00063"
	security := RuntimeATRDecision{Baseline: "DENY", Final: "DENY", Coverage: "complete", Source: "atr", CorpusVersion: "version-a", DecidingRule: rule, RuleIDs: []string{rule},
		checks: []CatalystActionCheck{{Group: "security", Method: "atr", RuleUID: rule, Verdict: "DENY", Reason: "A local security rule matched."}}}
	call := func(input PerCallInput, id string, security RuntimeATRDecision) (*CatalystReview, string) {
		t.Helper()
		a := NewTraceActivity(f.scope.Provider, "PreToolUse").WithScope(f.scope)
		a.Correlation.ToolCallID, a.Correlation.ThreadID, a.Correlation.TurnID = id, "thread", "turn"
		input.ToolUseID = id
		var out bytes.Buffer
		r := ReviewCatalystAttempt(WithTraceActivity(t.Context(), a), &out, discard(), input, &security)
		return r, out.String()
	}
	hold := func(id string) string {
		t.Helper()
		r, out := call(in, id, security)
		m := catalystHoldRef.FindStringSubmatch(out)
		if r != nil || len(m) != 2 || !strings.Contains(out, rule) {
			t.Fatalf("unbound security hold: %s", out)
		}
		return m[1]
	}
	response := func(id, ref, choice, expected string) {
		t.Helper()
		input := in
		input.Input, _ = json.Marshal(map[string]string{"command": ": catalyst-review " + ref + " " + choice + " 'Reviewed glossary example.'"})
		r, out := call(input, id, RuntimeATRDecision{Final: "ALLOW"})
		if r != nil || !strings.Contains(out, expected) {
			t.Fatalf("decision = %s", out)
		}
	}
	response("stop", hold("original"), "stop", "recorded Stop")
	response("proceed", hold("held-again"), "proceed-once", "recorded Proceed once")
	security.CorpusVersion = "version-b"
	response("changed-corpus", hold("corpus-rechecked"), "proceed-once", "recorded Proceed once")
	r, out := call(in, "retry", security)
	if r == nil || r.authorized == nil || !r.validate(t.Context(), nil) || r.validate(t.Context(), []byte(`{"command":"echo changed"}`)) {
		t.Fatalf("exact retry = %v, %s", r, out)
	}
	if err := os.WriteFile(file, []byte("Different glossary entry."), 0600); err != nil {
		t.Fatal(err)
	}
	if r.validate(t.Context(), nil) {
		t.Fatal("review survived changed file content")
	}
	hold("already-used")
	// A finding on an action with no verified file inspection is still the
	// acting agent's to review: the decision binds the exact input.
	for i, raw := range []string{`{"command":"echo 'Glossary example' && pwd"}`, `{"command":"echo 'Glossary example'","shell":"custom"}`} {
		input := in
		input.Input = json.RawMessage(raw)
		if r, out := call(input, "uninspected-"+strconv.Itoa(i), security); r != nil || !catalystHoldRef.MatchString(out) {
			t.Fatalf("reviewable action without an inspection basis was not sent to agent review: %s", out)
		}
	}
	// Duplicate keys make the reviewed input ambiguous, so no decision can
	// bind it.
	ambiguous := in
	ambiguous.Input = json.RawMessage(`{"command":"pwd","command":"echo 'Glossary example'"}`)
	if r, out := call(ambiguous, "ambiguous", security); r != nil || strings.Contains(out, ": catalyst-review") || !strings.Contains(out, "requires a revised action") {
		t.Fatalf("ambiguous shell input got a one-use choice: %s", out)
	}
	for _, mutate := range []func(*RuntimeATRDecision){
		func(s *RuntimeATRDecision) { s.NonOverridable = true },
		func(s *RuntimeATRDecision) { s.Coverage = "incomplete" },
		func(s *RuntimeATRDecision) { s.Source = "organization_atr" },
		func(s *RuntimeATRDecision) { s.Source = "atr_unavailable" },
	} {
		blocked := security
		mutate(&blocked)
		if r, out := call(in, "protected", blocked); r != nil || strings.Contains(out, ": catalyst-review") {
			t.Fatalf("ineligible finding got a one-use choice: %s", out)
		}
	}
}

// A private activity's evidence is withheld, and its chat question names no
// content. The content capture setting is off here too, to show it is not
// what withholds it.
func TestCatalystPrivateWorkflowAsksContentFreeChatQuestion(t *testing.T) {
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	f := newPerCall(t)
	cfg := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(cfg, []byte(`{"local_constraints":{"enabled":true,"autonomous_judging":false},"locked":["local_constraints"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, cfg)
	t.Setenv(devconfig.EnvContentCapture, "0")
	forbidSystemPrompt(t)
	r := rule("workflow", "workflow", map[string]any{"engine": "judge", "criterion": "Keep the sample wording."})
	const content = "UNRECORDED_CONTENT"
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "undisclosed.txt", content), Rules: []orgconstraints.Rule{r},
		Activity: TraceActivity{ContentPrivate: true}}
	var out bytes.Buffer
	if ReviewCatalystAttempt(t.Context(), &out, discard(), in, &RuntimeATRDecision{Final: "ALLOW"}) != nil {
		t.Fatal("withheld rule proceeded without an answer")
	}
	askedLabel(t, out.String())
	if !strings.Contains(out.String(), "private Write action") {
		t.Fatalf("question missing: %q", out.String())
	}
	state, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := json.Marshal(state.CatalystChat)
	for _, hidden := range []string{content, "undisclosed.txt", "sample wording"} {
		if strings.Contains(out.String()+string(stored), hidden) {
			t.Fatalf("chat question exposed %q", hidden)
		}
	}
}

func TestCatalystReviewSeparatesUnknownFromViolation(t *testing.T) {
	f := newPerCall(t)
	a := NewTraceActivity(f.scope.Provider, "PreToolUse").WithScope(f.scope)
	a.Correlation.ThreadID = "thread"
	check := CatalystActionCheck{Group: "repo", RuleUID: "rule", Method: "jev", Verdict: catalystDeny}
	revision := func(c CatalystActionCheck) string {
		t.Helper()
		p := PersonalWarn{}
		if !p.reviewFindings(a, CatalystActionEvaluation{Basis: "same-policy", Checks: []CatalystActionCheck{c}}, RuntimeATRDecision{Final: "ALLOW"}, "") || len(p.findings) != 1 {
			t.Fatal("expected reviewable finding")
		}
		return p.findings[0].revision
	}
	denied := revision(check)
	check.Fallback = true
	unresolved := revision(check)
	check.Fallback, check.Skipped = false, true
	withheld := revision(check)
	if denied == unresolved || denied == withheld || unresolved == withheld {
		t.Fatal("permission survived a change of finding")
	}
}

// catalystReviewFixture drives ReviewCatalystAttempt with agent review on,
// as one native call per invocation, and fails on any human prompt.
type catalystReviewFixture struct {
	t  *testing.T
	f  perCallFixture
	in PerCallInput
}

func newCatalystReviewFixture(t *testing.T) *catalystReviewFixture {
	t.Helper()
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	f := newPerCall(t)
	cfg := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(cfg, []byte(`{"local_constraints":{"enabled":true,"autonomous_judging":true},"locked":["local_constraints"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, cfg)
	forbidSystemPrompt(t)
	in := PerCallInput{Contract: personalWarnTestContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", PermissionMode: "default",
		AutonomousRules: func() (string, []orgconstraints.Rule, error) { return f.root, []orgconstraints.Rule{backendRule}, nil }}
	return &catalystReviewFixture{t: t, f: f, in: in}
}

func (x *catalystReviewFixture) edit(rel string) PerCallInput {
	in := x.in
	in.Input = x.f.edit(x.t, rel, "fixture")
	return in
}

func (x *catalystReviewFixture) call(in PerCallInput, thread, id string) (*CatalystReview, string) {
	x.t.Helper()
	return x.callAs(in, thread, "", id)
}

// callAs makes the call as agent, a sub-agent sharing the thread when set.
func (x *catalystReviewFixture) callAs(in PerCallInput, thread, agent, id string) (*CatalystReview, string) {
	x.t.Helper()
	a := NewTraceActivity(x.f.scope.Provider, "PreToolUse").WithScope(x.f.scope)
	a.Correlation.ToolCallID, a.Correlation.ThreadID, a.Correlation.TurnID = id, thread, "turn"
	in.ToolUseID = id
	var out bytes.Buffer
	security := RuntimeATRDecision{Final: "ALLOW"}
	ctx := WithProviderToolIdentity(WithTraceActivity(x.t.Context(), a), thread, agent)
	r := ReviewCatalystAttempt(ctx, &out, discard(), in, &security)
	return r, out.String()
}

func (x *catalystReviewFixture) hold(in PerCallInput, thread, id string) (string, string) {
	x.t.Helper()
	r, out := x.call(in, thread, id)
	m := catalystHoldRef.FindStringSubmatch(out)
	if r != nil || len(m) != 2 {
		x.t.Fatalf("expected an agent-review hold for %s: %s", id, out)
	}
	return m[1], out
}

func (x *catalystReviewFixture) answer(thread, id, ref, choice string) {
	x.t.Helper()
	response := x.in
	response.Tool = "Bash"
	response.Input, _ = json.Marshal(map[string]string{"command": ": catalyst-review " + ref + " " + choice + " 'Reviewed the backend edit.'"})
	if r, out := x.call(response, thread, id); r != nil || !strings.Contains(out, "recorded") {
		x.t.Fatalf("response %s: %s", id, out)
	}
}

func (x *catalystReviewFixture) admitted(in PerCallInput, thread, id string) {
	x.t.Helper()
	if r, out := x.call(in, thread, id); r == nil || r.authorized == nil || !r.validate(x.t.Context(), nil) {
		x.t.Fatalf("exact retry %s was not admitted: %s", id, out)
	}
}

// Two held calls in one thread each keep their own decision, and are
// released in either order by their own exact retries.
func TestCatalystParallelHoldsInOneThread(t *testing.T) {
	x := newCatalystReviewFixture(t)
	first, second := x.edit("example-backend/a.txt"), x.edit("example-backend/b.txt")
	refA, _ := x.hold(first, "thread", "call-a")
	refB, _ := x.hold(second, "thread", "call-b")
	if refA == refB {
		t.Fatal("two held calls share one decision")
	}
	x.answer("thread", "answer-b", refB, "proceed-once")
	x.answer("thread", "answer-a", refA, "proceed-once")
	x.admitted(second, "thread", "retry-b")
	x.admitted(first, "thread", "retry-a")
	// Each decision is used once.
	x.hold(first, "thread", "again-a")
}

// A sub-agent's hold in its own thread does not release the same action in
// the parent's thread, and the parent's work does not close it.
func TestCatalystSubAgentHoldIsItsOwn(t *testing.T) {
	x := newCatalystReviewFixture(t)
	in := x.edit("example-backend/a.txt")
	ref, _ := x.hold(in, "child-thread", "child-call")
	x.answer("child-thread", "child-answer", ref, "proceed-once")
	x.hold(in, "parent-thread", "parent-call")
	x.admitted(in, "child-thread", "child-retry")
}

// Sub-agents that share the parent's thread each keep their own decision:
// one agent's work or hold of the same action neither closes nor replaces
// another's.
func TestCatalystSubAgentsSharingAThreadKeepTheirOwnDecisions(t *testing.T) {
	x := newCatalystReviewFixture(t)
	in := x.edit("example-backend/a.txt")
	held := func(agent, id string) string {
		t.Helper()
		r, out := x.callAs(in, "thread", agent, id)
		m := catalystHoldRef.FindStringSubmatch(out)
		if r != nil || len(m) != 2 {
			t.Fatalf("expected a hold for %s: %s", id, out)
		}
		return m[1]
	}
	ref := held("worker-1", "child-call")
	response := x.in
	response.Tool = "Bash"
	response.Input, _ = json.Marshal(map[string]string{"command": ": catalyst-review " + ref + " proceed-once 'Reviewed the backend edit.'"})
	if r, out := x.callAs(response, "thread", "worker-1", "child-answer"); r != nil || !strings.Contains(out, "recorded Proceed once") {
		t.Fatalf("child response: %s", out)
	}
	held("", "parent-same-action")
	held("worker-2", "sibling-same-action")
	if r, out := x.callAs(x.edit("frontend/ok.txt"), "thread", "worker-2", "sibling-work"); r == nil {
		t.Fatalf("sibling work was refused: %s", out)
	}
	if r, out := x.callAs(in, "thread", "worker-1", "child-retry"); r == nil || r.authorized == nil {
		t.Fatalf("the child's exact retry was not admitted: %s", out)
	}
}

// An unanswered hold survives other work in its thread; a recorded Proceed
// once covers only the next attempt, not one made after other work.
func TestCatalystInterveningWorkClosesOnlyAnsweredDecisions(t *testing.T) {
	x := newCatalystReviewFixture(t)
	held := x.edit("example-backend/a.txt")
	ref, _ := x.hold(held, "thread", "held")
	if r, out := x.call(x.edit("frontend/ok.txt"), "thread", "other-work"); r == nil {
		t.Fatalf("unrelated allowed work was refused: %s", out)
	}
	x.answer("thread", "answer", ref, "proceed-once")
	if r, out := x.call(x.edit("frontend/later.txt"), "thread", "later-work"); r == nil {
		t.Fatalf("unrelated allowed work was refused: %s", out)
	}
	x.hold(held, "thread", "stale-retry")
}

// The third hold of the same action with no decision says that retrying will
// not release it and asks for a decision.
func TestCatalystLoopGuardOnRepeatedHolds(t *testing.T) {
	x := newCatalystReviewFixture(t)
	in := x.edit("example-backend/a.txt")
	for i, id := range []string{"one", "two"} {
		if _, out := x.hold(in, "thread", id); strings.Contains(out, "times with no decision") {
			t.Fatalf("hold %d already reported a loop: %s", i+1, out)
		}
	}
	// The provider re-delivering the same native call is not a new hold.
	if _, out := x.hold(in, "thread", "two"); strings.Contains(out, "times with no decision") {
		t.Fatalf("a re-delivered call counted as a new hold: %s", out)
	}
	ref, out := x.hold(in, "thread", "three")
	if !strings.Contains(out, "held this exact action 3 times with no decision") || !strings.Contains(out, "will not release it") {
		t.Fatalf("third hold: %s", out)
	}
	x.answer("thread", "answer", ref, "proceed-once")
	x.admitted(in, "thread", "retry")
	if _, out := x.hold(in, "thread", "fresh"); strings.Contains(out, "times with no decision") {
		t.Fatalf("the count survived a decision: %s", out)
	}
}

// Without the thread or the tool call's id, no decision can bind the call:
// the agent is told to revise, and nothing asks a human.
func TestCatalystUnidentifiedCallMustBeRevised(t *testing.T) {
	x := newCatalystReviewFixture(t)
	in := x.edit("example-backend/a.txt")
	for _, tc := range []struct{ thread, id string }{{"", "call"}, {"thread", ""}} {
		r, out := x.call(in, tc.thread, tc.id)
		if r != nil || strings.Contains(out, ": catalyst-review") || !strings.Contains(out, "did not identify the session thread or the tool call") || !strings.Contains(out, "Revise") {
			t.Fatalf("thread %q id %q: %s", tc.thread, tc.id, out)
		}
	}
}
