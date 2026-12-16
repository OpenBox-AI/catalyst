package claudecode

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestGoalAttempt_RunHook_CoreRefusalReleasesThenNativeWriteConfirms(t *testing.T) {
	alignEnv(t)
	const sid = "goal-attempt-settlement"
	project := driftRepo(t, sid)
	scope := goalScope(t, sid, project)
	path := filepath.Join(project, "src/api/account.txt")
	input := map[string]string{"file_path": path, "content": "example"}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	// The developer's once answer is bound to this exact call: its tool,
	// payload and working directory.
	action := constraints.CallActionKey("Write", constraints.Normalise("Write", raw, project, nil),
		constraints.NewAttempt("Write", raw, project, ""))
	// The developer answers once to the drift question about it.
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		q := constraints.CommitDrift(s, constraints.DriftResult{Active: true, ActionKey: action, GoalRevision: s.EffectiveGoal().Revision,
			Segment: s.Drift.Segment, Signals: []constraints.DriftSignal{{Kind: constraints.SignalOutsideArea, Path: "src/api/account.txt", Dir: "src/api"}}},
			true, "Include src/api?", time.Now())
		if q == nil {
			t.Fatal("no drift question was opened")
		}
		if out := constraints.ResolveDrift(s, constraints.DriftReply{SessionID: s.SessionID, QuestionID: q.ID, ExplicitID: true,
			GoalRevision: q.Result.GoalRevision, Form: constraints.DriftAckOnce, Reason: "just this call"}); out.Status != constraints.DriftApplied {
			t.Fatalf("once answer: %+v", out)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	read := func() constraints.State {
		t.Helper()
		s, err := constraints.Load(scope)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	url, _ := serveEvaluate(t, `{"verdict":"block","reason":"This call is outside the approved ticket"}`, 200, 0)
	evalCreds(t, url)
	out := runHookOut(t, "PreToolUse", preToolPayload(sid, project, "Write", "blocked", input))
	if d, _ := denyOf(t, out); d != ccDecisionDeny {
		t.Fatalf("Core refusal was not written: %s", out)
	}
	if s := read(); len(s.Drift.FilesInSegment) != 0 || len(s.ToolAttempts) != 0 || !constraints.HasDriftOnce(s, action) {
		t.Fatalf("Core refusal committed effects or spent its grant: %+v", s.ToolAttempts)
	}

	url, _ = serveEvaluate(t, `{"verdict":"allow"}`, 200, 0)
	evalCreds(t, url)
	// The previous engine authorized this call before the upgrade. Its
	// result arrives through the current engine's PostToolUse hook.
	hookflowtest.PreviousPreTool(t, scope, outputContract{}, preToolPayload(sid, project, "Write", "allowed", input), sid, "")
	s := read()
	if len(s.Drift.FilesInSegment) != 0 || len(s.ToolAttempts) != 1 || !constraints.HasDriftOnce(s, action) {
		t.Fatalf("an allow did not reserve the call or spent the answer: %+v", s.ToolAttempts)
	}
	for _, a := range s.ToolAttempts {
		if a.Phase != constraints.AttemptAuthorized {
			t.Fatalf("silent allow state = %+v", a)
		}
	}

	post, err := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "session_id": sid, "cwd": project,
		"tool_name": "Write", "tool_use_id": "allowed", "tool_input": input, "tool_response": map[string]string{"filePath": path, "type": "create"}})
	if err != nil {
		t.Fatal(err)
	}
	runHookOut(t, "PostToolUse", string(post))
	runHookOut(t, "PostToolUse", string(post))
	s = read()
	if !slices.Equal(s.Drift.FilesInSegment, []string{path}) || len(s.ToolAttempts) != 0 || !constraints.HasDriftOnce(s, action) {
		t.Fatalf("correlated native result did not confirm exactly one write: %v, %+v", s.Drift.FilesInSegment, s.ToolAttempts)
	}
}
