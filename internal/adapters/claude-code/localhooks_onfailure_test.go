package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// gatedOnFailureEvents are the two synchronous decision points where a hook
// that fails (cannot start, crashes, times out, prints invalid output) must
// stop the action rather than let it run ungoverned.
var gatedOnFailureEvents = []string{"UserPromptSubmit", "PreToolUse"}

// primaryHook returns the OpenBox primary handler for event in a written
// settings file, or nil when it is absent.
func primaryHook(t *testing.T, settingsPath, engine, event string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Hooks []map[string]any `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("settings is not JSON: %v", err)
	}
	want := unquoteHookCommand(managedHookCommand(engine, event))
	for _, group := range doc.Hooks[event] {
		for _, h := range group.Hooks {
			if got, _ := h["command"].(string); unquoteHookCommand(got) == want {
				return h
			}
		}
	}
	return nil
}

// TestWriteHooks_GatedEventsCarryOnFailureBlock a fresh install writes
// onFailure "block" on the two gated events and on no other row, so a broken
// hook blocks the action instead of failing open.
func TestWriteHooks_GatedEventsCarryOnFailureBlock(t *testing.T) {
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	const engine = "/opt/openbox/bin/openbox"
	if err := writeHooks(settingsPath, engine); err != nil {
		t.Fatalf("writeHooks: %v", err)
	}
	gated := map[string]bool{}
	for _, ev := range gatedOnFailureEvents {
		gated[ev] = true
	}
	for _, ev := range localHookEvents {
		hook := primaryHook(t, settingsPath, engine, ev.Event)
		if hook == nil {
			t.Fatalf("%s: no OpenBox handler written", ev.Event)
		}
		got, has := hook["onFailure"]
		switch {
		case gated[ev.Event] && got != "block":
			t.Errorf("%s: onFailure = %v, want \"block\"", ev.Event, got)
		case !gated[ev.Event] && has:
			t.Errorf("%s: onFailure = %v, want absent", ev.Event, got)
		}
		if gated[ev.Event] && hook["timeout"] != float64(30) {
			t.Errorf("%s: timeout = %v, want 30", ev.Event, hook["timeout"])
		}
	}
}

// TestManagedTemplate_MatchesInstallerGatedHooks the managed template and the
// installer must agree on timeout and onFailure for the gated events; a drift
// between them is a fleet whose managed hooks fail differently from a local
// install.
func TestManagedTemplate_MatchesInstallerGatedHooks(t *testing.T) {
	// TestMain moves cwd into a sentinel dir, so locate the repo from this file.
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(self), "..", "..", "..", "deployments", "managed", "claude-code", "managed-settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var tmpl struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Timeout   int    `json:"timeout"`
				OnFailure string `json:"onFailure"`
			} `json:"hooks"`
		} `json:"hooks"`
		MinimumVersion string `json:"minimumVersion"`
	}
	if err := json.Unmarshal(raw, &tmpl); err != nil {
		t.Fatalf("managed template is not JSON: %v", err)
	}
	for _, event := range gatedOnFailureEvents {
		var want *struct {
			Timeout   int
			OnFailure string
		}
		for _, ev := range localHookEvents {
			if ev.Event == event {
				want = &struct {
					Timeout   int
					OnFailure string
				}{ev.Timeout, ev.OnFailure}
			}
		}
		if want == nil {
			t.Fatalf("%s: not an installer row", event)
		}
		groups := tmpl.Hooks[event]
		if len(groups) == 0 || len(groups[0].Hooks) == 0 {
			t.Fatalf("%s: missing from managed template", event)
		}
		got := groups[0].Hooks[0]
		if got.Timeout != want.Timeout || got.OnFailure != want.OnFailure {
			t.Errorf("%s: template {timeout %d, onFailure %q} != installer {timeout %d, onFailure %q}",
				event, got.Timeout, got.OnFailure, want.Timeout, want.OnFailure)
		}
	}
	// onFailure is ignored below 2.1.295, so the template's floor must name it.
	if tmpl.MinimumVersion != "2.1.295" {
		t.Errorf("minimumVersion = %q, want 2.1.295 (the first release honouring onFailure)", tmpl.MinimumVersion)
	}
}

// TestReconcileLocalHook_AddsOnFailureToExistingEntry an install that predates
// onFailure is upgraded in place by a re-run, and a non-gated row that somehow
// carries the key loses it, so absent and "block" stay the only two states.
func TestReconcileLocalHook_AddsOnFailureToExistingEntry(t *testing.T) {
	dir := t.TempDir()
	const engine = "/opt/openbox/bin/openbox"
	settingsPath := writeSettingsHooks(t, dir, map[string]any{
		"PreToolUse": managedEventEntry(engine, "PreToolUse", 5),
		"PostToolUse": []any{map[string]any{"matcher": "*", "hooks": []any{map[string]any{
			"type": "command", "command": managedHookCommand(engine, "PostToolUse"),
			"timeout": otherHookTimeoutSec, "onFailure": "block",
		}}}},
	})
	if err := writeHooks(settingsPath, engine); err != nil {
		t.Fatalf("writeHooks: %v", err)
	}
	pre := primaryHook(t, settingsPath, engine, "PreToolUse")
	if pre == nil || pre["onFailure"] != "block" || pre["timeout"] != float64(30) {
		t.Errorf("PreToolUse after reconcile = %v, want onFailure block, timeout 30", pre)
	}
	post := primaryHook(t, settingsPath, engine, "PostToolUse")
	if _, has := post["onFailure"]; post == nil || has {
		t.Errorf("PostToolUse after reconcile = %v, want no onFailure", post)
	}
}
