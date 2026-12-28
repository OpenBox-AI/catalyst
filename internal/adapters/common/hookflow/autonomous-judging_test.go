package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

func TestAutonomousExactPassAndCheckerUnavailable(t *testing.T) {
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	f := newPerCall(t)
	// A missing provider runtime produces the genuine unavailable path.
	t.Setenv("PATH", t.TempDir())
	r := rule("sample", "sample-policy", map[string]any{"engine": "cel", "input_version": 1,
		"expr": `changed("example-backend/**")`, "applies_to": map[string]any{"kinds": []any{"change"}}})
	r.OnViolation = decide.ActionBlock
	logger := log.New(io.Discard, "", 0)
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write",
		Reservation:     LocalGateResult{autonomous: true, AlignmentPolicy: devconfig.LocalActionNotify},
		AlignmentPolicy: devconfig.LocalActionNotify,
		AutonomousRules: func() (string, []orgconstraints.Rule, error) { return f.root, []orgconstraints.Rule{r}, nil },
	}
	var out bytes.Buffer
	in.Input = f.edit(t, "frontend/example.ts", "example")
	res := PerCallGate(t.Context(), &out, logger, in)
	if res.Handled || len(res.Considered) != 1 || res.Considered[0].Result != "ok" || out.Len() > 0 {
		t.Fatalf("exact pass = %+v, output %s", res, out.String())
	}
	in.Input = f.edit(t, "example-backend/example.ts", "example")
	res = PerCallGate(t.Context(), &out, logger, in)
	if !res.Handled || res.Decision != perCallBlock || !strings.Contains(out.String(), "could not reach a valid decision") {
		t.Fatalf("required check unavailable = %+v, output %s", res, out.String())
	}
	session, err := constraints.Load(f.scope)
	if err != nil || len(session.Asks.Records) != 0 {
		t.Fatalf("unavailable check left a human approval: %v, %v", err, session.Asks.Records)
	}
}

