package muse

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// The admin-owned Muse hooks.json (Windows' %ProgramFiles%\muse\hooks.json)
// is IT's file. These golden tests hold the merge to it: IT's bytes survive,
// OpenBox's handlers read as a managed install, a re-merge changes nothing, a
// new engine replaces the old one's handlers, and removal gives IT's bytes
// back exactly.

const otherTestEngine = "/Users/Dev Person/.local/bin/openbox"

// itManagedHooks is IT's managed document: the schema version Muse requires,
// IT's own handler on an event OpenBox does not register, written in IT's own
// indentation.
const itManagedHooks = `{
    "schema_version": 1,
    "hooks": {
        "PostToolBatch": [
            {"hooks": [{"type": "command", "command": "C:\\IT\\batch-audit.exe", "timeout": 3}]}
        ]
    }
}
`

// itManagedHooksOnAnOpenBoxEvent puts IT's handler on an event OpenBox also
// registers.
const itManagedHooksOnAnOpenBoxEvent = `{
    "schema_version": 1,
    "hooks": {
        "PreToolUse": [
            {"matcher": "shell", "hooks": [{"type": "command", "command": "C:\\IT\\audit.exe", "timeout": 3}]}
        ]
    }
}
`

func mustMergeMuse(t *testing.T, before []byte, engine, home string) []byte {
	t.Helper()
	out, err := MergeManagedHooks(before, engine, home)
	if err != nil {
		t.Fatalf("MergeManagedHooks: %v", err)
	}
	if _, err := ValidateSettings(out); err != nil {
		t.Fatalf("the merged document is not one Muse reads: %v\n%s", err, out)
	}
	return out
}

func assertNoAllowedSources(t *testing.T, doc []byte) {
	t.Helper()
	for _, banned := range []string{"allowed_sources", "allowManagedHooksOnly", "allow_managed_hooks_only"} {
		if bytes.Contains(doc, []byte(banned)) {
			t.Errorf("the merge wrote %q; OpenBox must never shut off the developer's own hooks:\n%s", banned, doc)
		}
	}
}

func TestMergeManagedHooks_GoldenITDocument(t *testing.T) {
	if HookPostToolBatch.Observed() {
		t.Fatal("the fixture's IT event is one OpenBox registers; pick another so the test proves preservation")
	}
	before := []byte(itManagedHooks)
	if ManagedHooksInstalled(before, "") {
		t.Fatal("IT's document reads as OpenBox's install before any merge")
	}

	out := mustMergeMuse(t, before, testEngine, "")
	if !ManagedHooksInstalled(out, "") {
		t.Errorf("the merged document does not read as OpenBox's managed install:\n%s", out)
	}
	assertNoAllowedSources(t, out)
	if got := gjson.GetBytes(out, "hooks.PostToolBatch").Raw; got != gjson.Get(itManagedHooks, "hooks.PostToolBatch").Raw {
		t.Errorf("IT's handler changed:\n%s", got)
	}
	if !bytes.Contains(out, []byte("\n    \"schema_version\": 1,\n")) {
		t.Errorf("IT's indentation was reformatted:\n%s", out)
	}
	if strings.Contains(string(out), `hook muse PreToolUse`) {
		t.Errorf("the merge wrote the user-level form:\n%s", out)
	}

	t.Run("re-merge is byte-identical", func(t *testing.T) {
		if again := mustMergeMuse(t, out, testEngine, ""); !bytes.Equal(again, out) {
			t.Errorf("a second merge changed the file:\n--- first ---\n%s\n--- second ---\n%s", out, again)
		}
	})
	t.Run("remove returns IT's exact bytes", func(t *testing.T) {
		removed, names, err := RemoveManagedHooks(out)
		if err != nil {
			t.Fatalf("RemoveManagedHooks: %v", err)
		}
		if len(names) != ExpectedHandlers() {
			t.Errorf("removal reported %d handlers, want %d", len(names), ExpectedHandlers())
		}
		if !bytes.Equal(removed, before) {
			t.Errorf("removal did not give IT's bytes back:\n--- want ---\n%s\n--- got ---\n%s", before, removed)
		}
	})
	t.Run("a new engine replaces the old one's handlers", func(t *testing.T) {
		moved := mustMergeMuse(t, out, otherTestEngine, "")
		if bytes.Contains(moved, []byte(testEngine)) {
			t.Errorf("the old engine survived a merge at a new engine:\n%s", moved)
		}
		if !ManagedHooksInstalled(moved, "") || !bytes.Contains(moved, []byte(otherTestEngine)) {
			t.Errorf("the new engine's handlers are missing:\n%s", moved)
		}
		removed, _, err := RemoveManagedHooks(moved)
		if err != nil || !bytes.Equal(removed, before) {
			t.Errorf("removal after an engine move = %v:\n%s", err, removed)
		}
	})
}

