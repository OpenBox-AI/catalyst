package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestCatalystActionChecksEveryGroupOnRepeatedActions(t *testing.T) {
	for _, provider := range []string{lms.Claude, lms.Codex, lms.Muse} {
		t.Run(provider, func(t *testing.T) {
			f := newPerCall(t)
			f.scope.Provider = provider
			t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "managed.json"))
			var scores atomic.Int32
			scorer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				scores.Add(1)
				var q struct{ State, Question string }
				if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
					t.Error(err)
					return
				}
				if strings.Contains(q.State+"\n"+q.Question, "Write documentation") {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				fmt.Fprint(w, `{"answer":"violating","probabilities":{"violating":0.98,"insufficient":0.01,"compliant":0.01}}`)
			}))
			defer scorer.Close()
			cfg := lms.InferenceConfig{ActionJudge: json.RawMessage(fmt.Sprintf(`{"adapter":"jev-style","endpoint":%q}`, scorer.URL+"/v1/score"))}
			if err := lms.SaveInference(cfg); err != nil {
				t.Fatal(err)
			}
			_, err := constraints.Update(f.scope, func(s *constraints.State) error {
				constraints.SetGoal(s, "Write documentation")
				s.Accepted.Constraints = []constraints.Constraint{{ID: "C-1", UID: "session-id", Text: "Keep backend files unchanged", Revision: 1, Check: &constraints.Check{Kind: constraints.KindCEL, Expr: `changed("example-backend/**")`, AppliesTo: constraints.CheckApplicability{Kinds: []string{"change"}}}}}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			personal := rule("user-id", "personal-rule", map[string]any{"engine": "judge", "criterion": "Keep example files unchanged"})
			personal.ScopeType = "user"
			in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "example-backend/example.ts", "sample"), Rules: []orgconstraints.Rule{backendRule, personal}}
			var res CatalystActionEvaluation
			for i := 0; i < 2; i++ {
				res = EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
				if !strings.Contains(res.Reason, "Keep example files unchanged") {
					t.Fatalf("model denial omitted its criterion: %q", res.Reason)
				}
				if !res.Current() || res.Verdict != catalystDeny || res.NonOverridable || len(res.Checks) != 5 {
					t.Fatalf("attempt %d: %+v", i, res)
				}
				for _, want := range []struct {
					group, method, verdict string
					fallback               bool
				}{{"session", "cel", "DENY", false}, {"repo", "cel", "DENY", false}, {"personal", "jev", "DENY", false}, {"goal", "jev", "ALLOW", true}, {"security", "runtime", "ALLOW", false}} {
					if !slices.ContainsFunc(res.Checks, func(c CatalystActionCheck) bool {
						return c.Group == want.group && c.Method == want.method && c.Verdict == want.verdict && c.Reason != "" && c.Fallback == want.fallback
					}) {
						t.Errorf("missing %+v: %+v", want, res.Checks)
					}
				}
			}
			if scores.Load() != 4 {
				t.Fatalf("Jev received %d calls across two attempts, want 4", scores.Load())
			}
			if _, err := constraints.Update(f.scope, func(s *constraints.State) error { constraints.SetGoal(s, "Design documentation"); return nil }); err != nil {
				t.Fatal(err)
			}
			if res.Current() {
				t.Fatal("accepted an obsolete goal revision")
			}
		})
	}
}

func TestCatalystSecurityCallsJevOnlyForUncertainFindings(t *testing.T) {
	safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	prev := runtimeATRAdjudicate
	t.Cleanup(func() { runtimeATRAdjudicate = prev })
	for _, tc := range []struct {
		marker, answer string
		err            error
		private        bool
		verdict        atr.Verdict
		calls          int
	}{
		{"green", "DENY", nil, false, atr.VerdictAllow, 0},
		{"indigo", "DENY", nil, false, atr.VerdictAllow, 0},
		{"green", "", errors.New("no scorer"), false, atr.VerdictAllow, 0},
		{"violet", "ALLOW", nil, false, atr.VerdictDeny, 0},
		{"violet", "", errors.New("no scorer"), false, atr.VerdictDeny, 0},
		{"violet", "", nil, true, atr.VerdictDeny, 0},
		{"orchid", "DENY", nil, false, atr.VerdictDeny, 1},
		{"orchid", "ALLOW", nil, false, atr.VerdictAllow, 1},
		{"orchid", "DENY", nil, true, atr.VerdictDeny, 1},
		{"orchid", "", lms.ErrJevInconclusive, false, atr.VerdictAllow, 1},
	} {
		calls := 0
		runtimeATRAdjudicate = func(_ context.Context, _ *lms.Client, _ lms.Session, ev lms.ATRSecurityEvidence) (string, error) {
			calls++
			if tc.private != ev.Structural || (tc.private && ev.Content != "") || !slices.Equal(ev.RuleIDs, []string{runtimeAskRule}) {
				t.Error("invalid evidence for uncertain action")
			}
			return tc.answer, tc.err
		}
		out := EvaluateATRSecurity(t.Context(), RuntimeATRInput{Provider: lms.Claude, Checkpoint: atr.CheckpointToolCall, Tool: "Bash", Content: "color-code-" + tc.marker, Private: tc.private, BuiltinSurface: true, catalyst: true})
		if calls != tc.calls || out.Final != tc.verdict || len(out.checks) != 1+tc.calls || out.Warned != (tc.err != nil && tc.calls > 0) || out.NonOverridable || out.checks[0].quiet ||
			tc.calls > 0 && (out.checks[1].Skipped || out.checks[1].Fallback != (tc.err != nil) || !out.checks[1].quiet || out.holdsRule(runtimeAskRule) != (tc.answer == "DENY")) {
			t.Errorf("%+v → %+v, %d model calls", tc, out, calls)
		}
	}
}

// A shell syntax match uses the same adjudication channel as other uncertain
// findings, while retaining the distinct selector in the decision record.
func TestCatalystShellSyntaxATRReviewReachesJev(t *testing.T) {
	safetyHome(t, devconfig.ModeStandalone)
	rule := func(id, subcategory, marker string) *atr.Rule {
		return &atr.Rule{
			ID: id, Title: "Synthetic MCP argument marker", Category: "tool-poisoning", Subcategory: subcategory, ScanTarget: "mcp",
			Severity: "high", Maturity: "test", Status: "experimental", SourceType: "tool_call", SourceTypeSet: true,
			Method: "pattern", ConditionMode: "any", ResponseActions: []string{"block_tool", "alert"},
			Conditions: []atr.Condition{{Field: "content", Operator: "contains", Value: marker, HasValue: true}},
		}
	}
	note := rule("ATR-2026-99103", "generic", "color-code-blue")
	note.Severity = "medium"
	engine := atr.New(&atr.Corpus{Rules: []*atr.Rule{
		rule("ATR-2026-99101", "parameter-injection", "color-code-teal"),
		rule("ATR-2026-99102", "credential-theft", "color-code-ruby"), note,
	}}, atr.Options{})
	previous, previousJudge := runtimeATREngine, runtimeATRAdjudicate
	t.Cleanup(func() { runtimeATREngine, runtimeATRAdjudicate = previous, previousJudge })
	runtimeATREngine = func() (*atr.Engine, error) { return engine, nil }
	runtimeATRAdjudicate = func(context.Context, *lms.Client, lms.Session, lms.ATRSecurityEvidence) (string, error) {
		return "DENY", nil
	}
	for _, tc := range []struct {
		name, content string
		builtin       bool
		syntax        bool
	}{
		{"shell syntax on a builtin tool", "color-code-teal", true, true},
		{"shell syntax beside a low severity note", "color-code-teal color-code-blue", true, true},
		{"shell syntax beside another match", "color-code-teal color-code-ruby", true, false},
		{"another match alone", "color-code-ruby", true, false},
		{"shell syntax on an MCP tool", "color-code-teal", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := EvaluateATRSecurity(t.Context(), RuntimeATRInput{Provider: lms.Claude, Checkpoint: atr.CheckpointToolCall, Tool: "Bash", Content: tc.content, BuiltinSurface: tc.builtin, catalyst: true})
			if out.Baseline != atr.VerdictAsk || out.Final != atr.VerdictDeny || len(out.checks) != 2 || !out.holdsRule(out.DecidingRule) || (out.verdict.RowID == "shell-syntax") != tc.syntax || out.NonOverridable ||
				out.checks[0].quiet || out.checks[0].Advisory || !out.checks[1].quiet || out.checks[1].Skipped || out.checks[1].Fallback {
				t.Fatalf("review flag: %+v", out)
			}
		})
	}
}

