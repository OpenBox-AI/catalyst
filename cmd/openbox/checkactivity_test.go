package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// fxCheck is one evaluated check of a fixture Catalyst call, as the hook
// writes it: the check (checks[]) and its considered row at the same index.
type fxCheck struct {
	group, rule, method, verdict, result string
	fallback, skipped, quiet, advisory   bool
	// grade is an organization row's: "unknown" when the rule could not
	// check the call.
	grade        string
	answer, band string
}

// The checks fixture calls are made of.
var (
	fxATROK      = fxCheck{group: "security", method: "atr", verdict: "ALLOW", result: "ok"}
	fxJevOK      = fxCheck{group: "security", method: "jev", verdict: "ALLOW", result: "ok"}
	fxGoalScope  = fxCheck{group: "goal", method: "scope", verdict: "ALLOW", result: "ok"}
	fxRepoScope  = fxCheck{group: "repo", method: "scope", verdict: "ALLOW", result: "ok"}
	fxGoalOK     = fxCheck{group: "goal", rule: "goal", method: "jev", verdict: "ALLOW", result: "ok"}
	fxPlanWarned = fxCheck{group: "repo", rule: "plan-first", method: "jev", verdict: "ALLOW", result: "advisory", advisory: true}
	// The judge read the action and could not decide a warn rule: kept in
	// the trace, not told to the agent.
	fxPlanQuiet = fxCheck{group: "repo", rule: "plan-first", method: "jev", verdict: "ALLOW", result: "advisory", advisory: true, fallback: true, quiet: true, answer: "insufficient", band: "high"}
	// A judged rule with on_timeout: allow whose check timed out: the call
	// goes ahead with a warning.
	fxSlowTimedOut = fxCheck{group: "repo", rule: "slow-rule", method: "jev", verdict: "ALLOW", result: "advisory", advisory: true, fallback: true}
	fxNoBackend    = fxCheck{group: "repo", rule: "no-backend", method: "cel", verdict: "DENY", result: "breaks"}
	// The organization's threat-rule block list denied it: a security check.
	fxOrgATR = fxCheck{group: "security", rule: "ATR-2026-00042", method: "atr", verdict: "DENY", result: "breaks"}
	// Rules the organization pushes to this machine, organization and group
	// scope: organization policy. The organization gate records them
	// (fxOrgCall), never the Catalyst pass.
	fxOrgRuleOK     = fxCheck{group: "org", rule: "no-prod-credentials", method: "exact", result: "ok"}
	fxOrgRuleBroken = fxCheck{group: "org", rule: "no-prod-credentials", method: "exact", result: "breaks"}
	fxGroupRuleOK   = fxCheck{group: "group", rule: "ticket-first", method: "exact", result: "ok"}
)

// fxCall is one Catalyst per-call record.
func fxCall(at time.Time, session, invocation, verdict, digest string, checks ...fxCheck) trace.Record {
	var cs, considered []any
	for _, c := range checks {
		cs = append(cs, map[string]any{"group": c.group, "rule_uid": c.rule, "method": c.method, "verdict": c.verdict,
			"reason": "The " + c.method + " check returned " + c.verdict + ".", "fallback": c.fallback, "advisory": c.advisory, "skipped": c.skipped})
		considered = append(considered, map[string]any{"rule_uid": c.rule, "label": "", "source": c.group, "method": c.method,
			"result": c.result, "quiet": c.quiet, "answer": c.answer, "band": c.band})
	}
	detail := map[string]any{"tool": "Bash", "verdict": verdict, "checks": cs, "considered": considered, "judge": map[string]any{}}
	if digest != "" {
		detail["action_digest"] = digest
	}
	return trace.Record{TS: at, Provider: "claude-code", SessionID: session, HookInvocationID: invocation,
		Stage: trace.StagePerCall, Outcome: "catalyst", Detail: detail}
}

