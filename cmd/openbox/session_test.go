package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// seedDemoSession writes the state the demo prompt's extraction leaves, for
// a session rooted at the test's working directory.
func seedDemoSession(t *testing.T, sid string) string {
	t.Helper()
	root := t.TempDir()
	// The session's project is its canonical checkout, symlinks resolved.
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	t.Chdir(root)
	seedDemoGoal(t, goalScope(t, sid, root))
	return root
}

func seedDemoGoal(t *testing.T, scope constraints.Scope) {
	t.Helper()
	rev, err := constraints.QueuePrompt(scope, "Rework the OpenBox login page to follow the OpenBox Design System. Do not make any changes on example-backend, only work on frontend code.")
	if err != nil {
		t.Fatal(err)
	}
	if !constraints.ApplyExtraction(scope, rev, lms.ExtractResult{
		Revision: rev, Op: lms.GoalReplace, Goal: "rework the OpenBox login page",
		NewConstraints: []string{"follow the OpenBox design system", "do not change example-backend", "only work on frontend code"},
	}) {
		t.Fatal("seed extraction not applied")
	}
}

func TestSessionCLI_ShowGolden(t *testing.T) {
	isolateHome(t)
	root := seedDemoSession(t, "sess-show")
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "show"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	want := "session: sess-show (claude-code)\n" +
		"project: " + root + "\n" +
		"goal (rev 1): \"rework the OpenBox login page\" (from your prompts)\n" +
		"C-1 \"follow the OpenBox design system\"    check: pending (extracted)\n" +
		"C-2 \"do not change example-backend\"    check: pending (extracted)\n" +
		"C-3 \"only work on frontend code\"    check: pending (extracted)\n" +
		"goal_revision: 1\n" +
		"goal_op: replace\n" +
		"drift: active (0 authored rules)\n" +
		"judged: not run yet\n" +
		"interruptions: 0/10\n"
	if out.String() != want {
		t.Fatalf("show =\n%s\nwant\n%s", out.String(), want)
	}
}

func TestSessionCLI_ShowJSONSchema(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-json")
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "show", "--session", "sess-json", "--json"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var v map[string]any
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out.String())
	}
	keys := func(m map[string]any) string {
		var ks []string
		for k := range m {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return strings.Join(ks, ",")
	}
	requireMachineLines(t, out.String())
	if got := keys(v); got != "constraints,drift,goal,inference,project_root,prompt_revision,protection,questions,readiness_complete,schema_version,session_id,session_ref,tool" {
		t.Errorf("top-level keys = %s", got)
	}
	if questions, ok := v["questions"].([]any); !ok || len(questions) != 0 {
		t.Errorf("questions = %#v, want explicit empty array", v["questions"])
	}
	if got := keys(v["goal"].(map[string]any)); got != "op,revision,source,status,text,updated_at" {
		t.Errorf("goal keys = %s", got)
	}
	cs := v["constraints"].([]any)
	if len(cs) != 3 {
		t.Fatalf("constraints = %v", cs)
	}
	c0 := cs[0].(map[string]any)
	if got := keys(c0); got != "authority,check,id,released,revision,source,text,uid" {
		t.Errorf("constraint keys = %s", got)
	}
	if c0["id"] != "C-1" || c0["check"] != "pending" || c0["source"] != constraints.SourceExtracted {
		t.Errorf("constraint 0 = %v", c0)
	}
}