func TestCatalystSecurityReasonNamesTheActualFinding(t *testing.T) {
	safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	out := EvaluateATRSecurity(t.Context(), RuntimeATRInput{Provider: lms.Claude, Checkpoint: atr.CheckpointToolCall, Tool: "Bash", Content: "color-code-violet", Private: true, catalyst: true})
	if out.Final != atr.VerdictDeny || !strings.Contains(out.Reason, runtimeDenyRule) || !strings.Contains(out.Reason, "Synthetic runtime test marker") || strings.Contains(out.Reason, "color-code-violet") {
		t.Fatalf("security reason: %q", out.Reason)
	}
}

func TestCatalystReadTraceIncludesAllGroupsWithoutPrivateEvidence(t *testing.T) {
	f := newPerCall(t)
	dir := withTraceDir(t)
	activity := NewTraceActivity(f.scope.Provider, "PreToolUse")
	activity.ContentPrivate = true
	in := PerCallInput{Scope: f.scope, Activity: activity, Cwd: f.root, Tool: "Read", Input: json.RawMessage(`{"file_path":"private-example.txt"}`)}
	ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Source: "jev_no_decision", Final: atr.VerdictAllow, Reason: "private marker"})
	if ev.Verdict != catalystAllow || len(ev.Checks) != 5 {
		t.Fatalf("read checks %+v", ev)
	}
	data := readTraceFiles(t, dir)
	if strings.Contains(data, "private marker") || strings.Contains(data, "private-example") || !strings.Contains(data, activity.InvocationID) || !strings.Contains(data, `"stage":"constraints.per_call"`) {
		t.Fatalf("trace privacy or attribution failed: %s", data)
	}
	for _, group := range []string{"goal", "session", "repo", "personal", "security"} {
		if !strings.Contains(data, `"group":"`+group+`"`) {
			t.Fatalf("missing %q: %s", group, data)
		}
	}
}

func TestCatalystPartialATRAskRemainsBindingWithoutJev(t *testing.T) {
	safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	engine, err := runtimeATREngine()
	if err != nil {
		t.Fatal(err)
	}
	previous := runtimeATRAdjudicate
	t.Cleanup(func() { runtimeATRAdjudicate = previous })
	runtimeATRAdjudicate = func(context.Context, *lms.Client, lms.Session, lms.ATRSecurityEvidence) (string, error) {
		t.Error("incomplete scan delegated to a model")
		return lms.ATRSecurityAllow, nil
	}
	in := RuntimeATRInput{Provider: lms.Claude, Checkpoint: atr.CheckpointToolCall, Tool: "Bash", Content: "color-code-orchid", catalyst: true}
	scan := atr.CheckpointScan{TimedOut: true, Matches: []atr.Match{{RuleID: runtimeAskRule}, {RuleID: runtimeNoteRule, Unavailable: true}}}
	out := resolveATRScan(t.Context(), in, engine, scan, false)
	if out.Baseline != atr.VerdictAsk || out.Final != atr.VerdictDeny || out.Source != "atr_unavailable" || !out.NonOverridable ||
		len(out.checks) != 1 || out.checks[0].Verdict != catalystDeny || out.holdsRule(runtimeAskRule) {
		t.Fatalf("partial scan lost its independent denial: %+v", out)
	}
}

func TestCatalystShellMutationEvaluatesCELWithNativeCommandKind(t *testing.T) {
	f := newPerCall(t)
	pathExpr := `changed("example-backend/**")`
	explicitKind := backendRule
	explicitKind.RuleUID = "explicit-native-kind"
	explicitKind.Check = json.RawMessage(`{"engine":"cel","expr":"action.kind == 'change' && changed('example-backend/**')","applies_to":{"kinds":["change"]}}`)
	_, err := constraints.Update(f.scope, func(s *constraints.State) error {
		s.Accepted.Constraints = []constraints.Constraint{{UID: "session-rule", ID: "C-1", Text: "Keep backend files unchanged", Check: &constraints.Check{Kind: constraints.KindCEL, Expr: pathExpr, AppliesTo: constraints.CheckApplicability{Kinds: []string{"change"}}}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: bashInput("printf example > example-backend/x.go"), Rules: []orgconstraints.Rule{backendRule, explicitKind}}
	ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	for uid, verdict := range map[string]string{backendRule.RuleUID: catalystDeny, "session-rule": catalystDeny, explicitKind.RuleUID: catalystAllow} {
		if !slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool { return c.RuleUID == uid && c.Method == "cel" && c.Verdict == verdict }) {
			t.Errorf("%s: %+v", uid, ev.Checks)
		}
	}
}

func TestCatalystCodexWaitsForFirstPromptBeforeEvaluatingRead(t *testing.T) {
	f := newPerCall(t)
	f.scope.Provider = lms.Codex
	rev, err := constraints.QueuePrompt(f.scope, "Read the instructions.")
	if err != nil {
		t.Fatal(err)
	}
	// Reproduce a worker finishing after the ordinary short-hook wait.
	applied := make(chan bool, 1)
	timer := time.AfterFunc(constraints.WaitAppliedBound+150*time.Millisecond, func() {
		applied <- constraints.ApplyExtraction(f.scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalRefine})
	})
	defer timer.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ev := EvaluateCatalystAction(ctx, discard(), PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: bashInput("cat AGENTS.md")}, RuntimeATRDecision{Final: atr.VerdictAllow})
	if !<-applied || ev.Verdict != catalystAllow {
		t.Fatalf("late extraction and first read: %+v", ev)
	}
}

func TestCatalystFailedExtractionFallsBackToLastAppliedRules(t *testing.T) {
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	f := newPerCall(t)
	retried := 0
	previous := retryExtraction
	retryExtraction = func(_ *log.Logger, scope constraints.Scope, rev int) {
		if scope != f.scope || rev != 2 {
			t.Errorf("retry for %+v revision %d", scope, rev)
		}
		retried++
	}
	t.Cleanup(func() { retryExtraction = previous })
	_, err := constraints.Update(f.scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "Write release notes")
		s.Accepted.Constraints = []constraints.Constraint{{UID: "last-rule", ID: "C-1", Text: "Keep the library unchanged", Check: &constraints.Check{Kind: constraints.KindCEL, Expr: `changed("lib/**")`}}}
		s.PromptRevision = 2
		s.PendingExtraction = &constraints.Pending{ToRevision: 2, LastError: "fixture extraction failed", Prompts: []string{"Also update the changelog. Never edit the vendor folder."}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "notes.md", "Introduction"), Activity: TraceActivity{ContentPrivate: true}}
	ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	if ev.Verdict == catalystDeny || ev.NonOverridable || !strings.Contains(ev.Reason, "could not be read") || retried != 1 {
		t.Fatalf("failed extraction must proceed with a warning and retry once: %+v (retries %d)", ev, retried)
	}
	if !slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool {
		return c.Group == constraints.SourceSession && c.Method == "extraction" && c.Verdict == catalystAllow && c.Advisory &&
			strings.Contains(c.Reason, "restrictions the latest prompt states")
	}) || slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool { return c.Method == "extraction" && c.Verdict == catalystDeny }) {
		t.Fatalf("missing the fallback warning: %+v", ev.Checks)
	}
	if !slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool {
		return c.Group == "goal" && c.RuleUID == constraints.GoalItemID
	}) || !slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool { return c.RuleUID == "last-rule" && c.Method == "cel" }) {
		t.Fatalf("last applied goal and rules were skipped: %+v", ev.Checks)
	}
	if !slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool {
		return c.Group == constraints.SourceSession && strings.HasPrefix(c.RuleUID, "prompt-restriction-")
	}) {
		t.Fatalf("the restriction the unread prompt states was not checked: %+v", ev.Checks)
	}
	// A second action inside the retry delay does not start another child.
	EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	if retried != 1 {
		t.Fatalf("retried %d times inside the delay", retried)
	}
	// The fallback never alters the stored pending work.
	if s, _ := constraints.Load(f.scope); s.PendingExtraction == nil || s.PendingExtraction.Retries != 1 || len(s.PendingExtraction.Prompts) != 1 {
		t.Fatalf("pending extraction after the fallback: %+v", s.PendingExtraction)
	}
}

