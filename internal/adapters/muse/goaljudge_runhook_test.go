package muse

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

func TestDeferredGoalNoticeOnProceedingHook(t *testing.T) {
	t.Setenv(devconfig.EnvHome, t.TempDir())
	logger := log.New(io.Discard, "", 0)
	policy := hookflow.WarningOutputPolicy{MaxBytes: maxStdoutBytes, AcceptsContext: acceptsWarningContext}
	call := func(hook HookName, session, raw, note string) string {
		t.Helper()
		var out bytes.Buffer
		w, warn, finish := hookflow.WithSessionWarnings(&out, logger, string(hook), provider, session, warningContextHook(hook), policy)
		if raw != "" {
			if _, err := io.WriteString(w, raw); err != nil {
				t.Fatal(err)
			}
		}
		if note != "" {
			warn(note)
		}
		finish()
		return out.String()
	}
	const first = "Check the scope of src/main.ts"
	const second = "Check the scope of src/main"
	const third = "Check the configuration"
	const blocked = `{"decision":"block","reason":"Review required"}`
	for _, note := range []string{first, second, first} {
		if raw := call(HookPreToolUse, "one", "", note); raw != "" {
			t.Fatalf("changed tool response %q", raw)
		}
	}
	if raw := call(HookPreLLMCall, "one", blocked, third); raw != blocked+"\n" {
		t.Fatalf("changed closed block %q", raw)
	}
	if raw := call(HookPreLLMCall, "two", "", ""); raw != "" {
		t.Fatalf("warning escaped its session %q", raw)
	}
	raw := call(HookPreLLMCall, "one", "", third)
	var response struct {
		Body map[string]string `json:"hookSpecificOutput"`
	}
	if json.Unmarshal([]byte(raw), &response) != nil || len(response.Body) != 2 || response.Body["hookEventName"] != string(HookPreLLMCall) ||
		response.Body["additionalContext"] != first+"\n\n"+second+"\n\n"+third {
		t.Fatalf("missing, reordered or repeated warnings %q", raw)
	}
	if raw := call(HookPreLLMCall, "one", "", ""); raw != "" {
		t.Fatalf("warning was delivered twice %q", raw)
	}
}

func TestGoalJudgeBeforeTheCallThroughTheHook_Muse(t *testing.T) {
	goalEnv(t)
	const sid = "goal-judge-muse"
	root := goalRepo(t, sid)
	calls := lmstest.GoalScorer(t, func(action string) string {
		if strings.Contains(action, "src/api/") {
			return "violating"
		}
		return "compliant"
	})
	write := func(id, rel string) string {
		out, _ := runHook(t, "PreToolUse", payload("PreToolUse", sid, root, map[string]any{"tool_name": "write_file", "tool_use_id": id, "tool_input": map[string]string{"path": rel, "content": "example"}}))
		return out
	}
	for _, id := range []string{"first", "retry"} {
		if r := denyReasonOf(t, write(id, "src/api/auth.ts")); !strings.Contains(r, "Goal alignment") {
			t.Fatalf("goal denial: %s", r)
		}
	}
	if out := write("revised", "src/login/form.tsx"); out != "" || calls.Load() != 3 {
		t.Fatalf("revised response %q, goal scores %d", out, calls.Load())
	}
}