// The agent's own task list is shown under the goal, in both views, and only
// when the agent has one.
func TestSessionCLI_ShowCarriesTheAgentsPlan(t *testing.T) {
	isolateHome(t)
	root := seedDemoSession(t, "sess-plan")
	show := func(args ...string) string {
		a, out, errb := testApp(nil)
		if code := a.run(append([]string{"session", "show", "--session", "sess-plan"}, args...)); code != exitOK {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
		return out.String()
	}
	if strings.Contains(show("--json"), "agent_plan") || strings.Contains(show(), "agent plan") {
		t.Fatal("a session with no plan shows one")
	}
	if _, err := constraints.Update(goalScope(t, "sess-plan", root), func(s *constraints.State) error {
		s.AgentPlan = []string{"Fix login", "Add a test"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var v struct {
		AgentPlan []string `json:"agent_plan"`
	}
	if err := json.Unmarshal([]byte(show("--json")), &v); err != nil || len(v.AgentPlan) != 2 || v.AgentPlan[0] != "Fix login" {
		t.Fatalf("json plan = %+v, %v", v.AgentPlan, err)
	}
	if text := show(); !strings.Contains(text, `agent plan`) || !strings.Contains(text, `"Fix login"`) {
		t.Fatalf("text view lacks the plan:\n%s", text)
	}
}

func TestSessionCLI_GoalSetBumpsRevision(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-goal")
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "goal", "set", "rework the login and signup pages"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if out.String() != "goal (rev 2): \"rework the login and signup pages\" (set by you); your next prompt can refine or replace it\n" {
		t.Errorf("output = %q", out.String())
	}
	s, _ := constraints.Load(goalScopeOf(t, "sess-goal"))
	if s.EffectiveGoal().Revision != 2 || s.EffectiveGoal().Text != "rework the login and signup pages" || !s.InjectionPending {
		t.Errorf("state = %+v (the agent must be re-told at the next prompt)", s.EffectiveGoal())
	}
	a, _, _ = testApp(nil)
	if code := a.run([]string{"session", "goal", "set", "  "}); code != exitError {
		t.Errorf("empty goal accepted: exit %d", code)
	}
}

// A goal set from the CLI is the session goal until a later prompt restates
// it; releasing it leaves the session without one until a prompt states a
// task, and there is no confirm verb for goals.
func TestSessionCLI_GoalSetIsReplacedByTheNextPromptAndReleaseClearsIt(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "latest-goal")
	scope := goalScopeOf(t, "latest-goal")
	a, _, errb := testApp(nil)
	if code := a.run([]string{"session", "goal", "confirm"}); code == exitOK {
		t.Fatal("a confirm verb for goals still runs")
	}
	if !strings.Contains(errb.String(), "goal release [--session <id>]") || strings.Contains(errb.String(), "confirm|release") {
		t.Fatalf("usage = %q", errb.String())
	}
	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "goal", "set", "rework the signup page"}); code != exitOK {
		t.Fatal(errb.String())
	}
	rev, err := constraints.QueuePrompt(scope, "now write the release notes")
	if err != nil || !constraints.ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "write the release notes"}) {
		t.Fatal("follow-up extraction failed", err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "show", "--json"}); code != exitOK {
		t.Fatal(errb.String())
	}
	var view sessionView
	if err := json.Unmarshal(out.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Goal.Text != "write the release notes" || view.Goal.Source != constraints.SourceExtracted || view.Goal.UpdatedAt.IsZero() ||
		strings.Contains(out.String(), "extracted_goal") || strings.Contains(out.String(), "authority\":\"accepted") {
		t.Fatalf("session view: %s", out)
	}
	a, out, errb = testApp(nil)
	if code := a.run([]string{"session", "goal", "release"}); code != exitOK {
		t.Fatal(errb.String())
	}
	if out.String() != "goal released; the session has no goal until a later prompt states a task\n" {
		t.Errorf("release output = %q", out.String())
	}
	a, out, _ = testApp(nil)
	a.run([]string{"session", "show"})
	for _, want := range []string{"goal: released", "drift: inactive (goal released)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("show lacks %q:\n%s", want, out.String())
		}
	}
	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "goal", "release"}); code == exitOK || !strings.Contains(errb.String(), "no goal to release") {
		t.Fatalf("released twice: %s", errb.String())
	}
}

func TestSessionCLI_AddAssignsNextID(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-add")
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "constraint", "add", "keep the login page accessible"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if out.String() != "C-4 \"keep the login page accessible\" (added)\n" {
		t.Errorf("output = %q", out.String())
	}
	s, _ := constraints.Load(goalScopeOf(t, "sess-add"))
	last := s.Accepted.Constraints[0]
	if last.ID != "C-4" || last.Source != constraints.SourceCLI || s.MemoryRevision() != 2 {
		t.Errorf("added = %+v, goal rev %d", last, s.MemoryRevision())
	}
}

