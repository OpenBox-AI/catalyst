package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// fxProbation is a Catalyst call on which rule pr, in probation, was
// evaluated with result, as the hook records it: checks[] and considered[]
// at the same index, the call allowed.
func fxProbation(at time.Time, invocation string, pr probationRule, method, result string, wouldStop, undecided bool) trace.Record {
	checks := []any{map[string]any{"group": pr.source, "rule_uid": pr.uid, "method": method, "verdict": "ALLOW", "fallback": undecided, "advisory": result == "advisory"}}
	considered := []any{map[string]any{"rule_uid": pr.uid, "label": "", "source": pr.source, "method": method, "result": result,
		"quiet": result == "advisory", "probation": true, "would_stop": wouldStop, "revision_uid": pr.revision, "check_revision_uid": pr.checkRevision}}
	return trace.Record{TS: at, Provider: "claude-code", SessionID: "sess-prob", HookInvocationID: invocation, Stage: trace.StagePerCall,
		Outcome: "catalyst", Detail: map[string]any{"tool": "Edit", "verdict": "ALLOW", "checks": checks, "considered": considered}}
}

func fxConfirmedReal(at time.Time, uid, invocation string) trace.Record {
	return trace.Record{TS: at, Provider: "claude-code", SessionID: "sess-prob", Stage: trace.StageCheckLabel, Outcome: constraints.LabelProbationReal,
		Detail: map[string]any{"check": constraints.LabelCheckProbation, "rule": uid, "answer": constraints.AnswerProbationReal,
			"label": constraints.LabelProbationReal, "occurrence_id": invocation}}
}

// probationDays is n passing evaluations of pr, the first on the day
// `first` days before now and the rest spread up to now.
func probationDays(now time.Time, pr probationRule, n, first int) []trace.Record {
	var out []trace.Record
	for i := range n {
		d := first - i*first/max(n, 1)
		out = append(out, fxProbation(now.AddDate(0, 0, -d).Add(-time.Minute*time.Duration(i)), "inv-ok-"+string(rune('a'+i)), pr, "cel", "ok", false, false))
	}
	return out
}

