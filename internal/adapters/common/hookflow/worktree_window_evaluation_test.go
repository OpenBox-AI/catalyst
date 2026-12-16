package hookflow

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestWindowEvidenceRoot(t *testing.T) {
	e := WorktreeEffect{Window: &WindowEffect{Checkout: "/checkout"}}
	if got := e.evidenceRoot("/session"); got != "/checkout" {
		t.Fatalf("measured checkout = %q", got)
	}
}

func TestGroupWindowDeclaredMembers(t *testing.T) {
	w := WindowEffect{Members: []string{"one", "two"}, DeclaredBy: map[string]string{"/repo/a": "one"}}
	if got := w.membersForPath("/repo/a"); len(got) != 1 || got[0] != "one" {
		t.Fatal(got)
	}
	if got := w.membersForPath("/repo/b"); len(got) != 2 {
		t.Fatal(got)
	}
}

func TestGroupFindingNamesWindow(t *testing.T) {
	w := WindowEffect{Members: []string{"one", "two"}}
	line := w.describeGroup()
	if !strings.Contains(line, "one") || !strings.Contains(line, "two") || strings.Contains(line, "by one") || strings.Contains(line, "by two") {
		t.Fatal(line)
	}
}

func TestWindowRecordsAreContentFree(t *testing.T) {
	w := WindowEffect{ID: "window", Members: []string{"one", "two"}}
	a := TraceActivity{InvocationID: "hook", Tool: "secret marker", Correlation: trace.Correlation{ToolCallID: "two"}}
	effect := trace.Record{Detail: map[string]any{"window_id": "window"}}
	records := append([]trace.Record{windowEffectRecord(a, &w, effect)}, windowMemberRecords(a, w, effect.Outcome)...)
	if len(records) != 3 || records[0].Correlation.ToolCallID != "" {
		t.Fatalf("records: %+v", records)
	}
	raw, _ := json.Marshal(records)
	if strings.Contains(string(raw), "secret marker") {
		t.Fatal(string(raw))
	}
	for i, r := range records[1:] {
		if r.Stage != "goal.worktree_member" || r.Detail["tool_use_id"] != w.Members[i] || r.Detail["window_id"] != "window" {
			t.Fatal(r)
		}
	}
}

func TestGroupWindowJudgementUsesAllMembersAndNoCloserIntent(t *testing.T) {
	e := WorktreeEffect{Window: &WindowEffect{ID: "window", Members: []string{"a", "b"}, nativeMembers: []windowMember{{ID: "a", ToolKind: "shell"}, {ID: "b", ToolKind: "write"}}}, Changes: []constraints.FileChange{{Path: "/project/file", Coverage: constraints.CoveragePathOnly}}, Outcome: "verified"}
	s := constraints.State{}
	constraints.SetGoal(&s, "change the file")
	e.goalRevision = s.EffectiveGoal().Revision
	j := groupWindowJudgement(&s, constraints.Scope{Checkout: "/project"}, e, nil)
	if j.ID != "window" || !j.WindowUncertain || !j.Request.Changing || !strings.Contains(j.Request.Action, "a (shell)") || !strings.Contains(j.Request.Action, "b (write)") || !strings.Contains(j.Request.Action, "file") {
		t.Fatalf("group judgement: %+v", j)
	}
}

func TestWindowRuleSetsKeepIndependentFailures(t *testing.T) {
	dup := orgconstraints.Rule{RuleUID: "same"}
	load := func(root string) ([]orgconstraints.Rule, error) {
		if root == "broken" {
			return nil, errors.New("unreadable")
		}
		return []orgconstraints.Rule{dup, {RuleUID: root}}, nil
	}
	sets := loadWindowRuleSets("session", "checkout", nil, load)
	if len(sets) != 2 || len(sets[0].rules) != 2 || len(sets[1].rules) != 2 {
		t.Fatal(sets)
	}
	sets = loadWindowRuleSets("broken", "checkout", nil, load)
	if sets[0].err == nil || sets[1].err != nil || len(sets[1].rules) != 2 {
		t.Fatal(sets)
	}
	sets = loadWindowRuleSets("checkout", "checkout", nil, load)
	if len(sets) != 1 {
		t.Fatal(sets)
	}
}

