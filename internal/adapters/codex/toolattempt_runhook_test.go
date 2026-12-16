package codex

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestGoalAttempt_RunHook_UnidentifiedPermissionDenialKeepsBothReservations(t *testing.T) {
	alignEnv(t)
	const sid = "goal-attempt-unidentified"
	root := driftRepoAt(t, t.TempDir(), sid)
	scope := goalScope(t, sid, root)
	input := map[string]string{"command": "touch src/components/proof.txt"}
	for _, id := range []string{"one", "two"} {
		out := hookflowtest.PreviousPreTool(t, scope, outputContract{}, codexPreTool(sid, root, "Bash", id, input), sid, "")
		if strings.Contains(out, `"permissionDecision":"deny"`) {
			t.Fatalf("PreToolUse refused %s: %s", id, out)
		}
	}
	payload := func(hook, id string) string {
		t.Helper()
		event := map[string]any{"hook_event_name": hook, "session_id": sid, "cwd": root, "tool_name": "Bash", "tool_input": input}
		if id != "" {
			event["tool_use_id"] = id
			event["tool_response"] = map[string]bool{"success": true}
		}
		b, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	serveVerdictServer(t, `{"verdict":"block","reason":"The requested permission was refused"}`)
	out, _ := runHook(t, "PermissionRequest", payload("PermissionRequest", ""))
	if !strings.Contains(out, `"behavior":"deny"`) {
		t.Fatalf("expected Codex to receive a permission denial, got %q", out)
	}
	runHook(t, "PostToolUse", payload("PostToolUse", "one"))
	runHook(t, "Stop", payload("Stop", ""))
	s, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.ToolAttempts) != 2 || len(s.Drift.FilesInSegment) != 0 {
		t.Fatalf("Codex result without structural outcome moved the ledger: %+v", s.ToolAttempts)
	}
	dispatched := 0
	for _, a := range s.ToolAttempts {
		if a.Phase != constraints.AttemptUnresolved || len(a.Paths) != 1 {
			t.Fatalf("missing execution evidence released the reservation: %+v", a)
		}
		if a.Dispatched {
			dispatched++
		}
	}
	if dispatched != 1 {
		t.Fatalf("dispatched attempts = %d, want only the paired post event", dispatched)
	}
}
