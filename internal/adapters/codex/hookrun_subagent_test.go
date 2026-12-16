package codex

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// subagentHookEnv is a Codex hook environment with an allowing core and
// local constraints set as given.
func subagentHookEnv(t *testing.T, local bool) {
	t.Helper()
	setHookEnv(t)
	serveVerdict(t, `{"verdict":"allow"}`)
	devconfigtest.SetLocalConstraints(t, local)
}

func subagentStartPayload(sid string) string {
	return `{"hook_event_name":"SubagentStart","session_id":"` + sid + `","cwd":"/tmp","turn_id":"turn-1","agent_id":"agent-1","agent_type":"worker","permission_mode":"default"}`
}

type contextLine struct {
	HookSpecificOutput struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
	SystemMessage *string `json:"systemMessage"`
}

// oneContextLine parses stdout as exactly one hook context line.
func oneContextLine(t *testing.T, hook, out string) contextLine {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("%s: %d stdout lines, want 1: %q", hook, len(lines), out)
	}
	var m contextLine
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatalf("%s: stdout not JSON: %v %q", hook, err, out)
	}
	if m.HookSpecificOutput.HookEventName != hook || m.SystemMessage != nil {
		t.Fatalf("%s: line = %s", hook, lines[0])
	}
	return m
}

// A subagent starts knowing the session's goal and constraints (Codex sends
// subagent hooks under the parent's session id), in the same words the
// session re-tells after a compaction; the parent's own re-tell bookkeeping
// is untouched by it.
func TestSubagentStartTellsTheSubagentTheGoal_Codex(t *testing.T) {
	subagentHookEnv(t, true)
	storageCleanupOff(t)
	const sid = "thr-subagent"
	goalSeed(t, sid)
	before, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error { s.InjectionPending = true; return nil })
	if err != nil {
		t.Fatal(err)
	}

	out, _ := runHook(t, "SubagentStart", subagentStartPayload(sid))
	sub := oneContextLine(t, "SubagentStart", out).HookSpecificOutput.AdditionalContext
	for _, want := range []string{"rework the OpenBox login page", "\nC-1 \"follow the OpenBox design system\"", "\nC-2 \"do not change example-backend\"", "\nC-3 \"only work on frontend code\""} {
		if !strings.Contains(sub, want) {
			t.Fatalf("context missing %q: %q", want, sub)
		}
	}
	after, _ := constraints.Load(goalScopeOf(t, sid))
	if !after.InjectionPending || after.InjectedRevision != before.InjectedRevision {
		t.Fatalf("parent bookkeeping changed: pending %v injected %d (was %d)", after.InjectionPending, after.InjectedRevision, before.InjectedRevision)
	}

	out, _ = runHook(t, "SessionStart", `{"hook_event_name":"SessionStart","session_id":"`+sid+`","cwd":"/tmp","source":"compact"}`)
	if ctx := oneContextLine(t, "SessionStart", out).HookSpecificOutput.AdditionalContext; ctx != sub {
		t.Fatalf("compaction re-told a different block:\n%s\nsubagent got:\n%s", ctx, sub)
	}
}

func TestSubagentStartWithoutGoalWritesNothing_Codex(t *testing.T) {
	subagentHookEnv(t, true)
	if out, _ := runHook(t, "SubagentStart", subagentStartPayload("thr-subagent-empty")); out != "" {
		t.Fatalf("SubagentStart wrote %q for a session with no goal or constraints", out)
	}
}

func TestSubagentStartWithLocalConstraintsOffWritesNothing_Codex(t *testing.T) {
	subagentHookEnv(t, false)
	const sid = "thr-subagent-off"
	goalSeed(t, sid)
	if out, _ := runHook(t, "SubagentStart", subagentStartPayload(sid)); out != "" {
		t.Fatalf("SubagentStart wrote %q with local constraints off", out)
	}
}
