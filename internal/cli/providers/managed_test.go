package providers_test

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
)

const managedTestEngine = "/opt/openbox/bin/openbox"

// userLevelDocs are each provider's user-level hook file as an older install
// wrote it: OpenBox's handlers in the unmarked form.
var userLevelDocs = map[string]string{
	"claude-code": `{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"\"/opt/openbox/bin/openbox\" hook claude-code PreToolUse","timeout":30}]}]}}`,
	"codex":       `{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"\"/opt/openbox/bin/openbox\" hook codex PreToolUse","timeout":30}]}]}}`,
	"muse": `{"schema_version":1,"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"\"/opt/openbox/bin/openbox\" hook muse --home \"/Users/dev/.openbox-work\" PreToolUse","timeout":30,` +
		`"onFailure":{"type":"command","command":"\"/opt/openbox/bin/openbox\" hook muse --home \"/Users/dev/.openbox-work\" --fail-closed PreToolUse","timeout":5}}]}]}}`,
}

// TestManagedHooksMentioned: the hook runtime's cheap check reads each
// provider's managed document as carrying OpenBox's managed handlers, and an
// older user-level document as not, so a user-level handler stands down only
// while a managed one is in place.
func TestManagedHooksMentioned(t *testing.T) {
	for _, name := range []string{"claude-code", "codex", "muse"} {
		t.Run(name, func(t *testing.T) {
			homes := []string{""}
			if name == "muse" {
				homes = append(homes, "/Users/dev/.openbox-work")
			}
			for _, home := range homes {
				doc, err := providers.MergeManagedHooks(name, nil, managedTestEngine, home)
				if err != nil {
					t.Fatalf("MergeManagedHooks(home %q): %v", home, err)
				}
				if !providers.ManagedHooksMentioned(name, doc) {
					t.Errorf("home %q: the managed document is not mentioned:\n%s", home, doc)
				}
				if !providers.ManagedHooksInstalled(name, doc, home) {
					t.Errorf("home %q: the managed document does not read as installed:\n%s", home, doc)
				}
			}
			user := []byte(userLevelDocs[name])
			if providers.ManagedHooksMentioned(name, user) {
				t.Errorf("a user-level document with the old command form reads as managed:\n%s", user)
			}
			if providers.ManagedHooksInstalled(name, user, "") {
				t.Errorf("a user-level document reads as a managed install")
			}
			if providers.ManagedHooksMentioned(name, nil) || providers.ManagedHooksMentioned(name, []byte("{}")) {
				t.Error("an empty document reads as managed")
			}
		})
	}
	// A managed document of one provider never stands another down.
	claude, err := providers.MergeManagedHooks("claude-code", nil, managedTestEngine, "")
	if err != nil {
		t.Fatal(err)
	}
	if providers.ManagedHooksMentioned("codex", claude) || providers.ManagedHooksMentioned("muse", claude) {
		t.Error("Claude Code's managed document reads as another provider's")
	}
	if providers.ManagedHooksMentioned("cursor", claude) {
		t.Error("an unknown provider reads as managed")
	}
}

