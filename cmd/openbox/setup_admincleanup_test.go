package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

// elevateOutsideSetupJournal applies the administrator step in process, as the
// tests do, but the way root runs it: outside setup's journal, which the
// elevated process never sees, so rollback cannot restore what it wrote.
func elevateOutsideSetupJournal(t *testing.T) {
	t.Helper()
	prev := elevateFn
	elevateFn = func(a *app, plan activation.AdminPlanRef) (elevation, string) {
		journal := os.Getenv(setuptransaction.Env)
		_ = os.Unsetenv(setuptransaction.Env)
		defer os.Setenv(setuptransaction.Env, journal)
		return prev(a, plan)
	}
	t.Cleanup(func() { elevateFn = prev })
}

// setupRollbackDocument rolls back a setup attempt through the machine verb
// and returns the closing result document.
func setupRollbackDocument(t *testing.T, id string) map[string]any {
	t.Helper()
	a, out, errb := testApp(nil)
	if code := a.run([]string{"setup", "rollback", "--transaction", id, "--json"}); code != exitOK {
		t.Fatalf("rollback: exit %d, %s%s", code, out, errb)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var doc map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &doc); err != nil {
		t.Fatalf("rollback result: %v\n%s", err, out)
	}
	return doc
}

// Setup restores only the files the developer owns. Hooks an administrator
// installed during the attempt stay, and the rollback document names them
// instead of reporting the machine restored. A declined prompt installed
// nothing, so it names nothing.
func TestSetupRollbackNamesAdministratorOwnedHooksItLeaves(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declined bool
		want     []any
	}{
		{name: "applied", want: []any{"claude-code"}},
		{name: "declined", declined: true, want: []any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateStandaloneHome(t) // isolates the managed files too
			if tc.declined {
				withElevation(t, elevationDeclined)
			} else {
				elevateOutsideSetupJournal(t)
			}
			// The engine the administrator step copies, as setup installs it.
			engine := filepath.Join(os.Getenv("HOME"), ".local", "bin", "openbox")
			writeManagedForTest(t, engine, []byte("#!/bin/sh\nexit 0\n"))
			if err := os.Chmod(engine, 0o755); err != nil {
				t.Fatal(err)
			}
			withEngineSource(t, engine)
			id, err := setuptransaction.Begin(home, os.Getpid(), nil)
			if err != nil {
				t.Fatal(err)
			}
			a, out, errb := testApp(nil)
			a.stdin = strings.NewReader(`{"args":["init","--provider","claude-code","--standalone"]}`)
			code := a.run([]string{"setup", "run", "--transaction", id, "--json"})
			if (code == exitOK) == tc.declined {
				t.Fatalf("init under setup: exit %d, %s%s", code, out, errb)
			}
			doc := setupRollbackDocument(t, id)
			if got := doc["admin_cleanup_required"]; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("admin_cleanup_required = %#v, want %#v\n%v", got, tc.want, doc)
			}
			raw, _ := os.ReadFile(devconfig.ManagedHooksFileHere("claude-code").Path)
			if left := providers.ManagedHooksMentioned("claude-code", raw); left != !tc.declined {
				t.Fatalf("administrator-owned hooks present = %v after rollback", left)
			}
			// Remove runs uninstall's managed-hook removal, which clears them.
			a, out, errb = testApp(nil)
			if code := a.run([]string{"setup", "admin-cleanup", "--json"}); code != exitOK {
				t.Fatalf("admin-cleanup: exit %d, %s%s", code, out, errb)
			}
			raw, _ = os.ReadFile(devconfig.ManagedHooksFileHere("claude-code").Path)
			if providers.ManagedHooksMentioned("claude-code", raw) {
				t.Fatalf("admin-cleanup left OpenBox's hooks:\n%s", raw)
			}
		})
	}
}

// Hooks that were already in the administrator-owned file before setup, and
// that the attempt did not change, are not setup's to report.
func TestSetupAdminCleanupIgnoresUnchangedEarlierHooks(t *testing.T) {
	isolateStandaloneHome(t)
	doc, err := providers.MergeManagedHooks("codex", nil, devconfig.AdminEnginePath(), "")
	if err != nil {
		t.Fatal(err)
	}
	writeManagedForTest(t, devconfig.ManagedHooksFileHere("codex").Path, doc)
	entries := adminHooksEntries("plan", []string{"codex", "claude-code"})
	state := setuptransaction.State{AdminHooks: entries}
	if got := adminCleanupRequired(state); len(got) != 0 {
		t.Fatalf("unchanged earlier hooks reported: %v", got)
	}
	// The same file confirmed by this attempt's administrator step is setup's.
	state.AdminHooks[0].Applied = true
	if got := adminCleanupRequired(state); !reflect.DeepEqual(got, []string{"codex"}) {
		t.Fatalf("applied hooks = %v", got)
	}
	// A file the attempt changed is reported without a confirmation.
	state.AdminHooks[0].Applied = false
	state.AdminHooks[0].Before = ""
	if got := adminCleanupRequired(state); !reflect.DeepEqual(got, []string{"codex"}) {
		t.Fatalf("changed hooks = %v", got)
	}
}