// fxOrgCall is the organization gate's per-call record of the same call:
// one considered row per organization or group rule that applied, and the
// call's final verdict.
func fxOrgCall(at time.Time, session, invocation, verdict string, rows ...fxCheck) trace.Record {
	considered := []any{}
	for _, c := range rows {
		row := map[string]any{"rule_uid": c.rule, "label": "", "source": c.group, "method": c.method, "result": c.result,
			"revision_uid": c.rule + "-rev", "quiet": c.quiet}
		if c.grade != "" {
			row["grade"] = c.grade
		}
		considered = append(considered, row)
	}
	return trace.Record{TS: at, Provider: "claude-code", SessionID: session, HookInvocationID: invocation, Stage: trace.StagePerCall,
		Outcome: hookflow.OrgPerCallOutcome, Detail: map[string]any{"tool": "Edit", "verdict": verdict, "coverage": "complete", "considered": considered}}
}

// fxAsked is the finding a held call asked about.
func fxAsked(at time.Time, session, invocation, ref, rule string) trace.Record {
	return trace.Record{TS: at, Provider: "claude-code", SessionID: session, HookInvocationID: invocation, Stage: trace.StageDecisionFinding,
		Outcome: "block", Detail: map[string]any{"finding_ref": ref, "category": "rule", "rule_id": rule, "decision_required": true, "route": "chat"}}
}

func fxDeclined(at time.Time, session, ref string) trace.Record {
	return trace.Record{TS: at, Provider: "claude-code", SessionID: session, HookInvocationID: "prompt-" + ref, Stage: trace.StageDecisionResponse,
		Outcome: "developer_declined", Detail: map[string]any{"finding_ref": ref, "actor": "developer", "channel": "chat"}}
}

func fxReleased(at time.Time, session, invocation, ref string) trace.Record {
	return trace.Record{TS: at, Provider: "claude-code", SessionID: session, HookInvocationID: invocation, Stage: trace.StageDecisionRetry,
		Outcome: "authorized", Detail: map[string]any{"finding_ref": ref, "decided_by": "developer", "channel": "chat"}}
}

// activityFixture is a trace whose counts are known: eight checked calls and
// a released retry. The expected figures are activityFixtureWant.
func activityFixture(at func() time.Time) []trace.Record {
	return []trace.Record{
		// 1: nothing said; the goal checked it, and the organization gate's
		// record of the same call has two organization rules that passed.
		fxCall(at(), "sess-cat", "inv-1", "ALLOW", "d-ls", fxATROK, fxJevOK, fxGoalOK, fxRepoScope),
		fxOrgCall(at(), "sess-cat", "inv-1", "ALLOW", fxOrgRuleOK, fxGroupRuleOK),
		// 2: a warn rule's finding reached the agent.
		fxCall(at(), "sess-cat", "inv-2", "ALLOW", "d-plan", fxATROK, fxJevOK, fxGoalScope, fxPlanWarned),
		// 3: an undecided finding kept quiet: nothing said.
		fxCall(at(), "sess-cat", "inv-3", "ALLOW", "d-plan2", fxATROK, fxJevOK, fxGoalScope, fxPlanQuiet),
		// 4 and 5: a block rule held the same action twice in one session.
		fxCall(at(), "sess-cat", "inv-4", "DENY", "d-backend", fxATROK, fxJevOK, fxGoalScope, fxNoBackend),
		fxAsked(at(), "sess-cat", "inv-4", "F-4", "no-backend"),
		fxCall(at(), "sess-cat", "inv-5", "DENY", "d-backend", fxATROK, fxJevOK, fxGoalScope, fxNoBackend),
		fxAsked(at(), "sess-cat", "inv-5", "F-5", "no-backend"),
		// The developer released the second hold; the retry that ran is not
		// another call, and not a third hold.
		fxCall(at(), "sess-cat", "inv-5r", "DENY", "d-backend", fxATROK, fxJevOK, fxGoalScope, fxNoBackend),
		fxReleased(at(), "sess-cat", "inv-5r", "F-5"),
		// 6: a timed-out judged rule that allows on timeout: one undecided,
		// passed, with a warning.
		fxCall(at(), "sess-cat", "inv-6", "ALLOW", "d-slow", fxATROK, fxJevOK, fxGoalScope, fxSlowTimedOut),
		// 7: the organization's block list (a security check) denied it, so
		// the organization gate never saw it.
		fxCall(at(), "sess-cat", "inv-7", "DENY", "d-curl", fxOrgATR, fxJevOK, fxGoalScope, fxRepoScope),
		// 8: Catalyst let it through and Core held it on an organization
		// rule: one call, held, counted once.
		fxCall(at(), "sess-cat", "inv-8", "ALLOW", "d-env", fxATROK, fxJevOK, fxGoalScope, fxRepoScope),
		fxOrgCall(at(), "sess-cat", "inv-8", "DENY", fxOrgRuleBroken),
	}
}