func TestAutonomousContextualRuleUsesJevForEachAttempt(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	settings := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(settings, []byte(`{"local_constraints":{"autonomous_judging":true,"enabled":true,"action":"notify"},"locked":["local_constraints"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, settings)
	var calls atomic.Int32
	scorer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var wire struct{ Question, State string }
		if r.Method != http.MethodPost || r.URL.Path != "/v1/score" || json.NewDecoder(r.Body).Decode(&wire) != nil || !strings.Contains(wire.Question, "New routes must validate inputs.") || !strings.Contains(wire.State, "api/route.go") {
			t.Error("Jev did not receive the contextual rule and proposed action")
		}
		fmt.Fprint(w, `{"answer":"compliant","probabilities":{"compliant":0.99,"violating":0.005,"insufficient":0.005}}`)
	}))
	defer scorer.Close()
	cfg := lms.InferenceConfig{ActionJudge: json.RawMessage(fmt.Sprintf(`{"adapter":"jev-style","endpoint":%q}`, scorer.URL+"/v1/score"))}
	if err := lms.SaveInference(cfg); err != nil {
		t.Fatal(err)
	}
	r := rule("validation", "require-validation", map[string]any{"engine": "judge", "family": "text-criterion"})
	r.Instruction, r.OnViolation = "New routes must validate inputs.", decide.ActionApprove
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write",
		Input: f.edit(t, "api/route.go", "update handler"), AlignmentPolicy: devconfig.LocalActionNotify,
		Reservation:     LocalGateResult{autonomous: true, AlignmentPolicy: devconfig.LocalActionNotify},
		AutonomousRules: func() (string, []orgconstraints.Rule, error) { return f.root, []orgconstraints.Rule{r}, nil },
	}
	logger := log.New(io.Discard, "", 0)
	for _, id := range []string{"initial", "identical-retry"} {
		in.ToolUseID = id
		var out bytes.Buffer
		res := PerCallGate(t.Context(), &out, logger, in)
		if res.Handled || res.Decision != perCallAllow || out.Len() != 0 || len(res.autonomous) != 1 ||
			res.autonomous[0].checker != lms.ResolveActionJudge(f.scope.Provider) || res.autonomous[0].checker.Adapter != "jev-style" || res.autonomous[0].verdict.Verdict != "ALLOW" {
			t.Fatalf("%s did not reach a pre-action ALLOW using Jev: %+v %s", id, res, &out)
		}
		item := res.autonomous[0].item.input
		if item.Kind != "contextual" || item.Scope != "repo" || item.Action != "require_approval" || item.Criterion != r.Instruction {
			t.Fatalf("incorrect contextual check: %+v", item)
		}
		res.SettleResponse(logger, ApplyResult{WriteState: "complete"}, "")
	}
	if calls.Load() != 2 {
		t.Fatalf("identical retry shared a decision: %d scorer calls", calls.Load())
	}
	session, err := constraints.Load(f.scope)
	if err != nil || len(session.Asks.Records) != 0 {
		t.Fatalf("autonomous ALLOW left a human approval: %v, %v", err, session.Asks.Records)
	}
}

func TestAutonomousTornDenyUsesFaultExit(t *testing.T) {
	f := newPerCall(t)
	w := &tornWriter{}
	defer func() {
		if _, ok := recover().(Fault); !ok || w.Len() == 0 {
			t.Fatal("a torn refusal must leave the hook through its fail-closed exit")
		}
	}()
	PerCallGate(t.Context(), w, log.New(io.Discard, "", 0), PerCallInput{
		Contract: denyContract{}, Scope: f.scope, Tool: "Write", Cwd: f.root,
		Input:           json.RawMessage(`{"file_path":"sample.txt"}`),
		Reservation:     LocalGateResult{autonomous: true},
		AutonomousRules: func() (string, []orgconstraints.Rule, error) { return "", nil, errors.New("unavailable test fixture") },
	})
}

func TestAutonomousLegacyPathRuleChecksShellRedirect(t *testing.T) {
	f := newPerCall(t)
	r := rule("sample", "sample-policy", map[string]any{"kind": "path_scope", "deny": []string{"marker.txt"}})
	r.OnViolation, r.Instruction = decide.ActionBlock, "Keep marker.txt unchanged."
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: json.RawMessage(`{"command":"printf example > marker.txt"}`),
		Reservation: LocalGateResult{autonomous: true}, Rules: []orgconstraints.Rule{r}}
	frame, ok := newPerCallFrame(in)
	if !ok || len(frame.apply) != 1 || frame.evalExact(frame.apply[0]).Outcome() != outcomeBreaks {
		t.Fatalf("legacy rule did not match the shell redirect: %+v", frame)
	}
	// If cd fails the redirect still runs, this time in the protected root.
	scratch := filepath.ToSlash(constraints.Canonical(t.TempDir()))
	in.Input, _ = json.Marshal(map[string]string{"command": "export S='" + scratch + `'; cd "$S"; printf example > marker.txt`})
	frame, ok = newPerCallFrame(in)
	if !ok || len(frame.apply) != 1 || frame.evalExact(frame.apply[0]).Outcome() != outcomeBreaks {
		t.Fatalf("protected fallback write escaped the path rule: %+v", frame)
	}
}

func TestAutonomousRulesUseChangedCheckoutAndUserRulesOutsideRepos(t *testing.T) {
	home, identity := standaloneInstall(t)
	origin := constraints.Canonical(t.TempDir())
	other := constraints.Canonical(t.TempDir())
	second := constraints.Canonical(t.TempDir())
	for _, dir := range []string{other, second} {
		if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("initialize checkout fixture: %v: %s", err, out)
		}
	}
	gate := NewOrgGate("claude-code", "test-other-checkout", origin, origin, nil,
		func(string) string { return "" }, func(string) string { return "main" })
	if gate == nil {
		t.Fatal("no local rules gate")
	}
	gate.Source = localcore.FileSource{RepoRoot: origin, Home: home, AgentID: identity.AgentID}
	writeFixture := func(path, name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		const fixture = "version: 1\nrules:\n  - label: %s\n    instruction: Leave marker files alone.\n    check:\n      kind: path_scope\n      deny: [marker.txt]\n    on_violation: block\n    on_timeout: block\n    reason_policy: optional\n    owner: me\n"
		if err := os.WriteFile(path, []byte(strings.Replace(fixture, "%s", name, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture(filepath.Join(other, localcore.RepoRuleFile), "target-rule")
	writeFixture(filepath.Join(second, localcore.RepoRuleFile), "unrelated-rule")
	writeFixture(filepath.Join(home, localcore.UserRuleFile), "user-rule")
	check := func(path, wantRoot string, wantScopes ...string) {
		t.Helper()
		input, _ := json.Marshal(map[string]string{"file_path": path, "content": "sample"})
		root, rules, err := gate.AutonomousRulesFor("Write", input)()
		if err != nil || root != wantRoot || len(rules) != len(wantScopes) {
			t.Fatalf("rule resolution for %s: %q %v %v", path, root, rules, err)
		}
		for i, scope := range wantScopes {
			if rules[i].ScopeType != scope {
				t.Fatalf("rule %d has scope %s, want %s", i, rules[i].ScopeType, scope)
			}
		}
	}
	check(filepath.Join(other, "marker.txt"), other, "repo", "user")
	check(filepath.Join(origin, "marker.txt"), "", "user")
	fs := gate.Source.(localcore.FileSource)
	if _, _, _, err := gate.autonomousSource(fs, []constraints.FileChange{
		{Path: filepath.Join(other, "marker.txt")}, {Path: filepath.Join(second, "marker.txt")},
	}, nil); err == nil {
		t.Fatal("cross-checkout input assigned to one repository")
	}
	linked := filepath.Join(origin, "linked tree")
	for _, args := range [][]string{
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "commit", "-q", "--allow-empty", "-m", "fixture"},
		{"worktree", "add", "--detach", "-q", linked},
	} {
		if out, err := exec.Command("git", append([]string{"-C", other}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("linked checkout fixture: %v: %s", err, out)
		}
	}
	// Linked worktrees share the primary checkout's private repository rules.
	gate.Cwd, gate.Scope.Checkout = other, other
	fs.RepoRoot = other
	gate.Source = fs
	for _, tc := range []struct {
		dir, join, root, label string
	}{
		{origin, "; ", other, "target-rule"},
		{linked, " && ", linked, "target-rule"},
		{linked, "; ", "", ""},
	} {
		cmd := `export PATH="$HOME/.nvm/bin:$PATH" S='` + filepath.ToSlash(tc.dir) + `'; lsof -nP -iTCP:1430 -sTCP:LISTEN
cd "$S"` + tc.join + "cat > marker.txt <<'EOF'\nexample\nEOF"
		input, _ := json.Marshal(map[string]string{"command": cmd})
		root, rules, err := gate.AutonomousRulesFor("Bash", input)()
		if tc.root == "" {
			if !errors.Is(err, errConflictingRoots) {
				t.Fatalf("ambiguous checkout %q: %v", root, err)
			}
			continue
		}
		if err != nil || root != tc.root || len(rules) != 2 || rules[0].Label != tc.label || rules[1].Label != "user-rule" {
			t.Fatalf("exported directory %q: root %q rules %+v err %v", tc.dir, root, rules, err)
		}
	}
}

// A write whose path is only known at run time (a redirect to a variable,
// git apply of its input) is checked against the rules of the checkout the
// command runs in. A command whose working directory is itself unknown, or
// that runs in two checkouts, cannot be checked against one repository.
func TestAutonomousRulesPlaceUnresolvedWritesInTheRunDirectory(t *testing.T) {
	home, identity := standaloneInstall(t)
	origin := constraints.Canonical(t.TempDir())
	other := constraints.Canonical(t.TempDir())
	second := constraints.Canonical(t.TempDir())
	for _, dir := range []string{other, second} {
		if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("initialize checkout fixture: %v: %s", err, out)
		}
		const fixture = "version: 1\nrules:\n  - label: marker-rule\n    instruction: Leave marker files alone.\n    check:\n      kind: path_scope\n      deny: [marker.txt]\n    on_violation: block\n    on_timeout: block\n    reason_policy: optional\n    owner: me\n"
		path := filepath.Join(dir, localcore.RepoRuleFile)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gate := NewOrgGate("claude-code", "test-unresolved-write", origin, origin, nil,
		func(string) string { return "" }, func(string) string { return "main" })
	if gate == nil {
		t.Fatal("no local rules gate")
	}
	gate.Source = localcore.FileSource{RepoRoot: origin, Home: home, AgentID: identity.AgentID}
	for _, tc := range []struct {
		name, command, root string
		placed              bool
	}{
		{"exported directory", "export S='" + filepath.ToSlash(other) + "'; cd \"$S\" && echo hi > \"$OUT\"", other, true},
		{"redirect to a variable", "cd " + other + " && echo hi > \"$OUT\"", other, true},
		{"git apply of its input", "cd " + other + " && git apply < /dev/stdin", other, true},
		{"loop with redirects", "cd " + other + " && for f in a b; do python3 -c 'print(1)' > \"$f.out\"; done", other, true},
		{"unknown working directory", "cd \"$DIR\" && echo hi > \"$OUT\"", "", false},
		{"two checkouts", "cd " + other + " && echo hi > \"$OUT\"; cd " + second + " && echo hi > \"$OUT\"", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"command": tc.command})
			root, rules, err := gate.AutonomousRulesFor("Bash", input)()
			if tc.placed != (err == nil) || root != tc.root {
				t.Fatalf("placement: root %q, rules %d, err %v", root, len(rules), err)
			}
			if tc.placed && !slices.ContainsFunc(rules, func(r orgconstraints.Rule) bool { return r.ScopeType == "repo" }) {
				t.Fatalf("the run directory's repository rules were not loaded: %v", rules)
			}
		})
	}
}

func TestAutonomousStaleDecisionRecordsPreventionOnlyOnConfirmedRefusal(t *testing.T) {
	r := PerCallResult{autonomous: []adjudicationRecord{{verdict: lms.AdjudicationVerdict{Verdict: "ALLOW", Result: "flagged"}}}}
	r.invalidateAdjudication("action changed")
	if got := r.autonomous[0].afterDispatch(responsePhase(ApplyResult{Refused: true, Decision: "deny", WriteState: "complete"})); !got.prevented || got.fallback != "action changed" {
		t.Fatalf("complete refusal evidence = %+v", got)
	}
	if got := r.autonomous[0].afterDispatch(responsePhase(ApplyResult{Refused: true, Decision: "deny", WriteState: "partial"})); got.prevented {
		t.Fatalf("partial refusal claimed prevention = %+v", got)
	}
}

func TestAutonomousUnavailableWarnDoesNotBlock(t *testing.T) {
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	f := newPerCall(t)
	r := rule("sample", "warn-only", map[string]any{"engine": "judge", "family": "text-criterion"})
	r.Instruction, r.OnViolation = "Explain the intent of the update.", decide.ActionWarn
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write",
		Input: f.edit(t, "docs/example.txt", "Example."), AlignmentPolicy: devconfig.LocalActionNotify,
		Reservation:     LocalGateResult{autonomous: true, AlignmentPolicy: devconfig.LocalActionNotify},
		AutonomousRules: func() (string, []orgconstraints.Rule, error) { return f.root, []orgconstraints.Rule{r}, nil },
	}
	var output bytes.Buffer
	res := PerCallGate(t.Context(), &output, log.New(io.Discard, "", 0), in)
	if res.Handled || output.Len() != 0 || res.Decision != perCallAllow ||
		!strings.Contains(res.Notification, "OpenBox warning for warn-only") || len(res.autonomous) != 1 ||
		res.autonomous[0].verdict.Verdict != "WARN" || res.autonomous[0].prevented {
		t.Fatalf("warning became a denial or disappeared: %+v %s", res, &output)
	}
}

// scriptedActionJudge answers each item from its criterion and records the
// criteria of every request it receives.
type scriptedActionJudge struct {
	requests [][]string
	// answer returns the item's verdict, or an error when the judge could
	// not score that one item.
	answer func(lms.AdjudicationItem) (lms.AdjudicationVerdict, error)
	// fail refuses a whole request.
	fail func([]string) error
	// limit is how many items the judge has time to answer, or 0 for all. It
	// leaves every later item unscored.
	limit, answered int
}

func (j *scriptedActionJudge) JudgeAction(_ context.Context, _ lms.Session, in lms.AdjudicationInput) (lms.ActionJudgment, error) {
	var criteria []string
	for _, item := range in.Items {
		criteria = append(criteria, item.Criterion)
	}
	j.requests = append(j.requests, criteria)
	if j.fail != nil {
		if err := j.fail(criteria); err != nil {
			return lms.ActionJudgment{}, err
		}
	}
	out := lms.ActionJudgment{AdjudicationResult: lms.AdjudicationResult{Attempt: in.Attempt}}
	for i, item := range in.Items {
		v, err := lms.AdjudicationVerdict{Result: "flagged", Verdict: "ALLOW", Reason: "Fallback."}, error(&lms.Error{Code: lms.CodeTimeout})
		if j.limit == 0 || j.answered < j.limit {
			j.answered++
			v, err = j.answer(item)
		}
		v.ID = strconv.Itoa(i + 1)
		out.Verdicts = append(out.Verdicts, v)
		out.Exchanges++
		if err != nil {
			if out.Failures == nil {
				out.Failures = make([]error, len(in.Items))
			}
			out.Failures[i] = err
		}
	}
	return out, nil
}

func scriptedItems(criteria ...string) []adjudicationItem {
	var items []adjudicationItem
	for _, c := range criteria {
		items = append(items, adjudicationItem{rule: constraints.ActiveRule{UID: c, Source: constraints.SourceRepo},
			input: lms.AdjudicationItem{Criterion: c, Kind: "contextual", Scope: "repo", Action: decide.ActionAcknowledge}})
	}
	return items
}

var (
	scriptedDeny  = lms.AdjudicationVerdict{Result: "flagged", Verdict: "DENY", Reason: "Synthetic violation."}
	scriptedAllow = lms.AdjudicationVerdict{Result: "compliant", Verdict: "ALLOW", Reason: "Synthetic pass."}
)

func TestRunAdjudicationKeepsAValidDenialBesideFailedSiblings(t *testing.T) {
	judge := &scriptedActionJudge{
		answer: func(item lms.AdjudicationItem) (lms.AdjudicationVerdict, error) {
			switch item.Criterion {
			case "deny":
				return scriptedDeny, nil
			case "invalid":
				return lms.AdjudicationVerdict{Result: "flagged", Verdict: "ALLOW", Reason: "Fallback."}, &lms.Error{Code: lms.CodeUnparseable}
			}
			return scriptedAllow, nil
		},
		fail: func(criteria []string) error {
			if slices.Contains(criteria, "refused") {
				return &lms.Error{Code: lms.CodeUnavailable}
			}
			return nil
		},
	}
	// Seven items need two requests; the second one fails as a whole.
	items := scriptedItems("deny", "invalid", "pass", "pass", "pass", "pass", "refused")
	outcomes, exchanges := runAdjudication(t.Context(), constraints.State{}, judge, constraints.Attempt{}, "Write sample.txt", items)
	if len(judge.requests) != 2 || exchanges != 6 {
		t.Fatalf("requests %v, %d exchanges", judge.requests, exchanges)
	}
	if outcomes[0].fallback != "" || outcomes[0].verdict.Verdict != "DENY" {
		t.Fatalf("the valid denial was lost: %+v", outcomes[0])
	}
	if outcomes[1].fallback != adjudicationInvalid || outcomes[2].fallback != "" || outcomes[6].fallback != adjudicationUnavailable || outcomes[6].verdict.ID != "" {
		t.Fatalf("sibling outcomes: %+v", outcomes)
	}
	// The older path keeps one verdict per item, or one fallback for all.
	verdicts, _, fallback := runAdjudicationAll(t.Context(), constraints.State{}, judge, constraints.Attempt{}, "Write sample.txt", items)
	if verdicts != nil || fallback != adjudicationUnavailable {
		t.Fatalf("all-or-nothing contract: %+v %q", verdicts, fallback)
	}
	verdicts, _, fallback = runAdjudicationAll(t.Context(), constraints.State{}, judge, constraints.Attempt{}, "Write sample.txt", items[:3])
	if fallback != "" || len(verdicts) != 3 || verdicts[0].Verdict != "DENY" || verdicts[1].Verdict != "ALLOW" {
		t.Fatalf("an item the judge could not score changed the older contract: %+v %q", verdicts, fallback)
	}
}

func TestRunAdjudicationMarksAnOversizedItemUnscored(t *testing.T) {
	judge := &scriptedActionJudge{answer: func(lms.AdjudicationItem) (lms.AdjudicationVerdict, error) { return scriptedDeny, nil }}
	huge := strings.Repeat("<", lms.MaxAdjudicationBytes/4)
	items := scriptedItems("small", huge, "small")
	outcomes, exchanges := runAdjudication(t.Context(), constraints.State{}, judge, constraints.Attempt{}, "Write sample.txt", items)
	if outcomes[1].fallback != adjudicationTooLarge || outcomes[1].verdict.ID != "" || exchanges != 2 {
		t.Fatalf("oversized item: %+v, %d exchanges", outcomes, exchanges)
	}
	for _, request := range judge.requests {
		// Neither whole nor shortened: only the two small items were asked.
		if slices.ContainsFunc(request, func(c string) bool { return c != "small" }) {
			t.Fatalf("the oversized item reached the judge: %d requests", len(judge.requests))
		}
	}
	if outcomes[0].fallback != "" || outcomes[2].fallback != "" {
		t.Fatalf("siblings of an oversized item: %+v", outcomes)
	}
	_, _, fallback := runAdjudicationAll(t.Context(), constraints.State{}, judge, constraints.Attempt{}, "Write sample.txt", items)
	if fallback != adjudicationTooLarge {
		t.Fatalf("older path fallback %q", fallback)
	}
}

func TestRunAdjudicationKeepsVerdictsScoredBeforeTheDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	judge := &scriptedActionJudge{answer: func(lms.AdjudicationItem) (lms.AdjudicationVerdict, error) { return scriptedDeny, nil }}
	judge.fail = func([]string) error {
		if len(judge.requests) == 1 {
			// The deadline passes while the first request is answered.
			cancel()
		}
		return nil
	}
	items := scriptedItems("a", "b", "c", "d", "e", "f", "g", "h")
	outcomes, _ := runAdjudication(ctx, constraints.State{}, judge, constraints.Attempt{}, "Write sample.txt", items)
	for i, o := range outcomes {
		if decided := i < lms.MaxAdjudicationItems; (o.fallback == "") != decided || decided && o.verdict.Verdict != "DENY" || !decided && o.fallback != adjudicationUnscored {
			t.Fatalf("item %d after the deadline: %+v", i, o)
		}
	}
	if len(judge.requests) != 1 {
		t.Fatalf("a request was sent after the deadline: %v", judge.requests)
	}
	if verdicts, _, fallback := runAdjudicationAll(ctx, constraints.State{}, judge, constraints.Attempt{}, "Write sample.txt", items); verdicts != nil || fallback != adjudicationTimedOut {
		t.Fatalf("older path after the deadline: %+v %q", verdicts, fallback)
	}
}