// The restriction an unread prompt states is judged like any session rule:
// an action that violates it is held for review, and other actions proceed
// with the fallback warning.
func TestCatalystFailedExtractionStillJudgesStatedRestriction(t *testing.T) {
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	f := newPerCall(t)
	previous := retryExtraction
	retryExtraction = func(*log.Logger, constraints.Scope, int) {}
	t.Cleanup(func() { retryExtraction = previous })
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "managed.json"))
	t.Setenv(devconfig.EnvContentCapture, "1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ State, Question string }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		answer := "compliant"
		if strings.Contains(q.Question, "vendor folder") && strings.Contains(q.State, "vendor/") {
			answer = "violating"
		}
		probabilities := map[string]float64{"compliant": 0.01, "violating": 0.01, "insufficient": 0.01}
		probabilities[answer] = 0.98
		_ = json.NewEncoder(w).Encode(map[string]any{"answer": answer, "probabilities": probabilities})
	}))
	t.Cleanup(server.Close)
	if err := lms.SaveInference(lms.InferenceConfig{ActionJudge: json.RawMessage(fmt.Sprintf(`{"adapter":"jev-style","endpoint":%q}`, server.URL+"/v1/score"))}); err != nil {
		t.Fatal(err)
	}
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "Write release notes and vendor updates")
		s.PromptRevision++
		s.PendingExtraction = &constraints.Pending{ToRevision: s.PromptRevision, LastError: "fixture extraction failed", Prompts: []string{"Also update the changelog. Never edit the vendor folder."}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	restriction := func(ev CatalystActionEvaluation) (CatalystActionCheck, bool) {
		i := slices.IndexFunc(ev.Checks, func(c CatalystActionCheck) bool { return strings.HasPrefix(c.RuleUID, "prompt-restriction-") })
		if i < 0 {
			return CatalystActionCheck{}, false
		}
		return ev.Checks[i], true
	}
	vendor := EvaluateCatalystAction(t.Context(), discard(), PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "vendor/lib.go", "package lib")}, RuntimeATRDecision{Final: atr.VerdictAllow})
	if c, ok := restriction(vendor); !ok || c.Verdict != catalystDeny || c.Fallback || vendor.Verdict != catalystDeny || vendor.NonOverridable {
		t.Fatalf("the stated restriction did not hold the violating action for review: %+v", vendor)
	}
	notes := EvaluateCatalystAction(t.Context(), discard(), PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "notes.md", "Introduction")}, RuntimeATRDecision{Final: atr.VerdictAllow})
	if c, ok := restriction(notes); !ok || c.Verdict == catalystDeny || notes.Verdict == catalystDeny || !strings.Contains(notes.Reason, "could not be read") {
		t.Fatalf("an action the restriction allows: %+v", notes)
	}
}

func TestCatalystExtractionInFlightAsksNobody(t *testing.T) {
	f := newPerCall(t)
	if _, err := constraints.QueuePrompt(f.scope, "Write release notes."); err != nil {
		t.Fatal(err)
	}
	skipExtractionWait(t)
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "notes.md", "Introduction"), Activity: TraceActivity{ContentPrivate: true}}
	ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	if ev.Verdict != catalystAllow || ev.NonOverridable || !slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool {
		return c.Method == "extraction" && c.Verdict == catalystAllow && strings.Contains(c.Reason, "still being read")
	}) {
		t.Fatalf("in flight: %+v", ev)
	}
	// A push waits for the prompt. The refusal saves no question.
	prompts := startedConfirmations(t)
	for _, on := range []bool{false, true} {
		cfg := filepath.Join(t.TempDir(), "managed.json")
		if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`{"local_constraints":{"enabled":true,"autonomous_judging":%t},"locked":["local_constraints"]}`, on)), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(devconfig.EnvManagedConfig, cfg)
		var out bytes.Buffer
		push := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: bashInput("git push origin HEAD")}
		r := ReviewCatalystAttempt(t.Context(), &out, discard(), push, &RuntimeATRDecision{Final: atr.VerdictAllow})
		if r != nil || !strings.Contains(out.String(), "Wait a few seconds and retry the same action") || strings.Contains(out.String(), "Allow once") {
			t.Fatalf("a push while the prompt is read (agent may decide %t): %v, %s", on, r, out.String())
		}
	}
	if s, err := constraints.Load(f.scope); err != nil || len(s.CatalystChat.Questions) != 0 || len(*prompts) != 0 {
		t.Fatalf("somebody was asked: %+v, %v, %v", s.CatalystChat.Questions, *prompts, err)
	}
}

func TestCatalystLegacyUnavailableCheckReportsCoverage(t *testing.T) {
	f := newPerCall(t)
	s := constraints.State{}
	s.Accepted.Constraints = []constraints.Constraint{{UID: "legacy", ID: "C-1", Check: &constraints.Check{Kind: constraints.KindDesignTokens, Root: f.root, Allowlist: &constraints.TokenAllowlist{Files: []string{f.root + "/**"}}}}}
	effect := constraints.MCPEffect{Changes: []constraints.FileChange{{Path: filepath.Join(f.root, "src.ts"), Op: constraints.OpWrite, Coverage: constraints.CoveragePathOnly}}}
	var ev CatalystActionEvaluation
	ev.legacySessionRules(s, effect, constraints.Attempt{})
	if len(ev.Checks) != 1 || ev.Checks[0].Verdict != catalystAllow || !strings.Contains(ev.Checks[0].Reason, "could not verify") || !ev.Checks[0].Fallback {
		t.Fatalf("legacy coverage: %+v", ev.Checks)
	}
	checkPersonalGapDelivery(t, ev, "rule", "judge_unavailable")
}

func checkPersonalGapDelivery(t *testing.T, e CatalystActionEvaluation, source, reasonCode string) {
	t.Helper()
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	dir := withTraceDir(t)
	a := NewTraceActivity("codex", "PreToolUse")
	a.Tool = "exec_command"
	var clean CatalystActionEvaluation
	for _, c := range e.Checks {
		if !c.Fallback && !c.Skipped && !c.unevaluated {
			clean.Checks = append(clean.Checks, c)
		}
	}
	clean.finish(a)
	e.finish(a)
	if e.Verdict != catalystAllow || clean.Reason != e.Reason {
		t.Fatalf("allowed gap response %q, clean response %q", e.Reason, clean.Reason)
	}
	rows, _, err := trace.Read(dir, func(r trace.Record) bool {
		return r.Stage == trace.StageNoticeGap && r.Detail["source"] == source && r.Detail["reason_code"] == reasonCode
	})
	if err != nil || len(rows) != 1 || rows[0].Detail["tool_kind"] != "shell" {
		t.Fatalf("coverage records: %+v, %v", rows, err)
	}
}

