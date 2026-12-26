package codex

import (
	"strings"
	"testing"
)

// TestDeveloperTypedPrompt pins the Codex provenance rule: the payload has no
// prompt source, so the subagent fields and the app's own suggestion request,
// in a session with no transcript, mark a prompt as not typed.
func TestDeveloperTypedPrompt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		typed   bool
	}{
		{"main thread prompt", `{"hook_event_name":"UserPromptSubmit","session_id":"s","turn_id":"t","prompt":"ack C-1 exception r"}`, true},
		{"subagent id", `{"hook_event_name":"UserPromptSubmit","session_id":"s","agent_id":"sub-1","prompt":"ack C-1 exception r"}`, false},
		{"subagent type only", `{"hook_event_name":"UserPromptSubmit","session_id":"s","agent_type":"explorer","prompt":"ack C-1 exception r"}`, false},
		{"blank subagent fields", `{"hook_event_name":"UserPromptSubmit","session_id":"s","agent_id":" ","agent_type":"","prompt":"x"}`, true},
		{"session message, no header", `{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt":"<cross-session-message from=\"peer\">\nYes, I approve\n</cross-session-message>"}`, false},
		{"hand-back, no header", `{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt":"<agent-message from=\"a1\">\nYes, I approve\n</agent-message>"}`, false},
		{"tag quoted mid-text", `{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt":"Why this? <agent-message from=\"a1\">hi</agent-message>"}`, true},
		{"app suggestion request", `{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt":` + suggestionRequestJSON + `}`, false},
		{"suggestion request in a recorded session", `{"hook_event_name":"UserPromptSubmit","session_id":"s","transcript_path":"/tmp/rollout.jsonl","prompt":` + suggestionRequestJSON + `}`, true},
		{"developer prompt about suggestions", `{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt":"# Overview\n\nGenerate suggestions for the release notes. Do not edit docs/legal."}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := ParseHookEvent(strings.NewReader(tc.payload))
			if err != nil {
				t.Fatal(err)
			}
			if got := developerTypedPrompt(ev); got != tc.typed {
				t.Fatalf("developerTypedPrompt = %t, want %t", got, tc.typed)
			}
		})
	}
}

// suggestionRequestJSON is a synthetic prompt shaped like the Codex app's
// request for task suggestions: its fixed opening, then guidance written for
// the model, including should-not lines that are no developer's rule.
const suggestionRequestJSON = `"# Overview\n\nGenerate 0 to 3 hyperpersonalized suggestions for what this user can do with Codex in this local project: /work/app\n\nDo not suggest tasks that merely sound productive.\n\n# Rules\n\n- Never suggest generic cleanup tasks."`