func TestWindowCrossRepositoryScope(t *testing.T) {
	f := newPerCall(t)
	other := t.TempDir()
	path := filepath.Join(other, "src", "x")
	e := WorktreeEffect{Window: &WindowEffect{Checkout: other}, Changes: []constraints.FileChange{{Path: path, CanonicalPath: path, Op: constraints.OpEdit, Coverage: constraints.CoverageFull}}, sets: []windowRuleSet{{name: "session", root: f.root, rules: []orgconstraints.Rule{
		rule("outside", "outside", map[string]any{"kind": "path_scope", "deny": []string{"src/**"}}),
		rule("all", "all", map[string]any{"kind": "path_scope", "deny": []string{"**"}}),
	}}}}
	checks := e.windowChecks(f.scope, constraints.State{}, WorktreeTool{}, nil)
	if len(checks) != 1 || checks[0].rule.UID != "all" || observedExact(checks[0].call, checks[0].rule).Outcome() != outcomeBreaks {
		t.Fatalf("cross checkout %v", checks)
	}
}

func TestWindowRecordsPreserveMemberProviderAndOrigin(t *testing.T) {
	w := WindowEffect{Members: []string{"a", "b"}, nativeMembers: []windowMember{
		{ID: "a", Session: "one", Provider: "muse", Invocation: "hook-a"},
		{ID: "b", Session: "two", Provider: "codex", Invocation: "hook-b"},
	}}
	a := TraceActivity{InvocationID: "close", Provider: "codex", SessionRef: "sref1_two"}
	effect := trace.Record{Outcome: "unavailable"}
	records := append([]trace.Record{windowEffectRecord(a, &w, effect)}, windowMemberRecords(a, w, effect.Outcome)...)
	for i, m := range w.nativeMembers {
		r := records[i+1]
		if r.Provider != m.Provider || r.HookInvocationID != m.Invocation || r.SessionRef != "sref1_"+m.Session || r.Outcome != "unavailable" {
			t.Fatal(r)
		}
	}
}

func TestWindowCannotSettleForUnrelatedSession(t *testing.T) {
	f := newPerCall(t)
	w := &WindowEffect{nativeMembers: []windowMember{{Provider: f.scope.Provider, Session: "bad/entry"}}}
	if _, ok := w.participatingScope(f.scope); ok {
		t.Fatal("unrelated session selected")
	}
	w.nativeMembers[0].Session = f.scope.Key()
	if got, ok := w.participatingScope(f.scope); !ok || got != f.scope {
		t.Fatal(got, ok)
	}
}

func TestWindowGapLabelsIdentifyUnavailableRuleSet(t *testing.T) {
	for _, reason := range []string{"rules_unavailable", "group_window"} {
		gap := AgentNotice{Kind: NoticeGap, Source: "rule", Ref: "checkout", ReasonCode: reason}.gapRecord("PostToolUse", "shell")
		if gap.Ref != "checkout" || gap.ReasonCode != reason {
			t.Fatal(gap)
		}
	}
}

func TestGroupCommandChecksSeparateDeclaredWrites(t *testing.T) {
	f := newPerCall(t)
	p := filepath.Join(f.root, "owned.txt")
	q := filepath.Join(f.root, "shared.txt")
	e := WorktreeEffect{Window: &WindowEffect{ID: "group", Members: []string{"writer", "shell"}, DeclaredBy: map[string]string{p: "writer"}}, Changes: []constraints.FileChange{{Path: p, CanonicalPath: p, Coverage: constraints.CoverageFull}, {Path: q, CanonicalPath: q, Coverage: constraints.CoverageFull}}, Outcome: "verified"}
	r := rule("guard", "guard", map[string]any{"engine": "cel", "expr": `changed("**") && !command_matches("ok")`})
	e.record(nopLogger(), f.scope, TraceActivity{}, WorktreeTool{Tool: "Bash", ID: "shell", Input: json.RawMessage(`{"command":"ok"}`)}, []orgconstraints.Rule{r})
	s, _ := constraints.Load(f.scope)
	if !slices.Contains(e.Window.Gaps, "group_window") || len(s.Run.Flagged) != 1 || s.Run.Flagged[0].ToolUseID != "writer" || s.Run.Flagged[0].Path != "owned.txt" {
		t.Fatalf("mixed ownership: gaps=%v flags=%+v", e.Window.Gaps, s.Run.Flagged)
	}
}

