package claudecode

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/tidwall/gjson"
)

// The admin-owned managed-settings.json is IT's file. These golden tests hold
// the merge to it: every byte of IT's content survives a merge, OpenBox's
// entries are recognisably installed, a re-merge changes nothing, a merge at
// a new engine replaces the old one's entries, and removal gives IT's bytes
// back exactly.

const (
	goldenEngine      = "/Applications/OpenBox.app/Contents/Resources/plugin/bin/openbox"
	goldenOtherEngine = "/Users/Dev Person/.claude/plugins/openbox-observe/bin/openbox"
)

// itManagedSettings is an IT-owned managed file: IT's own policy keys, a
// four-space indent inside one of them, and an IT hook on an event OpenBox
// never registers.
const itManagedSettings = `{
  "permissions": {
    "deny": [
        "Bash(curl:*)"
    ]
  },
  "env": {"CORP_PROXY": "http://proxy.corp.example:3128"},
  "companyAnnouncements": ["Use the corporate proxy"],
  "hooks": {
    "WorktreeCreate": [
      {"matcher": "*", "hooks": [{"type": "command", "command": "/usr/local/bin/it-audit worktree"}]}
    ]
  },
  "disableBypassPermissionsMode": "disable"
}
`

// itManagedSettingsWithPreToolUse adds an IT handler on an event OpenBox
// also registers.
const itManagedSettingsWithPreToolUse = `{
  "permissions": {"deny": ["Bash(curl:*)"]},
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "/usr/local/bin/it-audit pretool", "timeout": 10}]}
    ]
  }
}
`

func mustMergeManaged(t *testing.T, before []byte, engine string) []byte {
	t.Helper()
	out, _, err := MergeManagedHooks(before, engine)
	if err != nil {
		t.Fatalf("MergeManagedHooks: %v", err)
	}
	if !gjson.ValidBytes(out) {
		t.Fatalf("the merged document is not valid JSON:\n%s", out)
	}
	return out
}

func assertNoManagedOnlyKeys(t *testing.T, doc []byte) {
	t.Helper()
	for _, banned := range []string{"allowManagedHooksOnly", "allow_managed_hooks_only", "allowed_sources"} {
		if bytes.Contains(doc, []byte(banned)) {
			t.Errorf("the merge wrote %q; OpenBox must never shut off the developer's own hooks:\n%s", banned, doc)
		}
	}
}

func TestMergeManagedHooks_GoldenITDocument(t *testing.T) {
	before := []byte(itManagedSettings)
	if ManagedHooksInstalled(before) {
		t.Fatal("IT's document reads as holding OpenBox's install before any merge")
	}

	out := mustMergeManaged(t, before, goldenEngine)
	if !ManagedHooksInstalled(out) {
		t.Errorf("the merged document does not read as OpenBox's managed install:\n%s", out)
	}
	assertNoManagedOnlyKeys(t, out)

	// Every key IT wrote keeps its exact bytes.
	for _, key := range []string{"permissions", "env", "companyAnnouncements", "disableBypassPermissionsMode", "hooks.WorktreeCreate"} {
		if got, want := gjson.GetBytes(out, key).Raw, gjson.Get(itManagedSettings, key).Raw; got != want {
			t.Errorf("IT's %s changed:\nwant %s\ngot  %s", key, want, got)
		}
	}
	if !bytes.Contains(out, []byte("\n        \"Bash(curl:*)\"\n")) {
		t.Errorf("IT's indentation inside permissions was reformatted:\n%s", out)
	}
	if strings.Contains(string(out), " hook claude-code PreToolUse") {
		t.Errorf("the merge wrote the user-level command form:\n%s", out)
	}

	t.Run("re-merge is byte-identical", func(t *testing.T) {
		if again := mustMergeManaged(t, out, goldenEngine); !bytes.Equal(again, out) {
			t.Errorf("a second merge changed the file:\n--- first ---\n%s\n--- second ---\n%s", out, again)
		}
	})

	t.Run("remove returns IT's exact bytes", func(t *testing.T) {
		removed, names, err := RemoveOwnedHooks(out)
		if err != nil {
			t.Fatalf("RemoveOwnedHooks: %v", err)
		}
		if len(names) == 0 {
			t.Error("removal reported nothing removed")
		}
		if !bytes.Equal(removed, before) {
			t.Errorf("removal did not give IT's bytes back:\n--- want ---\n%s\n--- got ---\n%s", before, removed)
		}
	})

	t.Run("a new engine replaces the old one's entries", func(t *testing.T) {
		moved, notes, err := MergeManagedHooks(out, goldenOtherEngine)
		if err != nil {
			t.Fatalf("MergeManagedHooks at a new engine: %v", err)
		}
		if bytes.Contains(moved, []byte(goldenEngine)) {
			t.Errorf("the old engine's entries survived a merge at a new engine:\n%s", moved)
		}
		if !ManagedHooksInstalled(moved) || !bytes.Contains(moved, []byte(`\"`+goldenOtherEngine+`\" hook claude-code --managed PreToolUse`)) {
			t.Errorf("the new engine's managed entries are missing:\n%s", moved)
		}
		if len(notes) == 0 || !strings.Contains(strings.Join(notes, "\n"), goldenEngine) {
			t.Errorf("no note names the replaced engine: %q", notes)
		}
		removed, _, err := RemoveOwnedHooks(moved)
		if err != nil {
			t.Fatalf("RemoveOwnedHooks: %v", err)
		}
		if !bytes.Equal(removed, before) {
			t.Errorf("removal after an engine move did not give IT's bytes back:\n--- want ---\n%s\n--- got ---\n%s", before, removed)
		}
	})
}