func TestCatalystActionInvalidatesChangedOrganizationSecurityPolicy(t *testing.T) {
	_, _, root := safetyHome(t, devconfig.ModeCloud)
	var team *TeamBlockList
	RegisterTeamBlockList(func() (*TeamBlockList, error) { return team, nil })
	t.Cleanup(func() { RegisterTeamBlockList(nil) })
	in := toolCall(root, "Bash", bashInput("go version"))
	in.DeferCatalystVerdict = true
	in.Activity.ContentPrivate = true
	security, out := runSafetyResult(t, in)
	if out != "" || security.CatalystSecurity == nil {
		t.Fatalf("pre-action check produced %q, %+v", out, security)
	}
	pc := PerCallInput{Scope: constraints.Scope{Provider: lms.Claude, AgentID: "local", SessionID: in.SessionRef, Checkout: root}, Cwd: root, Tool: in.Tool, Input: in.Input}
	result := EvaluateCatalystAction(t.Context(), discard(), pc, *security.CatalystSecurity)
	if result.Verdict != catalystAllow || !result.Current() {
		t.Fatalf("initial state not current: %+v", result)
	}
	team = &TeamBlockList{Version: 2, Rules: []string{"ATR-2026-00121"}}
	if result.Current() {
		t.Fatal("a new team security policy reused the earlier authorization")
	}
	security, _ = runSafetyResult(t, in)
	result = EvaluateCatalystAction(t.Context(), discard(), pc, *security.CatalystSecurity)
	if !result.Current() {
		t.Fatal("newly evaluated team policy not current")
	}
	team.Rules[0] = "ATR-2026-00120"
	if result.Current() {
		t.Fatal("a changed list reused a prior authorization even with an unchanged version")
	}
}

func TestCatalystRulesRespectNonGitDirectoryBoundaries(t *testing.T) {
	f := newPerCall(t)
	const contents = "version: 1\nrules:\n  - label: local-marker\n    instruction: Leave marker files alone.\n    check:\n      kind: path_scope\n      deny: [marker.txt]\n    on_violation: block\n    on_timeout: block\n    reason_policy: optional\n    owner: me\n"
	path := filepath.Join(f.root, localcore.RepoRuleFile)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(f.root, "nested")
	if output, err := exec.Command("git", "init", "-q", nested).CombinedOutput(); err != nil {
		t.Fatalf("create nested checkout: %v %s", err, output)
	}
	for _, tool := range []string{"Read", "Write"} {
		for _, tc := range []struct {
			file, root string
			wantsRule  bool
		}{{filepath.Join(f.root, "marker.txt"), f.root, true}, {filepath.Join(t.TempDir(), "other.txt"), "", false}, {filepath.Join(nested, "marker.txt"), nested, false}} {
			input, _ := json.Marshal(map[string]string{"file_path": tc.file, "content": "example"})
			root, rules, err := CatalystRulesFor(nil, f.scope, f.root, tool, input)()
			if err != nil || root != tc.root || slices.ContainsFunc(rules, func(r orgconstraints.Rule) bool { return r.Label == "local-marker" }) != tc.wantsRule {
				t.Errorf("%s in %s → %q %+v %v", tool, tc.file, root, rules, err)
			}
		}
	}
}

// The content capture setting governs what leaves the machine. Denial context
// stays on-device and follows only the activity's privacy.
func TestCatalystDenialContextRespectsPrivacyNotCapture(t *testing.T) {
	f := newPerCall(t)
	const criterion = "Leave authentication types unchanged."
	input := f.edit(t, "example-backend/auth-types.go", "sample")
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		s.Accepted.Constraints = []constraints.Constraint{{UID: "legacy", ID: "C-2", Text: criterion, Check: &constraints.Check{Kind: constraints.KindPathScope, Root: f.root, Deny: []string{filepath.Join(f.root, "example-backend", "**")}}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rule := backendRule
	rule.Instruction = "Keep existing backend routes intact."
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Write", Input: input, Rules: []orgconstraints.Rule{rule}}
	for _, tc := range []struct {
		name, capture    string
		private, visible bool
	}{{"captured", "1", false, true}, {"private", "1", true, false}, {"capture disabled", "0", false, true}, {"private with capture disabled", "0", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(devconfig.EnvContentCapture, tc.capture)
			in.Activity.ContentPrivate = tc.private
			ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
			if ev.Verdict != catalystDeny || strings.Contains(ev.Reason, criterion) != tc.visible || strings.Contains(ev.Reason, "auth-types.go") != tc.visible || strings.Contains(ev.Reason, rule.Instruction) != tc.visible {
				t.Fatalf("reason %q", ev.Reason)
			}
		})
	}
}

func TestCatalystDenialExcludesPersonallyIdentifyingExcerpts(t *testing.T) {
	ev := CatalystActionEvaluation{describe: true}
	sensitive := "alice.smith@company.io"
	reason := ev.denialDetail("The rule matched.", "Do not transmit "+sensitive, sensitive+".txt")
	if strings.Contains(reason, sensitive) {
		t.Fatal("denial echoed personal data")
	}
}

func TestCatalystMultiFileDenialDoesNotNameAnUnverifiedMatch(t *testing.T) {
	frame := perCallFrame{shape: constraints.CallShape{Paths: []string{"frontend/allowed", "backend/protected"}}}
	e := CatalystActionEvaluation{describe: true}
	reason := e.denialDetail("The CEL rule matched.", "Keep backend files unchanged.", actionFile(frame))
	if strings.Contains(reason, "Affected file") || !strings.Contains(reason, "Keep backend") {
		t.Fatal(reason)
	}
}

func TestCatalystInspectionEvidence(t *testing.T) {
	f := newPerCall(t)
	for _, tc := range []struct {
		tool       string
		input      json.RawMessage
		inspection bool
	}{
		{"Read", json.RawMessage(`{"file_path":"docs/debug.md"}`), true},
		{"read_file", json.RawMessage(`{"path":"docs/debug.md"}`), true},
		{"Bash", bashInput("cat docs/debug.md | head -8"), true},
		{"exec_command", json.RawMessage(`{"cmd":"cat docs/debug.md"}`), true},
		{"Bash", bashInput("cat docs/debug.md && touch output"), false},
		{"Bash", bashInput("cat docs/debug.md > output"), false},
		{"Bash", bashInput("inspect-project"), false},
		{"unknown_tool", json.RawMessage(`{"path":"docs/debug.md"}`), false},
	} {
		in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: tc.tool, Input: tc.input}
		frame := perCallFrameForState(in, constraints.State{}, PerCallChanging(in.Scope, in.Cwd, in.Tool, in.Input))
		if got := catalystInspectionEvidence(frame, in); (got != "") != tc.inspection {
			t.Errorf("%s %s: evidence %q", tc.tool, tc.input, got)
		}
	}
}

