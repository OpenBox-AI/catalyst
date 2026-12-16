package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// factsMode is one install mode the timeline facts are recorded in, and the
// stage of the hook's own activity record there.
type factsMode struct {
	name, stage string
	setup       func(t *testing.T)
}

var factsModes = []factsMode{
	{name: "standalone", stage: "activity.local", setup: func(t *testing.T) {
		standaloneHookEnv(t)
		armEgressTripwire(t)
	}},
	{name: "cloud", stage: "activity.mapped", setup: func(t *testing.T) {
		goalHookEnv(t, true)
	}},
}

// factsHookEnv is one mode's hook environment with capture as given, local
// constraints on, the project directory at a scratch checkout and the trace
// at a scratch directory, whose reader it returns.
func factsHookEnv(t *testing.T, mode factsMode, capture bool) (cwd string, read func() []trace.Record) {
	t.Helper()
	mode.setup(t)
	devconfigtest.SetLocalConstraints(t, true)
	value := "0"
	if capture {
		value = "1"
	}
	t.Setenv(devconfig.EnvContentCapture, value)
	cwd = t.TempDir()
	if canon, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = canon
	}
	t.Setenv("CLAUDE_PROJECT_DIR", cwd)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	return cwd, func() []trace.Record {
		rows, _, err := trace.Read(dir, nil)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return rows
	}
}

func hookJSON(t *testing.T, fields map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// hookRecords are the records of stage written for hook, by its label.
func hookRecords(rows []trace.Record, stage, hook string) []trace.Record {
	var found []trace.Record
	for _, r := range rows {
		if r.Stage == stage && r.Activity != nil && r.Activity.Labels[trace.LabelHook] == hook {
			found = append(found, r)
		}
	}
	return found
}

// hookRecord is the one record of stage written for hook.
func hookRecord(t *testing.T, rows []trace.Record, stage, hook string) trace.Record {
	t.Helper()
	found := hookRecords(rows, stage, hook)
	if len(found) != 1 {
		t.Fatalf("%s records for %s = %d", stage, hook, len(found))
	}
	return found[0]
}

// assertHookLabels checks every record of stage written for hook: a gated
// hook in cloud mode maps its event twice (observe copy and evaluation).
func assertHookLabels(t *testing.T, rows []trace.Record, stage, hook string, want map[string]string) {
	t.Helper()
	found := hookRecords(rows, stage, hook)
	if len(found) == 0 {
		t.Fatalf("no %s record for %s", stage, hook)
	}
	for _, r := range found {
		assertLabels(t, r, want)
	}
}

func contentValue(t *testing.T, r trace.Record, name string) (state, value string) {
	t.Helper()
	content, _ := r.Detail["content"].(map[string]any)
	field, _ := content[name].(map[string]any)
	state, _ = field["state"].(string)
	value, _ = field["value"].(string)
	if got := r.Activity.Content[name].State; got != state {
		t.Fatalf("%s availability %q disagrees with detail %q", name, got, state)
	}
	return state, value
}

func assertLabels(t *testing.T, r trace.Record, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got := r.Activity.Labels[k]; got != v {
			t.Fatalf("%s %s label %s = %q, want %q (labels %v)", r.Stage, r.EventType, k, got, v, r.Activity.Labels)
		}
	}
}