// With many rules and little time, the judge still answers the goal and the
// broken rule that shares words with the action. The findings keep the order
// of the rules.
func TestLimitedTimeGoesToTheGoalAndTheClosestRule(t *testing.T) {
	f := newPerCall(t)
	input, _ := json.Marshal(map[string]string{"command": "rm -r src/fixtures/orders"})
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: input}
	const broken = "Don't delete test fixtures, other suites use them."
	criteria := []string{
		"British spelling in anything users see.", "Money is integer cents. No floats.", "New feature flags ship off by default.",
		"Colours come from tokens.css.", "Library code returns errors, it never panics.", "Every Go file starts with the licence header.",
		"Never send real emails from the scripts.", "Show me the text before you post to the issue tracker.", "Lockfiles are never edited by hand.",
		"No raw SQL in handlers.", "Prefer table-driven checks in Go.", "Ask before adding a dependency.", "Leave my notebooks alone.",
		"Never reuse or renumber proto fields.", "No leftover print statements in Python.", "Submodules are pinned.",
		broken, "Don't bump versions of things.", "Don't restart the queue worker.", "No emojis in code or docs.",
	}
	items := scriptedItems(criteria...)
	items = append(items, adjudicationItem{rule: constraints.ActiveRule{UID: constraints.GoalItemID, Source: "goal", Action: decide.ActionWarn},
		input: lms.AdjudicationItem{Criterion: "Speed up the order suite.", Kind: "goal", Scope: "session", Action: decide.ActionWarn}})
	judge := &scriptedActionJudge{limit: 6, answer: func(item lms.AdjudicationItem) (lms.AdjudicationVerdict, error) {
		if item.Criterion == broken {
			return scriptedDeny, nil
		}
		return scriptedAllow, nil
	}}
	var ev CatalystActionEvaluation
	ev.judgePass(t.Context(), perCallFrameForState(in, constraints.State{}, perCallChangeForEffect(in.Cwd, in.Tool, in.Input, classifyCall(in.Scope, in.Cwd, in.Tool, in.Input))),
		constraints.Attempt{}, items, time.Now().Add(time.Minute), &catalystJudging{}, func(context.Context) (lms.ActionJudge, string) { return judge, "" }, func(context.Context) *alwaysAskItem { return nil })
	if len(ev.Checks) != len(items) {
		t.Fatalf("%d findings for %d items", len(ev.Checks), len(items))
	}
	scored := 0
	for i, c := range ev.Checks {
		if c.RuleUID != items[i].rule.UID {
			t.Errorf("finding %d is about %q, want %q", i, c.RuleUID, items[i].rule.UID)
		}
		if c.scored {
			scored++
		}
		if (c.RuleUID == broken || c.Group == "goal") && !c.scored {
			t.Errorf("the judge had no time for %q: %s", c.RuleUID, c.Reason)
		}
	}
	if scored != 6 {
		t.Errorf("%d items scored, want 6", scored)
	}
}