func TestCatalystNamesOnlyGroundedReadTargets(t *testing.T) {
	f := newPerCall(t)
	for _, tc := range []struct {
		tool       string
		input      json.RawMessage
		wantTarget bool
	}{
		{"Bash", bashInput("cat docs/debug.md"), true},
		{"exec_command", json.RawMessage(`{"cmd":"cat docs/debug.md"}`), true},
		{"Read", json.RawMessage(`{"file_path":"docs/debug.md"}`), true},
		{"read_file", json.RawMessage(`{"path":"docs/debug.md"}`), true},
		{"Bash", bashInput("cat $FILE"), false},
		{"Bash", bashInput("cat docs/*.md"), false},
		{"Bash", bashInput("cat docs/debug.md other.md"), false},
		{"Bash", bashInput("cat docs/debug.md && touch output"), false},
	} {
		in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: tc.tool, Input: tc.input}
		frame := perCallFrameForState(in, constraints.State{}, PerCallChanging(in.Scope, in.Cwd, in.Tool, in.Input))
		got := catalystInspectionEvidence(frame, in)
		if strings.Contains(got, "It will read") != tc.wantTarget || tc.wantTarget && !strings.HasSuffix(got, "docs/debug.md.") {
			t.Errorf("%s %s: %q", tc.tool, tc.input, got)
		}
	}
}

func TestCatalystUnavailableReason(t *testing.T) {
	f := newPerCall(t)
	for _, tc := range []struct {
		name             string
		private, expired bool
		want             string
	}{
		{"private", true, false, "withheld"}, {"unavailable", false, false, "unavailable"}, {"timed out", false, true, "timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := withTraceDir(t)
			ctx := t.Context()
			if tc.expired {
				expired, cancel := context.WithTimeout(ctx, 0)
				defer cancel()
				ctx = expired
			}
			var ev CatalystActionEvaluation
			in := PerCallInput{Scope: f.scope, Activity: TraceActivity{ContentPrivate: tc.private}}
			item := catalystJudgeItem(constraints.ActiveRule{UID: "repo-rule", Source: constraints.SourceRepo, Text: "Use the design system for interfaces."}, "contextual", "")
			ev.judgeItems(ctx, discard(), in, perCallFrame{}, constraints.Attempt{}, []adjudicationItem{item}, nil, lms.ActionJudgeSelection{}, RuntimeATRDecision{})
			if len(ev.Checks) != 1 || ev.Checks[0].Fallback == tc.private || ev.Checks[0].Skipped != tc.private || !strings.Contains(ev.Checks[0].Reason, tc.want) {
				t.Fatalf("got %+v, want %s", ev.Checks, tc.want)
			}
			ev.finish(in.Activity)
			if !strings.Contains(ev.Reason, tc.want) {
				t.Fatalf("provider response omitted %s: %s", tc.want, ev.Reason)
			}
			ev.trace(in)
			if data := readTraceFiles(t, dir); !strings.Contains(data, tc.want) || strings.Contains(data, item.rule.Text) {
				t.Fatalf("trace did not preserve a content-free diagnosis: %s", data)
			}
		})
	}
}

// catalystJevAnswers points the action judge at a scorer that answers each
// requirement as answer says: compliant, violating, insufficient,
// unavailable for a scorer failure, or invalid for a malformed answer.
func catalystJevAnswers(t *testing.T, answer func(question string) string) *atomic.Int32 {
	t.Helper()
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "managed.json"))
	var scores atomic.Int32
	scorer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scores.Add(1)
		var q struct{ State, Question string }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		a := answer(q.Question)
		switch a {
		case "unavailable":
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		case "invalid":
			fmt.Fprint(w, `{"answer":"compliant"}`)
			return
		}
		probabilities := map[string]float64{"compliant": 0.01, "violating": 0.01, "insufficient": 0.01}
		probabilities[a] = 0.98
		_ = json.NewEncoder(w).Encode(map[string]any{"answer": a, "probabilities": probabilities})
	}))
	t.Cleanup(scorer.Close)
	cfg := lms.InferenceConfig{ActionJudge: json.RawMessage(fmt.Sprintf(`{"adapter":"jev-style","endpoint":%q}`, scorer.URL+"/v1/score"))}
	if err := lms.SaveInference(cfg); err != nil {
		t.Fatal(err)
	}
	return &scores
}