func TestGroupCannotQueueCapturedOffJudgement(t *testing.T) {
	f := newPerCall(t)
	setGoal(t, f)
	s, _ := constraints.Load(f.scope)
	count := scriptJudge(t, nil)
	e := WorktreeEffect{Window: &WindowEffect{ID: "g", Members: []string{"a", "b"}}, Outcome: "verified", Changes: []constraints.FileChange{{Path: filepath.Join(f.root, "f")}}, goalRevision: s.EffectiveGoal().Revision}
	queueToolJudgement(nopLogger(), f.scope, f.root, "Bash", json.RawMessage(`{"command":"pwd"}`), "b", "", "", &e, nil)
	if *count != 0 {
		t.Fatalf("judge called %d times with capture off", *count)
	}
}

func TestWindowJudgementKeepsOwnerAndModes(t *testing.T) {
	f := newPerCall(t)
	a := constraints.ActiveRule{UID: "abc", RevisionUID: "v", Method: constraints.MethodJudged, Source: constraints.SourceRepo}
	j := (windowCheck{owned: true, root: f.root, set: "checkout", rule: a}).judgedItem()
	if j.OwnerCheckout != f.root || j.RuleSet != "checkout" || j.UID != a.UID {
		t.Fatal(j)
	}
}

func TestWindowEnforcementPrefixesUseOriginalCommand(t *testing.T) {
	c := catalystClass{class: "action", scope: "all", triggers: []string{"git push"}}
	f := perCallFrame{kind: constraints.CallChange}
	for _, x := range []struct {
		cmd              string
		group, skip, gap bool
	}{{"git push", false, false, false}, {"ls", false, true, false}, {"ls", true, false, true}} {
		in := PerCallInput{Tool: "Bash", Input: json.RawMessage(`{"command":"` + x.cmd + `"}`)}
		skip, gap := windowApplicability(c, in, f, x.group, func(perCallFrame) string { return "" })
		if skip != x.skip || gap != x.gap {
			t.Fatalf("%+v => %t,%t", x, skip, gap)
		}
	}
}

func TestMultipleObservedCheckoutsJudgeEachWindowOnce(t *testing.T) {
	f := newPerCall(t)
	setGoal(t, f)
	s, _ := constraints.Load(f.scope)
	count := scriptJudge(t, nil)
	for _, id := range []string{"window-one", "window-two"} {
		e := WorktreeEffect{Window: &WindowEffect{ID: id, Single: true, Members: []string{"same-call"}}, Outcome: "verified", Changes: []constraints.FileChange{{Path: filepath.Join(f.root, id)}}, goalRevision: s.EffectiveGoal().Revision, capture: true, independentJudgement: true}
		queueToolJudgement(nopLogger(), f.scope, f.root, "Bash", json.RawMessage(`{"command":"pwd"}`), "same-call", "", "", &e, nil)
	}
	if *count != 2 {
		t.Fatalf("judgements=%d", *count)
	}
}

func TestGroupGoalRevisionBindsParticipatingSession(t *testing.T) {
	f := newPerCall(t)
	v := 7
	e := WorktreeEffect{goalRevision: 3, Window: &WindowEffect{nativeMembers: []windowMember{{Session: "different"}, {Session: f.scope.Key(), GoalRevision: &v}}}}
	if got := e.revisionFor(f.scope); got != 7 {
		t.Fatalf("closing session inherited opener goal revision %d", got)
	}
}
