package hookflow

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestAgentPlanOfReadsEachAgentsTaskList(t *testing.T) {
	for _, tc := range []struct {
		name, tool, input string
		want              []string
		ok                bool
	}{
		{"claude todos", "TodoWrite", `{"todos":[{"content":"Fix login","status":"in_progress","activeForm":"Fixing"},{"content":"Add test","status":"pending"}]}`, []string{"Fix login", "Add test"}, true},
		{"codex plan", "update_plan", `{"explanation":"x","plan":[{"step":"Read the form","status":"completed"},{"step":"Patch it","status":"pending"}]}`, []string{"Read the form", "Patch it"}, true},
		{"muse todos by mcp name", "mcp__muse__write_todos", `{"todos":["one","two"]}`, []string{"one", "two"}, true},
		{"empty list", "TodoWrite", `{"todos":[]}`, nil, true},
		{"another tool with a plan field", "Bash", `{"plan":[{"step":"x"}]}`, nil, false},
		{"not json", "TodoWrite", `nope`, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := AgentPlanOf(tc.tool, json.RawMessage(tc.input))
			if ok != tc.ok || strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("AgentPlanOf = %q, %v; want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// The list is bounded and redacted before it is kept.
func TestAgentPlanOfBoundsAndRedacts(t *testing.T) {
	var items []map[string]string
	for i := 0; i < 30; i++ {
		items = append(items, map[string]string{"content": strings.Repeat("a", 500)})
	}
	items[0]["content"] = "use key AKIAIOSFODNN7EXAMPLE to deploy"
	raw, _ := json.Marshal(map[string]any{"todos": items})
	got, _ := AgentPlanOf("TodoWrite", raw)
	if len(got) != constraints.MaxPlanTasks {
		t.Fatalf("kept %d tasks", len(got))
	}
	for _, task := range got {
		if len(task) > constraints.MaxPlanTaskBytes {
			t.Fatalf("a task has %d bytes", len(task))
		}
	}
	if strings.Contains(got[0], "AKIAIOSFODNN7EXAMPLE") {
		t.Fatalf("a secret was kept: %q", got[0])
	}
}

// A planning tool's call records the list in the session; the goal judge is
// then shown it, and the agent's reasoning, with the next changing call.
func TestStagedJudgementCarriesTheAgentsReasoningAndPlan(t *testing.T) {
	f := newPerCall(t)
	var seen constraints.BatchRequest
	scriptJudge(t, nil)
	prev := perCallJudge
	perCallJudge = func(c context.Context, cl *lms.Client, s constraints.State, req constraints.BatchRequest) constraints.BatchVerdicts {
		seen = req
		return prev(c, cl, s, req)
	}
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error { constraints.SetGoal(s, "Fix the login page"); return nil }); err != nil {
		t.Fatal(err)
	}
	logger := log.New(io.Discard, "", 0)
	PerCallGate(t.Context(), io.Discard, logger, PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "TodoWrite",
		Input: json.RawMessage(`{"todos":[{"content":"Fix login","status":"pending"}]}`)})
	if st, _ := constraints.Load(f.scope); len(st.AgentPlan) != 1 || st.AgentPlan[0] != "Fix login" {
		t.Fatalf("the plan was not kept: %+v", st.AgentPlan)
	}
	input := f.edit(t, "login/a.ts", "x")
	PerCallGate(t.Context(), io.Discard, logger, PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write", Input: input,
		ToolUseID: "t1", Reasoning: func() string { return "Fixing login with key AKIAIOSFODNN7EXAMPLE" }})
	queuePostJudgement(logger, f.scope, f.root, "Write", input, "t1")
	if seen.Plan == nil || seen.Plan[0] != "Fix login" || !strings.Contains(seen.Reasoning, "Fixing login") || strings.Contains(seen.Reasoning, "AKIAIOSFODNN7EXAMPLE") {
		t.Fatalf("the judge was shown: reasoning=%q plan=%q", seen.Reasoning, seen.Plan)
	}
}

func TestPrepareReasoningKeepsTheEndWithinTheCap(t *testing.T) {
	long := strings.Repeat("é", constraints.MaxReasoningBytes) + " the last words"
	got := PrepareReasoning(long)
	if len(got) > constraints.MaxReasoningBytes || !strings.HasSuffix(got, "the last words") {
		t.Fatalf("PrepareReasoning kept %d bytes, ends %q", len(got), got[max(0, len(got)-20):])
	}
}

// Finished items stay in the list (the goal judge reads it whole) and are
// also reported apart, for the room to leave out.
func TestAgentPlanItemsReportsFinishedTasks(t *testing.T) {
	tasks, done, ok := agentPlanItems("update_plan", json.RawMessage(`{"plan":[`+
		`{"step":"Read the form","status":"completed"},{"step":"Patch it","status":"in_progress"},`+
		`{"step":"Drop the old flag","status":"cancelled"}]}`))
	if !ok || strings.Join(tasks, "|") != "Read the form|Patch it|Drop the old flag" || strings.Join(done, "|") != "Read the form|Drop the old flag" {
		t.Fatalf("tasks %q, done %q, %v", tasks, done, ok)
	}
	if _, done, _ := agentPlanItems("mcp__muse__write_todos", json.RawMessage(`{"todos":["one","two"]}`)); len(done) != 0 {
		t.Fatalf("plain strings have no status: %q", done)
	}
}