func TestMeasureProbation(t *testing.T) {
	now := todayNow
	day := func(d int) time.Time { return now.AddDate(0, 0, -d) }
	// The rule was compiled seven days ago: its clock has its days.
	pr := probationRule{source: "repo", uid: "uid-1", revision: "rev-1", checkRevision: "chk-1", compiled: day(7)}
	measureRule := func(r probationRule, recs []trace.Record, retain int) *probationView {
		t.Helper()
		v := measureProbation(recs, []probationRule{r}, now, retain)[r]
		if v == nil {
			t.Fatal("no view for the rule")
		}
		return v
	}
	measure := func(recs []trace.Record, retain int) *probationView {
		t.Helper()
		return measureRule(pr, recs, retain)
	}
	stopped := fxProbation(day(1), "inv-ws", pr, "cel", "advisory", true, false)

	t.Run("seven quiet days and twenty evaluations are offered", func(t *testing.T) {
		v := measure(probationDays(now, pr, 20, 6), 7)
		if !v.Measured || v.Evaluated != 20 || v.WouldHaveStopped != 0 || !v.Offer || v.Reminder || v.Since == nil || !v.Since.Equal(day(7)) {
			t.Fatalf("view = %+v", v)
		}
		if v.Text != "in probation; evaluated 20 times, would have stopped 0" {
			t.Fatalf("text = %q", v.Text)
		}
		if adv := v.advice("no-backend", false); !strings.Contains(adv, "`openbox rules arm no-backend`") {
			t.Fatalf("advice = %q", adv)
		}
	})
	t.Run("a would-have-stopped action withholds the offer and the full window reminds", func(t *testing.T) {
		v := measure(append(probationDays(now, pr, 20, 6), stopped), 7)
		if v.Evaluated != 21 || v.WouldHaveStopped != 1 || v.Offer || !v.Reminder || len(v.Actions) != 1 || v.Actions[0].ID != "inv-ws" || v.Actions[0].Tool != "Edit" {
			t.Fatalf("view = %+v", v)
		}
		if adv := v.advice("no-backend", true); !strings.Contains(adv, "whole retained window") || !strings.Contains(adv, "--personal") {
			t.Fatalf("advice = %q", adv)
		}
	})
	t.Run("an action confirmed real does not withhold it", func(t *testing.T) {
		v := measure(append(probationDays(now, pr, 20, 6), stopped, fxConfirmedReal(day(0), "uid-1", "inv-ws")), 7)
		if v.ConfirmedReal != 1 || !v.Actions[0].Confirmed || !v.Offer || v.Reminder {
			t.Fatalf("view = %+v", v)
		}
		if !strings.Contains(v.Text, "would have stopped 1 (1 confirmed real)") {
			t.Fatalf("text = %q", v.Text)
		}
	})
	t.Run("a confirmation for another rule or action counts for nothing", func(t *testing.T) {
		v := measure(append(probationDays(now, pr, 20, 6), stopped, fxConfirmedReal(day(0), "uid-2", "inv-ws"), fxConfirmedReal(day(0), "uid-1", "inv-other")), 7)
		if v.ConfirmedReal != 0 || v.Offer {
			t.Fatalf("view = %+v", v)
		}
	})
	t.Run("nineteen evaluations are not enough", func(t *testing.T) {
		if v := measure(probationDays(now, pr, 19, 6), 7); v.Offer || !v.Reminder {
			t.Fatalf("view = %+v", v)
		}
	})
	t.Run("six days are not enough and do not remind", func(t *testing.T) {
		young := pr
		young.compiled = day(6)
		if v := measureRule(young, probationDays(now, young, 30, 5), 7); v.Offer || v.Reminder || v.Evaluated != 30 {
			t.Fatalf("view = %+v", v)
		}
	})
	t.Run("the days come from the compile, not from the oldest retained record", func(t *testing.T) {
		// Every record falls in the last two days: the oldest retained day
		// holds none, and the rule still has its seven days.
		v := measure(probationDays(now, pr, 20, 2), 7)
		if !v.Offer || v.Reminder || v.Evaluated != 20 {
			t.Fatalf("view = %+v", v)
		}
		// A day later, with the same records, it is still offered.
		if v := measureProbation(probationDays(now, pr, 20, 2), []probationRule{pr}, now.AddDate(0, 0, 1), 7)[pr]; !v.Offer {
			t.Fatalf("a day later: %+v", v)
		}
		// Records on the oldest retained day do not make a younger rule old.
		young := pr
		young.compiled = day(3)
		if v := measureRule(young, probationDays(now, young, 25, 6), 7); v.Offer || v.Reminder || !v.Since.Equal(day(3)) {
			t.Fatalf("compiled three days ago: %+v", v)
		}
	})
	t.Run("a rule with no clock is neither offered nor reminded, and says why", func(t *testing.T) {
		unknown := pr
		unknown.compiled = time.Time{}
		v := measureRule(unknown, probationDays(now, unknown, 25, 6), 7)
		if v.Offer || v.Reminder || v.Since != nil || v.OfferNotMeasured != probationNoClock || v.Evaluated != 25 {
			t.Fatalf("view = %+v", v)
		}
		if adv := v.advice("no-backend", false); !strings.Contains(adv, "no record of when the rule was compiled") {
			t.Fatalf("advice = %q", adv)
		}
	})
	t.Run("a revision change restarts the count and says so", func(t *testing.T) {
		old := pr
		old.revision = "rev-0"
		// A new text is compiled again, which starts the clock again.
		edited := pr
		edited.compiled = day(1)
		recs := append(probationDays(now, old, 25, 6), probationDays(now, edited, 3, 1)...)
		v := measureRule(edited, recs, 7)
		if v.Evaluated != 3 || !v.Restarted || v.Offer || v.Reminder || !strings.Contains(v.Text, "counted since the rule or its check last changed") {
			t.Fatalf("view = %+v", v)
		}
		recheck := pr
		recheck.checkRevision = "chk-0"
		if v := measure(probationDays(now, recheck, 25, 6), 7); v.Evaluated != 0 || !v.Restarted || v.Offer {
			t.Fatalf("a recompiled check: %+v", v)
		}
	})
	t.Run("retention under seven days cannot be offered", func(t *testing.T) {
		v := measure(probationDays(now, pr, 30, 2), 3)
		if v.Offer || v.OfferNotMeasured == "" || !v.Reminder || v.Evaluated != 30 {
			t.Fatalf("view = %+v", v)
		}
	})
	t.Run("records before the retained window are not counted", func(t *testing.T) {
		recs := append(probationDays(now, pr, 20, 6), fxProbation(day(9), "inv-old", pr, "cel", "advisory", true, false))
		if v := measure(recs, 7); v.WouldHaveStopped != 0 || !v.Offer {
			t.Fatalf("view = %+v", v)
		}
	})
	t.Run("undecided and unchecked calls are not evaluations", func(t *testing.T) {
		recs := append(probationDays(now, pr, 20, 6),
			fxProbation(day(2), "inv-unsure", pr, "cel", "unsure", true, true),
			fxProbation(day(2), "inv-skipped", pr, "jev", "skipped", false, true))
		v := measure(recs, 7)
		if v.Evaluated != 20 || v.WouldHaveStopped != 1 || v.NotChecked != 1 || !v.Actions[0].Undecided || v.Offer {
			t.Fatalf("view = %+v", v)
		}
	})
	t.Run("a released retry, scope rows, other rules and enforced rows are not counted", func(t *testing.T) {
		recs := probationDays(now, pr, 20, 6)
		retry := fxProbation(day(1), "inv-retry", pr, "cel", "advisory", true, false)
		released := trace.Record{TS: day(1), Provider: "claude-code", SessionID: "sess-prob", HookInvocationID: "inv-retry",
			Stage: trace.StageDecisionRetry, Outcome: "authorized", Detail: map[string]any{"finding_ref": "F-1"}}
		scope := fxProbation(day(1), "inv-scope", pr, "scope", "ok", false, false)
		other := fxProbation(day(1), "inv-other", probationRule{source: "repo", uid: "uid-2", revision: "rev-1", checkRevision: "chk-1"}, "cel", "advisory", true, false)
		personal := fxProbation(day(1), "inv-personal", probationRule{source: "personal", uid: "uid-1", revision: "rev-1", checkRevision: "chk-1"}, "cel", "advisory", true, false)
		enforced := fxProbation(day(1), "inv-enforced", pr, "cel", "ok", false, false)
		enforced.Detail["considered"].([]any)[0].(map[string]any)["probation"] = false
		v := measure(append(recs, retry, released, scope, other, personal, enforced), 7)
		if v.Evaluated != 20 || v.WouldHaveStopped != 0 || !v.Offer {
			t.Fatalf("view = %+v", v)
		}
	})
	t.Run("a rule with no compiled check is never offered", func(t *testing.T) {
		bare := pr
		bare.checkRevision = ""
		if v := measureProbation(probationDays(now, bare, 25, 6), []probationRule{bare}, now, 7)[bare]; v.Offer {
			t.Fatalf("view = %+v", v)
		}
	})
	t.Run("no record is measured and quiet, not offered, and reminded once the window has passed", func(t *testing.T) {
		v := measure(nil, 7)
		if !v.Measured || v.Evaluated != 0 || v.Offer || !v.Reminder || v.Since == nil {
			t.Fatalf("view = %+v", v)
		}
	})
}

