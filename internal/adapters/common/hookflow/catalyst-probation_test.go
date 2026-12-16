package hookflow

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

func inProbation(r orgconstraints.Rule) orgconstraints.Rule {
	r.Status = constraints.RuleProbation
	return r
}

// probationRow is the trace row of rule uid in the only Catalyst record in dir.
func probationRow(t *testing.T, dir, uid string) Considered {
	t.Helper()
	recs := catalystTraceRecords(t, dir)
	if len(recs) == 0 {
		t.Fatal("no Catalyst record")
	}
	rows := recs[len(recs)-1].detail.Considered
	i := slices.IndexFunc(rows, func(c Considered) bool { return c.RuleUID == uid && c.Method != "scope" && c.Method != "class" })
	if i < 0 {
		t.Fatalf("rule %s not evaluated: %+v", uid, rows)
	}
	return rows[i]
}

// A rule in probation is evaluated on the Catalyst path and the action goes
// ahead with exactly the verdict and the note it gets with no such rule: the
// finding is a quiet advisory record of what the rule would have stopped.
// Exact, legacy path-scope and CEL rules alike; armed, the same rule denies.
func TestCatalystProbationExactRuleStopsNothing(t *testing.T) {
	pathScope := rule("r-forbidden", "no-forbidden", map[string]any{"kind": "path_scope", "deny": []any{"example-backend/**"}})
	for _, base := range []orgconstraints.Rule{backendRule, pathScope} {
		t.Run(base.Label, func(t *testing.T) {
			f := newPerCall(t)
			t.Setenv(devconfig.EnvContentCapture, "1")
			dir := withTraceDir(t)
			evaluate := func(rules ...orgconstraints.Rule) CatalystActionEvaluation {
				in := PerCallInput{Scope: f.scope, Activity: NewTraceActivity(f.scope.Provider, "PreToolUse"), Cwd: f.root, Tool: "Write",
					Input: f.edit(t, "example-backend/file.txt", "example"), Rules: rules}
				return EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
			}
			clean := evaluate()
			if armed := evaluate(base); armed.Verdict != catalystDeny {
				t.Fatalf("the active rule did not deny: %+v", armed)
			}
			ev := evaluate(inProbation(base))
			if ev.Verdict != clean.Verdict || ev.Reason != clean.Reason || ev.NonOverridable {
				t.Fatalf("probation changed the outcome: %q %q, want %q %q", ev.Verdict, ev.Reason, clean.Verdict, clean.Reason)
			}
			row := probationRow(t, dir, base.RuleUID)
			if !row.Probation || !row.WouldStop || !row.Quiet || row.Result != "advisory" || row.RevisionUID != base.RuleRevisionUID || row.CheckRevisionUID == "" {
				t.Fatalf("probation row = %+v", row)
			}
			if !strings.HasSuffix(row.Reason, probationSuffix) {
				t.Fatalf("recorded reason %q does not say the rule is in probation", row.Reason)
			}
		})
	}
}

// A rule the organization marks probation stops nothing on the Catalyst
// path and tells the agent nothing. The pass checks session, repository and
// personal rules only, so an organization or group rule in probation leaves
// the verdict and the agent's note exactly as they are with no such rule,
// and adds no row naming it. (The session-start rule list does not name it
// either: orgconstraints TestContextBlockDoesNotNameProbation.)
func TestCatalystOrganizationRuleInProbationStopsNothing(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	dir := withTraceDir(t)
	evaluate := func(rules ...orgconstraints.Rule) CatalystActionEvaluation {
		in := PerCallInput{Scope: f.scope, Activity: NewTraceActivity(f.scope.Provider, "PreToolUse"), Cwd: f.root, Tool: "Write",
			Input: f.edit(t, "example-backend/file.txt", "example"), Rules: rules}
		return EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	}
	clean := evaluate()
	for _, scope := range []string{constraints.SourceOrg, constraints.SourceGroup} {
		r := inProbation(backendRule)
		r.ScopeType = scope
		ev := evaluate(r)
		if ev.Verdict != clean.Verdict || ev.Reason != clean.Reason || ev.NonOverridable {
			t.Fatalf("%s rule in probation changed the outcome: %q %q, want %q %q", scope, ev.Verdict, ev.Reason, clean.Verdict, clean.Reason)
		}
		if slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool { return c.RuleUID == r.RuleUID }) {
			t.Fatalf("%s rule in probation reached the agent's checks: %+v", scope, ev.Checks)
		}
		recs := catalystTraceRecords(t, dir)
		if slices.ContainsFunc(recs[len(recs)-1].detail.Considered, func(c Considered) bool { return c.RuleUID == r.RuleUID }) {
			t.Fatalf("%s rule in probation has a trace row: %+v", scope, recs[len(recs)-1].detail.Considered)
		}
	}
}