func TestSessionCLI_RefusesOverlongAndBlankText(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-limits")
	a, _, errb := testApp(nil)
	if code := a.run([]string{"session", "goal", "set", strings.Repeat("a", constraints.MaxGoalRunes+1)}); code != exitError ||
		!strings.Contains(errb.String(), "at most 4096") {
		t.Fatalf("an overlong goal is refused naming the limit: exit %d %q", code, errb.String())
	}
	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "constraint", "add", "\u202e\u200b"}); code != exitError || !strings.Contains(errb.String(), "empty") {
		t.Fatalf("a constraint of invisible characters is refused: exit %d %q", code, errb.String())
	}
	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "goal", "set", "Thiết kế lại trang đăng nhập 🚀 — ログイン画面"}); code != exitOK {
		t.Fatalf("a non-English goal: %s", errb.String())
	}
	s, _ := constraints.Load(goalScopeOf(t, "sess-limits"))
	if s.EffectiveGoal().Text != "Thiết kế lại trang đăng nhập 🚀 — ログイン画面" {
		t.Fatalf("goal = %q", s.EffectiveGoal().Text)
	}
}

func TestSessionCLI_RemoveKeepsIDReserved(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-rm")
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "constraint", "remove", "C-3"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if out.String() != "C-3 released (the id stays reserved)\n" {
		t.Errorf("output = %q", out.String())
	}
	a, out, _ = testApp(nil)
	a.run([]string{"session", "constraint", "add", "a new rule"})
	if out.String() != "C-4 \"a new rule\" (added)\n" {
		t.Errorf("an id was reused: %q", out.String())
	}
	a, out, _ = testApp(nil)
	a.run([]string{"session", "show"})
	if !strings.Contains(out.String(), "C-3 \"only work on frontend code\"    released (extracted)\n") {
		t.Errorf("show after remove:\n%s", out.String())
	}
	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "constraint", "remove", "C-9"}); code != exitError || !strings.Contains(errb.String(), "C-9") {
		t.Errorf("unknown id: exit %d, %q", code, errb.String())
	}
}

// Extra coverage outside the Verify patterns.

func TestSessionShowWithoutStateNamesTheFix(t *testing.T) {
	isolateHome(t)
	t.Chdir(t.TempDir())
	a, _, errb := testApp(nil)
	if code := a.run([]string{"session", "show"}); code != exitError || !strings.Contains(errb.String(), "--session") {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "bogus"}); code != exitError || !strings.Contains(errb.String(), "show") {
		t.Errorf("unknown verb: exit %d, %q", code, errb.String())
	}
}

// Setting a goal before the session's first prompt says plainly that the
// session has not started and how to go on, for a named session and for the
// current directory.
func TestSessionGoalBeforeFirstPromptSaysNotStarted(t *testing.T) {
	isolateHome(t)
	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		{"session", "goal", "set", "--session", "72810545-4236-4ca3-971c-0d2b45d25ed9", "Rework the OpenBox login page"},
		{"session", "show", "--session", "72810545-4236-4ca3-971c-0d2b45d25ed9"},
		{"session", "goal", "set", "Rework the OpenBox login page"},
	} {
		a, _, errb := testApp(nil)
		if code := a.run(args); code != exitError {
			t.Fatalf("%q: exit %d", args, code)
		}
		msg := errb.String()
		if !strings.Contains(msg, "started yet") || !strings.Contains(msg, "Type a first prompt") {
			t.Errorf("%q: stderr %q", args, msg)
		}
	}
}

type stubExtractor struct {
	res lms.ExtractResult
	err error
}

func (s stubExtractor) Extract(_ context.Context, _ lms.Session, p lms.ExtractPayload) (lms.ExtractResult, error) {
	r := s.res
	r.Revision = p.Revision
	return r, s.err
}

