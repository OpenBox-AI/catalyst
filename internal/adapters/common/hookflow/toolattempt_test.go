package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/desktopapproval"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

func TestDesktopClaimCannotReplaceCurrentScopeOrSpendAlongsideChat(t *testing.T) {
	for _, changeGoal := range []bool{false, true} {
		name := "chat grant wins"
		if changeGoal {
			name = "old goal claim is rejected"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			scope := constraints.Scope{Provider: "codex", Checkout: root, SessionID: "desktop-claim"}
			state := constraints.State{SessionID: scope.SessionID, ProjectRoot: root, DesktopTurnNonce: "turn"}
			state.Extracted.Goal = constraints.Goal{Text: "Edit inside the task area", Revision: 1,
				Status: constraints.GoalActive, AreaPaths: []string{"allowed/**"}}
			state.Drift.FilesInSegment = []string{constraints.Canonical(filepath.Join(root, "allowed", "existing.txt"))}
			state.Drift.CoverageExact = true
			budget := constraints.DriftConfig{MaxFiles: 1}
			snapshot := state
			desktop := desktopEdit{action: desktopapproval.Action{Revision: 1, Turn: state.DesktopTurnNonce}, segment: state.Drift.Segment}
			if changeGoal {
				state.Extracted.Goal.Revision++
			}
			target := filepath.Join(root, "different", "file.txt")
			input, err := json.Marshal(map[string]string{"file_path": target, "content": "example"})
			if err != nil {
				t.Fatal(err)
			}
			effect := constraints.ClassifyCall("Write", input, root, nil, nil)
			attempt := constraints.NewAttempt("Write", input, root, "retry")
			key := constraints.CallActionKey("Write", effect.Changes, attempt)
			dr := constraints.DecideDrift(state, effect.DriftChanges(), budget, key, attempt)
			now := time.Now()
			constraints.RemindDrift(&state, dr, "earlier", "", now)
			q := constraints.CommitDrift(&state, dr, true, "May drift from the task", now)
			if q == nil {
				t.Fatal("expected the current goal to ask about the edit")
			}
			if !changeGoal {
				answered := constraints.ResolveDrift(&state, constraints.DriftReply{SessionID: state.SessionID,
					QuestionID: q.ID, ExplicitID: true, GoalRevision: dr.GoalRevision, Form: constraints.DriftAckOnce})
				if answered.Status != constraints.DriftApplied {
					t.Fatalf("chat reply = %s", answered.Status)
				}
			}
			reservation := toolReservationFor(context.Background(), scope, attempt, "retry")
			x := localDecision{snapshot: snapshot, cfg: budget, reservation: reservation, effect: effect, changes: effect.Changes,
				key: key, attempt: attempt, toolUseID: "retry", taken: true, desktop: desktop}
			if err := x.decide(&state); err != nil {
				t.Fatal(err)
			}
			if x.deny != changeGoal || x.usedDesktopClaim(scope, &desktopClaim{edit: desktop, id: "reserved"}) != nil {
				t.Fatal("the broker claim was used despite a current chat grant or a goal change")
			}
			if changeGoal {
				return
			}
			// The chat answer lets the call through and holds for this
			// exact call for the rest of the session: it is reserved with
			// the call but never moved out of the session or spent.
			if _, ok := state.ToolAttempts[reservation.key]; x.approval == nil || !ok {
				t.Fatal("the current chat grant did not let the reserved call through")
			}
			if len(state.ToolAttempts[reservation.key].DriftGrants) != 0 || !constraints.HasDriftOnce(state, key) {
				t.Fatal("the chat answer was moved out of the session")
			}
		})
	}
}

// A verdict for a goal or a rule revision that changed while it was being
// judged never acts: it holds nothing, asks nothing and is recorded stale.
func TestGoalAttempt_StaleJudgeCannotAct(t *testing.T) {
	for _, revise := range []string{"goal", "authored_rule"} {
		t.Run(revise, func(t *testing.T) {
			root, scope := goalJudgeSession(t, "stale-"+revise)
			rules := []orgconstraints.Rule{{RuleUID: "rule", RuleRevisionUID: "revision-1", Check: json.RawMessage(`{"engine":"judge"}`),
				Label: "Current Task", Instruction: "Stay on the current task", Status: "active"}}
			entered, resumed := make(chan struct{}), make(chan struct{})
			t.Cleanup(SetPerCallJudge(func(ctx context.Context, c *lms.Client, s constraints.State, r constraints.BatchRequest) constraints.BatchVerdicts {
				close(entered)
				<-resumed
				// Only what is revised breaks: the goal, or the rule.
				v := GoalBreaksJudge(ctx, c, s, r)
				if revise != "goal" {
					v.Goal.Result = constraints.TextOK
					for i := range v.Items {
						v.Items[i].Result = constraints.TextBreaks
					}
				}
				return v
			}))
			logger := log.New(io.Discard, "", 0)
			edit := func(rel string) json.RawMessage {
				b, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, rel), "content": "example"})
				return b
			}
			call := func(id string, input json.RawMessage) (PerCallResult, string) {
				var out bytes.Buffer
				res := PerCallGate(context.Background(), &out, logger, PerCallInput{
					Contract: denyContract{}, Scope: scope, Cwd: root, Tool: "Write", Input: input, ToolUseID: id,
					AlignmentPolicy: devconfig.LocalActionBlock, Rules: rules, CurrentRules: func() []orgconstraints.Rule { return rules },
				})
				return res, out.String()
			}
			first := edit("login/index.ts")
			call("in-flight", first)
			done := make(chan struct{})
			go func() {
				queuePostJudgement(logger, scope, root, "Write", first, "in-flight")
				close(done)
			}()
			<-entered
			if revise == "goal" {
				if _, err := constraints.Update(scope, func(s *constraints.State) error {
					s.Extracted.Goal.Revision++
					s.Extracted.Goal.Text = "A replacement task"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				rules = append([]orgconstraints.Rule(nil), rules...)
				rules[0].RuleRevisionUID = "revision-2"
			}
			close(resumed)
			<-done
			res, out := call("next", edit("login/form.ts"))
			if res.Handled || out != "" {
				t.Fatalf("a stale verdict acted: %+v %s", res, out)
			}
			st, err := constraints.Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			if len(st.Asks.Records) != 0 || len(constraints.PendingDriftQuestions(st)) != 0 || len(st.Drift.Confirmations) != 0 {
				t.Fatalf("a stale verdict changed the session: %+v", st)
			}
			stale := slices.ContainsFunc(res.Considered, func(c Considered) bool { return c.Result == "stale" || c.Reason == constraints.JudgedStale })
			if !stale {
				t.Fatalf("the stale verdict was not recorded: %+v", res.Considered)
			}
		})
	}
}
