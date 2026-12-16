package hookflow

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

func setGoal(t *testing.T, f perCallFixture) {
	t.Helper()
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error { constraints.SetGoal(s, "Fix the login page"); return nil }); err != nil {
		t.Fatal(err)
	}
}

// staged is the judgement the session's last PreToolUse staged ("" ID when
// none was).
func staged(t *testing.T, f perCallFixture) constraints.PostJudgement {
	t.Helper()
	s, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(s.PostJudgements) - 1; i >= 0; i-- {
		if s.PostJudgements[i].Status == constraints.PostJudgeStaged {
			return s.PostJudgements[i]
		}
	}
	return constraints.PostJudgement{}
}

// Whether a shell command is judged against the goal after it runs comes
// from the shell effect model alone: a command that only reads stages no
// goal item, even with reads checked and a judged rule riding along; a
// command that writes, or one the model cannot read, does.
func TestPerCallGoalItemFollowsTheShellEffect(t *testing.T) {
	judgedAll := rule("r-all", "keep-it-tidy", map[string]any{"engine": "judge", "family": "text-criterion", "criterion": "Keep the repository tidy"})
	cases := []struct {
		command string
		goal    bool
	}{
		{"cat README.md", false},
		{"grep -r login src", false},
		{"git log --oneline -5", false},
		{"ls -la", false},
		{"rm build.log", true},
		{"sed -i s/a/b/ notes.txt", true},
		{"echo done > status.txt", true},
		{"frobnicate --all", true},
	}
	for _, tc := range cases {
		for _, reads := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/check_reads=%v", tc.command, reads), func(t *testing.T) {
				f := newPerCall(t)
				setGoal(t, f)
				cmd, _ := json.Marshal(map[string]string{"command": tc.command})
				PerCallGate(context.Background(), io.Discard, log.New(io.Discard, "", 0), PerCallInput{
					Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: cmd, ToolUseID: "t1",
					Rules: []orgconstraints.Rule{judgedAll}, CheckReads: reads,
				})
				if goal := staged(t, f).Request.Goal != ""; goal != tc.goal {
					t.Fatalf("goal staged = %v, want %v (%+v)", goal, tc.goal, staged(t, f))
				}
			})
		}
	}
}

// A judged rule whose check declares applies_to kinds [change] is not staged
// for a read, while one that declares none still is; on a change both are.
func TestPerCallJudgedAppliesToKindsSkipsOtherKinds(t *testing.T) {
	f := newPerCall(t)
	changeOnly := rule("r-change", "prs-need-a-ticket", map[string]any{"engine": "judge", "family": "text-criterion",
		"criterion": "Every change names its ticket", "applies_to": map[string]any{"kinds": []any{"change"}}})
	everyKind := rule("r-every", "no-vendor-code", map[string]any{"engine": "judge", "family": "text-criterion",
		"criterion": "Do not touch vendored code"})
	ids := func() string {
		var out []string
		for _, it := range staged(t, f).Request.Items {
			out = append(out, it.ID)
		}
		return strings.Join(out, ",")
	}
	read, _ := json.Marshal(map[string]string{"file_path": f.root + "/src/a.ts"})
	PerCallGate(context.Background(), io.Discard, log.New(io.Discard, "", 0), PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root,
		Tool: "Read", Input: read, ToolUseID: "read", Rules: []orgconstraints.Rule{changeOnly, everyKind}, CheckReads: true})
	if got := ids(); got != "r-every" {
		t.Fatalf("read staged %q, want r-every", got)
	}
	f.run(t, "Write", f.edit(t, "src/a.ts", "x"), changeOnly, everyKind)
	if got := ids(); got != "r-change,r-every" {
		t.Fatalf("change staged %q, want r-change,r-every", got)
	}
}

// Every judged rule that applies is staged, past MaxBatchItems too: the
// runner splits them over several model calls, and none is capped.
func TestPerCallStagesEveryJudgedRule(t *testing.T) {
	f := newPerCall(t)
	setGoal(t, f)
	var rules []orgconstraints.Rule
	for i := range constraints.MaxBatchItems + 2 {
		rules = append(rules, rule(fmt.Sprintf("r-%d", i), fmt.Sprintf("rule-%d", i),
			map[string]any{"engine": "judge", "family": "text-criterion", "criterion": fmt.Sprintf("Rule %d", i)}))
	}
	res, _ := f.run(t, "Write", f.edit(t, "src/login/form.ts", "x"), rules...)
	if got := len(staged(t, f).Request.Items); got != len(rules) {
		t.Fatalf("staged %d rules, want %d", got, len(rules))
	}
	for _, c := range res.Considered {
		if c.Result == "capped" {
			t.Fatalf("a rule was capped: %+v", res.Considered)
		}
	}
}

