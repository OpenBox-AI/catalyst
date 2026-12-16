package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLocalHookCommandQuotesTheEnginePath a home directory with a space is
// ordinary; an account named for a person on macOS or Windows. Unquoted, the
// shell splits the command and every hook in the project silently fails to
// start.
func TestLocalHookCommandQuotesTheEnginePath(t *testing.T) {
	dir := t.TempDir()
	engine := filepath.Join("/Users/John Doe/.claude/plugins/openbox-observe/bin", "openbox")
	if err := writeHooks(ProjectSettingsPath(dir), engine); err != nil {
		t.Fatalf("writeHooks: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".claude", "settings.local.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct{ Command string } `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for event, entries := range settings.Hooks {
		for _, entry := range entries {
			for _, h := range entry.Hooks {
				seen++
				if !strings.HasPrefix(h.Command, `"`+engine+`"`) {
					t.Errorf("%s command does not quote the engine path: %q", event, h.Command)
				}
			}
		}
	}
	if seen == 0 {
		t.Fatal("no hook commands written")
	}
}

// TestLocalHooksIdempotentAgainstAnUnquotedLegacyEntry the merge must stay
// idempotent across the quoting change: an install written by an earlier
// version carries unquoted commands, and appending a quoted duplicate beside
// it would make every hook fire twice.
func TestLocalHooksIdempotentAgainstAnUnquotedLegacyEntry(t *testing.T) {
	dir := t.TempDir()
	engine := "/opt/openbox/bin/openbox"
	settingsPath := filepath.Join(dir, ".claude", "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"` + engine + ` hook claude-code --managed SessionStart","timeout":5}]}]}}`
	if err := os.WriteFile(settingsPath, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := writeHooks(ProjectSettingsPath(dir), engine); err != nil {
		t.Fatalf("writeHooks: %v", err)
	}
	raw, _ := os.ReadFile(settingsPath)
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct{ Command string } `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, entry := range settings.Hooks["SessionStart"] {
		n += len(entry.Hooks)
	}
	if n != 1 {
		t.Errorf("SessionStart has %d handlers, want 1; a re-init duplicated the hook across the quoting change", n)
	}
}

// TestReInitAddsTheNewHooksExactlyOnce every install that exists today
// predates the four newer hooks, so the first thing this change meets in the
// field is a settings file holding the old seven and none of the new four.
func TestReInitAddsTheNewHooksExactlyOnce(t *testing.T) {
	dir := t.TempDir()
	engine := filepath.Join(dir, "bin", "openbox")

	preStatusHooks := map[string]bool{
		"SessionStart": true, "UserPromptSubmit": true, "PreToolUse": true,
		"PostToolUse": true, "Stop": true, "SubagentStop": true, "SessionEnd": true,
	}
	settingsPath := filepath.Join(dir, ".claude", "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	old := map[string]any{"hooks": map[string]any{}}
	for _, ev := range localHookEvents {
		if !preStatusHooks[ev.Event] {
			continue
		}
		old["hooks"].(map[string]any)[ev.Event] = []any{map[string]any{
			"matcher": ev.Matcher,
			"hooks": []any{map[string]any{
				"type":    "command",
				"command": managedHookCommand(engine, ev.Event),
				"timeout": ev.Timeout,
			}},
		}}
	}
	old["hooks"].(map[string]any)["PostToolUse"] = append(
		old["hooks"].(map[string]any)["PostToolUse"].([]any),
		map[string]any{"matcher": "*", "hooks": []any{map[string]any{"type": "command", "command": "my-own-linter"}}})
	raw, _ := json.MarshalIndent(old, "", "  ")
	if err := os.WriteFile(settingsPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := writeHooks(ProjectSettingsPath(dir), engine); err != nil {
		t.Fatalf("re-init: %v", err)
	}

	got, _ := os.ReadFile(settingsPath)
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct{ Command string } `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(got, &settings); err != nil {
		t.Fatal(err)
	}

	for _, ev := range localHookEvents {
		want := managedHookCommand(engine, ev.Event)
		n := 0
		for _, entry := range settings.Hooks[ev.Event] {
			for _, h := range entry.Hooks {
				if h.Command == want {
					n++
				}
			}
		}
		switch {
		case n == 0:
			t.Errorf("%s is not registered after re-init; an existing install never fires it", ev.Event)
		case n > 1:
			t.Errorf("%s registered %d times; re-init must be additive AND idempotent", ev.Event, n)
		}
	}

	var foreign bool
	for _, entry := range settings.Hooks["PostToolUse"] {
		for _, h := range entry.Hooks {
			if h.Command == "my-own-linter" {
				foreign = true
			}
		}
	}
	if !foreign {
		t.Error("re-init dropped a foreign PostToolUse hook the developer had added")
	}
}