func TestLMSExtractVerbAppliesOrRecords(t *testing.T) {
	isolateHome(t)
	if err := lms.SaveInference(lms.InferenceConfig{Default: lms.BuiltinPair(lms.Codex)}); err != nil {
		t.Fatal(err)
	}
	prev := lmsExtractor
	t.Cleanup(func() { lmsExtractor = prev })

	scope := goalScope(t, "sess-x", t.TempDir())
	rev, err := constraints.QueuePrompt(scope, "Rework the OpenBox login page")
	if err != nil {
		t.Fatal(err)
	}
	lmsExtractor = func(*log.Logger) constraints.Extractor {
		return stubExtractor{err: lms.Unavailable{Code: lms.UnavailableNoHelper}}
	}
	a, _, _ := testApp(nil)
	if code := a.run([]string{"lms", "extract", "--tool", "claude-code", "--agent", scope.AgentID, "--checkout", scope.Checkout, "--session", "sess-x", "--revision", "1"}); code != exitError {
		t.Errorf("helper down: exit %d", code)
	}
	if s, _ := constraints.Load(goalScopeOf(t, "sess-x")); s.PendingExtraction == nil || s.PendingExtraction.LastError != lms.UnavailableNoHelper {
		t.Errorf("pending after failure = %+v", s.PendingExtraction)
	}
	// The outage is kept machine-wide for the hooks, and a success clears it.
	record, err := legacyModelPath("inference-codex-availability.json")
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(record); err != nil || !strings.Contains(string(raw), lms.UnavailableNoHelper) {
		t.Errorf("availability record after failure = %q, %v", raw, err)
	}
	lmsExtractor = func(*log.Logger) constraints.Extractor {
		return stubExtractor{res: lms.ExtractResult{Op: lms.GoalReplace, Goal: "rework the OpenBox login page"}}
	}
	a, _, errb := testApp(nil)
	if code := a.run([]string{"lms", "extract", "--tool", "claude-code", "--agent", scope.AgentID, "--checkout", scope.Checkout, "--session", "sess-x", "--revision", "1"}); code != exitOK {
		t.Errorf("apply: exit %d %s", code, errb.String())
	}
	if s, _ := constraints.Load(goalScopeOf(t, "sess-x")); s.EffectiveGoal().Text != "rework the OpenBox login page" || rev != 1 {
		t.Errorf("goal = %+v", s.EffectiveGoal())
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Errorf("availability record after a success: %v", err)
	}
	for _, bad := range [][]string{
		{"lms", "extract", "--tool", "nope", "--agent", "a", "--checkout", "/w", "--session", "s", "--revision", "1"},
		{"lms", "extract", "--tool", "claude-code", "--agent", "a", "--checkout", "/w", "--revision", "1"},
		{"lms", "extract", "--tool", "claude-code", "--agent", "a", "--checkout", "/w", "--session", "s"},
		{"lms", "extract", "--tool", "claude-code", "--checkout", "/w", "--session", "s", "--revision", "1"},
		{"lms", "extract", "--tool", "claude-code", "--agent", "a", "--checkout", "w", "--session", "s", "--revision", "1"},
	} {
		a, _, _ := testApp(nil)
		if code := a.run(bad); code != exitError {
			t.Errorf("%q: exit %d", bad, code)
		}
	}
}

