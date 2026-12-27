package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
)

// countElevations wraps the in-process administrator step, counting the
// prompts a run would have shown.
func countElevations(t *testing.T) *int {
	t.Helper()
	n := 0
	prev := elevateFn
	elevateFn = func(a *app, plan activation.AdminPlanRef) (elevation, string) {
		n++
		return prev(a, plan)
	}
	t.Cleanup(func() { elevateFn = prev })
	return &n
}

func withElevation(t *testing.T, e elevation) {
	t.Helper()
	prev := elevateFn
	elevateFn = func(*app, activation.AdminPlanRef) (elevation, string) { return e, "refused for the test" }
	t.Cleanup(func() { elevateFn = prev })
}

func managedDoc(t *testing.T, tool string) []byte {
	t.Helper()
	raw, err := os.ReadFile(devconfig.ManagedHooksFileHere(tool).Path)
	if err != nil {
		t.Fatalf("%s's managed file: %v", tool, err)
	}
	return raw
}

func userDoc(t *testing.T, tool string) string {
	t.Helper()
	path, _ := providers.UserHooksPath(tool)
	raw, _ := os.ReadFile(path)
	return string(raw)
}

// The install puts the hooks only in the administrator-owned file (2.1), with
// one administrator step, and never sets the key that would switch off the
// developer's other hooks (decision 7).
func TestInitInstallsHooksOnlyInTheAdministratorOwnedFile(t *testing.T) {
	for _, tool := range []string{"claude-code", "codex"} {
		t.Run(tool, func(t *testing.T) {
			isolateManaged(t)
			prompts := countElevations(t)
			runStandaloneInit(t, tool)
			raw := managedDoc(t, tool)
			if !providers.ManagedHooksInstalled(tool, raw, "") {
				t.Fatalf("the managed file does not hold OpenBox's hooks:\n%s", raw)
			}
			for _, key := range []string{"allowManagedHooksOnly", "allow_managed_hooks_only", "allowed_sources"} {
				if strings.Contains(string(raw), key) {
					t.Errorf("the install set %s", key)
				}
			}
			for _, m := range providers.HookMarkers(tool) {
				if strings.Contains(userDoc(t, tool), m) {
					t.Errorf("the developer's own settings carry %q", m)
				}
			}
			if *prompts != 1 {
				t.Errorf("administrator prompts = %d, want 1", *prompts)
			}
			if state, _, _ := toolHookState(tool); state != hookStateManaged {
				t.Errorf("state = %s", state)
			}
			// A re-run with nothing to change asks for no administrator.
			initStandalone(t, tool)
			if *prompts != 1 {
				t.Errorf("an up-to-date install prompted again: %d prompts", *prompts)
			}
		})
	}
}

// An existing user-level install moves to the administrator-owned file with
// one prompt (2.8): OpenBox's user-level entries go in the same run, so each
// hook runs once (2.3), and the developer's own hook beside them stays and
// keeps running (2.7).
func TestInitMigratesAUserLevelInstallWithOnePrompt(t *testing.T) {
	for _, tool := range []string{"claude-code", "codex"} {
		t.Run(tool, func(t *testing.T) {
			isolateStandaloneHome(t)
			isolateManaged(t)
			userPath, _ := providers.UserHooksPath(tool)
			legacy := `{"hooks":{"PreToolUse":[` +
				`{"matcher":"*","hooks":[{"type":"command","command":"\"/old/bin/openbox\" hook ` + tool + ` PreToolUse","timeout":30}]},` +
				`{"matcher":"*","hooks":[{"type":"command","command":"my-own-audit --log","timeout":5}]}]}}`
			writeManagedForTest(t, userPath, []byte(legacy))
			if state, _, _ := toolHookState(tool); state != hookStateNeedsMigration {
				t.Fatalf("before: state = %s", state)
			}
			prompts := countElevations(t)
			initStandalone(t, tool)
			if *prompts != 1 {
				t.Fatalf("administrator prompts = %d, want 1", *prompts)
			}
			if !providers.ManagedHooksInstalled(tool, managedDoc(t, tool), "") {
				t.Fatal("after: the managed file does not hold OpenBox's hooks")
			}
			user := userDoc(t, tool)
			if strings.Contains(user, "hook "+tool+" PreToolUse") {
				t.Errorf("the user-level OpenBox entry survived the migration:\n%s", user)
			}
			if !strings.Contains(user, "my-own-audit --log") {
				t.Errorf("the developer's own hook was removed:\n%s", user)
			}
			if state, _, _ := toolHookState(tool); state != hookStateManaged {
				t.Errorf("after: state = %s", state)
			}
		})
	}
}