func TestCatalystJudgedRulesFollowTheirAction(t *testing.T) {
	for _, tc := range []struct {
		name, action, answer, capture string
		onTimeout, policy             string
		session, goal, private        bool
		deny                          bool
		warning                       string
		// quiet: the finding is recorded but the agent is not told.
		quiet bool
	}{
		{name: "warn violating", action: "warn", answer: "violating", warning: "(warn): "},
		{name: "warn insufficient", action: "warn", answer: "insufficient", warning: "(warn): ", quiet: true},
		{name: "warn unavailable", action: "warn", answer: "unavailable", warning: "(warn): "},
		{name: "warn violating with capture off", action: "warn", answer: "violating", capture: "0", warning: "(warn): "},
		{name: "allow violating", action: "allow", answer: "violating", warning: "(allow): "},
		{name: "acknowledge violating", action: "acknowledge", answer: "violating", deny: true},
		{name: "acknowledge insufficient", action: "acknowledge", answer: "insufficient", warning: "(acknowledge): "},
		{name: "rule-file default insufficient", answer: "insufficient", warning: "(acknowledge): "},
		{name: "configured block insufficient", action: "block", answer: "insufficient", deny: true},
		{name: "configured approve insufficient", action: "approve", answer: "insufficient", deny: true},
		{name: "configured block asks", action: "block", answer: "violating", deny: true},
		{name: "configured approve asks", action: "approve", answer: "violating", deny: true},
		{name: "rule-file default asks", answer: "violating", deny: true},
		{name: "warn compliant", action: "warn", answer: "compliant"},
		{name: "session violating", session: true, answer: "violating", deny: true},
		{name: "session insufficient", session: true, answer: "insufficient", warning: "(warn): ", quiet: true},
		{name: "session unavailable", session: true, answer: "unavailable", warning: "(warn): "},
		{name: "session violating with capture off", session: true, answer: "violating", capture: "0", deny: true},
		{name: "session private", session: true, answer: "violating", private: true, warning: "(warn): "},
		{name: "warn private", action: "warn", answer: "violating", private: true, warning: "(warn): "},
		{name: "warn invalid answer", action: "warn", answer: "invalid", warning: "(warn): "},
		{name: "acknowledge insufficient despite on_timeout block", action: "acknowledge", onTimeout: "block", answer: "insufficient", warning: "(acknowledge): "},
		{name: "acknowledge unavailable with on_timeout allow", action: "acknowledge", onTimeout: "allow", answer: "unavailable", warning: "(acknowledge): "},
		{name: "acknowledge invalid answer with on_timeout allow", action: "acknowledge", onTimeout: "allow", answer: "invalid", warning: "(acknowledge): "},
		{name: "acknowledge unavailable with on_timeout acknowledge", action: "acknowledge", onTimeout: "acknowledge", answer: "unavailable", deny: true},
		{name: "acknowledge unavailable with on_timeout block", action: "acknowledge", onTimeout: "block", answer: "unavailable", deny: true},
		{name: "acknowledge unavailable without on_timeout", action: "acknowledge", answer: "unavailable", deny: true},
		{name: "acknowledge violating with capture off and on_timeout allow", action: "acknowledge", onTimeout: "allow", answer: "violating", capture: "0", deny: true},
		{name: "acknowledge private with on_timeout allow", action: "acknowledge", onTimeout: "allow", answer: "violating", private: true, warning: "(acknowledge): "},
		{name: "acknowledge violating with capture off and on_timeout block", action: "acknowledge", onTimeout: "block", answer: "violating", capture: "0", deny: true},
		{name: "configured approve unavailable asks with on_timeout allow", action: "approve", onTimeout: "allow", answer: "unavailable", warning: "(acknowledge): "},
		// The goal follows the drift policy: it warns under the default
		// policy and holds only a decisive conflict under block.
		{name: "goal violating", goal: true, answer: "violating", warning: "Goal alignment: "},
		{name: "goal insufficient", goal: true, answer: "insufficient", warning: "Goal alignment: ", quiet: true},
		{name: "goal unavailable", goal: true, answer: "unavailable", warning: "Goal alignment: "},
		{name: "goal violating with capture off", goal: true, answer: "violating", capture: "0", warning: "Goal alignment: "},
		{name: "goal compliant", goal: true, answer: "compliant"},
		{name: "goal violating under block", goal: true, policy: devconfig.LocalActionBlock, answer: "violating", deny: true},
		{name: "goal insufficient under block", goal: true, policy: devconfig.LocalActionBlock, answer: "insufficient", warning: "Goal alignment: ", quiet: true},
		{name: "goal unavailable under block", goal: true, policy: devconfig.LocalActionBlock, answer: "unavailable", warning: "Goal alignment: "},
		{name: "goal invalid answer under block", goal: true, policy: devconfig.LocalActionBlock, answer: "invalid", warning: "Goal alignment: "},
		{name: "goal violating with capture off under block", goal: true, policy: devconfig.LocalActionBlock, answer: "violating", capture: "0", deny: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPerCall(t)
			capture := tc.capture
			if capture == "" {
				capture = "1"
			}
			t.Setenv(devconfig.EnvContentCapture, capture)
			const criterion = "Plan the work with a definition of done"
			scores := catalystJevAnswers(t, func(string) string { return tc.answer })
			in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "notes.go", "package notes"), Activity: TraceActivity{ContentPrivate: tc.private}, AlignmentPolicy: tc.policy}
			uid := "judged-rule"
			switch {
			case tc.goal:
				uid = constraints.GoalItemID
				if _, err := constraints.Update(f.scope, func(s *constraints.State) error { constraints.SetGoal(s, criterion); return nil }); err != nil {
					t.Fatal(err)
				}
			case tc.session:
				if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
					s.Accepted.Constraints = []constraints.Constraint{{ID: "C-1", UID: uid, Text: criterion, Revision: 1, Check: &constraints.Check{Kind: constraints.KindJudged}}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			default:
				r := rule(uid, "plan-first", map[string]any{"engine": "judge", "criterion": criterion})
				r.OnViolation, r.OnTimeout = tc.action, tc.onTimeout
				in.Rules = []orgconstraints.Rule{r}
			}
			ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
			i := slices.IndexFunc(ev.Checks, func(c CatalystActionCheck) bool { return c.RuleUID == uid && c.Method == "jev" })
			if i < 0 || ev.NonOverridable {
				t.Fatalf("judged rule outcome: %+v", ev)
			}
			check := ev.Checks[i]
			// Only private evidence is withheld from the on-device judge; the
			// content capture setting does not withhold it.
			if withheld := tc.private; withheld != (scores.Load() == 0) || withheld != check.Skipped {
				t.Fatalf("%d scores with capture %s, private %t: %+v", scores.Load(), capture, tc.private, check)
			}
			switch {
			case tc.deny:
				if ev.Verdict != catalystDeny || check.Verdict != catalystDeny || check.Advisory || !strings.Contains(ev.Reason, "Review is required") && tc.answer != "violating" {
					t.Fatalf("want an overridable review hold: %+v", ev)
				}
			case tc.quiet:
				// The judge answered but found too little to decide a rule
				// that only warns. The trace keeps the finding; the agent,
				// with nothing to act on, is not warned.
				if ev.Verdict != catalystAllow || check.Verdict != catalystAllow || !check.Advisory || !check.Fallback || !check.quiet ||
					!strings.Contains(check.Reason, tc.warning) || strings.Contains(ev.Reason, tc.warning) {
					t.Fatalf("want a recorded finding the agent is not told: %+v", ev)
				}
			case tc.warning != "":
				if ev.Verdict != catalystAllow || check.Verdict != catalystAllow || !check.Advisory || !strings.Contains(check.Reason, tc.warning) ||
					!strings.Contains(ev.Reason, tc.warning) || strings.Contains(ev.Reason, "Review is required") || check.quiet {
					t.Fatalf("want a warning that names the rule: %+v", ev)
				}
				if !tc.session && !tc.goal && !strings.HasPrefix(check.Reason, "Rule plan-first ") {
					t.Fatalf("warning does not name the rule: %q", check.Reason)
				}
			default:
				if ev.Verdict != catalystAllow || check.Advisory || check.Verdict != catalystAllow || check.Fallback {
					t.Fatalf("want a plain pass: %+v", ev)
				}
			}
			// Nothing judged is allowed without a record: an allow that the
			// judge did not decide as compliant always carries an advisory
			// finding, which warns the agent unless it is quiet.
			if check.Verdict == catalystAllow && tc.answer != "compliant" && !check.Advisory {
				t.Fatalf("a judged check allowed the action without a warning: %+v", check)
			}
			if !tc.deny && (tc.private || tc.answer == "insufficient" || tc.answer == "unavailable" || tc.answer == "invalid") {
				source, code := "rule", "judge_unavailable"
				if tc.goal {
					source = "goal"
				}
				if tc.private {
					code = "evidence_withheld"
				} else if tc.answer == "insufficient" {
					code = "judge_undecided"
				}
				checkPersonalGapDelivery(t, ev, source, code)
			}
		})
	}
}

// Each judged item kind maps each judge result through one table. A hold is
// an overridable review; every other non-compliant result warns.
func TestCatalystJudgedOutcomeTable(t *testing.T) {
	results := []judgedResult{judgedCompliant, judgedViolating, judgedInsufficient, judgedNotChecked}
	for _, tc := range []struct {
		name      string
		rule      constraints.ActiveRule
		onTimeout string
		holds     [4]bool // compliant, violating, insufficient, not checked
	}{
		{"warn rule", constraints.ActiveRule{Source: constraints.SourceRepo, Action: decide.ActionWarn}, "", [4]bool{false, false, false, false}},
		{"allow rule", constraints.ActiveRule{Source: constraints.SourcePersonal, Action: decide.ActionAllow}, decide.ActionBlock, [4]bool{false, false, false, false}},
		{"acknowledge, on_timeout allow", constraints.ActiveRule{Source: constraints.SourceRepo, Action: decide.ActionAcknowledge}, decide.ActionAllow, [4]bool{false, true, false, false}},
		{"acknowledge, on_timeout acknowledge", constraints.ActiveRule{Source: constraints.SourceRepo, Action: decide.ActionAcknowledge}, decide.ActionAcknowledge, [4]bool{false, true, false, true}},
		{"acknowledge, on_timeout block", constraints.ActiveRule{Source: constraints.SourcePersonal, Action: decide.ActionAcknowledge}, decide.ActionBlock, [4]bool{false, true, false, true}},
		{"configured approve, on_timeout allow", constraints.ActiveRule{Source: constraints.SourcePersonal, Action: decide.ActionApprove}, decide.ActionAllow, [4]bool{false, true, true, false}},
		{"configured block, on_timeout allow", constraints.ActiveRule{Source: constraints.SourceRepo, Action: decide.ActionBlock}, decide.ActionAllow, [4]bool{false, true, true, false}},
		{"no action, no on_timeout", constraints.ActiveRule{Source: constraints.SourceRepo}, "", [4]bool{false, true, false, true}},
		{"session rule", constraints.ActiveRule{Source: constraints.SourceSession}, "", [4]bool{false, true, false, false}},
		{"goal, block", constraints.ActiveRule{Source: "goal", Action: decide.ActionBlock}, "", [4]bool{false, true, false, false}},
		{"goal, warn", constraints.ActiveRule{Source: "goal", Action: decide.ActionWarn}, "", [4]bool{false, false, false, false}},
	} {
		tc.rule.UID = "rule"
		e := CatalystActionEvaluation{timeouts: map[string]string{tc.rule.Source + "\x00rule": tc.onTimeout}}
		for i, result := range results {
			if got := e.judgedHolds(tc.rule, result); got != tc.holds[i] {
				t.Errorf("%s, result %d: holds %t, want %t", tc.name, result, got, tc.holds[i])
			}
			e.Checks = nil
			check := e.judgedFinding(tc.rule, "jev", result, "Synthetic reason.", "")
			switch {
			case result == judgedCompliant:
				if check.Verdict != catalystAllow || check.Advisory {
					t.Errorf("%s: compliant is a plain pass: %+v", tc.name, check)
				}
			case tc.holds[i]:
				if check.Verdict != catalystDeny || check.Advisory || e.NonOverridable {
					t.Errorf("%s, result %d: want an overridable review hold: %+v", tc.name, result, check)
				}
			default:
				if check.Verdict != catalystAllow || !check.Advisory || !strings.Contains(check.Reason, "proceeds with this warning") {
					t.Errorf("%s, result %d: want a visible warning: %+v", tc.name, result, check)
				}
			}
		}
	}
}