// probationTrace points the trace at a fresh directory, written at times
// the returned function sets, and fixes the probation clock at todayNow.
func probationTrace(t *testing.T) (dir string, at func(time.Time)) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv(trace.EnvDir, dir)
	ts := todayNow
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook", Now: func() time.Time { return ts }}))
	prev := probationNow
	t.Cleanup(func() { probationNow = prev })
	probationNow = func() time.Time { return todayNow }
	return dir, func(t time.Time) { ts = t }
}

// emitProbation writes recs to the trace as the hook does.
func emitProbation(at func(time.Time), recs ...trace.Record) {
	for _, r := range recs {
		at(r.TS)
		trace.Emit(r)
	}
}

// servedProbationRule is the served rule id of the fixture's repository
// file and its probation identity.
func servedProbationRule(t *testing.T, root, id string) (orgconstraints.Rule, probationRule) {
	t.Helper()
	r, ok := servedRule(root, mustOpenBoxHome(t), id, false)
	if !ok {
		t.Fatalf("rule %s is not served", id)
	}
	return r, probationRuleOf(r)
}

func mustOpenBoxHome(t *testing.T) string {
	t.Helper()
	_, home, err := rulesPlaces("")
	if err != nil {
		t.Fatal(err)
	}
	return home
}

const backendRuleID = "don-t-change-example-backend"