// A passing rule in probation is an evaluation that would have stopped
// nothing; an exact check that cannot evaluate would have denied, so it is
// recorded as undecided and would-stop, never as an evaluation.
func TestCatalystProbationRecordsPassesAndUnevaluatedChecks(t *testing.T) {
	f := newPerCall(t)
	dir := withTraceDir(t)
	evaluate := func(r orgconstraints.Rule, rel, content string) CatalystActionEvaluation {
		in := PerCallInput{Scope: f.scope, Activity: NewTraceActivity(f.scope.Provider, "PreToolUse"), Cwd: f.root, Tool: "Write",
			Input: f.edit(t, rel, content), Rules: []orgconstraints.Rule{inProbation(r)}}
		return EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	}
	passing := rule("r-pass", "never-matches", map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("nowhere/**")`,
		"applies_to": map[string]any{"kinds": []any{"change"}}})
	if ev := evaluate(passing, "src/a.go", "package a"); ev.Verdict != catalystAllow {
		t.Fatalf("verdict %+v", ev)
	}
	if row := probationRow(t, dir, "r-pass"); row.Result != "ok" || row.WouldStop || !row.Probation {
		t.Fatalf("pass row = %+v", row)
	}
	if ev := evaluate(brokenRule, "src/a.go", "package a"); ev.Verdict != catalystAllow || ev.NonOverridable {
		t.Fatalf("an unevaluable rule in probation stopped the call: %+v", ev)
	}
	if row := probationRow(t, dir, "r-broken"); row.Result != "unsure" || !row.WouldStop || row.Quiet {
		t.Fatalf("unevaluated row = %+v", row)
	}
}

// A judged rule in probation costs a judge call, and its violation, which
// would have asked, stops nothing and is not told to the agent; an undecided
// answer that would have asked is recorded as undecided and would-stop.
func TestCatalystProbationJudgedRuleIsEvaluated(t *testing.T) {
	for _, tc := range []struct {
		answer, result string
		wouldStop      bool
	}{
		{"violating", "advisory", true},
		{"insufficient", "unsure", true},
		{"compliant", "ok", false},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			f := newPerCall(t)
			t.Setenv(devconfig.EnvContentCapture, "1")
			dir := withTraceDir(t)
			scores := catalystJevAnswers(t, func(string) string { return tc.answer })
			r := rule("judged-rule", "plan-first", map[string]any{"engine": "judge", "criterion": "Plan the work with a definition of done"})
			r.OnViolation = "acknowledge"
			evaluate := func(rules ...orgconstraints.Rule) CatalystActionEvaluation {
				in := PerCallInput{Scope: f.scope, Activity: NewTraceActivity(f.scope.Provider, "PreToolUse"), Cwd: f.root, Tool: "Write",
					Input: f.edit(t, "notes.go", "package notes"), Rules: rules}
				return EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
			}
			clean := evaluate()
			ev := evaluate(inProbation(r))
			if scores.Load() == 0 {
				t.Fatal("the judged rule in probation was not evaluated")
			}
			if ev.Verdict != catalystAllow || ev.Reason != clean.Reason {
				t.Fatalf("probation changed the outcome: %+v, want %q", ev, clean.Reason)
			}
			row := probationRow(t, dir, "judged-rule")
			if row.Result != tc.result || row.WouldStop != tc.wouldStop || !row.Probation {
				t.Fatalf("judged probation row = %+v", row)
			}
		})
	}
}

// Rules in probation are judged after the enforced ones, in a request of
// their own, and are skipped (recorded as skipped, never an evaluation) when
// the judge's time left is short, so they cannot cost an enforced rule its
// answer.
func TestCatalystProbationYieldsTheJudgeBudget(t *testing.T) {
	const active, probation = "Keep handlers small", "Name every exported symbol"
	setup := func(t *testing.T) (perCallFixture, string, *[]string, PerCallInput) {
		f := newPerCall(t)
		t.Setenv(devconfig.EnvContentCapture, "1")
		dir := withTraceDir(t)
		var mu sync.Mutex
		var asked []string
		catalystJevAnswers(t, func(q string) string {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, q)
			return "violating"
		})
		a := rule("r-active", "small-handlers", map[string]any{"engine": "judge", "criterion": active})
		a.OnViolation = "warn"
		p := inProbation(rule("r-probation", "named-exports", map[string]any{"engine": "judge", "criterion": probation}))
		p.OnViolation = "acknowledge"
		in := PerCallInput{Scope: f.scope, Activity: NewTraceActivity(f.scope.Provider, "PreToolUse"), Cwd: f.root, Tool: "Write",
			Input: f.edit(t, "notes.go", "package notes"), Rules: []orgconstraints.Rule{p, a}}
		return f, dir, &asked, in
	}
	t.Run("after the enforced rules", func(t *testing.T) {
		_, dir, asked, in := setup(t)
		EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
		first := slices.IndexFunc(*asked, func(q string) bool { return strings.Contains(q, active) })
		last := slices.IndexFunc(*asked, func(q string) bool { return strings.Contains(q, probation) })
		if first < 0 || last < 0 || last < first {
			t.Fatalf("questions asked out of order: %q", *asked)
		}
		if row := probationRow(t, dir, "r-probation"); row.Result != "advisory" || !row.WouldStop {
			t.Fatalf("probation row = %+v", row)
		}
	})
	t.Run("skipped when time is short", func(t *testing.T) {
		_, dir, asked, in := setup(t)
		// The judge's deadline is the hook's less its reserve: here under the
		// floor the rules in probation need.
		ctx, cancel := context.WithTimeout(t.Context(), autonomousReserve+probationJudgeFloor-time.Second)
		defer cancel()
		ev := EvaluateCatalystAction(ctx, discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
		if slices.ContainsFunc(*asked, func(q string) bool { return strings.Contains(q, probation) }) {
			t.Fatalf("the rule in probation was judged with too little time left: %q", *asked)
		}
		if row := probationRow(t, dir, "r-active"); row.Result != "advisory" || row.Probation {
			t.Fatalf("the enforced rule was not judged: %+v", row)
		}
		row := probationRow(t, dir, "r-probation")
		if row.Result != "skipped" || row.WouldStop || !row.Probation {
			t.Fatalf("skipped probation row = %+v", row)
		}
		if strings.Contains(ev.Reason, "withheld") || strings.Contains(ev.Reason, probationNotJudged) {
			t.Fatalf("the skip reached the agent: %q", ev.Reason)
		}
	})
}

// A rule in probation binds nothing: the reviewed call proceeds with no
// output of its own, its note is the clean pass's, and an input the core
// rewrote still validates, as it does with no rule.
func TestCatalystProbationReviewBindsNothing(t *testing.T) {
	f := newPerCall(t)
	review := func(rules ...orgconstraints.Rule) (*CatalystReview, string) {
		in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "example-backend/file.txt", "example"),
			AutonomousRules: func() (string, []orgconstraints.Rule, error) { return f.root, rules, nil }}
		var out bytes.Buffer
		security := RuntimeATRDecision{Final: atr.VerdictAllow}
		return ReviewCatalystAttempt(t.Context(), &out, discard(), in, &security), out.String()
	}
	clean, cleanOut := review()
	r, out := review(inProbation(backendRule))
	if clean == nil || r == nil || out != cleanOut || out != "" || r.reason != clean.reason {
		t.Fatalf("probation output %q / %v differs from the clean pass %q / %v", out, r, cleanOut, clean)
	}
	updated := f.edit(t, "example-backend/file.txt", "rewritten")
	if !r.validate(t.Context(), updated) || !clean.validate(t.Context(), updated) {
		t.Fatal("a rule in probation bound the call to its original input")
	}
}
