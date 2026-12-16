package timeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// judgementRecord is a goal.judgement record as the hook (queued) and the
// background runner (done, failed) write it.
func judgementRecord(provider, outcome string, offset int, detail map[string]any) trace.Record {
	return trace.Record{TS: testTime.Add(time.Duration(offset) * time.Second), Provider: provider, SessionRef: testScope,
		SessionID: "native", Stage: trace.StageGoalJudgement, Outcome: outcome, Detail: detail}
}

func TestTimelineGoalJudgementFollowsItsToolCall(t *testing.T) {
	queued := func(call string, offset int) trace.Record {
		return judgementRecord("claude-code", "queued", offset, map[string]any{"tool_use_id": call, "runner_started": true})
	}
	answered := func(call, goal string, broken, offset int) trace.Record {
		return judgementRecord("claude-code", "done", offset, map[string]any{"tool_use_id": call, "goal": goal, "rules_broken": broken, "code": ""})
	}
	failed := func(call, code string, offset int) trace.Record {
		return judgementRecord("claude-code", "failed", offset, map[string]any{"tool_use_id": call, "goal": "", "rules_broken": 0, "code": code})
	}
	for _, tc := range []struct {
		name       string
		judgements []trace.Record
		want       *GoalCheck
	}{
		{"none recorded", nil, nil},
		{"queued", []trace.Record{queued("call", 1)}, &GoalCheck{State: "queued"}},
		{"answered on goal", []trace.Record{queued("call", 1), answered("call", "ok", 0, 5)}, &GoalCheck{State: "answered", Goal: "ok"}},
		{"answered off goal with broken rules", []trace.Record{queued("call", 1), answered("call", "breaks", 2, 5)}, &GoalCheck{State: "answered", Goal: "breaks", RulesBroken: 2}},
		{"not answered", []trace.Record{queued("call", 1), failed("call", "timeout", 5)}, &GoalCheck{State: "not_answered", Code: "timeout"}},
		{"an outcome read before its queued record still wins", []trace.Record{answered("call", "unsure", 0, 5), queued("call", 9)}, &GoalCheck{State: "answered", Goal: "unsure"}},
		{"another call's judgement", []trace.Record{answered("other", "breaks", 1, 5)}, nil},
		{"another provider's call", []trace.Record{judgementRecord("codex", "done", 5, map[string]any{"tool_use_id": "call", "goal": "breaks"})}, nil},
		{"an unknown outcome", []trace.Record{judgementRecord("claude-code", "started", 5, map[string]any{"tool_use_id": "call"})}, nil},
		{"values its writer never produces", []trace.Record{judgementRecord("claude-code", "done", 5, map[string]any{"tool_use_id": "call", "goal": "maybe", "rules_broken": -3, "code": "bad code\n"})}, &GoalCheck{State: "answered"}},
		{"a control character in the call id", []trace.Record{answered("ca\nll", "breaks", 0, 5)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := append([]trace.Record{toolRecord("claude-code", "call", "post", "succeeded")}, tc.judgements...)
			for _, listOnly := range []bool{false, true} {
				b, err := NewBuilder(testScope, Options{ListOnly: listOnly})
				if err != nil {
					t.Fatal(err)
				}
				for i, r := range records {
					if err := b.Add(string(rune('a'+i)), r); err != nil {
						t.Fatal(err)
					}
				}
				activities, err := b.Build(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				// A judgement is a fact about its call, never an activity or evidence of its own.
				if len(activities) != 1 || activities[0].Item.EvidenceCount != 1 {
					t.Fatalf("got %d activities, want the one call", len(activities))
				}
				got := activities[0].Item.GoalCheck
				if (got == nil) != (tc.want == nil) || got != nil && (got.State != tc.want.State || got.Goal != tc.want.Goal || got.RulesBroken != tc.want.RulesBroken || got.Code != tc.want.Code) {
					t.Fatalf("goal check %+v, want %+v", got, tc.want)
				}
			}
		})
	}
}

func TestTimelineGoalJudgementWireShape(t *testing.T) {
	a := projectForTest(t, toolRecord("claude-code", "call", "post", "succeeded"),
		judgementRecord("claude-code", "failed", 5, map[string]any{"tool_use_id": "call", "code": "model_unavailable"}))
	raw, err := json.Marshal(a[0].Item)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"goal_check":{"state":"not_answered","code":"model_unavailable"}`) {
		t.Fatalf("item %s", raw)
	}
	plain, _ := json.Marshal(projectForTest(t, toolRecord("claude-code", "call", "post", "succeeded"))[0].Item)
	if strings.Contains(string(plain), "goal_check") {
		t.Fatalf("a call with no judgement names one: %s", plain)
	}
}

// The activity document carrying a silent note and a goal check matches the
// published timeline contract.
func TestTimelineNotCheckedAndGoalCheckMatchTheContract(t *testing.T) {
	raw, err := os.ReadFile("../../api/timeline.v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract any
	if err = json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err = compiler.AddResource("timeline.json", contract); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("timeline.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewBuilder(testScope, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range []trace.Record{toolRecord("claude-code", "call", "pre", "succeeded"),
		governanceRecord("call", "pre", "per_call", "not_checked", "Not checked against the goal: src/app.go; the model did not answer (timeout).", 1),
		judgementRecord("claude-code", "done", 5, map[string]any{"tool_use_id": "call", "goal": "breaks", "rules_broken": 1})} {
		// Evidence ids as the index writes them.
		if err = b.Add(fmt.Sprintf("e1_%064x", i+1), r); err != nil {
			t.Fatal(err)
		}
	}
	activities, err := b.Build(context.Background())
	if err != nil || len(activities) != 1 {
		t.Fatalf("activities %d, %v", len(activities), err)
	}
	a := activities[0]
	if a.Item.Status != "not_checked" || a.Item.GoalCheck == nil {
		t.Fatalf("item %+v", a.Item)
	}
	doc := map[string]any{"schema_version": 1, "projection_version": ProjectionVersion, "session_ref": testScope, "mode": "activity", "snapshot": "snapshot",
		"activity": a.Item, "content": a.Content, "checks": a.Item.Governance, "facts": a.Facts, "usage": a.Usage, "timing": a.Timing, "evidence": a.Evidence}
	encoded, _ := json.Marshal(doc)
	var decoded any
	if err = json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if err = schema.Validate(decoded); err != nil {
		t.Fatal(err)
	}
}