var activityFixtureWant = struct {
	groups []checkActivityGroup
	rules  []checkActivityRule
}{
	groups: []checkActivityGroup{
		{Group: "all", Checked: 8, NothingSaid: 2, Noted: 2, Held: 4},
		{Group: "rules", Checked: 5, NothingSaid: 1, Noted: 2, Held: 2},
		{Group: "goal", Checked: 1, NothingSaid: 1},
		{Group: "security", Checked: 8, NothingSaid: 7, Held: 1},
		{Group: "org_policy", Checked: 2, NothingSaid: 1, Held: 1},
	},
	rules: []checkActivityRule{
		{Check: "repo", Rule: "no-backend", Evaluated: 2, Repeated: 1},
		{Check: "repo", Rule: "plan-first", Evaluated: 2, Undecided: 1, UndecidedPassed: 1},
		{Check: "repo", Rule: "slow-rule", Evaluated: 1, Undecided: 1, UndecidedPassed: 1},
	},
}

func minuteClock(start time.Time) func() time.Time {
	n := 0
	return func() time.Time { n++; return start.Add(time.Duration(n) * time.Minute) }
}

// On a fixture trace with known counts, the figures are exactly those counts
// per check group, and the hints name the rules behind them.
func TestCheckActivityCountsAFixtureTrace(t *testing.T) {
	asOf := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	v := summarizeCheckActivity(activityFixture(minuteClock(asOf.Add(-3*time.Hour))), asOf.AddDate(0, 0, -7), asOf, 7)
	if v == nil {
		t.Fatal("no figures")
	}
	if !reflect.DeepEqual(v.Groups, activityFixtureWant.groups) {
		t.Errorf("groups =\n%+v\nwant\n%+v", v.Groups, activityFixtureWant.groups)
	}
	if !reflect.DeepEqual(v.Rules, activityFixtureWant.rules) {
		t.Errorf("rules =\n%+v\nwant\n%+v", v.Rules, activityFixtureWant.rules)
	}
}

func TestChecksReportAndQualityCardCountGapsWithoutToolCalls(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	gap := trace.Record{TS: now, Stage: "notice.gap", Detail: map[string]any{"source": "observation"}}
	older := gap
	older.TS = since.Add(-time.Minute)
	line, err := json.Marshal(gap)
	if err != nil || !checksPrefilter(line) || !qualityPrefilter(line) {
		t.Fatal("report and quality card must admit gap records")
	}
	v := summarizeCheckActivity([]trace.Record{gap, older, gap}, since, now, 7)
	if v == nil || v.Gaps["observation"] != 2 || len(v.Groups) != 0 {
		t.Fatalf("unexpected gap-only activity: %+v", v)
	}
	var out bytes.Buffer
	printCheckActivity(&out, v)
	if !strings.Contains(out.String(), "observation") {
		t.Fatal(out.String())
	}
}

