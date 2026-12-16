package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

func TestExplicitMCPSelectorSave(t *testing.T) {
	const input = `{"id":"review","text":"Review reads","scope":{"selector":{"version":1,"server":"fixture","operation":"read"}},"compiled":{"method":"judged","check":{"kind":"judged","family":"text-criterion","criterion":"Review reads"}}}`
	var req setRequest
	if err := readJSONStdin(strings.NewReader(input), &req); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "rules.yaml")
	before := rulefile.MarshalV2([]rulefile.V2Rule{{ID: req.ID, Text: req.Text}})
	if err := os.WriteFile(file, before, 0600); err != nil {
		t.Fatal(err)
	}
	opts := rulefile.Options{}
	lines, err := ruleLoosening(file, opts, req, nil)
	if err != nil || !strings.Contains(strings.Join(lines, " "), "fixture/read") {
		t.Fatalf("missing weakening: %v %v", lines, err)
	}
	a := &app{}
	if _, err := a.setRule(dir, dir, file, opts, req, false, func(*celcheck.Outcome) (int, bool) { return 1, true }); err != errSetStopped {
		t.Fatalf("gate: %v", err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != string(before) {
		t.Fatal("denied write changed rules")
	}
	var lock rulelock.File
	for range 2 {
		var view setView
		outcome := &celcheck.Outcome{Method: req.Compiled.Method, Check: req.Compiled.Check}
		if err := applySet(file, opts, dir, &lock, req, outcome, "fixture", false, &view); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(view.RuleFile, "selector") {
			t.Fatalf("lost selector: %s", view.RuleFile)
		}
		req.Scope = nil
	}
}

func TestMCPSelectorTransferAndPreview(t *testing.T) {
	old := rulefile.V2Rule{ID: "review", Text: "Review reads"}
	next := old
	next.Selector = &rulefile.MCPSelector{Version: 1, Server: "fixture", Operation: "read"}
	draft := draftRule(next.Text, &ruleScope{Selector: next.Selector}, nil)
	if !strings.Contains(string(draft.Trigger), `"server":"fixture"`) {
		t.Errorf("missing preview selector: %s", draft.Trigger)
	}
	write := func(r rulefile.V2Rule) transferRuleFiles {
		files := transferRuleFilesIn(t.TempDir())
		if err := os.MkdirAll(filepath.Dir(files.Rules), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(files.Rules, rulefile.MarshalV2([]rulefile.V2Rule{r}), 0600); err != nil {
			t.Fatal(err)
		}
		return files
	}
	diff, lines, err := compareTransferRules(write(old), write(next), rulefile.Options{})
	if err != nil || !diff.Loosening || len(diff.Changed) != 1 || !strings.Contains(strings.Join(lines, " "), "fixture/read") {
		t.Fatalf("missed changed selector: %+v %v %v", diff, lines, err)
	}
}

func TestUnknownScopeNeverJudgedOrReportedPassed(t *testing.T) {
	req := replayRequest{judge: true, judgeMarked: true, judgeFor: func(string) lms.ActionJudge { t.Fatal("unknown scope requested a judge"); return nil }}
	view := &replayView{Rule: replayRuleView{Method: "judged"}}
	calls := []replayedCall{{result: hookflow.ReplayResult{Applies: true, Judged: true, Undecided: true}, old: &hookflow.ReplayResult{Applies: true, Matched: true}}}
	replayJudgedCalls(t.Context(), req, view, calls)
	if view.Judged.Sampled != 0 || view.Judged.JudgeCalls != 0 {
		t.Fatal("sampled unknown evidence")
	}
	rule := draftRule("protect file", nil, map[string]any{"engine": "cel", "input_version": 1, "expr": "true"})
	req.replaces = &rule
	req.rule = rule
	calls[0].rc.Declined = []string{rule.RuleUID}
	d := replayDecisionDiff(t.Context(), req, calls)
	if d.Compared || d.NewlyPassedCount != 0 || d.MarkedReal != 1 || d.MarkedRealChecked != 0 || !strings.Contains(d.Note, "unavailable") {
		t.Fatalf("unknown reported as decision: %+v", d)
	}
}

func TestScopedRuleRecheckAndDryRun(t *testing.T) {
	selector := &rulefile.MCPSelector{Version: 2, Server: "bank", Operation: "transfer_funds", ReviewAbovePence: 100000}
	req := setRequest{Text: "Review the transfer", Scope: &ruleScope{Selector: selector}, OnViolation: "acknowledge"}
	var view setView
	var lock rulelock.File
	dir := t.TempDir()
	outcome := &celcheck.Outcome{Method: "judged", Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": req.Text}}
	if err := applySet(filepath.Join(dir, "rules.yaml"), rulefile.Options{}, dir, &lock, req, outcome, "fixture", true, &view); err != nil {
		t.Fatal(err)
	}
	if view.OnViolation != "acknowledge" || view.FailureBehavior != "Hold when transfer evidence is missing or stale." || view.Status == "" {
		t.Fatalf("draft disposition missing: %+v", view)
	}
	parsed, err := rulefile.Parse([]byte(view.RuleFile))
	if err != nil {
		t.Fatal(err)
	}
	if !sameSelector(candidateSource(parsed[0]).Selector, selector) {
		t.Fatal("rechecking lost the transfer selector")
	}
}

func TestReplaySeparatesNativeReadFromUnverifiedOperation(t *testing.T) {
	selector := &rulefile.MCPSelector{Version: 2, Server: "bank", Operation: "transfer_funds", ReviewAbovePence: 100000}
	rule := draftRule("review transfers", &ruleScope{Selector: selector}, map[string]any{"engine": "judge", "family": "text-criterion", "criterion": "review transfers"})
	root := t.TempDir()
	for _, tc := range []struct {
		provider, tool string
		unknown        bool
	}{{"claude-code", "Read", false}, {"codex", "exec_command", false}, {"muse", "read_file", false}, {"claude-code", "ToolSearch", false}, {"claude-code", "mcp__bank__lookup", true}, {"codex", "mcp__bank__transfer_funds", true}} {
		res, err := hookflow.ReplayRule(rule, hookflow.ReplayCall{Provider: tc.provider, Root: root, Cwd: root, Tool: tc.tool, Input: []byte(`{"command":"git status","file_path":"README.md","path":"README.md"}`)}, hookflow.RuleSetting{})
		if err != nil || res.Applies != tc.unknown || res.Undecided != tc.unknown || res.Matched {
			t.Errorf("%s %s applies=%v unknown=%v err=%v", tc.provider, tc.tool, res.Applies, res.Undecided, err)
		}
	}
}

func TestInvalidTransferScopeDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rules.yaml")
	req := setRequest{Text: "Review transfers", Scope: &ruleScope{Selector: &rulefile.MCPSelector{Version: 2, Server: "bank", Operation: "transfer_funds", ReviewAbovePence: 100000}, Paths: []string{"private/**"}}, OnViolation: "acknowledge"}
	outcome := &celcheck.Outcome{Method: "judged", Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": req.Text}}
	if err := applySet(path, rulefile.Options{}, dir, &rulelock.File{}, req, outcome, "fixture", false, &setView{}); err == nil {
		t.Fatal("accepted file scope")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("invalid file written before validation")
	}
}