// TestMergeManagedHooks_ITHandlerOnAnOpenBoxEvent: IT's own handler on an
// event OpenBox also registers keeps its content beside OpenBox's, and
// removal leaves IT's document as it was.
func TestMergeManagedHooks_ITHandlerOnAnOpenBoxEvent(t *testing.T) {
	before := []byte(itManagedSettingsWithPreToolUse)
	out := mustMergeManaged(t, before, goldenEngine)
	if !ManagedHooksInstalled(out) {
		t.Fatalf("not installed:\n%s", out)
	}
	assertNoManagedOnlyKeys(t, out)

	itGroup := gjson.Get(itManagedSettingsWithPreToolUse, "hooks.PreToolUse.0").Raw
	var kept bool
	for _, g := range gjson.GetBytes(out, "hooks.PreToolUse").Array() {
		kept = kept || hookflow.CanonicalJSONEqual([]byte(g.Raw), []byte(itGroup))
	}
	if !kept {
		t.Errorf("IT's PreToolUse handler did not survive the merge intact:\n%s", out)
	}
	if got := gjson.GetBytes(out, "permissions").Raw; got != gjson.Get(itManagedSettingsWithPreToolUse, "permissions").Raw {
		t.Errorf("IT's permissions changed: %s", got)
	}
	if again := mustMergeManaged(t, out, goldenEngine); !bytes.Equal(again, out) {
		t.Errorf("a second merge changed the file:\n%s\n---\n%s", out, again)
	}

	removed, _, err := RemoveOwnedHooks(out)
	if err != nil {
		t.Fatalf("RemoveOwnedHooks: %v", err)
	}
	if !hookflow.CanonicalJSONEqual(removed, before) {
		t.Fatalf("removal changed IT's document:\n--- want ---\n%s\n--- got ---\n%s", before, removed)
	}
	if !bytes.Equal(removed, before) {
		// The event array OpenBox shares with IT is re-encoded on merge, so
		// IT's own formatting inside it is not kept byte for byte.
		t.Errorf("removal keeps IT's PreToolUse handler but not its bytes:\n--- want ---\n%s\n--- got ---\n%s", before, removed)
	}
}

// TestMergeManagedHooks_FromEmpty: a machine with no managed file gets a
// readable document holding OpenBox's install and nothing else.
func TestMergeManagedHooks_FromEmpty(t *testing.T) {
	for _, before := range [][]byte{nil, []byte(""), []byte("  \n")} {
		out := mustMergeManaged(t, before, goldenEngine)
		if !ManagedHooksInstalled(out) {
			t.Errorf("not installed from %q:\n%s", before, out)
		}
		assertNoManagedOnlyKeys(t, out)
		if !bytes.HasSuffix(out, []byte("\n")) || !bytes.Contains(out, []byte("\n  \"hooks\"")) {
			t.Errorf("a created managed file is not indented for a person to read:\n%s", out)
		}
		if keys := gjson.ParseBytes(out).Map(); len(keys) != 1 {
			t.Errorf("a created managed file holds keys beyond hooks: %v", keys)
		}
	}
}

