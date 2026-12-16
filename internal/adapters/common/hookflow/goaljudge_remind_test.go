package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// nativeAskContract renders an ask as the provider's own permission prompt,
// as Claude Code's contract does.
type nativeAskContract struct{ denyContract }

func (nativeAskContract) RenderAsk(a Ask) ([]byte, string) {
	b, _ := json.Marshal(map[string]string{"decision": "ask", "reason": a.Reason})
	return b, "ask"
}

// goalJudgeAgent is one agent's PreToolUse shape: its output contract and
// whether its native ask is off (Claude Code in bypassPermissions).
type goalJudgeAgent struct {
	name        string
	contract    OutputContract
	noNativeAsk bool
	held        bool // the agent is told nothing on a call that goes on (Muse)
}

var goalJudgeAgents = []goalJudgeAgent{
	{name: "claude-code", contract: nativeAskContract{}},
	{name: "claude-code-bypass", contract: nativeAskContract{}, noNativeAsk: true},
	{name: "codex", contract: denyContract{}},
	{name: "muse", contract: heldContract{}, held: true},
}

// goalJudgeCall runs one call through the local gate and then the per-call
// evaluation, as the adapters do, and settles what both recorded with the
// answer the call got; a call that went on is judged after it ran, as its
// PostToolUse does. It reports whether the call was stopped, the line
// written, and the note the agent was given with a call that went on.
func goalJudgeCall(t *testing.T, a goalJudgeAgent, scope constraints.Scope, root, rel, body, toolUseID string) (stopped bool, out, note string) {
	t.Helper()
	logger := log.New(io.Discard, "", 0)
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, filepath.FromSlash(rel)), "content": body})
	var buf bytes.Buffer
	local := LocalGate(context.Background(), &buf, logger, a.contract, scope, root, "Write", in, toolUseID)
	if local.Handled {
		return true, buf.String(), ""
	}
	pc := PerCallGate(context.Background(), &buf, logger, PerCallInput{Contract: a.contract, Scope: scope, Cwd: root, Tool: "Write",
		Input: in, ToolUseID: toolUseID, NoNativeAsk: a.noNativeAsk, AlignmentPolicy: local.AlignmentPolicy,
		AlignmentNote: local.Notification, GoalWarned: local.GoalWarned, GoalApproval: local.GoalApproval, Reservation: local})
	if pc.Handled {
		local.SettleBeforeDispatch(logger, pc)
		return true, buf.String(), ""
	}
	// The gate after the checks lets the call go on with the note; the
	// call runs, and its PostToolUse has the goal judge judge it.
	note = JoinNotes(local.Notification, pc.Notification)
	response := ApplyResult{WriteState: "complete", Emitted: true}
	local.SettleResponse(logger, response, note)
	pc.SettleResponse(logger, response, note)
	queuePostJudgement(logger, scope, root, "Write", in, toolUseID)
	return false, buf.String(), note
}

func asksTheDeveloper(out string) bool {
	return strings.Contains(out, `"decision":"ask"`) || (strings.Contains(out, "Question title:") && strings.Contains(out, "Allow once"))
}

// On every agent, the goal judge judges a change after it ran: the change
// itself goes on, and in block mode, once the agent was reminded of a flag
// already, the next change is held with the drift question, which names the
// earlier change and the model's reason.
func TestGoalJudgeHoldsTheNextChangeOnEveryAgent(t *testing.T) {
	for _, a := range goalJudgeAgents {
		t.Run(a.name, func(t *testing.T) {
			root, scope := goalJudgeRepeatSession(t, "goal-judge-"+a.name)
			stopped, out, note := goalJudgeCall(t, a, scope, root, "login/index.ts", "change flow", "first")
			if stopped || asksTheDeveloper(out) || note != "" {
				t.Fatalf("the change was stopped or told something before it was judged: stopped=%v out=%s note=%q", stopped, out, note)
			}
			if s, _ := constraints.Load(scope); s.Interruptions.Total != 0 {
				t.Fatalf("the change interrupted the developer: %+v", s.Interruptions)
			}
			stopped, out, _ = goalJudgeCall(t, a, scope, root, "login/form.ts", "another change", "second")
			if !stopped || !asksTheDeveloper(out) {
				t.Fatalf("the next change was not held with the question: stopped=%v %s", stopped, out)
			}
			for _, want := range []string{"login/index.ts", "Assessment:"} {
				if !strings.Contains(out, want) {
					t.Fatalf("the question lacks %q: %s", want, out)
				}
			}
		})
	}
}