// TestMergeManagedHooks_ITHandlerOnAnOpenBoxEvent: IT's handler on an event
// OpenBox also registers stays beside OpenBox's, and removal gives IT's
// document back.
func TestMergeManagedHooks_ITHandlerOnAnOpenBoxEvent(t *testing.T) {
	before := []byte(itManagedHooksOnAnOpenBoxEvent)
	out := mustMergeMuse(t, before, testEngine, "")
	if !ManagedHooksInstalled(out, "") {
		t.Fatalf("not installed:\n%s", out)
	}
	if !bytes.Contains(out, []byte(`{"matcher": "shell", "hooks": [{"type": "command", "command": "C:\\IT\\audit.exe", "timeout": 3}]}`)) {
		t.Errorf("IT's PreToolUse group lost its bytes:\n%s", out)
	}
	if again := mustMergeMuse(t, out, testEngine, ""); !bytes.Equal(again, out) {
		t.Errorf("a second merge changed the file:\n%s\n---\n%s", out, again)
	}
	removed, _, err := RemoveManagedHooks(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(removed, before) {
		t.Errorf("removal did not give IT's bytes back:\n--- want ---\n%s\n--- got ---\n%s", before, removed)
	}
}

// TestMergeManagedHooks_EveryHandlerIsManagedExceptTheSuccessor: each
// primary handler carries the managed mark; the fail-closed successor, which
// runs only when its handler failed, never does.
func TestMergeManagedHooks_EveryHandlerIsManagedExceptTheSuccessor(t *testing.T) {
	out := mustMergeMuse(t, nil, testEngine, "")
	hooks := decodeHooks(t, string(out))
	for _, ev := range installedEvents() {
		groups := hooks[string(ev)]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 {
			t.Fatalf("%s: want one group with one handler, got %+v", ev, groups)
		}
		h := groups[0].Hooks[0]
		if want := `"` + testEngine + `" hook muse --managed ` + string(ev); h.Command != want {
			t.Errorf("%s: command = %q, want %q", ev, h.Command, want)
		}
		if inv, ok := parseInvocation(h.Command); !ok || !inv.Managed || inv.FailClosed {
			t.Errorf("%s: command does not parse as a managed primary handler: %+v %v", ev, inv, ok)
		}
		if ev.Gated() {
			if h.OnFailure == nil {
				t.Fatalf("%s: gated handler has no fail-closed successor", ev)
			}
			if want := `"` + testEngine + `" hook muse --fail-closed ` + string(ev); h.OnFailure.Command != want {
				t.Errorf("%s: successor = %q, want %q", ev, h.OnFailure.Command, want)
			}
		}
	}
}

// TestMergeManagedHooks_FromEmptyCarriesTheSchemaVersion: Muse rejects a
// hooks document without "schema_version": 1, so a created one has it.
func TestMergeManagedHooks_FromEmptyCarriesTheSchemaVersion(t *testing.T) {
	for _, before := range [][]byte{nil, []byte(""), []byte(" \n")} {
		out := mustMergeMuse(t, before, testEngine, "")
		if v := gjson.GetBytes(out, "schema_version"); v.Raw != "1" {
			t.Errorf("schema_version = %q, want 1:\n%s", v.Raw, out)
		}
		if !bytes.HasSuffix(out, []byte("}\n")) || !bytes.Contains(out, []byte("\n  \"hooks\"")) {
			t.Errorf("a created file is not indented for a person to read:\n%s", out)
		}
		if !ManagedHooksInstalled(out, "") {
			t.Errorf("not installed:\n%s", out)
		}
		assertNoAllowedSources(t, out)
	}
}

// TestMergeManagedHooks_NonDefaultHomeComesBeforeTheMark: Muse clears a
// hook's environment, so a non-default OpenBox home travels as --home, which
// the parse expects before --managed.
func TestMergeManagedHooks_NonDefaultHomeComesBeforeTheMark(t *testing.T) {
	home := filepath.Join(t.TempDir(), "Open Box Home")
	out := mustMergeMuse(t, nil, testEngine, home)
	want := `"` + testEngine + `" hook muse --home "` + home + `" --managed PreToolUse`
	hooks := decodeHooks(t, string(out))
	if got := hooks["PreToolUse"][0].Hooks[0].Command; got != want {
		t.Errorf("PreToolUse command = %q, want %q", got, want)
	}
	inv, ok := parseInvocation(want)
	if !ok || inv.Home != home || !inv.Managed {
		t.Errorf("the command does not parse back: %+v %v", inv, ok)
	}
	if !ManagedHooksInstalled(out, home) {
		t.Errorf("the install for the home does not read as installed for it:\n%s", out)
	}
	if _, err := MergeManagedHooks(nil, testEngine, "relative/home"); err == nil {
		t.Error("merged a relative home")
	}
	if _, err := MergeManagedHooks(nil, "relative/openbox", ""); err == nil {
		t.Error("merged a relative engine")
	}
}

// TestMergeManagedHooks_RefusesWhatMuseCannotRead: a document Muse could not
// read is refused, never rewritten.
func TestMergeManagedHooks_RefusesWhatMuseCannotRead(t *testing.T) {
	for name, doc := range map[string]string{
		"truncated":             `{"schema_version": 1, "hooks": {`,
		"not an object":         `["hooks"]`,
		"wrong schema version":  `{"schema_version": 2}`,
		"schema version string": `{"schema_version": "1"}`,
	} {
		t.Run(name, func(t *testing.T) {
			out, err := MergeManagedHooks([]byte(doc), testEngine, "")
			if err == nil {
				t.Fatalf("merged a document Muse cannot read:\n%s", out)
			}
			if out != nil {
				t.Errorf("a refusal still returned a document:\n%s", out)
			}
			if _, _, err := RemoveManagedHooks([]byte(doc)); err == nil {
				t.Error("removal accepted it")
			}
		})
	}
}

// TestManagedHooksInstalled_UserFormIsNotManaged: the user-level install's
// document is not a managed install.
func TestManagedHooksInstalled_UserFormIsNotManaged(t *testing.T) {
	user, err := mergeHooksDoc(nil, false, testEngine, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if ManagedHooksInstalled(user, "") {
		t.Errorf("a user-level document reads as a managed install:\n%s", user)
	}
	if ManagedHooksInstalled([]byte(`{"hooks":`), "") {
		t.Error("an unparsable document reads as installed")
	}
	managed := mustMergeMuse(t, nil, testEngine, "")
	partial, _, err := RemoveManagedHooks(managed)
	if err != nil {
		t.Fatal(err)
	}
	if ManagedHooksInstalled(partial, "") {
		t.Error("an emptied document reads as installed")
	}
}

// TestInstallWritesNoUserHooksWhereMuseHasAManagedLane: on a system with an
// admin-owned Muse lane (Windows), the user-level install writes the dev
// config and leaves settings.json alone; the elevated step owns the hooks.
func TestInstallWritesNoUserHooksWhereMuseHasAManagedLane(t *testing.T) {
	prev := museManagedLane
	museManagedLane = func() bool { return true }
	t.Cleanup(func() { museManagedLane = prev })

	t.Run("no settings file", func(t *testing.T) {
		i, path := newTestInstaller(t)
		if err := i.Install(testRef); err != nil {
			t.Fatalf("install: %v", err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("install wrote settings.json on a managed-lane system (stat err %v)", err)
		}
		if _, err := os.Stat(i.ConfigPath); err != nil {
			t.Errorf("install wrote no dev config: %v", err)
		}
	})
	t.Run("an existing settings file", func(t *testing.T) {
		i, path := newTestInstaller(t)
		const existing = "{\n  \"schema_version\": 1,\n  \"model\": \"x\"\n}\n"
		writeFile(t, path, existing)
		if err := i.Install(testRef); err != nil {
			t.Fatalf("install: %v", err)
		}
		if got := readFile(t, path); got != existing {
			t.Errorf("install rewrote settings.json on a managed-lane system:\n%s", got)
		}
	})
}