// TestMergeManagedHooks_RefusesWhatItCannotRead: a document that does not
// parse, or that gives an OpenBox event a shape that is not an array, is
// refused and never rewritten.
func TestMergeManagedHooks_RefusesWhatItCannotRead(t *testing.T) {
	for name, doc := range map[string]string{
		"truncated":          `{"permissions": {"deny": [`,
		"trailing comma":     `{"env": {"A": "b"},}`,
		"event not an array": `{"hooks": {"PreToolUse": {"matcher": "*"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			out, _, err := MergeManagedHooks([]byte(doc), goldenEngine)
			if err == nil {
				t.Fatalf("merged a document it cannot read:\n%s", out)
			}
			if out != nil {
				t.Errorf("a refusal still returned a document to write:\n%s", out)
			}
		})
	}
	if _, _, err := RemoveOwnedHooks([]byte(`{"hooks": `)); err == nil {
		t.Error("removal accepted a document it cannot read")
	}
}

// TestManagedHooksInstalled_NeedsEveryEventInTheManagedForm: the user-level
// form, a partial install and a document that does not parse are not a
// managed install.
func TestManagedHooksInstalled_NeedsEveryEventInTheManagedForm(t *testing.T) {
	full := mustMergeManaged(t, nil, goldenEngine)
	if !ManagedHooksInstalled(full) {
		t.Fatal("a full managed install does not read as installed")
	}
	userForm := bytes.ReplaceAll(full, []byte(" hook claude-code --managed "), []byte(" hook claude-code "))
	if ManagedHooksInstalled(userForm) {
		t.Error("the user-level command form reads as a managed install")
	}
	partial, _, err := RemoveOwnedHooks(full)
	if err != nil {
		t.Fatal(err)
	}
	if ManagedHooksInstalled(partial) {
		t.Error("an emptied document reads as installed")
	}
	missingOne := []byte(strings.Replace(string(full), "--managed SessionEnd", "--managed SessionEndX", 1))
	if ManagedHooksInstalled(missingOne) {
		t.Error("a document missing one event reads as installed")
	}
	if ManagedHooksInstalled([]byte(`{"hooks":`)) {
		t.Error("an unparsable document reads as installed")
	}
}

// TestMergeManagedHooks_UserFormAtTheSameEngineIsReplaced: an IT deployment
// of an older template (the user-level command form at the engine being
// installed) is OpenBox's, and the merge leaves exactly one OpenBox handler
// per event, idempotently.
func TestMergeManagedHooks_UserFormAtTheSameEngineIsReplaced(t *testing.T) {
	before := []byte(`{"hooks":{` +
		`"SessionStart":[{"matcher":"","hooks":[{"type":"command","command":"\"` + goldenEngine + `\" hook claude-code SessionStart","timeout":5}]}],` +
		`"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"\"` + goldenEngine + `\" hook claude-code PreToolUse","timeout":30},` +
		`{"type":"command","command":"\"` + goldenEngine + `\" rewake claude-code","asyncRewake":true,"timeout":2700}]}]}}`)
	out := mustMergeManaged(t, before, goldenEngine)
	again := mustMergeManaged(t, out, goldenEngine)
	var problems []string
	for _, ev := range []string{"SessionStart", "PreToolUse"} {
		n := 0
		for _, g := range gjson.GetBytes(out, "hooks."+ev).Array() {
			for _, h := range g.Get("hooks").Array() {
				if _, ok := ownedLocalHook(h.Get("type").String(), h.Get("command").String(), ev); ok {
					n++
				}
			}
		}
		want := 1
		if ev == "PreToolUse" {
			want = 2 // the gate and the rewake watcher
		}
		if n != want {
			problems = append(problems, fmt.Sprintf("%s holds %d OpenBox handlers, want %d", ev, n, want))
		}
	}
	if !bytes.Equal(out, again) {
		problems = append(problems, "a second merge changed the document")
	}
	if len(problems) > 0 {
		t.Errorf("MergeManagedHooks keeps a user-form OpenBox handler at the same engine beside the managed one "+
			"(%s):\n%s", strings.Join(problems, "; "), out)
	}
}
