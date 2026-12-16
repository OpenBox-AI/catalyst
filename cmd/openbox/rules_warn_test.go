package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

// judgedText is a rule the fake model can only judge (fakeModel).
const judgedText = "New API endpoints need input validation"

// An AI-judged rule cannot block or wait for an admin: `rules set` refuses
// both, for a new rule and for an existing one, and writes nothing; warn and
// acknowledge are accepted. A file that already holds the combination still
// loads.
func TestRulesSetRefusesBlockingJudgedRules(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	fakeConfirm(t, nil)
	for _, action := range []string{"block", "approve"} {
		in := fmt.Sprintf(`{"text": %q, "on_violation": %q}`, judgedText, action)
		if _, code, errs := runRulesJSON(t, in, "set", "--json"); code == exitOK || !strings.Contains(errs, "AI-judged rules can warn or ask, not block") {
			t.Fatalf("new judged rule on %s: exit %d %s", action, code, errs)
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatalf("a refused %s rule wrote the rule file (%v)", action, err)
		}
	}
	v, code, errs := runRulesJSON(t, fmt.Sprintf(`{"text": %q, "on_violation": "warn"}`, judgedText), "set", "--json")
	if code != exitOK || v["method"] != "judged" {
		t.Fatalf("judged warn rule: exit %d %v %s", code, v, errs)
	}
	id := v["id"].(string)
	if _, code, errs := runRulesJSON(t, fmt.Sprintf(`{"id": %q, "text": %q, "on_violation": "acknowledge"}`, id, judgedText), "set", "--json"); code != exitOK {
		t.Fatalf("judged rule to acknowledge: exit %d %s", code, errs)
	}
	before, _ := os.ReadFile(file)
	if _, code, errs := runRulesJSON(t, fmt.Sprintf(`{"id": %q, "text": %q, "on_violation": "block"}`, id, judgedText), "set", "--json"); code == exitOK || !strings.Contains(errs, "can warn or ask, not block") {
		t.Fatalf("existing judged rule to block: exit %d %s", code, errs)
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) {
		t.Fatalf("a refused change wrote the rule file:\n%s", after)
	}

	// A file written by hand with the combination is still read.
	if err := os.WriteFile(file, []byte(strings.Replace(string(before), `on_violation: "acknowledge"`, `on_violation: "block"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, code, errs := runRulesJSON(t, "", "show", "--local", "--json"); code != exitOK {
		t.Fatalf("a hand-written judged block rule no longer loads: exit %d %s", code, errs)
	}
}

// A request that leaves on_violation out keeps the rule's explicit value,
// acknowledge included, and asks nothing; setting another rule keeps it too.
func TestRulesSetOmittedOnViolationKeepsTheRules(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	reasons := fakeConfirm(t, nil)
	t.Setenv("CLAUDECODE", "1")
	v, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend", "on_violation": "acknowledge"}`, "set", "--json")
	if code != exitOK {
		t.Fatalf("add: exit %d %s", code, errs)
	}
	id := v["id"].(string)
	for _, step := range []struct{ name, in string }{
		{"same rule, on_violation left out", fmt.Sprintf(`{"id": %q, "text": "Don't change example-backend", "reference": "ADR-7"}`, id)},
		{"another rule", `{"text": "Leave the secrets folder alone", "on_violation": "warn"}`},
	} {
		if _, code, errs := runRulesJSON(t, step.in, "set", "--json"); code != exitOK {
			t.Fatalf("%s: exit %d %s", step.name, code, errs)
		}
	}
	if len(*reasons) != 0 {
		t.Fatalf("keeping on_violation asked: %q", *reasons)
	}
	raw, _ := os.ReadFile(file)
	if got := strings.Count(string(raw), `on_violation: "acknowledge"`); got != 1 || !strings.Contains(string(raw), `on_violation: "warn"`) {
		t.Fatalf("rule file lost an explicit on_violation:\n%s", raw)
	}
	shown, code, errs := runRulesJSON(t, "", "show", "--local", "--json")
	if code != exitOK {
		t.Fatalf("show: exit %d %s", code, errs)
	}
	for _, raw := range shown["rules"].([]any) {
		r := raw.(map[string]any)
		if r["label"] == id && r["on_violation"] != "acknowledge" {
			t.Fatalf("%s served as %v; the exact rule must keep acknowledge, not block by default", id, r["on_violation"])
		}
	}
}

// A rule not checked yet is listed with its file's on_violation.
func TestRulesShowUncheckedRuleHasItsOnViolation(t *testing.T) {
	root, _ := rulesFixture(t)
	if err := os.MkdirAll(filepath.Join(root, ".openbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".openbox", "constraints.yaml"),
		[]byte("version: 2\nrules:\n  - id: keep-it\n    text: Keep handlers small\n    on_violation: warn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	shown, code, errs := runRulesJSON(t, "", "show", "--local", "--json")
	if code != exitOK {
		t.Fatalf("show: exit %d %s", code, errs)
	}
	rules := shown["rules"].([]any)
	if len(rules) != 1 {
		t.Fatalf("rules = %v", rules)
	}
	if r := rules[0].(map[string]any); r["method"] != ruleMethodUncompiled || r["on_violation"] != "warn" || r["on_violation_written"] != "warn" {
		t.Fatalf("unchecked rule = %v; want method uncompiled with on_violation warn", r)
	}
}

// Warnings never push a block out of recent_findings: blocks and warnings
// are capped apart.
func TestStatusRecentWarningsNeverDisplaceBlocks(t *testing.T) {
	now := time.Date(2026, 11, 9, 15, 0, 0, 0, time.UTC)
	recent := []statusFinding{{ID: "old-block", Verdict: "BLOCK", Source: "constraint", At: now.Add(-time.Hour)}}
	for i := range statusMaxRecent + 10 {
		recent = append(recent, statusFinding{ID: fmt.Sprintf("W-%d", i), Verdict: hookflow.EnforcementVerdictWarn,
			Source: hookflow.WarnSourceRule, At: now.Add(-time.Duration(i) * time.Second)})
	}
	got := capRecent(recent)
	warns, block := 0, false
	for i, f := range got {
		if i > 0 && f.At.After(got[i-1].At) {
			t.Fatalf("recent findings out of order at %d", i)
		}
		switch f.Verdict {
		case hookflow.EnforcementVerdictWarn:
			warns++
		default:
			block = true
		}
	}
	if !block || warns != statusMaxRecent {
		t.Fatalf("capRecent kept block=%v and %d warnings; want the block and %d warnings", block, warns, statusMaxRecent)
	}
}

// Doctor's last verdict is the newest decision, never a WARN record of the
// warnings a call went on with.
func TestLastDecisionSummarySkipsWarnings(t *testing.T) {
	path := enforcementSink(t)
	warn, _ := json.Marshal(hookflow.EnforcementRecord{SessionID: "s", Verdict: hookflow.EnforcementVerdictWarn, Source: "local", Timestamp: sinkTS(2),
		Findings: []hookflow.EnforcementFinding{{FindingID: "W-1", Label: "no-secrets", Result: "violation", Source: hookflow.WarnSourceRule, Reason: "secrets/a"}}})
	writeEnforcementLines(t, path,
		`{"session_id":"s","verdict":"ALLOW","source":"evaluate","policy_id":"p-1","ts":"`+sinkTS(1)+`"}`, string(warn))
	if got, want := lastDecisionSummary(), "policy p-1 (ALLOW via evaluate)"; got != want {
		t.Fatalf("lastDecisionSummary() = %q, want %q", got, want)
	}
	writeEnforcementLines(t, path, string(warn))
	if got := lastDecisionSummary(); got != "(none recorded)" {
		t.Fatalf("only warnings: lastDecisionSummary() = %q, want (none recorded)", got)
	}
}

// A rule set to block whose check compiles as judged keeps that check, so it
// is not compiled again on every batch: it asks until the developer changes
// When broken, and the batch says what to change. rules show reports the
// action enforced, that the file wrote one, and why they differ; a rule that
// writes none reports its default.
func TestRulesCompileAllKeepsAJudgedBlockRuleAsking(t *testing.T) {
	root, calls := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	text := "version: 2\nrules:\n  - id: validate\n    text: " + judgedText + "\n    on_violation: block\n" +
		"  - id: backend\n    text: Don't change example-backend\n"
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	compileAll := func() string {
		a, out, errs := testApp(nil)
		a.run([]string{"rules", "compile", "--all", "--repo", root})
		return out.String() + errs.String()
	}
	if got := compileAll(); !strings.Contains(got, "validate: AI-judged rules can warn or ask, not block: change When broken to Warn or Ask Me") {
		t.Fatalf("compile --all output lacks the actionable failure:\n%s", got)
	}
	first := *calls
	compileAll()
	if *calls != first {
		t.Fatalf("the judged block rule was compiled again (%d model calls, then %d)", first, *calls)
	}
	shown, code, errs := runRulesJSON(t, "", "show", "--local", "--json")
	if code != exitOK {
		t.Fatalf("show: exit %d %s", code, errs)
	}
	byID := map[string]map[string]any{}
	for _, raw := range shown["rules"].([]any) {
		r := raw.(map[string]any)
		byID[r["label"].(string)] = r
	}
	if r := byID["validate"]; r["method"] != "judged" || r["on_violation"] != "acknowledge" || r["on_violation_written"] != "block" ||
		r["note"] != "AI-judged rules can't block; this rule asks instead" {
		t.Fatalf("judged block rule shown as %v", r)
	}
	if r := byID["backend"]; r["on_violation"] != "block" || r["on_violation_written"] != "" || r["note"] != nil {
		t.Fatalf("default exact rule shown as %v; want block, nothing written, no note", r)
	}
}

// Doctor says when every record it looked through was a warning, rather
// than that no decision was ever recorded.
func TestLastDecisionSummaryPastManyWarnings(t *testing.T) {
	path := enforcementSink(t)
	lines := []string{`{"session_id":"s","verdict":"BLOCK","source":"local","ts":"` + sinkTS(0) + `"}`}
	for i := range lastDecisionScanLines {
		warn, _ := json.Marshal(hookflow.EnforcementRecord{SessionID: "s", Verdict: hookflow.EnforcementVerdictWarn, Source: "local", Timestamp: sinkTS(1 + i%50),
			Findings: []hookflow.EnforcementFinding{{FindingID: fmt.Sprintf("W-%d", i), Label: "r", Result: "violation", Source: hookflow.WarnSourceRule, Reason: "a"}}})
		lines = append(lines, string(warn))
	}
	writeEnforcementLines(t, path, lines...)
	if got, want := lastDecisionSummary(), fmt.Sprintf("(none in the last %d records)", lastDecisionScanLines); got != want {
		t.Fatalf("lastDecisionSummary() = %q, want %q", got, want)
	}
}

// loosenFixture is a rule file holding an exact rule that writes no
// on_violation (it blocks), an exact rule that writes acknowledge, a judged
// rule the file sets to block (it asks), and a judged rule that writes none.
func loosenFixture(t *testing.T) string {
	t.Helper()
	root, _ := rulesFixture(t)
	fakeConfirm(t, nil)
	for _, in := range []string{
		`{"text": "Don't change example-backend"}`,
		`{"text": "Don't change example-backend docs", "on_violation": "acknowledge"}`,
		`{"text": "New API endpoints need input validation", "on_violation": "warn"}`,
		`{"text": "New API endpoints need tests"}`,
	} {
		if _, code, errs := runRulesJSON(t, in, "set", "--json"); code != exitOK {
			t.Fatalf("seed %s: exit %d %s", in, code, errs)
		}
	}
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	raw, _ := os.ReadFile(file)
	// The judged rule is set to block by hand, as an older OpenBox allowed.
	if err := os.WriteFile(file, []byte(strings.Replace(string(raw), `on_violation: "warn"`, `on_violation: "block"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// ruleLoosening compares the action in force before and after a save, as
// the rule loader decides it, never the words in the file.
func TestRuleLooseningComparesTheActionInForce(t *testing.T) {
	file := loosenFixture(t)
	const (
		exactDefault = "don-t-change-example-backend"
		exactAck     = "don-t-change-example-backend-docs"
		judgedBlock  = "new-api-endpoints-need-input-validation"
		judgedPlain  = "new-api-endpoints-need-tests"
	)
	texts := map[string]string{exactDefault: "Don't change example-backend", exactAck: "Don't change example-backend docs",
		judgedBlock: "New API endpoints need input validation", judgedPlain: "New API endpoints need tests"}
	judged := &celcheck.Outcome{Method: celcheck.MethodJudged}
	for _, tc := range []struct {
		name, id, onViolation string
		outcome               *celcheck.Outcome
		loosens               bool
	}{
		{"default exact block to acknowledge", exactDefault, "acknowledge", nil, true},
		{"default exact block to approve", exactDefault, "approve", nil, true},
		{"default exact block to warn", exactDefault, "warn", nil, true},
		{"default exact block to explicit block", exactDefault, "block", nil, false},
		{"default exact recompiled as judged", exactDefault, "", judged, true},
		{"explicit acknowledge kept", exactAck, "", nil, false},
		{"explicit acknowledge to block", exactAck, "block", nil, false},
		{"explicit acknowledge to warn", exactAck, "warn", nil, true},
		{"judged set to block, to acknowledge", judgedBlock, "acknowledge", nil, false},
		{"judged set to block, kept", judgedBlock, "", nil, false},
		{"judged set to block, to warn", judgedBlock, "warn", nil, true},
		{"judged default to warn", judgedPlain, "warn", nil, true},
		{"judged default to acknowledge", judgedPlain, "acknowledge", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ruleLoosening(file, rulefile.Options{}, setRequest{ID: tc.id, Text: texts[tc.id], OnViolation: tc.onViolation}, tc.outcome)
			if err != nil {
				t.Fatal(err)
			}
			loosens := slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "on violation") })
			if loosens != tc.loosens {
				t.Fatalf("loosening = %q; want on-violation loosening %v", got, tc.loosens)
			}
		})
	}
}

// From an agent session, moving an exact rule that blocks by default to Ask
// Me is refused, and the file is unchanged.
func TestRulesSetDefaultBlockToAskIsRefusedInAnAgentSession(t *testing.T) {
	file := loosenFixture(t)
	before, _ := os.ReadFile(file)
	t.Setenv("CLAUDECODE", "1")
	in := `{"id": "don-t-change-example-backend", "text": "Don't change example-backend", "on_violation": "acknowledge"}`
	if _, code, errs := runRulesJSON(t, in, "set", "--json"); code == exitOK || !strings.Contains(errs, "governed agent session") {
		t.Fatalf("default block to acknowledge in an agent session: exit %d %s", code, errs)
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) {
		t.Fatalf("a refused change wrote the rule file:\n%s", after)
	}
}

// A save that keeps a judged rule's block writes acknowledge, which is what
// runs anyway, says so, and asks nothing; rules show's text names the rule's
// note before that.
func TestRulesSetKeptJudgedBlockBecomesAcknowledge(t *testing.T) {
	file := loosenFixture(t)
	a, out, errs := testApp(nil)
	if code := a.run([]string{"rules", "show", "--local"}); code != exitOK || !strings.Contains(out.String(), "Note: AI-judged rules can't block; this rule asks instead") {
		t.Fatalf("rules show text: exit %d\n%s%s", code, out, errs)
	}
	t.Setenv("CLAUDECODE", "1")
	v, code, stderr := runRulesJSON(t, `{"id": "new-api-endpoints-need-input-validation", "text": "New API endpoints need input validation", "reference": "ADR-9"}`, "set", "--json")
	if code != exitOK || !strings.Contains(fmt.Sprint(v["note"]), "When broken is now Ask Me") {
		t.Fatalf("kept judged block: exit %d %v %s", code, v, stderr)
	}
	raw, _ := os.ReadFile(file)
	if strings.Contains(string(raw), `on_violation: "block"`) || !strings.Contains(string(raw), "reference: \"ADR-9\"") {
		t.Fatalf("rule file:\n%s", raw)
	}
}

// When the action in force comes from the other file's rule with the same
// id (the stricter one wins), rules show says so for the rule shown.
func TestRulesShowNotesAStricterSameIDRule(t *testing.T) {
	rulesFixture(t)
	fakeConfirm(t, nil)
	for _, args := range [][]string{
		{"set", "--json"},
		{"set", "--json", "--personal"},
	} {
		action := "acknowledge"
		if len(args) == 3 {
			action = "block"
		}
		in := fmt.Sprintf(`{"text": "Don't change example-backend", "on_violation": %q}`, action)
		if _, code, errs := runRulesJSON(t, in, args...); code != exitOK {
			t.Fatalf("%v: exit %d %s", args, code, errs)
		}
	}
	shown, code, errs := runRulesJSON(t, "", "show", "--local", "--json")
	if code != exitOK {
		t.Fatalf("show: exit %d %s", code, errs)
	}
	rules := shown["rules"].([]any)
	if len(rules) != 1 {
		t.Fatalf("rules = %v; want the one merged rule", rules)
	}
	r := rules[0].(map[string]any)
	if r["scope_type"] != "repo" || r["on_violation"] != "block" || r["on_violation_written"] != "acknowledge" ||
		r["note"] != "Your personal rule with the same id makes this Block." {
		t.Fatalf("merged rule shown as %v", r)
	}
}

// A recheck that makes a Block rule's check AI-judged applies the check and
// writes Ask Me in the same update, saying so, rather than refusing; the
// developer's confirmation names the looser action.
func TestRulesRecheckToJudgedSetsAskMe(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, localcore.RepoRuleFile)
	recoveryWrite(t, file, rulefile.V2Rule{ID: "guard", Text: judgedText, OnViolation: "block"})
	c := recoveryPreview(t, root, false)
	if c.Compiled.Method != celcheck.MethodJudged {
		t.Fatalf("candidate method = %q, want judged", c.Compiled.Method)
	}
	reasons := fakeConfirm(t, nil)
	v, code, errs := runRulesJSON(t, recoveryJSON(t, setRequest{ID: c.ID, Recompile: c}), "set", "--json", "--repo", root)
	if code != exitOK || !strings.Contains(fmt.Sprint(v["note"]), "When broken is now Ask Me") || v["rule_file"] != nil {
		t.Fatalf("apply: exit %d %v %s", code, v, errs)
	}
	// Block to Ask Me is looser, and the confirmation says so.
	if len(*reasons) != 1 || !strings.Contains((*reasons)[0], "rule guard on violation acknowledge") {
		t.Fatalf("confirmation = %q; want it to name the looser action", *reasons)
	}
	raw, _ := os.ReadFile(file)
	if !strings.Contains(string(raw), `on_violation: "acknowledge"`) {
		t.Fatalf("rule file after the recheck:\n%s", raw)
	}
	lock, err := rulelock.Read(rulelock.PathFor(file))
	if err != nil || len(lock.Entries) != 1 || lock.Entries[0].Method != rulelock.MethodJudged {
		t.Fatalf("lock = %+v (%v); want the judged check", lock, err)
	}
}

// A recheck that keeps the action in force names only the supplied check.
func TestRulesRecheckKeepingTheActionNamesOnlyTheCheck(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, localcore.RepoRuleFile)
	recoveryWrite(t, file, rulefile.V2Rule{ID: "guard", Text: "Keep changes out of example-backend", OnViolation: "block"})
	c := recoveryPreview(t, root, false)
	if c.Compiled.Method != celcheck.MethodExact {
		t.Fatalf("candidate method = %q, want exact", c.Compiled.Method)
	}
	got, err := ruleLoosening(file, rulefile.Options{}, setRequest{ID: c.ID, Recompile: c}, nil)
	if err != nil || len(got) != 1 || got[0] != "a check supplied with the rule" {
		t.Fatalf("loosening = %q (%v); want only the supplied check", got, err)
	}
}