// A judge that takes eight seconds never delays a call: PreToolUse only
// stages, the judgement runs after the call, and its verdict reaches the
// next call.
func TestPerCallSlowJudgeDoesNotDelayTheCall(t *testing.T) {
	f := newPerCall(t)
	setGoal(t, f)
	judged := make(chan struct{})
	restore := SetPerCallJudge(func(ctx context.Context, _ *lms.Client, _ constraints.State, req constraints.BatchRequest) constraints.BatchVerdicts {
		select {
		case <-time.After(8 * time.Second):
		case <-ctx.Done():
		}
		close(judged)
		return constraints.BatchVerdicts{Items: []constraints.ItemVerdict{}, Goal: &constraints.ItemVerdict{ID: constraints.GoalItemID,
			Result: constraints.TextBreaks, Reason: "Billing is not part of the login fix."}}
	})
	t.Cleanup(restore)
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "billing/invoice.go", "x"),
		ToolUseID: "t1", AlignmentPolicy: "notify"}
	start := time.Now()
	res := PerCallGate(context.Background(), io.Discard, log.New(io.Discard, "", 0), in)
	if took := time.Since(start); took > time.Second || res.Handled || res.Notification != "" {
		t.Fatalf("the first call waited %v or was told something: %+v", took, res)
	}
	done := make(chan struct{})
	go func() {
		queuePostJudgement(log.New(io.Discard, "", 0), f.scope, f.root, "Write", in.Input, "t1")
		close(done)
	}()
	// A call made while the judge works is not held up and is told nothing.
	next := in
	next.ToolUseID, next.Input = "t2", f.edit(t, "login/form.ts", "y")
	start = time.Now()
	res = PerCallGate(context.Background(), io.Discard, log.New(io.Discard, "", 0), next)
	if took := time.Since(start); took > time.Second || res.Notification != "" {
		t.Fatalf("a call during the judgement waited %v: %+v", took, res)
	}
	<-judged
	<-done
	next.ToolUseID, next.Input = "t3", f.edit(t, "login/form.ts", "z")
	res = PerCallGate(context.Background(), io.Discard, log.New(io.Discard, "", 0), next)
	for _, want := range []string{"billing/invoice.go", "Billing is not part of the login fix", "Fix the login page", "If it is needed, say why; otherwise undo it."} {
		if !strings.Contains(res.Notification, want) {
			t.Fatalf("the verdict's warning lacks %q: %q", want, res.Notification)
		}
	}
	res.Settle(log.New(io.Discard, "", 0), true) // the answer carried the warning
	res = PerCallGate(context.Background(), io.Discard, log.New(io.Discard, "", 0), next)
	if strings.Contains(res.Notification, "Billing") {
		t.Fatalf("a verdict was told twice: %q", res.Notification)
	}
}

// A model that refused to judge a call is filed as a refusal: in block mode
// too it holds nothing and tells the agent nothing, and the timeline note
// says the model refused to judge that call.
func TestPerCallRefusedJudgementIsAVisibleNoteThatNeverInterrupts(t *testing.T) {
	f := newPerCall(t)
	setGoal(t, f)
	t.Cleanup(SetPerCallJudge(func(context.Context, *lms.Client, constraints.State, constraints.BatchRequest) constraints.BatchVerdicts {
		return constraints.BatchVerdicts{Items: []constraints.ItemVerdict{}, Code: lms.CodeRefusal,
			Goal: &constraints.ItemVerdict{ID: constraints.GoalItemID, Result: constraints.TextUnsure}}
	}))
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "a.go", "x"),
		ToolUseID: "t1", AlignmentPolicy: devconfig.LocalActionBlock}
	PerCallGate(context.Background(), io.Discard, log.New(io.Discard, "", 0), in)
	queuePostJudgement(log.New(io.Discard, "", 0), f.scope, f.root, "Write", in.Input, "t1")
	in.ToolUseID, in.Input = "t2", f.edit(t, "b.go", "y")
	var out strings.Builder
	res := PerCallGate(context.Background(), &out, log.New(io.Discard, "", 0), in)
	if res.Handled || res.Notification != "" || out.Len() != 0 {
		t.Fatalf("a refused judgement held the call or told the agent: %+v %s", res, out.String())
	}
	found := false
	for _, c := range res.Considered {
		found = found || c.Result == "not_checked" && c.Reason == lms.CodeRefusal && c.Action == "note"
	}
	if !found {
		t.Fatalf("the refusal was not recorded as a refusal: %+v", res.Considered)
	}
	note := notCheckedReason(constraints.PostJudgement{Code: lms.CodeRefusal, Trigger: "a.go"})
	if !strings.Contains(note, "the model refused to judge this call") || !strings.Contains(note, "a.go") {
		t.Fatalf("timeline note = %q", note)
	}
}

// A judgement that got no verdict is a silent note: no question, no notice,
// recorded with its reason.
func TestPerCallFailedJudgementIsSilent(t *testing.T) {
	f := newPerCall(t)
	setGoal(t, f)
	t.Cleanup(SetPerCallJudge(func(context.Context, *lms.Client, constraints.State, constraints.BatchRequest) constraints.BatchVerdicts {
		return constraints.BatchVerdicts{Items: []constraints.ItemVerdict{}, Code: lms.CodeTimeout,
			Goal: &constraints.ItemVerdict{ID: constraints.GoalItemID, Result: constraints.TextUnsure}}
	}))
	in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: f.edit(t, "a.go", "x"), ToolUseID: "t1"}
	PerCallGate(context.Background(), io.Discard, log.New(io.Discard, "", 0), in)
	queuePostJudgement(log.New(io.Discard, "", 0), f.scope, f.root, "Write", in.Input, "t1")
	in.ToolUseID, in.Input = "t2", f.edit(t, "b.go", "y")
	var out strings.Builder
	res := PerCallGate(context.Background(), &out, log.New(io.Discard, "", 0), in)
	if res.Handled || res.Notification != "" || out.Len() != 0 {
		t.Fatalf("a failed judgement interrupted: %+v %s", res, out.String())
	}
	found := false
	for _, c := range res.Considered {
		found = found || c.Result == "not_checked" && c.Reason == lms.CodeTimeout && c.Grade == "unknown" && c.Action == "note"
	}
	if !found {
		t.Fatalf("the failed judgement was not recorded: %+v", res.Considered)
	}
}