// A new rule whose action in force blocks starts in probation; one that
// asks or warns starts active; an edit keeps the status in the file; and
// only `rules arm` takes a rule out of probation.
func TestRulesSetStartsABlockingRuleInProbation(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	v, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json")
	if code != exitOK || v["status"] != "probation" || !strings.Contains(v["note"].(string), "starts in probation") ||
		!strings.Contains(v["note"].(string), "openbox rules arm "+backendRuleID) {
		t.Fatalf("create = %v %d %s", v, code, errs)
	}
	if raw := mustRead(t, file); !strings.Contains(string(raw), `status: "probation"`) {
		t.Fatalf("rule file:\n%s", raw)
	}
	if r, _ := servedProbationRule(t, root, backendRuleID); r.Status != "probation" {
		t.Fatalf("served = %+v", r)
	}

	// An edit with no status keeps probation.
	v, code, errs = runRulesJSON(t, `{"id": "`+backendRuleID+`", "text": "Never touch example-backend"}`, "set", "--json")
	if code != exitOK || v["status"] != "probation" {
		t.Fatalf("edit = %v %d %s", v, code, errs)
	}
	if raw := mustRead(t, file); !strings.Contains(string(raw), `status: "probation"`) {
		t.Fatalf("an edit armed the rule:\n%s", raw)
	}
	// A save that writes active is not an arm.
	if _, code, errs = runRulesJSON(t, `{"id": "`+backendRuleID+`", "text": "Never touch example-backend", "status": "active"}`, "set", "--json"); code == exitOK ||
		!strings.Contains(errs, "openbox rules arm "+backendRuleID) {
		t.Fatalf("set active: exit %d %s", code, errs)
	}

	// A judged rule asks, so it starts active.
	v, code, errs = runRulesJSON(t, `{"text": "New API endpoints need input validation"}`, "set", "--json")
	if code != exitOK || v["status"] != "active" || v["note"] != nil {
		t.Fatalf("judged = %v %d %s", v, code, errs)
	}
	// So does an exact rule that warns.
	v, code, errs = runRulesJSON(t, `{"text": "Never add a dependency without a lockfile change", "on_violation": "warn"}`, "set", "--json")
	if code != exitOK || v["status"] != "active" {
		t.Fatalf("warn = %v %d %s", v, code, errs)
	}
	// An edit of an active rule with no status keeps it active.
	warnID := v["id"].(string)
	v, code, errs = runRulesJSON(t, `{"id": "`+warnID+`", "text": "Never add a dependency without changing its lockfile"}`, "set", "--json")
	if code != exitOK || v["status"] != "active" {
		t.Fatalf("edit active = %v %d %s", v, code, errs)
	}
	if raw := mustRead(t, file); strings.Count(string(raw), "status:") != 1 {
		t.Fatalf("only the probation rule writes a status:\n%s", raw)
	}
}

// "Enforce now" writes active at creation and names what it skips; it is
// the developer's choice, refused in an agent session.
func TestRulesSetEnforceNow(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	in := `{"text": "Don't change example-backend", "status": "active"}`
	t.Setenv("CLAUDECODE", "1")
	if _, code, errs := runRulesJSON(t, in, "set", "--json"); code == exitOK || !strings.Contains(errs, "governed agent session") {
		t.Fatalf("enforce now in an agent session: exit %d %s", code, errs)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("a refused enforce-now wrote the rule file")
	}
	t.Setenv("CLAUDECODE", "")
	v, code, errs := runRulesJSON(t, in, "set", "--json")
	if code != exitOK || v["status"] != "active" || !strings.Contains(v["note"].(string), "stops nothing") {
		t.Fatalf("enforce now = %v %d %s", v, code, errs)
	}
	if raw := mustRead(t, file); strings.Contains(string(raw), "status:") {
		t.Fatalf("rule file:\n%s", raw)
	}
	// An agent may still add a rule: it starts in probation.
	t.Setenv("CLAUDECODE", "1")
	if v, code, errs := runRulesJSON(t, `{"text": "Never add a dependency without a lockfile change"}`, "set", "--json"); code != exitOK || v["status"] != "probation" {
		t.Fatalf("agent add = %v %d %s", v, code, errs)
	}
}

