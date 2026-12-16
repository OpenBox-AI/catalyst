package claudecode

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// HookEvent is what the mapper reads, so free text the timeline keeps for
// the developer must never be a field of it: an unbound field cannot egress.
func TestHookEventBindsNoDisplayText(t *testing.T) {
	forbidden := map[string]bool{"delta": true, "display_content": true, "displayContent": true, "command_args": true, "session_title": true}
	typ := reflect.TypeOf(HookEvent{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if forbidden[name] || forbidden[strings.ToLower(f.Name)] {
			t.Errorf("HookEvent binds %s (json %q)", f.Name, name)
		}
		for key := range forbidden {
			if strings.EqualFold(strings.ReplaceAll(key, "_", ""), f.Name) {
				t.Errorf("HookEvent binds %s", f.Name)
			}
		}
	}
}

// The events these hooks send to core are byte-identical whatever the local
// timeline records about them: these bytes were taken from the mapper before
// the timeline facts existed. {did} stands for testDID.
var goldenDevEvents = map[string]string{
	"SessionStart":        `{"schema_version":"1.12","event_id":"evt-golden","event_type":"SessionStarted","openbox_session_id":"golden","developer_did":"{did}","timestamp":"2026-11-19T03:00:00Z","tool":{"name":"claude-code","kind":"shell"},"metadata":{"cwd":"/r","model":"claude-opus","permission_mode":"default","provider":"claude-code","source":"resume"}}`,
	"PreCompact":          `{"schema_version":"1.12","event_id":"evt-golden","event_type":"PreCompact","openbox_session_id":"golden","developer_did":"{did}","timestamp":"2026-11-19T03:00:00Z","tool":{"name":"claude-code","kind":"shell"},"content":{"signal_detail":"keep it short"},"metadata":{"prompt_id":"p-1","trigger":"auto"}}`,
	"ConfigChange":        `{"schema_version":"1.12","event_id":"evt-golden","event_type":"ConfigChange","openbox_session_id":"golden","developer_did":"{did}","timestamp":"2026-11-19T03:00:00Z","tool":{"name":"claude-code","kind":"shell"},"metadata":{"file_path":"/home/dev/.claude/settings.json","prompt_id":"p-1","source":"user_settings"}}`,
	"InstructionsLoaded":  `{"schema_version":"1.12","event_id":"evt-golden","event_type":"InstructionsLoaded","openbox_session_id":"golden","developer_did":"{did}","timestamp":"2026-11-19T03:00:00Z","tool":{"name":"claude-code","kind":"shell"},"metadata":{"file_path":"/r/CLAUDE.md","load_reason":"session_start","memory_type":"Project"}}`,
	"UserPromptExpansion": `{"schema_version":"1.12","event_id":"evt-golden","event_type":"UserPromptExpansion","openbox_session_id":"golden","developer_did":"{did}","timestamp":"2026-11-19T03:00:00Z","tool":{"name":"claude-code","kind":"shell"},"metadata":{"command_name":"ak-cook","command_source":"user","expansion_type":"slash_command","prompt_id":"p-1"}}`,
	"MessageDisplay":      `{"schema_version":"1.12","event_id":"evt-golden","event_type":"MessageDisplay","openbox_session_id":"golden","developer_did":"{did}","timestamp":"2026-11-19T03:00:00Z","tool":{"name":"claude-code","kind":"shell"},"metadata":{"final":true,"index":0,"message_id":"m-1","prompt_id":"p-1","turn_id":"t-1"}}`,
	"UserPromptSubmit":    `{"schema_version":"1.12","event_id":"evt-golden","event_type":"PromptSubmitted","openbox_session_id":"golden","developer_did":"{did}","timestamp":"2026-11-19T03:00:00Z","tool":{"name":"claude-code","kind":"shell"},"content":{"prompt":"/ak-cook implement plans/x.md"},"metadata":{"prompt_id":"p-1"}}`,
}

func goldenDevEventPayloads() map[HookName]string {
	return map[HookName]string{
		HookSessionStart: `{"hook_event_name":"SessionStart","session_id":"golden","cwd":"/r","source":"resume","model":"claude-opus",` +
			`"permission_mode":"default","session_title":"Fix the login page"}`,
		HookPreCompact: `{"hook_event_name":"PreCompact","session_id":"golden","cwd":"/r","trigger":"auto",` +
			`"custom_instructions":"keep it short","prompt_id":"p-1"}`,
		HookConfigChange: `{"hook_event_name":"ConfigChange","session_id":"golden","cwd":"/r","source":"user_settings",` +
			`"file_path":"/home/dev/.claude/settings.json","prompt_id":"p-1"}`,
		HookInstructionsLoaded: `{"hook_event_name":"InstructionsLoaded","session_id":"golden","cwd":"/r","file_path":"/r/CLAUDE.md",` +
			`"memory_type":"Project","load_reason":"session_start"}`,
		HookUserPromptExpansion: `{"hook_event_name":"UserPromptExpansion","session_id":"golden","cwd":"/r","expansion_type":"slash_command",` +
			`"command_name":"ak-cook","command_args":"implement plans/x.md","command_source":"user","prompt":"/ak-cook implement plans/x.md","prompt_id":"p-1"}`,
		HookMessageDisplay: `{"hook_event_name":"MessageDisplay","session_id":"golden","cwd":"/r","turn_id":"t-1","message_id":"m-1",` +
			`"index":0,"final":true,"delta":"Working on it.","prompt_id":"p-1"}`,
		HookUserPromptSubmit: `{"hook_event_name":"UserPromptSubmit","session_id":"golden","cwd":"/r","prompt":"/ak-cook implement plans/x.md","prompt_id":"p-1"}`,
	}
}

func TestDevEventBytesAreUnchangedByTimelineFacts(t *testing.T) {
	m := NewMapper(Identity{DeveloperDID: testDID})
	m.Now = func() time.Time { return time.Date(2026, 11, 19, 3, 0, 0, 0, time.UTC) }
	m.NewID = func() string { return "evt-golden" }
	m.CaptureContent = true
	for hook, payload := range goldenDevEventPayloads() {
		t.Run(string(hook), func(t *testing.T) {
			e, err := ParseHookEvent(strings.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			ev, ok := m.Map(hook, e)
			if !ok {
				t.Fatal("not mapped")
			}
			got, err := json.Marshal(ev)
			if err != nil {
				t.Fatal(err)
			}
			want := strings.ReplaceAll(goldenDevEvents[string(hook)], "{did}", testDID)
			if string(got) != want {
				t.Fatalf("DevEvent bytes changed:\n got %s\nwant %s", got, want)
			}
			for _, text := range []string{"Fix the login page", "Working on it.", "implement plans/x.md\""} {
				if hook != HookUserPromptSubmit && strings.Contains(string(got), text) {
					t.Fatalf("display text %q reached the DevEvent", text)
				}
			}
		})
	}
}