// The organization gate's record joins its call's Catalyst record by the
// hook invocation: the call counts once in "all", held when either record
// held it, and its organization rows count under organization policy only.
// A call only the organization gate recorded still counts; a record with no
// invocation is a call of its own.
func TestCheckActivityJoinsTheOrganizationRecordToItsCall(t *testing.T) {
	asOf := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	at := minuteClock(asOf.Add(-time.Hour))
	undecided := fxCheck{group: "group", rule: "ticket-first", method: "judged", result: "unsure", grade: "unknown"}
	recs := []trace.Record{
		// a: Catalyst let it through, Core held it on an organization rule.
		fxCall(at(), "s", "inv-a", "ALLOW", "d-a", fxATROK),
		fxOrgCall(at(), "s", "inv-a", "DENY", fxOrgRuleBroken),
		// b: only the organization gate recorded it; its rule could not check
		// the call and Core let it through.
		fxOrgCall(at(), "s", "inv-b", "ALLOW", undecided),
		// c: no organization rule applied.
		fxCall(at(), "s", "inv-c", "ALLOW", "d-c", fxATROK),
		fxOrgCall(at(), "s", "inv-c", "ALLOW"),
	}
	v := summarizeCheckActivity(recs, asOf.AddDate(0, 0, -7), asOf, 7)
	if v == nil {
		t.Fatal("no figures")
	}
	wantGroups := []checkActivityGroup{
		{Group: "all", Checked: 3, NothingSaid: 2, Held: 1},
		{Group: "security", Checked: 2, NothingSaid: 2},
		{Group: "org_policy", Checked: 2, NothingSaid: 1, Held: 1},
	}
	if !reflect.DeepEqual(v.Groups, wantGroups) {
		t.Errorf("groups =\n%+v\nwant\n%+v", v.Groups, wantGroups)
	}
	wantRules := []checkActivityRule{{Check: "group", Rule: "ticket-first", Evaluated: 1, Undecided: 1, UndecidedPassed: 1}}
	if !reflect.DeepEqual(v.Rules, wantRules) {
		t.Errorf("rules = %+v, want %+v", v.Rules, wantRules)
	}

	// Two records with no invocation cannot be joined: two calls.
	v = summarizeCheckActivity([]trace.Record{fxCall(at(), "s", "", "ALLOW", "", fxATROK), fxOrgCall(at(), "s", "", "ALLOW", fxOrgRuleOK)},
		asOf.AddDate(0, 0, -7), asOf, 7)
	if v == nil || v.Groups[0].Group != "all" || v.Groups[0].Checked != 2 {
		t.Fatalf("records with no invocation = %+v", v)
	}

	// The organization record is read by the activity figures only: the
	// readers of the Catalyst record alone (goal coverage, probation) skip it.
	org := fxOrgCall(at(), "s", "inv-d", "DENY", fxOrgRuleBroken)
	if _, ok := catalystCallOf(org); ok {
		t.Fatal("the Catalyst record reader took the organization record")
	}
	line, err := json.Marshal(org)
	if err != nil {
		t.Fatal(err)
	}
	if !activityPrefilter(line) || !checksPrefilter(line) || !qualityPrefilter(line) {
		t.Fatalf("a prefilter drops the organization record: %s", line)
	}
}

// A timed-out judged rule is one undecided check, and the call passed.
func TestCheckActivityTimedOutRuleIsOneUndecidedPassed(t *testing.T) {
	asOf := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	recs := []trace.Record{fxCall(asOf.Add(-time.Hour), "s", "i", "ALLOW", "d", fxATROK, fxJevOK, fxSlowTimedOut)}
	v := summarizeCheckActivity(recs, asOf.AddDate(0, 0, -7), asOf, 7)
	want := []checkActivityRule{{Check: "repo", Rule: "slow-rule", Evaluated: 1, Undecided: 1, UndecidedPassed: 1}}
	if v == nil || !reflect.DeepEqual(v.Rules, want) {
		t.Fatalf("rules = %+v, want %+v", v, want)
	}
}

// An undecided judged rule that holds asks; an undecided check that holds
// with no question blocks.
func TestCheckActivitySplitsUndecidedByWhatTheCallDid(t *testing.T) {
	asOf := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	at := minuteClock(asOf.Add(-time.Hour))
	judged := fxCheck{group: "repo", rule: "ask-rule", method: "jev", verdict: "DENY", result: "unsure", fallback: true}
	security := fxCheck{group: "security", method: "runtime", verdict: "DENY", result: "unsure", fallback: true}
	recs := []trace.Record{
		fxCall(at(), "s", "i1", "DENY", "d1", fxATROK, judged),
		fxAsked(at(), "s", "i1", "F-1", "ask-rule"),
		fxCall(at(), "s", "i2", "DENY", "d2", security),
	}
	v := summarizeCheckActivity(recs, asOf.AddDate(0, 0, -7), asOf, 7)
	want := []checkActivityRule{
		{Check: "repo", Rule: "ask-rule", Evaluated: 1, Undecided: 1, UndecidedAsked: 1},
		{Check: "security", Rule: "runtime", Evaluated: 1, Undecided: 1, UndecidedBlocked: 1},
	}
	if v == nil || !reflect.DeepEqual(v.Rules, want) {
		t.Fatalf("rules = %+v, want %+v", v.Rules, want)
	}
	if g := v.Groups[0]; g.Group != "all" || g.Held != 2 {
		t.Fatalf("all = %+v", g)
	}
}