// Each hook's structural facts are on its own activity record and its free
// text on the invocation's local facts record, in both install modes.
func TestTimelineFactsPerHookInBothModes(t *testing.T) {
	for _, mode := range factsModes {
		t.Run(mode.name, func(t *testing.T) {
			cwd, read := factsHookEnv(t, mode, true)
			sid := "facts-" + mode.name
			base := func(hook string, extra map[string]any) string {
				fields := map[string]any{"hook_event_name": hook, "session_id": sid, "cwd": cwd}
				for k, v := range extra {
					fields[k] = v
				}
				return hookJSON(t, fields)
			}
			runHookOut(t, "SessionStart", base("SessionStart", map[string]any{"source": "resume", "session_title": "Fix the login page"}))
			runHookOut(t, "InstructionsLoaded", base("InstructionsLoaded", map[string]any{"file_path": filepath.Join(cwd, "CLAUDE.md"), "memory_type": "Project", "load_reason": "session_start"}))
			runHookOut(t, "UserPromptSubmit", base("UserPromptSubmit", map[string]any{"prompt": "/ak-cook implement plans/x.md", "prompt_id": "p-2"}))
			runHookOut(t, "UserPromptExpansion", base("UserPromptExpansion", map[string]any{"expansion_type": "slash_command", "command_name": "ak-cook",
				"command_args": "implement plans/x.md", "command_source": "user", "prompt": "/ak-cook implement plans/x.md", "prompt_id": "p-2"}))
			runHookOut(t, "MessageDisplay", base("MessageDisplay", map[string]any{"turn_id": "t-1", "message_id": "m-1", "index": 0, "final": true,
				"delta": "Reading the plan first.", "prompt_id": "p-2"}))
			runHookOut(t, "ConfigChange", base("ConfigChange", map[string]any{"source": "user_settings", "file_path": "/home/dev/.claude/settings.json", "prompt_id": "p-2"}))
			runHookOut(t, "PreCompact", base("PreCompact", map[string]any{"trigger": "auto", "prompt_id": "p-2"}))
			rows := read()

			assertHookLabels(t, rows, mode.stage, "SessionStart", map[string]string{trace.LabelSessionSource: "resume"})
			assertHookLabels(t, rows, mode.stage, "InstructionsLoaded", map[string]string{
				trace.LabelSettingsFile: filepath.Join(cwd, "CLAUDE.md"), trace.LabelMemoryType: "Project", trace.LabelLoadReason: "session_start"})
			assertHookLabels(t, rows, mode.stage, "UserPromptExpansion", map[string]string{trace.LabelCommandName: "ak-cook", trace.LabelPromptID: "p-2"})
			assertHookLabels(t, rows, mode.stage, "MessageDisplay", map[string]string{trace.LabelPromptID: "p-2"})
			assertHookLabels(t, rows, mode.stage, "ConfigChange", map[string]string{
				trace.LabelSettingsFile: "/home/dev/.claude/settings.json", trace.LabelConfigSource: "user_settings", trace.LabelPromptID: "p-2"})
			assertHookLabels(t, rows, mode.stage, "PreCompact", map[string]string{trace.LabelTrigger: "auto", trace.LabelPromptID: "p-2"})

			for _, tc := range []struct{ hook, name, want string }{
				{"SessionStart", trace.ContentSessionTitle, "Fix the login page"},
				{"UserPromptExpansion", trace.ContentCommandArgs, "implement plans/x.md"},
				{"MessageDisplay", trace.ContentMessage, "Reading the plan first."},
			} {
				r := hookRecord(t, rows, "activity.facts", tc.hook)
				if state, value := contentValue(t, r, tc.name); state != "captured" || value != tc.want {
					t.Fatalf("%s %s = %q %q, want captured %q", tc.hook, tc.name, state, value, tc.want)
				}
				own := hookRecord(t, rows, mode.stage, tc.hook)
				if r.HookInvocationID == "" || r.HookInvocationID != own.HookInvocationID || r.SessionRef != own.SessionRef {
					t.Fatalf("%s facts are not keyed on the invocation", tc.hook)
				}
			}
			if mode.name == "cloud" {
				assertSpoolLacks(t, "Fix the login page", "Reading the plan first.", "\"implement plans/x.md\"")
			}
		})
	}
}

