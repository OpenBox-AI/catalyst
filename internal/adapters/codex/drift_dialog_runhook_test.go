package codex

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

// TestRunHook_DriftDialogApprovalIsBoundToTheExactCall proves the Codex hook
// parser carries request_user_input_async's tool_use_id into the approval
// binding. A trusted, explicit chat answer allows the exact held attempt.
func TestRunHook_DriftDialogApprovalIsBoundToTheExactCall(t *testing.T) {
	alignEnv(t)
	const sid = "thr-drift-dialog"
	root := driftRepoAt(t, t.TempDir(), sid)
	scope := goalScope(t, sid, root)

	// The first matching signal warns; the repeated action is held and emits
	// the exact user-facing question that the agent must present.
	seedModelGoalBreak(t, scope, "src/api/auth.ts")
	hookflowtest.PreviousPreTool(t, scope, outputContract{}, codexPreTool(sid, root, "apply_patch", "edit-first", patchAuth()), sid, "")
	seedModelGoalBreak(t, scope, "src/api/auth.ts")
	held := hookflowtest.PreviousPreTool(t, scope, outputContract{}, codexPreTool(sid, root, "apply_patch", "edit-held", patchAuth()), sid, "")
	decision, reason, _ := parsePreToolUse(t, []byte(held))
	if decision != codexDecisionDeny {
		t.Fatalf("repeated drift decision = %q, want deny: %s", decision, held)
	}
	match := regexp.MustCompile(`Question title: ("(?:\\.|[^"\\])*")`).FindStringSubmatch(reason)
	if len(match) != 2 {
		t.Fatalf("held reason did not carry the exact chat question: %s", reason)
	}
	question, err := strconv.Unquote(match[1])
	if err != nil {
		t.Fatalf("decode chat question: %v", err)
	}
	reviewID := regexp.MustCompile(`(?i)\bD-[0-9A-F]{16}\b`)
	if reviewID.MatchString(question) {
		t.Fatalf("user-facing question exposed an internal review id: %q", question)
	}

	const dialogCall = "dialog-tool-use-1"
	dialogInput := map[string]any{"questions": []map[string]any{{
		"title":   question,
		"options": []string{"Allow once", "This drift warning is wrong", "No"},
	}}}
	// The fresh goal check is independent of the historical dialog receipt.
	lmstest.GoalScorer(t, func(action string) string {
		if strings.Contains(action, "request_user_input_async") || strings.Contains(action, "src/api/auth.ts") {
			return "compliant"
		}
		return "insufficient"
	})
	serveScript(t, fakecore.Script{Default: `{"verdict":"allow"}`, Verdicts: map[string]string{"blocked-question": `{"verdict":"block","reason":"Question not permitted"}`}})
	blocked, _ := runHook(t, "PreToolUse", codexPreTool(sid, root, "request_user_input_async", "blocked-question", dialogInput))
	if !strings.Contains(blocked, "Question not permitted") || !strings.Contains(blocked, `"permissionDecision":"deny"`) {
		t.Fatalf("Core refusal missing: %s", blocked)
	}
	if s, err := constraints.Load(scope); err != nil || len(s.Drift.Dialogs) != 0 {
		t.Fatalf("Core refused question registered a binding: %v, %v", s.Drift.Dialogs, err)
	}
	questionOut, _ := runHook(t, "PreToolUse", codexPreTool(sid, root, "request_user_input_async", dialogCall, dialogInput))

	state, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Drift.Dialogs) != 1 || state.Drift.Dialogs[0].CallID != dialogCall || state.Drift.Dialogs[0].Index != 0 {
		t.Fatalf("dialog binding = %+v, want one binding to the Codex tool_use_id; native response %s", state.Drift.Dialogs, questionOut)
	}

	itemID, err := json.Marshal([]any{"request_user_input_async", dialogCall, 0})
	if err != nil {
		t.Fatal(err)
	}
	answers, err := json.Marshal([]map[string]string{{
		"questionItemId": string(itemID),
		"question":       question,
		"answer":         "Allow once",
	}})
	if err != nil {
		t.Fatal(err)
	}
	reply := "<send_user_message_question_reply>" + string(answers) + "</send_user_message_question_reply>"
	submit := func(turnID, agentID string) string {
		payload := map[string]any{
			"hook_event_name": "UserPromptSubmit",
			"session_id":      sid,
			"cwd":             root,
			"turn_id":         turnID,
			"prompt":          reply,
		}
		if agentID != "" {
			payload["agent_id"] = agentID
			payload["agent_type"] = "worker"
		}
		prompt, marshalErr := json.Marshal(payload)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		out, _ := runHook(t, "UserPromptSubmit", string(prompt))
		return out
	}

	untrusted := submit("subagent-answer-turn", "agent-1")
	if strings.Contains(untrusted, "drift acknowledged") {
		t.Fatalf("subagent answer authorized the action: %s", untrusted)
	}
	state, err = constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(constraints.PendingDriftQuestions(state)) != 1 || len(state.Drift.Receipts) != 0 {
		t.Fatalf("untrusted answer changed approval state: pending %d, receipts %d", len(constraints.PendingDriftQuestions(state)), len(state.Drift.Receipts))
	}

	out := submit("trusted-answer-turn", "")
	if strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "drift acknowledged for that exact call") {
		t.Fatalf("trusted explicit answer was not recorded: %s", out)
	}

	state, err = constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(constraints.PendingDriftQuestions(state)) != 0 || len(state.Drift.Receipts) != 1 {
		t.Fatalf("approval state = pending %d, receipts %d; want 0 and 1", len(constraints.PendingDriftQuestions(state)), len(state.Drift.Receipts))
	}

	retry, _ := runHook(t, "PreToolUse", codexPreTool(sid, root, "apply_patch", "edit-retry", patchAuth()))
	if strings.Contains(retry, `"permissionDecision":"deny"`) {
		t.Fatalf("exact retry was denied: %s", retry)
	}
	// A new modeled finding still asks even with identical arguments.
	lmstest.GoalScorer(t, func(string) string { return "violating" })
	reuse, _ := runHook(t, "PreToolUse", codexPreTool(sid, root, "apply_patch", "edit-reuse", patchAuth()))
	if !strings.Contains(reuse, `"permissionDecision":"deny"`) {
		t.Fatalf("the identical call reused the consumed approval: %s", reuse)
	}
	changed, _ := runHook(t, "PreToolUse", codexPreTool(sid, root, "apply_patch", "edit-changed", patchAuthTo("v3")))
	if !strings.Contains(changed, `"permissionDecision":"deny"`) {
		t.Fatalf("a changed call reused the approval: %s", changed)
	}
	if reviewID.MatchString(held) || strings.Contains(held, "OpenBox app") {
		t.Fatalf("held output exposed an internal review id or obsolete desktop approval route: %s", held)
	}
}