// Two holds of a block rule the developer declined (the rule was right) are
// not repeated; two different commands held by one rule are not either.
func TestCheckActivityRepeatedHoldHint(t *testing.T) {
	asOf := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	since := asOf.AddDate(0, 0, -7)
	at := minuteClock(asOf.Add(-time.Hour))
	repeated := func(recs []trace.Record) int {
		t.Helper()
		v := summarizeCheckActivity(recs, since, asOf, 7)
		if v == nil {
			t.Fatal("no figures")
		}
		n := 0
		for _, r := range v.Rules {
			n += r.Repeated
		}
		return n
	}
	declined := []trace.Record{
		fxCall(at(), "s", "i1", "DENY", "d-rm", fxNoBackend),
		fxAsked(at(), "s", "i1", "F-1", "no-backend"),
		fxDeclined(at(), "s", "F-1"),
		fxCall(at(), "s", "i2", "DENY", "d-rm", fxNoBackend),
		fxAsked(at(), "s", "i2", "F-2", "no-backend"),
	}
	if n := repeated(declined); n != 0 {
		t.Errorf("declined holds: repeated %d", n)
	}
	different := []trace.Record{
		fxCall(at(), "s", "i3", "DENY", "d-one", fxNoBackend),
		fxCall(at(), "s", "i4", "DENY", "d-two", fxNoBackend),
	}
	if n := repeated(different); n != 0 {
		t.Errorf("two different commands: repeated %d", n)
	}
	// The same action in two sessions has two unrelated digests; the same
	// digest held in two sessions is not one session's repeat either.
	sessions := []trace.Record{
		fxCall(at(), "s1", "i5", "DENY", "d-x", fxNoBackend),
		fxCall(at(), "s2", "i6", "DENY", "d-x", fxNoBackend),
	}
	if n := repeated(sessions); n != 0 {
		t.Errorf("two sessions: repeated %d", n)
	}
	again := []trace.Record{
		fxCall(at(), "s", "i7", "DENY", "d-y", fxNoBackend),
		fxCall(at(), "s", "i8", "DENY", "d-y", fxNoBackend),
		fxCall(at(), "s", "i9", "DENY", "d-y", fxNoBackend),
	}
	if n := repeated(again); n != 2 {
		t.Errorf("one action held three times: repeated %d, want 2", n)
	}
}

// The often-undecided mark needs the noisy flag's volume.
func TestCheckActivityOftenUndecidedNeedsVolume(t *testing.T) {
	asOf := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	plan := fxCheck{group: "repo", rule: "plan-first", method: "jev", verdict: "ALLOW", result: "ok"}
	for _, tc := range []struct {
		name              string
		evaluated, unsure int
		want              bool
	}{
		{"one in five", 5, 1, true},
		{"none in five", 5, 0, false},
		{"four of four", 4, 4, false},
		{"one in six", 6, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := minuteClock(asOf.Add(-time.Hour))
			var recs []trace.Record
			for i := range tc.evaluated {
				c := plan
				if i < tc.unsure {
					c = fxPlanQuiet
				}
				recs = append(recs, fxCall(at(), "s", "", "ALLOW", "", c))
			}
			v := summarizeCheckActivity(recs, asOf.AddDate(0, 0, -7), asOf, 7)
			got := false
			for _, r := range v.Rules {
				got = got || r.OftenUndecided
			}
			if got != tc.want {
				t.Fatalf("often undecided = %v, want %v (%+v)", got, tc.want, v.Rules)
			}
		})
	}
}