// A rule saved while the model is unavailable starts active, as before, and
// the save says it skips probation.
func TestRulesSetUncompiledSkipsProbation(t *testing.T) {
	root, _ := rulesFixture(t)
	rulesCompiler = func(*app, string) celcheck.Proposer {
		return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
			return celcheck.Proposal{}, errors.New("model unavailable")
		}
	}
	v, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json")
	if code != exitOK || v["status"] != "active" || v["uncompiled"] != true || !strings.Contains(v["note"].(string), "without probation") {
		t.Fatalf("uncompiled = %v %d %s", v, code, errs)
	}
	if raw := mustRead(t, filepath.Join(root, ".openbox", "constraints.yaml")); strings.Contains(string(raw), "status:") {
		t.Fatalf("rule file:\n%s", raw)
	}
}

// A file with no status is active, and its rules are not touched by the
// probation default.
func TestRuleFileWithNoStatusStaysActive(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	if _, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend", "status": "active"}`, "set", "--json"); code != exitOK {
		t.Fatalf("set: %d %s", code, errs)
	}
	before := mustRead(t, file)
	if strings.Contains(string(before), "status:") {
		t.Fatalf("rule file:\n%s", before)
	}
	if r, _ := servedProbationRule(t, root, backendRuleID); r.Status != "active" {
		t.Fatalf("served = %+v", r)
	}
	// Adding another rule leaves it as it is.
	if _, code, errs := runRulesJSON(t, `{"text": "Never add a dependency without a lockfile change"}`, "set", "--json"); code != exitOK {
		t.Fatalf("add: %d %s", code, errs)
	}
	if r, _ := servedProbationRule(t, root, backendRuleID); r.Status != "active" {
		t.Fatalf("an existing rule changed: %+v", r)
	}
}