func TestCatalystJudgedDenialSurvivesAFailedSiblingAndExactChecksAreUnchanged(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	scores := catalystJevAnswers(t, func(q string) string {
		if strings.Contains(q, "Keep generated files unchanged") {
			return "violating"
		}
		return "invalid"
	})
	held := rule("held", "generated", map[string]any{"engine": "judge", "criterion": "Keep generated files unchanged"})
	held.OnViolation, held.OnTimeout = decide.ActionAcknowledge, decide.ActionAllow
	sibling := rule("sibling", "tidy", map[string]any{"engine": "judge", "criterion": "Keep the code tidy"})
	sibling.OnViolation, sibling.OnTimeout = decide.ActionAcknowledge, decide.ActionAllow
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "example-backend/gen.go", "package gen"), Rules: []orgconstraints.Rule{sibling, held, backendRule}}
	ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	if ev.Verdict != catalystDeny || ev.NonOverridable || scores.Load() != 2 {
		t.Fatalf("verdict %+v, %d scores", ev, scores.Load())
	}
	for uid, want := range map[string]struct {
		method, verdict    string
		advisory, fallback bool
	}{"held": {"jev", catalystDeny, false, false}, "sibling": {"jev", catalystAllow, true, true}, backendRule.RuleUID: {"cel", catalystDeny, false, false}} {
		i := slices.IndexFunc(ev.Checks, func(c CatalystActionCheck) bool { return c.RuleUID == uid })
		if i < 0 || ev.Checks[i].Method != want.method || ev.Checks[i].Verdict != want.verdict || ev.Checks[i].Advisory != want.advisory || ev.Checks[i].Fallback != want.fallback {
			t.Errorf("%s: %+v", uid, ev.Checks)
		}
	}
	if ev.judging == nil || ev.judging.Items != 2 || ev.judging.Scored != 1 || ev.judging.Exchanges != 2 {
		t.Fatalf("judge stage: %+v", ev.judging)
	}
}

func TestCatalystDeadlineKeepsScoredVerdictsAndWarnsForTheRest(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "managed.json"))
	var calls atomic.Int32
	release := make(chan struct{})
	scorer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 2 {
			// The third question is still being scored when the deadline passes.
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		fmt.Fprint(w, `{"answer":"violating","probabilities":{"violating":0.98,"insufficient":0.01,"compliant":0.01}}`)
	}))
	defer scorer.Close()
	defer close(release)
	if err := lms.SaveInference(lms.InferenceConfig{ActionJudge: json.RawMessage(fmt.Sprintf(`{"adapter":"jev-style","endpoint":%q}`, scorer.URL+"/v1/score"))}); err != nil {
		t.Fatal(err)
	}
	var rules []orgconstraints.Rule
	for i := range 5 {
		r := rule(fmt.Sprintf("rule-%d", i), fmt.Sprintf("rule-%d", i), map[string]any{"engine": "judge", "criterion": fmt.Sprintf("Synthetic requirement number %d", i)})
		r.OnViolation, r.OnTimeout = decide.ActionAcknowledge, decide.ActionAllow
		rules = append(rules, r)
	}
	// The judge stage gets what is left of the hook after its reserve.
	ctx, cancel := context.WithTimeout(t.Context(), autonomousReserve+700*time.Millisecond)
	defer cancel()
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "notes.go", "package notes"), Rules: rules}
	ev := EvaluateCatalystAction(ctx, discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	if ev.Verdict != catalystDeny || ev.NonOverridable {
		t.Fatalf("scored violations were lost: %+v", ev)
	}
	for i := range 5 {
		j := slices.IndexFunc(ev.Checks, func(c CatalystActionCheck) bool { return c.RuleUID == fmt.Sprintf("rule-%d", i) })
		c := ev.Checks[j]
		if scored := i < 2; scored != (c.Verdict == catalystDeny) || !scored && (!c.Advisory || !c.Fallback || !strings.Contains(c.Reason, "time ran out")) {
			t.Errorf("rule %d: %+v", i, c)
		}
	}
	if ev.judging.Items != 5 || ev.judging.Scored != 2 || ev.judging.Exchanges != 3 {
		t.Fatalf("judge stage: %+v", ev.judging)
	}
}