// The figures cover at most the retained days and say so: a window longer
// than the trace is cut, and a record older than the retained days, still
// in an index that was not pruned, is not counted.
func TestCheckActivityWindowIsTheRetainedTrace(t *testing.T) {
	asOf := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	old := fxCall(asOf.AddDate(0, 0, -10), "s", "old", "DENY", "d", fxNoBackend)
	recent := fxCall(asOf.Add(-time.Hour), "s", "new", "ALLOW", "e", fxATROK)
	v := summarizeCheckActivity([]trace.Record{old, recent}, asOf.AddDate(0, 0, -30), asOf, 7)
	if v == nil {
		t.Fatal("no figures")
	}
	w := v.Window
	if !w.Short || w.Days != 7 || w.RequestedDays != 30 || w.RetainedDays != 7 || !w.From.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("window = %+v", w)
	}
	if v.Groups[0].Checked != 1 || v.Groups[0].Held != 0 {
		t.Fatalf("a record older than the retained days was counted: %+v", v.Groups)
	}
	var out bytes.Buffer
	printCheckActivity(&out, v)
	if !strings.Contains(out.String(), "The trace keeps 7 days, so these figures cover 7 days, not the 30 asked for.") {
		t.Fatalf("the short window is not said:\n%s", out.String())
	}
	// Within the retained days nothing is cut.
	if w := activityWindowOf(asOf.Add(-48*time.Hour), asOf, 7); w.Short || w.Days != 2 {
		t.Fatalf("48h window = %+v", w)
	}
	if w := activityWindowOf(asOf.AddDate(0, 0, -7), asOf, 7); w.Short || w.Days != 7 {
		t.Fatalf("7d window = %+v", w)
	}
}

