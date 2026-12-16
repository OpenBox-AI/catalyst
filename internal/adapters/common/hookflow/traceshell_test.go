package hookflow

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestLocalShellInputBoundaries(t *testing.T) {
	a := NewTraceActivity("codex", "PreToolUse")
	a.SessionID, a.SessionRef, a.Tool = "native", "sref1_reference", "exec_command"
	marker := "gh" + "p_" + strings.Repeat("Zq9Lm2", 6)
	command := "echo " + marker + " fixture@company.invalid"
	raw, _ := json.Marshal(map[string]string{"cmd": command, "description": "unrelated detail"})
	in := SafetyInput{Tool: a.Tool, Input: raw}
	result := SafetyResult{Private: true, shellChecked: true}
	local := a.WithLocalShell(in, result, true)
	local.ContentPrivate = true
	ev := client.DevEvent{SessionID: a.SessionID, EventType: client.EventToolCall}
	r := EventActivity(WithTraceActivity(t.Context(), local), ev, "hook", true)
	field := r.Detail["content"].(map[string]trace.ContentField)["input"]
	if field.Value == nil || *field.Value != "echo [redacted secret] [redacted personal data]" || field.Redacted == nil || !*field.Redacted {
		t.Fatal("local trace did not contain the redacted command alone")
	}
	if wire, err := json.Marshal(BindEventProvenance(ev, r)); err != nil || strings.Contains(string(wire), "echo") {
		t.Fatal("local command attached to delivery")
	}
	private := a
	private.ContentPrivate = true
	for _, tc := range []struct {
		name          string
		activity      TraceActivity
		capture       bool
		state, reason string
	}{
		{"unchecked", a, true, "not_recorded", "safety_check_incomplete"},
		{"failed", a.WithLocalShell(in, SafetyResult{Private: true}, true), true, "not_recorded", "safety_check_incomplete"},
		{"private", private.WithLocalShell(in, result, true), true, "not_recorded", "private_session"},
		{"capture off", a.WithLocalShell(in, result, false), true, "capture_disabled", ""},
		{"capture revoked", local, false, "capture_disabled", ""},
		{"missing", a.WithLocalShell(SafetyInput{Tool: a.Tool, Input: json.RawMessage(`{"description":"hidden"}`)}, result, true), true, "not_recorded", "command_unavailable"},
		{"oversize", a.WithLocalShell(SafetyInput{Tool: a.Tool, Input: bashInput(strings.Repeat("€", MaxRedactBody/3+1))}, result, true), true, "not_recorded", "redaction_failed"},
		{"decision", a.WithLocalShell(SafetyInput{Tool: a.Tool, Input: bashInput(": catalyst-review hidden")}, result, true), true, "not_recorded", "private_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := EventActivity(WithTraceActivity(t.Context(), tc.activity), ev, "hook", tc.capture)
			f := r.Detail["content"].(map[string]trace.ContentField)["input"]
			if f.State != tc.state || f.WithheldReason != tc.reason || f.Value != nil || f.Bytes != nil || r.Activity.Content["input"].WithheldReason != tc.reason {
				t.Errorf("unexpected availability: %+v", f.Availability())
			}
		})
	}
	for _, tool := range []string{"Write", "bash_input", "Agent"} {
		a.Tool, in.Tool = tool, tool
		if a.WithLocalShell(in, result, true).localShell != nil {
			t.Errorf("promoted %s input to command", tool)
		}
	}
}