func TestStructuralGoalEvidenceReachesOnlyModelJudge(t *testing.T) {
	for _, a := range goalJudgeAgents[:3] {
		t.Run(a.name, func(t *testing.T) {
			root, scope := goalJudgeRepeatSession(t, "goal-judge-out-"+a.name)
			stopped, out, note := goalJudgeCall(t, a, scope, root, "billing/invoice.go", "package billing", "first")
			if stopped || out != "" || note != "" {
				t.Fatalf("structural inference was applied before the model response: stopped=%t out=%q note=%q", stopped, out, note)
			}
			state, err := constraints.Load(scope)
			if err != nil || len(state.PostJudgements) != 1 ||
				!strings.Contains(state.PostJudgements[0].Request.Action, "outside the area") ||
				!strings.Contains(state.PostJudgements[0].Request.Action, "billing/invoice.go") {
				t.Fatalf("structural observations were missing from the goal request: %+v, %v", state.PostJudgements, err)
			}
			if stopped, out, _ := goalJudgeCall(t, a, scope, root, "login/form.ts", "change", "second"); !stopped || !strings.Contains(out, "billing/invoice.go") {
				t.Fatalf("the judge's verdict did not hold the next change: %s", out)
			}
		})
	}
}

// goalJudgeSession is a block-mode session whose goal covers login/** and a
// judge that says every changing call breaks the goal.
func goalJudgeSession(t *testing.T, sid string) (root string, scope constraints.Scope) {
	t.Helper()
	goalEnv(t, true)
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{
		LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock},
	}); err != nil {
		t.Fatal(err)
	}
	scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks})
	root = constraints.Canonical(t.TempDir())
	scope = testScope(t, sid, root)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Extracted.Goal = constraints.Goal{Source: constraints.SourceExtracted, Text: "Fix the login page", Status: constraints.GoalActive,
			Revision: 1, AreaPaths: []string{"login/**"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return root, scope
}

// A BLOCK remains held until the developer answers, even when other questions
// have exhausted the legacy native-ask cap.
func TestGoalQuestionStaysBlockedUntilAnswered(t *testing.T) {
	codex := goalJudgeAgents[2]
	root, scope := goalJudgeRepeatSession(t, "goal-pending")
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		for range MaxAsksPerSession {
			constraints.OpenAsk(s, constraints.AskRecord{RuleUID: "other", Method: constraints.MethodJudged, Path: "elsewhere"}, time.Now())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	goalJudgeCall(t, codex, scope, root, "login/index.ts", "first", "first")
	for i := 0; i < 3; i++ {
		stopped, out, _ := goalJudgeCall(t, codex, scope, root, "login/form.ts", "change flow", "held")
		if !stopped || !asksTheDeveloper(out) {
			t.Fatalf("pending action escaped: %s", out)
		}
	}
	state, _ := constraints.Load(scope)
	if len(constraints.PendingDriftQuestions(state)) != 1 {
		t.Fatal("identical retries created duplicate questions")
	}
}

func TestSemanticDriftReplyParity(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	for _, agent := range goalJudgeAgents {
		for _, answer := range []struct {
			name, reply      string
			allowed, changed bool
		}{
			{"once", "Allow once", true, false},
			{"task", "include login/form.ts in this task", true, true},
			{"wrong", "This drift warning is wrong", true, false},
			{"decline", "No", false, false},
			{"ambiguous", "yes", false, false},
		} {
			t.Run(agent.name+"/"+answer.name, func(t *testing.T) {
				root, scope := goalJudgeRepeatSession(t, "semantic-reply")
				goalJudgeCall(t, agent, scope, root, "login/index.ts", "first change", "first")
				stopped, out, _ := goalJudgeCall(t, agent, scope, root, "login/form.ts", "second change", "second")
				if !stopped || !asksTheDeveloper(out) {
					t.Fatalf("no drift question: %s", out)
				}
				for _, want := range []string{"Original goal (recorded):", "Proposed action:", "Assessment:"} {
					if !strings.Contains(out, want) {
						t.Fatalf("missing explanation %s", want)
					}
				}
				before, _ := constraints.Load(scope)
				var reply bytes.Buffer
				if !ResolveNaturalDrift(t.Context(), &reply, log.New(io.Discard, "", 0), scope, "answer-turn", answer.reply, true) {
					t.Fatal("reply not resolved")
				}
				after, _ := constraints.Load(scope)
				if (after.EffectiveGoal().Revision != before.EffectiveGoal().Revision) != answer.changed {
					t.Fatal("unexpected goal mutation")
				}
				stopped, out, _ = goalJudgeCall(t, agent, scope, root, "login/form.ts", "second change", "retry")
				if stopped == answer.allowed {
					t.Fatalf("retry stopped=%v want allowed=%v: %s", stopped, answer.allowed, out)
				}
				if answer.name == "once" {
					stopped, out, _ = goalJudgeCall(t, agent, scope, root, "login/form.ts", "second change", "another-retry")
					if !stopped {
						t.Fatal("once approval reused")
					}
				}
			})
		}
	}
}