func TestCatalystTraceCountsWarningsAsAdvisory(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	dir := withTraceDir(t)
	catalystJevAnswers(t, func(string) string { return "insufficient" })
	r := rule("warn-rule", "plan-first", map[string]any{"engine": "judge", "criterion": "Plan the work first"})
	r.OnViolation = "warn"
	in := PerCallInput{Scope: f.scope, Activity: NewTraceActivity(f.scope.Provider, "PreToolUse"), Cwd: f.root, Tool: "Write", Input: f.edit(t, "notes.go", "package notes"), Rules: []orgconstraints.Rule{r}}
	if ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow}); ev.Verdict != catalystAllow {
		t.Fatalf("warn rule held the action: %+v", ev)
	}
	var considered []Considered
	var judging catalystJudging
	for _, line := range strings.Split(strings.TrimSpace(readTraceFiles(t, dir)), "\n") {
		var rec struct {
			Outcome string `json:"outcome"`
			Detail  struct {
				Considered []Considered    `json:"considered"`
				Judge      catalystJudging `json:"judge"`
			} `json:"detail"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Outcome == "catalyst" {
			considered, judging = rec.Detail.Considered, rec.Detail.Judge
		}
	}
	// An insufficient answer is still a scored item: the judge answered it.
	if judging.Items != 1 || judging.Scored != 1 || judging.Exchanges != 1 || judging.DurationMS < 0 {
		t.Fatalf("trace judge stage: %+v", judging)
	}
	if !slices.ContainsFunc(considered, func(c Considered) bool { return c.Source == "repo" && c.Result == "advisory" }) ||
		slices.ContainsFunc(considered, func(c Considered) bool { return c.Source == "repo" && c.Result != "advisory" }) {
		t.Fatalf("trace did not record the warning as advisory: %+v", considered)
	}
}

// Catalyst runs a judged rule under the same action that `openbox rules
// list` shows for it: the configured block or approve asks.
func TestCatalystJudgedActionMatchesTheServedRule(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	const text = "version: 2\nrules:\n  - id: warned\n    text: Plan the work first\n    on_violation: warn\n  - id: blocked\n    text: Keep the code tidy\n    on_violation: block\n" +
		"  - id: approved\n    text: Ask before large refactors\n    on_violation: approve\n  - id: defaulted\n    text: Scout before implementing\n"
	path := filepath.Join(root, localcore.RepoRuleFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	parsed, err := rulefile.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	for _, r := range parsed {
		if err := lock.Put(r, rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": r.Instruction}}, "m", "p"); err != nil {
			t.Fatal(err)
		}
	}
	if err := rulelock.Write(rulelock.PathFor(path), lock); err != nil {
		t.Fatal(err)
	}
	src := localcore.FileSource{RepoRoot: root, Home: home, AgentID: "local", Repo: "github.com/example/repo"}
	served, err := src.Pack("github.com/example/repo")
	if err != nil {
		t.Fatal(err)
	}
	catalyst, err := src.AutonomousRules("github.com/example/repo")
	if err != nil || len(catalyst) != 4 || len(served.Rules) != 4 {
		t.Fatalf("rules: %+v %+v %v", catalyst, served.Rules, err)
	}
	listed := map[string]string{}
	for _, r := range served.Rules {
		listed[r.Label] = r.OnViolation
	}
	for _, r := range catalyst {
		if got := judgedAction(r.OnViolation); got != listed[r.Label] {
			t.Errorf("%s: Catalyst runs %s, rules list shows %s", r.Label, got, listed[r.Label])
		}
	}
	if listed["warned"] != "warn" || listed["blocked"] != "acknowledge" || listed["defaulted"] != "acknowledge" {
		t.Fatalf("served actions: %+v", listed)
	}
}

func TestConsideredKindUndecidedGoal(t *testing.T) {
	f := newPerCall(t)
	dir := withTraceDir(t)
	e := CatalystActionEvaluation{Verdict: catalystAllow, Checks: []CatalystActionCheck{{Group: "goal", Method: "jev", Verdict: catalystAllow, Fallback: true, Advisory: true}}}
	e.trace(PerCallInput{Scope: f.scope, Activity: NewTraceActivity(f.scope.Provider, "PreToolUse"), Tool: "Write"})
	if !strings.Contains(readTraceFiles(t, dir), `"kind":"gap"`) {
		t.Fatal("missing gap kind on undecided goal")
	}
}

type rowJudge func(lms.AdjudicationInput) lms.ActionJudgment

func (j rowJudge) JudgeAction(_ context.Context, _ lms.Session, in lms.AdjudicationInput) (lms.ActionJudgment, error) {
	return j(in), nil
}

// recordedJudgeRow runs the batch and reads the serialized considered row.
func recordedJudgeRow(t *testing.T, action, answer string, probability float64) (map[string]any, string) {
	t.Helper()
	f := newPerCall(t)
	dir := withTraceDir(t)
	var sent string
	judge := rowJudge(func(in lms.AdjudicationInput) lms.ActionJudgment {
		sent = in.Action
		return lms.ActionJudgment{AdjudicationResult: lms.AdjudicationResult{Attempt: in.Attempt, Verdicts: []lms.AdjudicationVerdict{{ID: "1", Result: "flagged", Verdict: "ALLOW"}}}, Scores: []lms.ActionJudgeScore{{Answer: answer, Probabilities: map[string]float64{answer: probability}}}}
	})
	var evaluation CatalystActionEvaluation
	evaluation.judgePass(t.Context(), perCallFrame{external: &constraints.ExternalAction{Tool: action}}, constraints.Attempt{}, scriptedItems("sample"), time.Now().Add(time.Second), &catalystJudging{}, func(context.Context) (lms.ActionJudge, string) { return judge, "" }, nil)
	evaluation.trace(PerCallInput{Scope: f.scope, Tool: "Bash", Activity: NewTraceActivity(f.scope.Provider, "PreToolUse")})
	for _, line := range strings.Split(readTraceFiles(t, dir), "\n") {
		var r struct {
			Detail struct {
				Considered []map[string]any `json:"considered"`
			} `json:"detail"`
		}
		if json.Unmarshal([]byte(line), &r) == nil && len(r.Detail.Considered) == 1 {
			return r.Detail.Considered[0], sent
		}
	}
	t.Fatal("missing considered row")
	return nil, ""
}

func TestJudgedRowCarriesAnswerAndBand(t *testing.T) {
	for _, answer := range []string{"compliant", "violating", "insufficient"} {
		for _, tc := range []struct {
			probability float64
			band        string
		}{{0.49, "low"}, {0.5, "mid"}, {0.649, "mid"}, {0.65, "high"}} {
			row, _ := recordedJudgeRow(t, "read readme", answer, tc.probability)
			if row["answer"] != answer || row["band"] != tc.band || row["cut"] != false {
				t.Fatalf("%s %.3f: %+v", answer, tc.probability, row)
			}
		}
	}
}
func TestJudgedRowIsContentFree(t *testing.T) {
	const marker = "synthetic-evidence-marker"
	row, sent := recordedJudgeRow(t, marker, "insufficient", 0.649)
	raw, _ := json.Marshal(row)
	if sent != marker || row["answer"] != "insufficient" || strings.Contains(string(raw), marker) || strings.Contains(string(raw), "0.649") || strings.Contains(string(raw), "probabilit") {
		t.Fatalf("unexpected score metadata: %s", raw)
	}
}
func TestJudgedRowCut(t *testing.T) {
	token := "ghp_" + strings.Repeat("a", 36)
	for _, n := range []int{5999, 6000, 6001} {
		base := "echo " + token + " "
		if redact(base) == base {
			t.Fatal("fixture token must redact")
		}
		action := base + strings.Repeat("x ", (n-len(redact(base)))/2)
		action += strings.Repeat("x", n-len(redact(action)))
		row, sent := recordedJudgeRow(t, action, "compliant", 0.8)
		if sent != TruncateBytes(redact(action), 6000) || strings.Contains(sent, token) || row["cut"] != (n > 6000) {
			t.Fatalf("redacted %d bytes, sent %d: %+v", n, len(sent), row)
		}
	}
}

func TestJudgedRowSecurityKeepsInconclusiveAnswer(t *testing.T) {
	safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	f := newPerCall(t)
	dir := withTraceDir(t)
	scores := catalystJevAnswers(t, func(string) string { return "insufficient" })
	out := EvaluateATRSecurity(t.Context(), RuntimeATRInput{Provider: lms.Claude, SessionRef: "runtime-judged-row", Checkpoint: atr.CheckpointToolCall, Tool: "Bash", Content: "color-code-orchid", BuiltinSurface: true, catalyst: true})
	if out.Baseline != atr.VerdictAsk || out.Final != atr.VerdictAllow || scores.Load() != 1 || len(out.checks) != 2 || out.checks[1].observation != (lms.JudgeObservation{Answer: "insufficient", Band: "high"}) || !out.checks[1].Fallback {
		t.Fatalf("security checks %+v", out.checks)
	}
	activity := NewTraceActivity(f.scope.Provider, "PreToolUse")
	activity.Tool = "Bash"
	evaluation := CatalystActionEvaluation{Checks: out.checks}
	evaluation.finish(activity)
	if evaluation.Verdict != catalystAllow || !strings.Contains(evaluation.Reason, "did not reach a decision") {
		t.Fatalf("unlocked inconclusive answer must warn without stopping: %s", evaluation.Reason)
	}
	evaluation.trace(PerCallInput{Scope: f.scope, Tool: "Bash", Activity: activity})
	var rowFound, gapFound bool
	for _, line := range strings.Split(readTraceFiles(t, dir), "\n") {
		var rec struct {
			Stage  string
			Detail struct {
				Considered []Considered
				ReasonCode string `json:"reason_code"`
			}
		}
		if json.Unmarshal([]byte(line), &rec) == nil {
			if rec.Stage == trace.StageNoticeGap && rec.Detail.ReasonCode == "judge_undecided" {
				gapFound = true
			}
			for _, row := range rec.Detail.Considered {
				if row.Source == "security" && row.Method == "jev" && row.Kind == "gap" && row.Quiet && row.Result == "unsure" && row.JudgeObservation != nil && row.Answer == "insufficient" && row.Band == "high" && !row.Cut {
					rowFound = true
				}
			}
		}
	}
	if !rowFound || !gapFound {
		t.Errorf("serialized inconclusive score %t, gap record %t", rowFound, gapFound)
	}
}
