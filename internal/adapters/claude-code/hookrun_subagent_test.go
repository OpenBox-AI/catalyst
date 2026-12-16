package claudecode

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func subagentStartPayload(sid string) string {
	return `{"hook_event_name":"SubagentStart","session_id":"` + sid + `","cwd":"/tmp","agent_id":"agent-1","agent_type":"Explore"}`
}

// A subagent starts knowing the session's goal and constraints, in the same
// words the session re-tells after a compaction; the parent's own re-tell
// bookkeeping is untouched by it.
func TestSubagentStartTellsTheSubagentTheGoal_Claude(t *testing.T) {
	goalHookEnv(t, true)
	storageCleanupOff(t)
	const sid = "sess-subagent"
	seedGoal(t, sid)
	before, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error { s.InjectionPending = true; return nil })
	if err != nil {
		t.Fatal(err)
	}

	lines := hookLines(t, runHookOut(t, "SubagentStart", subagentStartPayload(sid)))
	if len(lines) != 1 {
		t.Fatalf("%d stdout lines, want 1", len(lines))
	}
	event, subCtx := contextOf(lines[0])
	if event != "SubagentStart" {
		t.Fatalf("hookEventName = %q", event)
	}
	assertDemoBlock(t, subCtx)
	if _, ok := lines[0]["systemMessage"]; ok {
		t.Errorf("unexpected systemMessage: %v", lines[0])
	}
	after, _ := constraints.Load(goalScopeOf(t, sid))
	if !after.InjectionPending || after.InjectedRevision != before.InjectedRevision {
		t.Fatalf("parent bookkeeping changed: pending %v injected %d (was %d)", after.InjectionPending, after.InjectedRevision, before.InjectedRevision)
	}

	compact := hookLines(t, runHookOut(t, "SessionStart", sessionStartPayload(sid, "compact")))
	if len(compact) != 1 {
		t.Fatalf("SessionStart(compact): %d stdout lines, want 1", len(compact))
	}
	if _, ctx := contextOf(compact[0]); ctx != subCtx {
		t.Fatalf("compaction re-told a different block:\n%s\nsubagent got:\n%s", ctx, subCtx)
	}
}

func TestSubagentStartWithoutGoalWritesNothing_Claude(t *testing.T) {
	goalHookEnv(t, true)
	if out := runHookOut(t, "SubagentStart", subagentStartPayload("sess-subagent-empty")); out != "" {
		t.Fatalf("SubagentStart wrote %q for a session with no goal or constraints", out)
	}
}

func TestSubagentStartWithLocalConstraintsOffWritesNothing_Claude(t *testing.T) {
	goalHookEnv(t, false)
	const sid = "sess-subagent-off"
	seedGoal(t, sid)
	if out := runHookOut(t, "SubagentStart", subagentStartPayload(sid)); out != "" {
		t.Fatalf("SubagentStart wrote %q with local constraints off", out)
	}
}