// A rule in probation whose first compile failed is compiled by
// `rules compile --all`, like an active one.
func TestRulesCompileAllCompilesARuleInProbation(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("version: 2\nrules:\n  - id: no-backend\n    text: Don't change example-backend\n    status: probation\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, _, errs := testApp(nil)
	if code := a.run([]string{"rules", "compile", "--all", "--repo", root}); code != exitOK {
		t.Fatalf("compile: exit %d: %s", code, errs.String())
	}
	lock, err := rulelock.Read(rulelock.PathFor(file))
	if err != nil || len(lock.Entries) != 1 || lock.Entries[0].ID != "no-backend" {
		t.Fatalf("lock = %+v %v", lock, err)
	}
	if r, _ := servedProbationRule(t, root, "no-backend"); r.Status != "probation" || len(r.Check) == 0 {
		t.Fatalf("served = %+v", r)
	}
}

// `rules arm` writes active and nothing else, needs a compiled check, and
// is refused in an agent session.
func TestRulesArm(t *testing.T) {
	root, _ := rulesFixture(t)
	probationTrace(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	if v, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json"); code != exitOK || v["status"] != "probation" {
		t.Fatalf("create = %v %d %s", v, code, errs)
	}
	lockBefore := mustRead(t, rulelock.PathFor(file))
	_, pr := servedProbationRule(t, root, backendRuleID)

	t.Setenv("CLAUDECODE", "1")
	if _, code, errs := runRulesJSON(t, "", "arm", backendRuleID); code == exitOK || !strings.Contains(errs, "governed agent session") {
		t.Fatalf("arm in an agent session: exit %d %s", code, errs)
	}
	t.Setenv("CLAUDECODE", "")
	v, code, errs := runRulesJSON(t, "", "arm", backendRuleID, "--json")
	if code != exitOK || v["status"] != "active" || v["already"] != nil {
		t.Fatalf("arm = %v %d %s", v, code, errs)
	}
	if !strings.Contains(v["text"].(string), "In probation it was evaluated 0 times, would have stopped 0.") {
		t.Fatalf("arm with nothing recorded yet = %v", v)
	}
	if raw := mustRead(t, file); strings.Contains(string(raw), "status:") {
		t.Fatalf("rule file after arm:\n%s", raw)
	}
	if after := mustRead(t, rulelock.PathFor(file)); string(after) != string(lockBefore) {
		t.Fatalf("arming changed the lock:\n%s\n---\n%s", lockBefore, after)
	}
	r, armed := servedProbationRule(t, root, backendRuleID)
	if r.Status != "active" || armed.revision != pr.revision || armed.checkRevision != pr.checkRevision {
		t.Fatalf("armed = %+v (%+v, was %+v)", r, armed, pr)
	}
	if v, code, _ := runRulesJSON(t, "", "arm", backendRuleID, "--json"); code != exitOK || v["already"] != true {
		t.Fatalf("arm again = %v %d", v, code)
	}

	// A rule in probation with no compiled check cannot be armed.
	if err := os.WriteFile(file, []byte("version: 2\nrules:\n  - id: later\n    text: Keep the changelog current\n    status: probation\n  - id: draft\n    text: d\n    status: draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, code, errs := runRulesJSON(t, "", "arm", "later"); code == exitOK || !strings.Contains(errs, "no compiled check") {
		t.Fatalf("arm uncompiled: exit %d %s", code, errs)
	}
	if _, code, errs := runRulesJSON(t, "", "arm", "draft"); code == exitOK || !strings.Contains(errs, "not in probation") {
		t.Fatalf("arm draft: exit %d %s", code, errs)
	}
	if _, code, _ := runRulesJSON(t, "", "arm", "missing"); code == exitOK {
		t.Fatal("armed a rule that does not exist")
	}
}

// The counter is shown to the developer in `rules show --local` and
// `review`, and to nobody in an agent session; an action it would have
// stopped is confirmed real out of band, once.
func TestProbationCounterShownAndConfirmed(t *testing.T) {
	root, _ := rulesFixture(t)
	if _, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json"); code != exitOK {
		t.Fatalf("create: %d %s", code, errs)
	}
	_, pr := servedProbationRule(t, root, backendRuleID)
	compileProbationRuleAt(t, root, backendRuleID, todayNow.AddDate(0, 0, -7))

	// With no trace on this machine the rule is not measured, never quiet.
	t.Setenv(trace.EnvDir, filepath.Join(t.TempDir(), "absent"))
	v, code, errs := runRulesJSON(t, "", "show", "--local", "--json")
	if code != exitOK {
		t.Fatalf("show: %d %s", code, errs)
	}
	if p := localProbationOf(t, v); p["measured"] != false || !strings.Contains(p["text"].(string), "not measured") || p["offer"] != false {
		t.Fatalf("no trace: %v", p)
	}

	_, at := probationTrace(t)
	day := func(d int) time.Time { return todayNow.AddDate(0, 0, -d) }
	emitProbation(at, probationDays(todayNow, pr, 20, 6)...)
	emitProbation(at, fxProbation(day(1), "inv-stop", pr, "cel", "advisory", true, false))

	v, code, errs = runRulesJSON(t, "", "show", "--local", "--json")
	if code != exitOK {
		t.Fatalf("show: %d %s", code, errs)
	}
	p := localProbationOf(t, v)
	if p["measured"] != true || p["evaluated"] != float64(21) || p["would_have_stopped"] != float64(1) || p["offer"] != false || p["reminder"] != true {
		t.Fatalf("measured: %v", p)
	}
	a, out, _ := testApp(nil)
	if code := a.run([]string{"rules", "show", "--local"}); code != exitOK ||
		!strings.Contains(out.String(), "in probation; evaluated 21 times, would have stopped 1") ||
		!strings.Contains(out.String(), "inv-stop") || !strings.Contains(out.String(), "whole retained window") {
		t.Fatalf("show text:\n%s", out)
	}
	_, rv, _ := reviewRun(t, mustOpenBoxHome(t), "--json")
	var review reviewView
	if err := json.Unmarshal([]byte(rv), &review); err != nil {
		t.Fatal(err)
	}
	if len(review.Probation) != 1 || review.Probation[0].ID != backendRuleID || review.Probation[0].Probation == nil ||
		review.Probation[0].Probation.WouldHaveStopped != 1 {
		t.Fatalf("review probation = %+v", review.Probation)
	}
	if _, text, _ := reviewRun(t, mustOpenBoxHome(t)); !strings.Contains(text, "Rules in probation") || !strings.Contains(text, "confirm-real") {
		t.Fatalf("review text:\n%s", text)
	}

	// The agent is shown none of it.
	t.Setenv("CLAUDECODE", "1")
	v, _, _ = runRulesJSON(t, "", "show", "--local", "--json")
	for _, r := range v["rules"].([]any) {
		if _, ok := r.(map[string]any)["probation"]; ok {
			t.Fatalf("an agent session was shown the counter: %v", r)
		}
	}
	a, out, _ = testApp(map[string]string{"CLAUDECODE": "1"})
	if a.run([]string{"rules", "show", "--local"}); strings.Contains(out.String(), "would have stopped") || strings.Contains(out.String(), "Rules in probation") {
		t.Fatalf("agent show text:\n%s", out)
	}
	if _, rv, _ := reviewRun(t, mustOpenBoxHome(t), "--json"); strings.Contains(rv, `"probation"`) {
		t.Fatalf("agent review: %s", rv)
	}
	// And may not confirm, arm or offer anything.
	reasons := fakeConfirm(t, nil)
	if _, code, errs := runRulesJSON(t, "", "confirm-real", backendRuleID, "inv-stop"); code == exitOK || !strings.Contains(errs, "governed agent session") || len(*reasons) != 0 {
		t.Fatalf("confirm in an agent session: exit %d %s", code, errs)
	}
	t.Setenv("CLAUDECODE", "")

	// A declined confirmation records nothing.
	declined := fakeConfirm(t, errNotConfirmed)
	if _, code, _ := runRulesJSON(t, "", "confirm-real", backendRuleID, "inv-stop"); code == exitOK || len(*declined) != 1 {
		t.Fatalf("declined confirm: exit %d, prompts %q", code, *declined)
	}
	if n := countProbationLabels(t); n != 0 {
		t.Fatalf("a declined confirmation wrote %d labels", n)
	}
	// Only an action the rule would have stopped can be confirmed.
	if _, code, errs := runRulesJSON(t, "", "confirm-real", backendRuleID, "inv-ok-a"); code == exitOK || !strings.Contains(errs, "no action inv-ok-a") {
		t.Fatalf("confirm a passing call: exit %d %s", code, errs)
	}
	confirmed := fakeConfirm(t, nil)
	at(todayNow)
	v, code, errs = runRulesJSON(t, "", "confirm-real", backendRuleID, "inv-stop", "--json")
	if code != exitOK || v["already"] != nil || len(*confirmed) != 1 || !strings.Contains((*confirmed)[0], "should have stopped") {
		t.Fatalf("confirm = %v %d %s, prompts %q", v, code, errs, *confirmed)
	}
	if n := countProbationLabels(t); n != 1 {
		t.Fatalf("labels after confirm = %d", n)
	}
	if v, code, _ := runRulesJSON(t, "", "confirm-real", backendRuleID, "inv-stop", "--json"); code != exitOK || v["already"] != true || len(*confirmed) != 1 {
		t.Fatalf("confirm again = %v %d, prompts %q", v, code, *confirmed)
	}
	// Confirmed, the rule qualifies: seven days, 21 evaluations, nothing
	// unconfirmed.
	v, _, _ = runRulesJSON(t, "", "show", "--local", "--json")
	if p := localProbationOf(t, v); p["offer"] != true || p["confirmed_real"] != float64(1) || p["reminder"] != false {
		t.Fatalf("after confirm: %v", p)
	}
	// The label is not a corpus label.
	for _, rec := range readTraceForTest(t) {
		if _, ok := constraints.CheckLabelOf(rec); ok {
			t.Fatalf("a probation confirmation reads as a corpus label: %+v", rec)
		}
	}
}

// probationClassKey is the rule-class store's key of rule id of the
// fixture's repository rule file.
func probationClassKey(t *testing.T, root, id string) ruleclass.Key {
	t.Helper()
	r, _ := servedProbationRule(t, root, id)
	file, err := localcore.RepoRulePath(root)
	if err != nil {
		t.Fatal(err)
	}
	return ruleclass.Key{Source: filepath.Clean(file), Rule: ruleclass.RuleID(rulefile.ScopeRepo, r.Label), Text: r.Instruction, Version: lms.RuleCompilePromptVersion}
}

// compileProbationRuleAt moves the time the rule-class store keeps for rule
// id, which its compile wrote, to at: as if the rule was compiled then.
func compileProbationRuleAt(t *testing.T, root, id string, at time.Time) {
	t.Helper()
	home := mustOpenBoxHome(t)
	key := probationClassKey(t, root, id)
	e, ok := ruleclass.Lookup(home, key)
	if !ok {
		t.Fatalf("the compile of rule %s stored no class", id)
	}
	e.Updated = at
	if err := ruleclass.Put(t.Context(), home, key, e); err != nil {
		t.Fatal(err)
	}
}

// The probation clock is the rule's compile on this machine, as the
// rule-class store keeps it, not the oldest day the trace still holds: a
// rule whose records all fall in the last two days is offered once it was
// compiled seven days ago, and a rule the store has no time for says so.
func TestProbationClockIsTheRuleCompile(t *testing.T) {
	root, _ := rulesFixture(t)
	if _, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json"); code != exitOK {
		t.Fatalf("create: %d %s", code, errs)
	}
	_, at := probationTrace(t)
	_, pr := servedProbationRule(t, root, backendRuleID)
	emitProbation(at, probationDays(todayNow, pr, 20, 2)...)
	show := func() map[string]any {
		t.Helper()
		v, code, errs := runRulesJSON(t, "", "show", "--local", "--json")
		if code != exitOK {
			t.Fatalf("show: %d %s", code, errs)
		}
		return localProbationOf(t, v)
	}

	compiled := todayNow.AddDate(0, 0, -8)
	compileProbationRuleAt(t, root, backendRuleID, compiled)
	if p := show(); p["offer"] != true || p["reminder"] != false || p["evaluated"] != float64(20) || p["since"] != compiled.Format(time.RFC3339) {
		t.Fatalf("compiled eight days ago: %v", p)
	}
	compileProbationRuleAt(t, root, backendRuleID, todayNow.AddDate(0, 0, -3))
	if p := show(); p["offer"] != false || p["reminder"] != false {
		t.Fatalf("compiled three days ago: %v", p)
	}

	// A rule the store holds no time for is not offered, and says why.
	if err := os.Remove(ruleclass.Path(mustOpenBoxHome(t))); err != nil {
		t.Fatal(err)
	}
	p := show()
	if p["offer"] != false || p["reminder"] != false || p["since"] != nil || !strings.Contains(p["offer_not_measured"].(string), "no record of when the rule was compiled") {
		t.Fatalf("no compile time: %v", p)
	}
	a, out, _ := testApp(nil)
	if code := a.run([]string{"rules", "show", "--local"}); code != exitOK || !strings.Contains(out.String(), "Arming offer not measured: this machine has no record of when the rule was compiled") {
		t.Fatalf("show text:\n%s", out)
	}
}