// assertSpoolLacks fails if any spooled byte carries one of texts.
func assertSpoolLacks(t *testing.T, texts ...string) {
	t.Helper()
	err := filepath.Walk(DefaultSpoolDir(), func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, text := range texts {
			if strings.Contains(string(raw), text) {
				t.Errorf("spooled %s carries %q", filepath.Base(path), text)
			}
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// A resume title is the only session title the timeline keeps.
func TestTimelineFactsKeepATitleOnlyOnResume(t *testing.T) {
	cwd, read := factsHookEnv(t, factsModes[0], true)
	runHookOut(t, "SessionStart", hookJSON(t, map[string]any{"hook_event_name": "SessionStart", "session_id": "facts-startup", "cwd": cwd,
		"source": "startup", "session_title": "Fix the login page"}))
	for _, r := range read() {
		if r.Stage == "activity.facts" {
			t.Fatalf("a startup title was recorded: %+v", r.Activity)
		}
	}
}

func TestTimelineFactsWithCaptureOffKeepNoText(t *testing.T) {
	for _, mode := range factsModes {
		t.Run(mode.name, func(t *testing.T) {
			cwd, read := factsHookEnv(t, mode, false)
			sid := "facts-off-" + mode.name
			runHookOut(t, "SessionStart", hookJSON(t, map[string]any{"hook_event_name": "SessionStart", "session_id": sid, "cwd": cwd,
				"source": "resume", "session_title": "Fix the login page"}))
			runHookOut(t, "MessageDisplay", hookJSON(t, map[string]any{"hook_event_name": "MessageDisplay", "session_id": sid, "cwd": cwd,
				"delta": "Reading the plan first.", "prompt_id": "p-off"}))
			rows := read()
			for _, tc := range []struct{ hook, name string }{
				{"SessionStart", trace.ContentSessionTitle},
				{"MessageDisplay", trace.ContentMessage},
			} {
				r := hookRecord(t, rows, "activity.facts", tc.hook)
				if state, value := contentValue(t, r, tc.name); state != "capture_disabled" || value != "" {
					t.Fatalf("%s %s = %q %q, want capture_disabled", tc.hook, tc.name, state, value)
				}
			}
		})
	}
}

// A prompt the safety check made private withholds the text of its turn:
// the expansion's arguments and every message Claude showed in it.
func TestTimelineFactsWithholdAPrivateTurn(t *testing.T) {
	cwd, read := factsHookEnv(t, factsModes[0], true)
	const sid = "facts-private"
	secret := "AKIA" + "IOSFODNN7EXAMPLE"
	out := runHookOut(t, "UserPromptSubmit", hookJSON(t, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": cwd,
		"prompt": "/ak-cook deploy with " + secret, "prompt_id": "p-private"}))
	if strings.Contains(out, secret) || strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("private prompt was leaked or denied by the retired secret check: %q", out)
	}
	runHookOut(t, "UserPromptExpansion", hookJSON(t, map[string]any{"hook_event_name": "UserPromptExpansion", "session_id": sid, "cwd": cwd,
		"expansion_type": "slash_command", "command_name": "ak-cook", "command_args": "deploy with " + secret, "command_source": "user",
		"prompt": "/ak-cook deploy with " + secret, "prompt_id": "p-private"}))
	runHookOut(t, "MessageDisplay", hookJSON(t, map[string]any{"hook_event_name": "MessageDisplay", "session_id": sid, "cwd": cwd,
		"delta": "Deploying private-turn-canary", "prompt_id": "p-private"}))
	runHookOut(t, "MessageDisplay", hookJSON(t, map[string]any{"hook_event_name": "MessageDisplay", "session_id": sid, "cwd": cwd,
		"delta": "A later turn speaks", "prompt_id": "p-later"}))
	rows := read()
	var facts []trace.Record
	for _, r := range rows {
		if r.Stage == "activity.facts" {
			facts = append(facts, r)
		}
	}
	raw, _ := json.Marshal(facts)
	if strings.Contains(string(raw), "private-turn-canary") || strings.Contains(string(raw), "IOSFODNN7EXAMPLE") {
		t.Fatalf("a private turn's text was recorded: %s", raw)
	}
	for _, r := range facts {
		if r.Activity.Labels[trace.LabelPromptID] != "p-private" {
			continue
		}
		for name, a := range r.Activity.Content {
			if a.State != "not_recorded" {
				t.Fatalf("private turn %s = %q", name, a.State)
			}
		}
	}
	later := 0
	for _, r := range facts {
		if r.Activity.Labels[trace.LabelPromptID] == "p-later" {
			later++
			if state, value := contentValue(t, r, trace.ContentMessage); state != "captured" || value != "A later turn speaks" {
				t.Fatalf("a later turn's message = %q %q", state, value)
			}
		}
	}
	if later != 1 {
		t.Fatalf("later turn facts = %d", later)
	}
}

// Arguments of an expansion whose prompt was never seen passing the submit
// gate are not kept: they would bypass the safety check the prompt gets.
func TestTimelineFactsWithholdArgumentsOfAnUnsubmittedPrompt(t *testing.T) {
	cwd, read := factsHookEnv(t, factsModes[0], true)
	runHookOut(t, "UserPromptExpansion", hookJSON(t, map[string]any{"hook_event_name": "UserPromptExpansion", "session_id": "facts-unsubmitted", "cwd": cwd,
		"expansion_type": "slash_command", "command_name": "ak-cook", "command_args": "unsubmitted-canary", "command_source": "user",
		"prompt": "/ak-cook unsubmitted-canary", "prompt_id": "p-unsubmitted"}))
	r := hookRecord(t, read(), "activity.facts", "UserPromptExpansion")
	if state, value := contentValue(t, r, trace.ContentCommandArgs); state != "not_recorded" || value != "" {
		t.Fatalf("command_args = %q %q, want not_recorded", state, value)
	}
}