// TestManagedHooksAtNamesTheEngineEveryHandlerRuns: a complete managed
// install reads as at the engine its handlers run and at no other, and one
// stray OpenBox handler at another engine (an older install's, IT's copy of
// the template) makes it at neither.
func TestManagedHooksAtNamesTheEngineEveryHandlerRuns(t *testing.T) {
	const other = "/Users/dev/.local/bin/openbox"
	for _, name := range []string{"claude-code", "codex", "muse"} {
		t.Run(name, func(t *testing.T) {
			doc, err := providers.MergeManagedHooks(name, nil, managedTestEngine, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := providers.ManagedHookEngines(name, doc); len(got) != 1 || got[0] != managedTestEngine {
				t.Fatalf("engines = %v, want [%s]", got, managedTestEngine)
			}
			if !providers.ManagedHooksAt(name, doc, managedTestEngine, "") {
				t.Error("the install does not read as at its own engine")
			}
			if providers.ManagedHooksAt(name, doc, other, "") || providers.ManagedHooksAt(name, doc, "", "") {
				t.Error("the install reads as at another engine")
			}
			moved := bytes.ReplaceAll(doc, []byte(managedTestEngine), []byte(other))
			if providers.ManagedHooksAt(name, moved, managedTestEngine, "") || !providers.ManagedHooksAt(name, moved, other, "") {
				t.Error("an install at another engine reads as at the first")
			}
			// One handler moved: the document names two engines.
			mixed := bytes.Replace(doc, []byte(managedTestEngine), []byte(other), 1)
			if got := providers.ManagedHookEngines(name, mixed); len(got) != 2 {
				t.Errorf("engines of a mixed document = %v, want two", got)
			}
			if providers.ManagedHooksAt(name, mixed, managedTestEngine, "") || providers.ManagedHooksAt(name, mixed, other, "") {
				t.Error("a document whose handlers run two engines reads as at one")
			}
		})
	}
}

// TestManagedHooksRoundTripThroughTheSwitch: install then remove through the
// provider switch leaves IT's document as it was, for every provider.
func TestManagedHooksRoundTripThroughTheSwitch(t *testing.T) {
	itDocs := map[string]string{
		"claude-code": "{\n  \"permissions\": {\"deny\": [\"Bash(curl:*)\"]}\n}\n",
		"codex":       "allowed_sandbox_modes = [\"read-only\"]\n",
		"muse":        "{\n  \"schema_version\": 1\n}\n",
	}
	for name, it := range itDocs {
		t.Run(name, func(t *testing.T) {
			out, err := providers.MergeManagedHooks(name, []byte(it), managedTestEngine, "")
			if err != nil {
				t.Fatalf("MergeManagedHooks: %v", err)
			}
			if !providers.ManagedHooksInstalled(name, out, "") {
				t.Fatalf("not installed:\n%s", out)
			}
			back, removed, err := providers.RemoveManagedHooks(name, out)
			if err != nil || !removed {
				t.Fatalf("RemoveManagedHooks = %v, %v", removed, err)
			}
			if !bytes.Equal(back, []byte(it)) {
				t.Errorf("removal did not give IT's bytes back:\n--- want ---\n%s\n--- got ---\n%s", it, back)
			}
			again, removed, err := providers.RemoveManagedHooks(name, back)
			if err != nil || removed || !bytes.Equal(again, back) {
				t.Errorf("removing from a document without OpenBox's entries = %v, %v and changed it", removed, err)
			}
		})
	}
}

func TestManagedHooksRefuseAnUnknownProvider(t *testing.T) {
	if _, err := providers.MergeManagedHooks("cursor", nil, managedTestEngine, ""); err == nil {
		t.Error("MergeManagedHooks accepted an unknown provider")
	}
	if _, _, err := providers.RemoveManagedHooks("cursor", []byte("{}")); err == nil {
		t.Error("RemoveManagedHooks accepted an unknown provider")
	}
	if providers.ManagedHooksInstalled("cursor", []byte("{}"), "") {
		t.Error("an unknown provider reads as installed")
	}
	if _, err := providers.UserHooksPath("cursor"); err == nil {
		t.Error("UserHooksPath accepted an unknown provider")
	}
	if providers.ManagedHookEngines("cursor", []byte("{}")) != nil || providers.ManagedHooksAt("cursor", []byte("{}"), managedTestEngine, "") {
		t.Error("an unknown provider has engines")
	}
	if got := providers.ManagedHome("codex"); got != "" {
		t.Errorf("ManagedHome(codex) = %q; only Muse carries a home", got)
	}
}

// TestUserHooksPathIsEachProvidersUserFile: the migration empties the file an
// older user-level install wrote, under this user's home.
func TestUserHooksPathIsEachProvidersUserFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	for name, want := range map[string]string{
		"claude-code": filepath.Join(home, ".claude", "settings.json"),
		"codex":       filepath.Join(home, ".codex", "hooks.json"),
		"muse":        filepath.Join(home, ".config", "muse", "settings.json"),
	} {
		got, err := providers.UserHooksPath(name)
		if err != nil || got != want {
			t.Errorf("UserHooksPath(%s) = %q, %v; want %q", name, got, err, want)
		}
	}
}
