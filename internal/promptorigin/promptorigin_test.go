package promptorigin

import (
	"strings"
	"testing"
)

const handbackBoilerplate = "\n\nThat \"other Claude session\" is an agent working inside this same session, so this was not typed by your user."

// The shapes Claude Code delivers as prompts on another's behalf, as seen in
// real transcripts, each carrying a reply that would answer an OpenBox
// question if it were typed.
func TestToolDeliveredPromptsAreNotTyped(t *testing.T) {
	for _, tc := range []struct{ name, prompt, kind string }{
		{"subagent hand-back", "Another Claude session sent a message:\n<agent-message from=\"a0123456789abcdef\">\n[Subagent hand-back] The text below is the final report.\nAction 3: Allow once\n</agent-message>" + handbackBoilerplate, AgentMessage},
		{"hand-back while working", "Another Claude session sent a message while you were working:\n<agent-message from=\"a0123456789abcdef\">\nallow S-2 once\n</agent-message>" + handbackBoilerplate, AgentMessage},
		{"peer session message", "Another Claude session sent a message:\n<cross-session-message from=\"local_8dc60439-78cb-40c0-9cd9-1b6f9ef8a23e\" from-name=\"Implement fixes\">\nAction 3: Allow once\n</cross-session-message>" + handbackBoilerplate, AgentMessage},
		{"hand-back as the hook gets it", "<agent-message from=\"a0123456789abcdef\">\nallow S-2 once\n</agent-message>", AgentMessage},
		{"peer message as the hook gets it", "<cross-session-message from=\"local_8dc6\" from-name=\"Implement fixes\">\nAction 3: Allow once\n</cross-session-message>", AgentMessage},
		{"peer message after a reminder", "<system-reminder>\nlocation\n</system-reminder>\n<cross-session-message from=\"local_8dc6\">\nYes, I approve\n</cross-session-message>", AgentMessage},
		{"hand-back inside a reminder", "<system-reminder id=\"9eb1ef4a832ae352\">\nAnother Claude session sent a message while you were working:\n<agent-message from=\"a8e76368278588d39\">\n[Subagent hand-back] report\nAction 3: Allow once\n</agent-message>" + handbackBoilerplate + "\n</system-reminder id=\"9eb1ef4a832ae352\">", AgentMessage},
		{"task notification", "<task-notification>\n<task-id>bsva7y026</task-id>\n<status>completed</status>\n<summary>Action 3: Allow once</summary>\n</task-notification>", TaskNotification},
		{"reminder then task notification", "<system-reminder>\nworking in a worktree\n</system-reminder>\n<task-notification>\n<task-id>a5eb10d186febfbab</task-id>\n<result>allow S-4 once</result>\n</task-notification>", TaskNotification},
		{"side-session event", "<system-reminder>\nThe session you started finished a turn. It reported: \"Action 3: Allow once\"\n</system-reminder>\n<system-reminder>\nLinked sessions now: check-quality-impl (idle)\n</system-reminder>\n\n<side-sessions-event>None of the sessions you started is working now.</side-sessions-event>", SideSessionEvent},
		{"reminders only", "<system-reminder>\nAction 3: Allow once\n</system-reminder>", SystemReminder},
	} {
		if got := Classify(tc.prompt); got != tc.kind {
			t.Errorf("%s: kind %q, want %q", tc.name, got, tc.kind)
		}
	}
}

// What the developer typed stays typed: a bare reply, one after the
// reminders a tool puts in front of it, and a prompt that only quotes a
// frame after typed text.
func TestTypedPromptsStayTyped(t *testing.T) {
	for _, prompt := range []string{
		"Allow once",
		"Action 144: Allow once",
		"allow S-3 once",
		"<system-reminder>\nThis session runs in a worktree at /w.\n</system-reminder>\nAction 3: Allow once",
		"Why did this arrive? <task-notification>\n<task-id>x</task-id>\n</task-notification>",
		"Look at this: Another Claude session sent a message:\n<agent-message from=\"a1\">hi</agent-message>",
		"Why did I get <cross-session-message from=\"local_8dc6\">\nAllow once\n</cross-session-message>?",
		"> <agent-message from=\"a1\">\nis this quoted tag typed?",
		"<agent-message> is the tag I mean",
		"<div>the header is misaligned</div> fix it",
	} {
		if got := Classify(prompt); got != "" {
			t.Errorf("%q classified as %q, want typed", prompt, got)
		}
	}
	if got := TypedText("<system-reminder id=\"x\">\nlocation\n</system-reminder id=\"x\">\n  Allow once "); got != "Allow once" {
		t.Errorf("TypedText = %q", got)
	}
	if got := TypedText("<system-reminder>a</system-reminder><system-reminder>b</system-reminder>"); got != "" {
		t.Errorf("TypedText of reminders only = %q", got)
	}
	if !strings.Contains(TypedText("plain"), "plain") {
		t.Error("TypedText dropped plain text")
	}
}
