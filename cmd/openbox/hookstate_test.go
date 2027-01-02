package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
)

// Status, doctor and the app read one answer for where a tool's hooks are:
// the administrator-owned file, the developer's own settings left by an older
// install (to migrate), or nowhere. Muse has no administrator-owned location
// on macOS, so there its own settings are the documented exception.
func TestToolHookStateIsWhereTheHooksAre(t *testing.T) {
	home := isolateHome(t)
	isolateManaged(t)
	engine := filepath.Join(t.TempDir(), "openbox")

	if state, _, _ := toolHookState("codex"); state != hookStateMissing || hooksInstalled("codex") {
		t.Fatalf("fresh machine: codex state = %s", state)
	}

	// An older install's user-level entry: still governed, to be migrated.
	userPath, _ := providers.UserHooksPath("codex")
	writeManagedForTest(t, userPath, []byte(`{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"\"`+engine+`\" hook codex PreToolUse","timeout":30}]}]}}`))
	if state, path, _ := toolHookState("codex"); state != hookStateNeedsMigration || path != userPath || !hooksInstalled("codex") {
		t.Fatalf("user-level codex: state = %s at %s", state, path)
	}

	// In the administrator-owned file but at an engine the developer owns: the
	// agent could change what runs, so it is still to be moved.
	mf := devconfig.ManagedHooksFileHere("codex")
	doc, err := providers.MergeManagedHooks("codex", nil, engine, "")
	if err != nil {
		t.Fatal(err)
	}
	writeManagedForTest(t, mf.Path, doc)
	if state, path, detail := toolHookState("codex"); state != hookStateNeedsMigration || path != mf.Path ||
		!strings.Contains(detail, "not the administrator-owned engine") {
		t.Fatalf("managed codex at a user engine: state = %s at %s (%s)", state, path, detail)
	}

	// The administrator-owned install at the administrator-owned engine wins,
	// wherever the user file is.
	writeAdminEngineForTest(t)
	if doc, err = providers.MergeManagedHooks("codex", nil, devconfig.AdminEnginePath(), ""); err != nil {
		t.Fatal(err)
	}
	writeManagedForTest(t, mf.Path, doc)
	if state, path, _ := toolHookState("codex"); state != hookStateManaged || path != mf.Path {
		t.Fatalf("managed codex: state = %s at %s", state, path)
	}

	// An install from before the gate fallback still governs, but setup
	// rewrites it, and doctor says why.
	if runtime.GOOS != "windows" {
		if !managedUpToDate("codex") || managedHooksOutdated("codex") {
			t.Fatal("a fresh codex install is not up to date")
		}
		quoted := strings.ReplaceAll(devconfig.CodexGateFallback, `"`, `\"`)
		writeManagedForTest(t, mf.Path, []byte(strings.ReplaceAll(string(doc), quoted, "")))
		if state, _, detail := toolHookState("codex"); state != hookStateManaged || managedUpToDate("codex") ||
			!strings.Contains(detail, "openbox init --provider codex") {
			t.Fatalf("older managed codex: state = %s (%s)", state, detail)
		}
		// The app learns it from status, with the command that fixes it.
		statusSeams(t)
		a, _, _ := testApp(nil)
		v, err := a.buildStatus(statusNow(), testStore(t, home, statusNow()))
		if err != nil {
			t.Fatal(err)
		}
		told := slices.ContainsFunc(v.HealthReasons, func(r statusHealthReason) bool {
			return r.Code == "provider.codex.hooks_needs_admin_install" && slices.Contains(r.Action.Argv, "init")
		})
		outdated := slices.ContainsFunc(v.Tools, func(tool statusTool) bool { return tool.Provider == "codex" && tool.HooksOutdated })
		if !told || !outdated {
			t.Fatalf("status does not say older codex hooks need setup: %+v", v.HealthReasons)
		}
	}

	if runtime.GOOS == "darwin" {
		musePath, _ := providers.UserHooksPath("muse")
		if err := os.MkdirAll(filepath.Dir(musePath), 0o755); err != nil {
			t.Fatal(err)
		}
		writeManagedForTest(t, musePath, []byte(`{"schema_version":1,"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"\"`+engine+`\" hook muse PreToolUse","timeout":30}]}]}}`))
		// Not every hook is there, so the next install has to finish it.
		if state, _, detail := toolHookState("muse"); state != hookStateNeedsMigration || detail == "" {
			t.Fatalf("incomplete muse on macOS: state = %s (%s)", state, detail)
		}
		if err := providers.PointUserHooksAtAdminEngine("muse"); err != nil {
			t.Fatal(err)
		}
		if state, _, detail := toolHookState("muse"); state != hookStateUserLevel || detail == "" {
			t.Fatalf("muse on macOS: state = %s (%s)", state, detail)
		}
	}
}