// Without administrator rights the install stops, says so and names what to
// ask IT for (decision 8), and leaves nothing half-done behind.
func TestInitStopsWithoutAnAdministrator(t *testing.T) {
	isolateStandaloneHome(t)
	isolateManaged(t)
	withElevation(t, elevationNotAdmin)
	a, _, errb := standaloneTestApp(t)
	if code := a.run([]string{"init", "--provider", "claude-code", "--standalone"}); code == exitOK {
		t.Fatal("the install succeeded without an administrator")
	}
	msg := errb.String()
	for _, want := range []string{"needs an administrator", "Ask IT", "Nothing was changed"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if _, err := os.Stat(devconfig.ManagedHooksFileHere("claude-code").Path); !os.IsNotExist(err) {
		t.Errorf("the managed file exists after a refused install: %v", err)
	}
	if plans, _ := filepath.Glob(filepath.Join(activation.AdminDir(a.homeDir()), "plan-*.json")); len(plans) != 0 {
		t.Errorf("a refused install left plans: %v", plans)
	}
}

// A declined prompt during a migration leaves the existing install working:
// its user-level hooks stay, and the desktop app keeps asking.
func TestDeclinedMigrationKeepsTheExistingInstall(t *testing.T) {
	isolateStandaloneHome(t)
	isolateManaged(t)
	userPath, _ := providers.UserHooksPath("codex")
	writeManagedForTest(t, userPath, []byte(`{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"\"/old/bin/openbox\" hook codex PreToolUse","timeout":30}]}]}}`))
	withElevation(t, elevationDeclined)
	a, _, errb := standaloneTestApp(t)
	if code := a.run([]string{"init", "--provider", "codex", "--standalone"}); code == exitOK {
		t.Fatal("a declined administrator step reported success")
	}
	if !strings.Contains(errb.String(), "declined") {
		t.Errorf("stderr = %q", errb.String())
	}
	if !strings.Contains(userDoc(t, "codex"), "hook codex PreToolUse") {
		t.Error("the existing user-level hooks were removed although the migration was declined")
	}
	if state, _, _ := toolHookState("codex"); state != hookStateNeedsMigration {
		t.Errorf("state = %s, want needs_migration so the app keeps asking", state)
	}
}

// A hook run from a user-level entry stands down while the managed one is in
// place, so a half-migrated machine never checks a call twice (2.3); the
// managed entry itself runs.
func TestUserLevelHookStandsDownBesideTheManagedOne(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	runs := 0
	withHookEngine(t, fakeEngine{run: func(string) { runs++ }})
	run := func(args ...string) {
		t.Helper()
		a, _, _ := testApp(nil)
		if code := a.runHook(args); code != exitOK {
			t.Fatalf("hook %v exit = %d", args, code)
		}
	}

	run("codex", "PreToolUse")
	if runs != 1 {
		t.Fatalf("with no managed file the user-level hook ran %d times", runs)
	}
	doc, err := providers.MergeManagedHooks("codex", nil, "/opt/openbox/bin/openbox", "")
	if err != nil {
		t.Fatal(err)
	}
	writeManagedForTest(t, devconfig.ManagedHooksFileHere("codex").Path, doc)
	run("codex", "PreToolUse")
	if runs != 1 {
		t.Fatalf("the user-level hook ran beside the managed one (%d runs)", runs)
	}
	run("codex", managedHookArg, "PreToolUse")
	if runs != 2 {
		t.Fatalf("the managed hook did not run (%d runs)", runs)
	}
}

// Uninstall takes OpenBox's entries out of the administrator-owned file
// through an administrator step and leaves IT's own entries byte for byte
// (2.5).
func TestManagedRemovalLeavesITsEntries(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	path := devconfig.ManagedHooksFileHere("claude-code").Path
	it := []byte("{\n  \"permissions\": {\"disableBypassPermissionsMode\": \"disable\"},\n  \"env\": {\"CORP\": \"1\"}\n}\n")
	writeManagedForTest(t, path, it)
	engine := filepath.Join(t.TempDir(), "openbox")
	if err := os.WriteFile(engine, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	merged, err := providers.MergeManagedHooks("claude-code", it, engine, "")
	if err != nil {
		t.Fatal(err)
	}
	writeManagedForTest(t, path, merged)

	prompts := countElevations(t)
	a, _, errb := testApp(nil)
	if !a.removeManagedHooks() {
		t.Fatalf("removal failed: %s", errb.String())
	}
	if *prompts != 1 {
		t.Errorf("administrator prompts = %d, want 1", *prompts)
	}
	if got, _ := os.ReadFile(path); string(got) != string(it) {
		t.Errorf("IT's file after removal:\n%s\nwant:\n%s", got, it)
	}
}
