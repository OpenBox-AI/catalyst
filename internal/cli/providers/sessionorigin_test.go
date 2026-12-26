package providers

import (
	"fmt"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestSessionOriginEvidence(t *testing.T) {
	t.Setenv("OPENBOX_SPOOL_DIR", t.TempDir())
	for _, tc := range []struct {
		tool, event, fields, child, parent string
		background                         bool
	}{
		{"claude-code", "SubagentStart", `"agent_id":"worker"`, "worker", "s", false},
		{"codex", "SubagentStop", `"agent_id":"worker"`, "worker", "s", false},
		{"muse", "SubagentStart", `"child_session_id":"s","subagent_id":"skill-reminder"`, "s", "", true},
		{"muse", "SubagentStop", `"child_session_id":"s","subagent_id":"worker"`, "s", "", false},
		{"muse", "SubagentStart", `"child_session_id":"another","subagent_id":"skill-reminder"`, "", "", false},
		{"codex", "SubagentStart", `"agent_id":"s"`, "", "", false},
		{"codex", "UserPromptSubmit", `"agent_id":"worker"`, "", "", false},
		{"claude-code", "SubagentStop", `"agent_type":"worker"`, "", "", false},
		{"other", "SubagentStart", `"agent_id":"worker"`, "", "", false},
	} {
		text := fmt.Sprintf(`{"hook_event_name":%q,"session_id":"s",%s}`, tc.event, tc.fields)
		r := trace.Record{Stage: trace.StageHookIn, Provider: tc.tool, SessionID: "s", EventType: tc.event, Outcome: "ok", Detail: map[string]any{"stdin": text}}
		child, parent, bg := SessionOriginEvidence(tc.tool, r)
		if child != tc.child || parent != tc.parent || bg != tc.background {
			t.Errorf("%s %s got (%q,%q,%t)", tc.tool, text, child, parent, bg)
		}
	}
}

func TestSessionOriginEvidenceRejectsInconsistentRecords(t *testing.T) {
	for _, change := range []func(*trace.Record){
		func(r *trace.Record) { r.Provider = "claude-code" },
		func(r *trace.Record) { r.EventType = "SubagentStop" },
		func(r *trace.Record) { r.SessionID = "other" },
		func(r *trace.Record) { r.Stage = trace.StageHookOut },
		func(r *trace.Record) { r.Outcome = "parse_error" },
		func(r *trace.Record) { r.Detail["stdin"] = "{" },
		func(r *trace.Record) { r.Detail["stdin"] = map[string]any{"bytes": 15} },
	} {
		r := trace.Record{Stage: trace.StageHookIn, Provider: "codex", SessionID: "s", EventType: "SubagentStart", Detail: map[string]any{"stdin": `{"session_id":"s","hook_event_name":"SubagentStart","agent_id":"worker"}`}}
		change(&r)
		if child, parent, bg := SessionOriginEvidence("codex", r); child != "" || parent != "" || bg {
			t.Errorf("unexpected evidence for %+v", r)
		}
	}
}