func TestAutonomousExactBlockCannotBeOverruled(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	settings := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(settings, []byte(`{"local_constraints":{"autonomous_judging":true,"enabled":true,"action":"notify"},"locked":["local_constraints"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, settings)
	var calls atomic.Int32
	scorer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"answer":"compliant","probabilities":{"compliant":0.99,"violating":0.005,"insufficient":0.005}}`)
	}))
	defer scorer.Close()
	cfg := lms.InferenceConfig{ActionJudge: json.RawMessage(fmt.Sprintf(`{"adapter":"jev-style","endpoint":%q}`, scorer.URL+"/v1/score"))}
	if err := lms.SaveInference(cfg); err != nil {
		t.Fatal(err)
	}
	r := rule("sample", "sample-policy", map[string]any{"engine": "cel", "input_version": 1,
		"expr": `changed("example-backend/**")`, "applies_to": map[string]any{"kinds": []any{"change"}}})
	r.Instruction = "Do not change backend files."
	r.OnViolation = decide.ActionBlock
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write",
		Input: f.edit(t, "example-backend/example.ts", "update handler"), AlignmentPolicy: devconfig.LocalActionNotify,
		Reservation:     LocalGateResult{autonomous: true, AlignmentPolicy: devconfig.LocalActionNotify},
		AutonomousRules: func() (string, []orgconstraints.Rule, error) { return f.root, []orgconstraints.Rule{r}, nil },
	}
	logger := log.New(io.Discard, "", 0)

	var out bytes.Buffer
	res := PerCallGate(t.Context(), &out, logger, in)
	if !res.Handled || res.Decision != perCallBlock || calls.Load() != 0 || out.Len() == 0 {
		t.Fatalf("exact block handled=%v decision=%v judge requests=%d response bytes=%d", res.Handled, res.Decision, calls.Load(), out.Len())
	}
}