// A damaged trace is not measured.
func TestProbationDamagedTraceIsNotMeasured(t *testing.T) {
	root, _ := rulesFixture(t)
	if _, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json"); code != exitOK {
		t.Fatalf("create: %d %s", code, errs)
	}
	dir, at := probationTrace(t)
	_, pr := servedProbationRule(t, root, backendRuleID)
	emitProbation(at, probationDays(todayNow, pr, 20, 6)...)
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(files) == 0 {
		t.Fatal("no trace written")
	}
	f, err := os.OpenFile(files[0], os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"stage":"` + trace.StagePerCall + `","outcome":"catalyst","detail":` + "\n")
	_ = f.Close()
	v, code, errs := runRulesJSON(t, "", "show", "--local", "--json")
	if code != exitOK {
		t.Fatalf("show: %d %s", code, errs)
	}
	if p := localProbationOf(t, v); p["measured"] != false || p["offer"] != false || !strings.Contains(p["text"].(string), "not measured") {
		t.Fatalf("damaged trace: %v", p)
	}
}

func localProbationOf(t *testing.T, v map[string]any) map[string]any {
	t.Helper()
	rules, _ := v["rules"].([]any)
	i := slices.IndexFunc(rules, func(r any) bool { return r.(map[string]any)["label"] == backendRuleID })
	if i < 0 {
		t.Fatalf("no rule %s in %v", backendRuleID, v)
	}
	p, ok := rules[i].(map[string]any)["probation"].(map[string]any)
	if !ok {
		t.Fatalf("no probation for %s: %v", backendRuleID, rules[i])
	}
	return p
}

func countProbationLabels(t *testing.T) int {
	t.Helper()
	n := 0
	for _, rec := range readTraceForTest(t) {
		if _, ok := constraints.ProbationRealLabelOf(rec); ok {
			n++
		}
	}
	return n
}

// The pack the hook reads serves a rule in probation with its check, so
// Catalyst evaluates it; the probation copy of a label does not replace an
// active one.
func TestProbationRuleIsServedWithItsCheck(t *testing.T) {
	root, _ := rulesFixture(t)
	if _, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json"); code != exitOK {
		t.Fatalf("create: %d %s", code, errs)
	}
	p, err := localcore.FileSource{RepoRoot: root, AgentID: "a"}.Pack("local/dev/r")
	if err != nil || len(p.Rules) != 1 || p.Rules[0].Status != "probation" || len(p.Rules[0].Check) == 0 {
		t.Fatalf("pack = %+v %v", p, err)
	}
}