// The hints are worded as hints and sit in their own section, apart from
// the answers and their wrong marks.
func TestCheckActivityWordingIsNotAVerdict(t *testing.T) {
	asOf := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	v := summarizeCheckActivity(activityFixture(minuteClock(asOf.Add(-3*time.Hour))), asOf.AddDate(0, 0, -7), asOf, 7)
	var out bytes.Buffer
	printCheckActivity(&out, v)
	text := out.String()
	if strings.Contains(strings.ToLower(text), "wrong") {
		t.Fatalf("the hints say wrong:\n%s", text)
	}
	for _, want := range []string{"Hints (to help tune a rule; they change no check and count toward nothing)", "repeated", "NOTHING SAID"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
}

// A Catalyst goal check that could not decide is a goal coverage gap.
func TestGoalCoverageCountsAnUndecidedCatalystGoal(t *testing.T) {
	at := minuteClock(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	unsure := fxCheck{group: "goal", rule: "goal", method: "jev", verdict: "ALLOW", result: "advisory", advisory: true, fallback: true}
	v := summarizeGoalCoverage([]trace.Record{
		fxCall(at(), "s", "i1", "ALLOW", "", fxATROK, unsure),
		fxCall(at(), "s", "i2", "ALLOW", "", fxATROK, fxGoalOK),
	})
	want := &goalCoverageView{Gaps: 1, Reasons: []goalCoverageReason{{Check: "catalyst", Reason: "undecided", Count: 1}}}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("goal coverage = %+v, want %+v", v, want)
	}
}

// activitySeed writes the fixture into the hook's trace, as the hook would.
func activitySeed(t *testing.T, start time.Time) {
	t.Helper()
	gaps := &trace.Writer{Dir: os.Getenv(trace.EnvDir), Proc: "hook", Now: func() time.Time { return start }}
	gaps.Emit(trace.Record{Stage: trace.StageNoticeGap, Detail: map[string]any{"source": "observation", "reason_code": "observation_unmeasured"}})
	for _, rec := range activityFixture(minuteClock(start)) {
		ts := rec.TS
		w := &trace.Writer{Dir: os.Getenv(trace.EnvDir), Proc: "hook", Now: func() time.Time { return ts }}
		w.Emit(rec)
	}
}

// The quality card (review --json) carries the same figures as the report,
// and they reach neither review's noisy flag nor the measured mode of any
// check.
func TestQualityCardCarriesTheFiguresAndHintsFeedNothing(t *testing.T) {
	home := todayHome(t)
	t.Setenv(trace.EnvDir, t.TempDir())
	activitySeed(t, todayNow.Add(-3*time.Hour))
	earnedPath := filepath.Join(store.Dir(home), earned.FileName)
	before, beforeErr := os.ReadFile(earnedPath)
	stateBefore, err := earned.Load(store.Dir(home))
	if err != nil {
		t.Fatal(err)
	}

	code, out, errOut := reviewRun(t, home, "--json")
	if code != exitOK {
		t.Fatalf("review exit %d: %s", code, errOut)
	}
	var doc reviewView
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Quality == nil || doc.Quality.Activity == nil {
		t.Fatalf("the quality card has no figures: %s", out)
	}
	if got := doc.Quality.Activity.Gaps["observation"]; got != 1 {
		t.Fatalf("quality card observation gaps = %d, want 1", got)
	}
	if got := doc.Quality.Activity; !reflect.DeepEqual(got.Groups, activityFixtureWant.groups) || !reflect.DeepEqual(got.Rules, activityFixtureWant.rules) {
		t.Fatalf("quality card figures =\n%+v\n%+v", got.Groups, got.Rules)
	}
	for _, r := range doc.Rules {
		if r.Noisy {
			t.Fatalf("a hint made a rule noisy: %+v", r)
		}
	}
	code, report, errOut := checksRun(t, home, "--json")
	if code != exitOK {
		t.Fatalf("checks report exit %d: %s", code, errOut)
	}
	var rep checksReport
	if err := json.Unmarshal([]byte(report), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Activity == nil || !reflect.DeepEqual(rep.Activity.Groups, doc.Quality.Activity.Groups) || !reflect.DeepEqual(rep.Activity.Rules, doc.Quality.Activity.Rules) {
		t.Fatalf("the report and the quality card differ:\n%+v\n%+v", rep.Activity, doc.Quality.Activity)
	}
	if !reflect.DeepEqual(rep.Activity.Gaps, doc.Quality.Activity.Gaps) {
		t.Fatalf("report gaps %v differ from quality card gaps %v", rep.Activity.Gaps, doc.Quality.Activity.Gaps)
	}
	for _, r := range rep.Rows {
		if r.Flagged {
			t.Fatalf("a hint flagged a rule: %+v", r)
		}
	}

	after, afterErr := os.ReadFile(earnedPath)
	if !bytes.Equal(before, after) || errors.Is(beforeErr, fs.ErrNotExist) != errors.Is(afterErr, fs.ErrNotExist) {
		t.Fatal("reading the figures changed the measured state")
	}
	stateAfter, err := earned.Load(store.Dir(home))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stateBefore, stateAfter) {
		t.Fatalf("earned state changed:\n%+v\n%+v", stateBefore, stateAfter)
	}
}

func TestChecksReportSplitsUndecidedAnswers(t *testing.T) {
	now := time.Now()
	var records []trace.Record
	for i, tc := range []struct {
		group, tool, answer, band string
		undecided                 bool
	}{
		{"repo", "Bash", "compliant", "mid", true}, {"repo", "exec_command", "violating", "low", true},
		{"goal", "Edit", "insufficient", "high", true}, {"security", "mcp__local__run", "violating", "mid", true},
		{"repo", "Bash", "", "", true}, {"repo", "Bash", "compliant", "high", false}, {"repo", "Bash", "invalid", "low", true},
	} {
		r := fxCall(now, "s", fmt.Sprint(i), "ALLOW", "", fxCheck{group: tc.group, method: "jev", verdict: "ALLOW", result: "advisory", fallback: tc.undecided})
		row := r.Detail["considered"].([]any)[0].(map[string]any)
		row["answer"], row["band"] = tc.answer, tc.band
		r.Detail["tool"] = tc.tool
		records = append(records, r)
	}
	v := summarizeCheckActivity(records, now.Add(-time.Hour), now, 7)
	want := []undecidedAnswers{{Group: "goal", ToolKind: "file", Insufficient: 1}, {Group: "rules", ToolKind: "shell", CompliantMid: 1, ViolatingLow: 1}, {Group: "security", ToolKind: "mcp", ViolatingMid: 1}}
	if !reflect.DeepEqual(v.UndecidedAnswers, want) {
		t.Fatalf("answer split %+v, want %+v", v.UndecidedAnswers, want)
	}
}