func TestLMSExtractRetriesPendingRules(t *testing.T) {
	isolateHome(t)
	previousExtractor, previousCompiler, previousWait := lmsExtractor, lmsCompiler, lmsCompileRetryDelay
	t.Cleanup(func() {
		lmsExtractor, lmsCompiler, lmsCompileRetryDelay = previousExtractor, previousCompiler, previousWait
	})

	scope := goalScope(t, "compile-retry", t.TempDir())
	revision, err := constraints.QueuePrompt(scope, "Edit the release notes")
	if err != nil {
		t.Fatal(err)
	}
	lmsExtractor = func(*log.Logger) constraints.Extractor {
		return stubExtractor{res: lms.ExtractResult{Op: lms.GoalReplace, Goal: "Edit the release notes"}}
	}
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.AddConstraint(s, "keep examples", constraints.SourceCLI)
		constraints.AddConstraint(s, "preserve the release summary", constraints.SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var asked []string
	var delays []time.Duration
	lmsCompileRetryDelay = func(delay time.Duration) { delays = append(delays, delay) }
	lmsCompiler = func(*log.Logger) *lms.Client {
		return &lms.Client{Respond: func(_ context.Context, req lms.Request) (lms.Result, error) {
			var payload lms.ExtractPayload
			if err := json.Unmarshal(req.Payload, &payload); err != nil || payload.Schema != lms.RuleCompileSchema || len(payload.Prompts) != 3 {
				t.Fatalf("compile payload = %+v, error = %v", payload, err)
			}
			asked = append(asked, payload.Prompts[0])
			if len(asked) == 2 {
				return nil, &lms.Error{Code: lms.CodeTimeout}
			}
			return json.Marshal(lms.RuleCompileResult{CannotExpress: true})
		}}
	}

	app, _, stderr := testApp(nil)
	args := []string{"lms", "extract", "--tool", scope.Provider, "--agent", scope.AgentID, "--checkout", scope.Checkout,
		"--session", scope.SessionID, "--revision", strconv.Itoa(revision)}
	if code := app.run(args); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !slices.Equal(asked, []string{"keep examples", "preserve the release summary", "preserve the release summary"}) ||
		len(delays) != 0 {
		t.Fatalf("requests = %v, delays = %v", asked, delays)
	}
	state, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if state.PromptRevision != revision || state.PendingExtraction != nil {
		t.Fatalf("unexpected prompt state: rev=%d pending=%+v", state.PromptRevision, state.PendingExtraction)
	}
	for _, rule := range state.AllConstraints() {
		if rule.Check == nil || rule.Check.Kind != constraints.KindJudged {
			t.Errorf("%s check = %+v", rule.ID, rule.Check)
		}
	}
}

func TestLMSCompileOnlyStopsOnSupersessionOrRepeatedFailure(t *testing.T) {
	for _, test := range []struct {
		name      string
		failure   error
		supersede bool
		wantCalls int
	}{
		{"superseded", &lms.Error{Code: lms.CodeQueuePressure}, true, 1},
		{"bounded", &lms.Error{Code: lms.CodeUnavailable}, false, 3},
		{"permanent", lms.Unavailable{Code: lms.UnavailableIncompatible}, false, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateHome(t)
			previousExtractor, previousCompiler, previousWait := lmsExtractor, lmsCompiler, lmsCompileRetryDelay
			t.Cleanup(func() {
				lmsExtractor, lmsCompiler, lmsCompileRetryDelay = previousExtractor, previousCompiler, previousWait
			})
			scope := goalScope(t, "compile-only", t.TempDir())
			if _, err := constraints.Update(scope, func(s *constraints.State) error {
				constraints.AddConstraint(s, "keep examples", constraints.SourceCLI)
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			lmsExtractor = func(*log.Logger) constraints.Extractor {
				t.Fatal("compile-only started prompt extraction")
				return nil
			}
			calls, waits := 0, 0
			lmsCompiler = func(*log.Logger) *lms.Client {
				return &lms.Client{Respond: func(context.Context, lms.Request) (lms.Result, error) {
					calls++
					return nil, test.failure
				}}
			}
			lmsCompileRetryDelay = func(time.Duration) {
				waits++
				if test.supersede {
					if _, err := constraints.QueuePrompt(scope, "new intent"); err != nil {
						t.Fatal(err)
					}
				}
			}
			app, _, stderr := testApp(nil)
			args := []string{"lms", "extract", "--tool", scope.Provider, "--agent", scope.AgentID, "--checkout", scope.Checkout,
				"--session", scope.SessionID, "--revision", "0", "--compile-only"}
			if code := app.run(args); code != exitOK {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			wantWaits := test.wantCalls - 1
			if test.supersede {
				wantWaits++
			}
			wantCalls := test.wantCalls
			if test.name != "permanent" {
				wantCalls *= 2
			} // Each transient proposal gets one retry inside CompileText.
			if calls != wantCalls || waits != wantWaits {
				t.Fatalf("calls=%d waits=%d, want calls=%d waits=%d", calls, waits, wantCalls, wantWaits)
			}
			state, err := constraints.Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			if rules := state.AllConstraints(); len(rules) != 1 || rules[0].Check != nil {
				t.Fatalf("unchecked rule changed: %+v", rules)
			}
		})
	}
}

// goalRoots remembers the project directory a test placed each session in,
// so later calls address the same store file the hook does.
var goalRoots sync.Map

// goalScope is the scope the hook computes for sid in dir.
func goalScope(t testing.TB, sid, dir string) constraints.Scope {
	t.Helper()
	goalRoots.Store(sid, dir)
	s, err := hookflow.GoalScopeFor("claude-code", sid, dir)
	if err != nil {
		t.Fatalf("goal scope for %s in %s: %v", sid, dir, err)
	}
	return s
}

// goalScopeOf is sid's scope in the directory goalScope last saw for it,
// /tmp (the payloads' cwd) by default.
func goalScopeOf(t testing.TB, sid string) constraints.Scope {
	t.Helper()
	dir := "/tmp"
	if v, ok := goalRoots.Load(sid); ok {
		dir = v.(string)
	}
	return goalScope(t, sid, dir)
}

// Lost state is shown, and only the developer's explicit recover clears
// the marker that pauses covered edits.
func TestSessionCLI_RecoverClearsTheLossMarker(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-recover")
	if _, err := constraints.Update(goalScopeOf(t, "sess-recover"), func(s *constraints.State) error {
		s.Recovery = &constraints.Recovery{QuarantinedAs: "x.json.corrupt-1", Reason: "unreadable", At: time.Now().UTC()}
		s.HistoryGap = constraints.GapPendingLimit
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "show"}); code != exitOK {
		t.Fatalf("show exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "state: lost") || !strings.Contains(out.String(), "history gap: "+constraints.GapPendingLimit) {
		t.Fatalf("show does not name the loss:\n%s", out.String())
	}
	a, out, errb = testApp(nil)
	if code := a.run([]string{"session", "recover"}); code != exitOK || !strings.Contains(out.String(), "recovered") {
		t.Fatalf("recover exit %d out %q err %q", code, out.String(), errb.String())
	}
	s, _ := constraints.Load(goalScopeOf(t, "sess-recover"))
	if s.Recovery != nil || s.HistoryGap != "" {
		t.Fatalf("after recover: recovery %+v gap %q", s.Recovery, s.HistoryGap)
	}
	if len(s.AllConstraints()) != 3 {
		t.Fatalf("recover touched the constraints: %d left", len(s.AllConstraints()))
	}
}

func TestSessionView_DenialIsOnlyTheRulesOpenDenial(t *testing.T) {
	deniedAt := time.Date(2026, 11, 22, 11, 21, 0, 0, time.UTC)
	cases := []struct {
		name      string
		mutate    func(r *sessionRef, c constraints.Constraint)
		wantPaths []string // nil: no denial expected
	}{
		{"live entry", func(r *sessionRef, c constraints.Constraint) {
			r.state.Pending = map[string]constraints.PendingFinding{c.ID: {ID: c.ID, ConstraintUID: c.UID, Revision: c.Revision,
				Result: constraints.ResultViolation, At: deniedAt, Matches: []constraints.PendingMatch{{Path: "src/login.tsx", Fingerprint: "fp", Match: "secret text"}}}}
		}, []string{"src/login.tsx"}},
		{"unavailable check with no path", func(r *sessionRef, c constraints.Constraint) {
			r.state.Pending = map[string]constraints.PendingFinding{c.ID: {ID: c.ID, ConstraintUID: c.UID, Revision: c.Revision,
				Result: constraints.ResultUnavailable, At: deniedAt}}
		}, []string{}},
		{"no entry", func(r *sessionRef, c constraints.Constraint) {}, nil},
		{"stale revision", func(r *sessionRef, c constraints.Constraint) {
			r.state.Pending = map[string]constraints.PendingFinding{c.ID: {ID: c.ID, ConstraintUID: c.UID, Revision: c.Revision - 1,
				Result: constraints.ResultViolation, At: deniedAt, Matches: []constraints.PendingMatch{{Path: "a.go"}}}}
		}, nil},
		{"stale uid", func(r *sessionRef, c constraints.Constraint) {
			r.state.Pending = map[string]constraints.PendingFinding{c.ID: {ID: c.ID, ConstraintUID: c.UID + "-old", Revision: c.Revision,
				Result: constraints.ResultViolation, At: deniedAt, Matches: []constraints.PendingMatch{{Path: "a.go"}}}}
		}, nil},
		{"released rule", func(r *sessionRef, c constraints.Constraint) {
			r.state.Extracted.Constraints[0].Released = true
			r.state.Pending = map[string]constraints.PendingFinding{c.ID: {ID: c.ID, ConstraintUID: c.UID, Revision: c.Revision,
				Result: constraints.ResultViolation, At: deniedAt, Matches: []constraints.PendingMatch{{Path: "a.go"}}}}
		}, nil},
		{"paths deduplicated and capped", func(r *sessionRef, c constraints.Constraint) {
			var ms []constraints.PendingMatch
			for _, p := range []string{"a.go", "a.go", "b.go", "c.go", "d.go", "e.go", "f.go", "g.go"} {
				ms = append(ms, constraints.PendingMatch{Path: p})
			}
			r.state.Pending = map[string]constraints.PendingFinding{c.ID: {ID: c.ID, ConstraintUID: c.UID, Revision: c.Revision,
				Result: constraints.ResultViolation, At: deniedAt, Matches: ms}}
		}, []string{"a.go", "b.go", "c.go", "d.go", "e.go"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateHome(t)
			seedDemoSession(t, "sess-denial")
			r, err := resolveSession("sess-denial", nil)
			if err != nil {
				t.Fatal(err)
			}
			first := r.state.AllConstraints()[0]
			tc.mutate(&r, first)
			raw, err := json.Marshal(viewOf(r))
			if err != nil {
				t.Fatal(err)
			}
			var v struct {
				Constraints []struct {
					ID     string      `json:"id"`
					Denial *denialView `json:"denial"`
				} `json:"constraints"`
			}
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatal(err)
			}
			got := v.Constraints[0].Denial
			if tc.wantPaths == nil {
				if got != nil {
					t.Fatalf("denial = %+v, want none", got)
				}
			} else {
				if got == nil || !slices.Equal(got.Paths, tc.wantPaths) || !got.At.Equal(deniedAt) {
					t.Fatalf("denial = %+v, want paths %v at %v", got, tc.wantPaths, deniedAt)
				}
				if strings.Contains(string(raw), "secret text") || strings.Contains(string(raw), `"fingerprint"`) {
					t.Fatalf("view leaks match content: %s", raw)
				}
			}
			for _, other := range v.Constraints[1:] {
				if other.Denial != nil {
					t.Fatalf("%s carries a denial it never had: %+v", other.ID, other.Denial)
				}
			}
		})
	}
}

func TestSessionTransferReviewRedacted(t *testing.T) {
	isolateHome(t)
	root := seedDemoSession(t, "session-transfer")
	scope := goalScope(t, "session-transfer", root)
	deadline := time.Now().UTC().Add(time.Minute).Truncate(time.Second)
	for _, tc := range []struct{ stored, want string }{{"pending", "pending"}, {"uncertain", "uncertain"}, {"consumed", "consumed"}, {"approved", "unverified"}, {"refused", "refused"}, {"arbitrary-sensitive-input", "unverified"}} {
		_, err := constraints.Update(scope, func(s *constraints.State) error {
			s.TransferReview = &constraints.TransferReview{Status: tc.stored, Signature: "private-signature", Binding: constraints.TransferBinding{Digest: "private-binding", Expires: deadline.UnixNano()}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		a, out, errb := testApp(nil)
		if code := a.run([]string{"session", "show", "--json"}); code != exitOK {
			t.Fatal(errb.String())
		}
		var view struct {
			Review map[string]string `json:"transfer_review"`
		}
		if json.Unmarshal(out.Bytes(), &view) != nil || len(view.Review) != 2 || view.Review["status"] != tc.want || view.Review["expires_at"] != deadline.Format(time.RFC3339) || strings.Contains(out.String(), "private-") || strings.Contains(out.String(), "arbitrary-sensitive-input") {
			t.Fatalf("unsafe or missing projection for %s", tc.stored)
		}
	}
}
