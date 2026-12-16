package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// wipeMachine is an installed machine that has been used: hooks, lanes and
// credentials from newInstalledMachine, plus a trace, the local store, the
// OpenBox app's data, OpenBox's leftovers in its config folder, and the backup
// exclusions `init` records.
type wipeMachine struct {
	*installedMachine
	openboxHome string
	store       string
	traceDir    string
	appData     []string
	configDir   string
	tm          *tmutilFake
}

func newWipeMachine(t *testing.T) *wipeMachine {
	t.Helper()
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	w := &wipeMachine{installedMachine: m, openboxHome: filepath.Join(m.home, ".openbox")}
	t.Setenv(devconfig.EnvHome, w.openboxHome)
	w.traceDir = installedTrace(t)
	w.store = devconfig.StoreDir(w.openboxHome)
	realStore(t, w.openboxHome)
	writeFile(t, filepath.Join(w.openboxHome, "rules.yaml"), "version: 1\nrules: []\n")
	writeFile(t, filepath.Join(w.openboxHome, "future-version", "unknown.bin"), "written by a newer OpenBox")

	a, _ := m.app(t)
	w.appData = desktopDataDirs(m.home, runtime.GOOS, a.getenv)
	for _, dir := range w.appData {
		writeFile(t, filepath.Join(dir, "notifications.json"), "[]")
	}
	w.configDir = devconfig.ConfigDir()
	writeFile(t, filepath.Join(w.configDir, "findings-claude-code.cursor"), "42")
	writeFile(t, filepath.Join(w.configDir, "dev.json"), "{}")

	w.tm = &tmutilFake{excluded: map[string]bool{}}
	if runtime.GOOS == "darwin" {
		w.tm = withTMUtil(t)
		a.excludeFromBackups()
		for _, dir := range []string{w.store, w.traceDir} {
			if !w.tm.isExcluded(dir) {
				t.Fatalf("fixture: %s was not excluded", dir)
			}
		}
	}
	return w
}

func (w *wipeMachine) uninstall(t *testing.T, args ...string) (int, string) {
	t.Helper()
	a, out := w.app(t)
	code := uninstallAtTerminal(a, args...)
	return code, out.String()
}

func (w *wipeMachine) installManagedRuntime(t *testing.T) string {
	t.Helper()
	agents := filepath.Join(w.openboxHome, "provider-runtimes")
	agent := filepath.Join(agents, "target", "claude", "1.2.3", "claude", "claude")
	if err := os.MkdirAll(filepath.Dir(agent), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agent, []byte("managed runtime"), 0o700); err != nil {
		t.Fatal(err)
	}
	return agents
}

func gone(t *testing.T, what, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s survived uninstall at %s (stat err %v)", what, path, err)
	}
}

func TestDesktopDataDirsFollowTheAppIdentifier(t *testing.T) {
	home := filepath.FromSlash("/Users/dev")
	env := map[string]string{
		"APPDATA":      filepath.FromSlash("/w/Roaming"),
		"LOCALAPPDATA": filepath.FromSlash("/w/Local"),
	}
	getenv := func(k string) string { return env[k] }
	for goos, want := range map[string][]string{
		"darwin": {
			filepath.Join(home, "Library", "Application Support", "ai.openbox.desktop"),
			filepath.Join(home, "Library", "Caches", "ai.openbox.desktop"),
			filepath.Join(home, "Library", "WebKit", "ai.openbox.desktop"),
		},
		"linux": {
			filepath.Join(home, ".local", "share", "ai.openbox.desktop"),
			filepath.Join(home, ".cache", "ai.openbox.desktop"),
		},
		"windows": {
			filepath.Join(env["APPDATA"], "ai.openbox.desktop"),
			filepath.Join(env["LOCALAPPDATA"], "ai.openbox.desktop"),
		},
	} {
		if got := desktopDataDirs(home, goos, getenv); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", goos, got, want)
		}
	}
	env["XDG_DATA_HOME"] = filepath.FromSlash("/xdg/data")
	env["XDG_CACHE_HOME"] = "relative/is/ignored"
	got := desktopDataDirs(home, "linux", getenv)
	want := []string{filepath.Join(env["XDG_DATA_HOME"], "ai.openbox.desktop"), filepath.Join(home, ".cache", "ai.openbox.desktop")}
	if !slices.Equal(got, want) {
		t.Errorf("linux with XDG: %v, want %v", got, want)
	}
}

// The whole promise: after `init`, use and `uninstall`, the OpenBox home and
// the app's data folder no longer exist, and every file `init` created
// elsewhere is gone or back to what it was.
func TestUninstallWipesEverythingOpenBoxCreated(t *testing.T) {
	w := newWipeMachine(t)
	agents := w.installManagedRuntime(t)

	code, out := w.uninstall(t)
	if code != exitOK {
		t.Fatalf("uninstall = %d:\n%s", code, out)
	}
	gone(t, "downloaded coding agents", agents)
	gone(t, "the OpenBox home", w.openboxHome)
	gone(t, "the trace", w.traceDir)
	gone(t, "OpenBox's config folder", w.configDir)
	gone(t, "the plugin bundle", w.pluginDir)
	for _, dir := range w.appData {
		gone(t, "the OpenBox app's data", dir)
	}
	gone(t, "the activation record", activation.RecordPath(w.home))
	for _, dir := range []string{w.store, w.traceDir} {
		if w.tm.called("removeexclusion", dir) {
			t.Errorf("tmutil was asked to restore %s, which went with its folder", dir)
		}
	}

	// Everything left under the user's home: the org's managed file, and
	// tool settings files that no longer carry anything of OpenBox's.
	_ = filepath.WalkDir(w.home, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if p == w.managedFile {
			return nil
		}
		for _, s := range []string{w.userHooks, w.codexHooks, providers.MuseSettingsPath()} {
			if p == s {
				if raw, _ := os.ReadFile(p); strings.Contains(string(raw), "openbox") {
					t.Errorf("%s still names OpenBox:\n%s", p, raw)
				}
				return nil
			}
		}
		t.Errorf("uninstall left %s", p)
		return nil
	})

	for _, want := range []string{"git notes", "commit trailers"} {
		if !strings.Contains(out, want) {
			t.Errorf("the report does not say %s stay in repositories:\n%s", want, out)
		}
	}
	if code, again := w.uninstall(t); code != exitOK || !strings.Contains(again, "nothing to remove") {
		t.Errorf("a second uninstall = %d:\n%s", code, again)
	}
}

func TestUninstallKeepDataKeepsOnlyTheStore(t *testing.T) {
	w := newWipeMachine(t)
	agents := w.installManagedRuntime(t)

	code, out := w.uninstall(t, "--keep-data")
	if code != exitOK {
		t.Fatalf("uninstall --keep-data = %d:\n%s", code, out)
	}
	gone(t, "downloaded coding agents", agents)
	left := uninstallRemaining(t, w.openboxHome)
	if len(left) == 0 {
		t.Fatal("--keep-data lost the store")
	}
	for _, rel := range left {
		if !strings.HasPrefix(rel, devconfig.StoreDirName+string(filepath.Separator)) {
			t.Errorf("--keep-data kept %s, which is not in the store", rel)
		}
	}
	if db, err := readindex.Open(w.openboxHome); err != nil {
		t.Errorf("the kept store does not open: %v", err)
	} else {
		_ = db.Close()
	}
	gone(t, "the trace", w.traceDir)
	for _, dir := range w.appData {
		gone(t, "the OpenBox app's data", dir)
	}
	// The store is kept, so the exclusion init added comes off it.
	if w.tm.isExcluded(w.store) {
		t.Error("the kept store is still excluded from Time Machine, which init did and uninstall must undo")
	}
	if !strings.Contains(out, w.store) || !strings.Contains(out, "--keep-data") {
		t.Errorf("the report does not name the kept store:\n%s", out)
	}
	gone(t, "the activation record", activation.RecordPath(w.home))
}

func TestUninstallKeepDataLeavesTheDevelopersOwnExclusion(t *testing.T) {
	requireTimeMachine(t)
	skipUnlessSupervised(t)
	m := newInstalledMachine(t)
	openboxHome := filepath.Join(m.home, ".openbox")
	t.Setenv(devconfig.EnvHome, openboxHome)
	store := devconfig.StoreDir(openboxHome)
	realStore(t, openboxHome)
	tm := withTMUtil(t)
	tm.excluded[store] = true
	a, _ := m.app(t)
	a.excludeFromBackups()

	b, out := m.app(t)
	if code := uninstallAtTerminal(b, "--keep-data"); code != exitOK {
		t.Fatalf("uninstall --keep-data = %d:\n%s", code, out)
	}
	if !tm.isExcluded(store) {
		t.Error("a folder the developer had excluded before init is no longer excluded")
	}
	if tm.called("removeexclusion", store) {
		t.Errorf("uninstall removed an exclusion init did not add: %v", tm.calls)
	}
}

// Old scripts keep working: --purge-home and --purge-rules are accepted and
// change nothing, and --keep-trace is --keep-data.
func TestUninstallOldFlagsAreAccepted(t *testing.T) {
	for _, tc := range []struct {
		args      []string
		keepStore bool
	}{
		{[]string{"--purge-home"}, false},
		{[]string{"--purge-rules"}, false},
		{[]string{"--purge-trace"}, false},
		{[]string{"--keep-trace"}, true},
		{[]string{"--purge-home", "--keep-trace"}, true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			w := newWipeMachine(t)
			code, out := w.uninstall(t, tc.args...)
			if code != exitOK {
				t.Fatalf("uninstall %v = %d:\n%s", tc.args, code, out)
			}
			gone(t, "the trace", w.traceDir)
			if !tc.keepStore {
				gone(t, "the OpenBox home", w.openboxHome)
				return
			}
			for _, rel := range uninstallRemaining(t, w.openboxHome) {
				if !strings.HasPrefix(rel, devconfig.StoreDirName+string(filepath.Separator)) {
					t.Errorf("%v kept %s", tc.args, rel)
				}
			}
			if !fileExists(devconfig.StorePath(w.openboxHome)) {
				t.Errorf("%v lost the store", tc.args)
			}
		})
	}
}

// A step that fails keeps the home, with the record a retry restores from.
func TestUninstallFailedStepKeepsTheHomeAndItsRecord(t *testing.T) {
	w := newWipeMachine(t)
	// A credential file that cannot be deleted: its folder is read-only.
	locked := filepath.Join(w.openboxHome, "codex")
	writeFile(t, filepath.Join(locked, ".env"), fixtureEnvFile())
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	code, out := w.uninstall(t)
	if code == exitOK {
		t.Fatalf("uninstall with an undeletable credential succeeded:\n%s", out)
	}
	if !dirExists(w.openboxHome) || !fileExists(devconfig.StorePath(w.openboxHome)) {
		t.Fatal("the home was deleted although a step failed")
	}
	if !strings.Contains(out, "kept") || !strings.Contains(out, w.openboxHome) {
		t.Errorf("the kept home is not reported:\n%s", out)
	}
	entries, err := activation.LoadBackupExclusions(w.home)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" && !slices.ContainsFunc(entries, func(e activation.BackupExclusion) bool { return e.Path == w.store }) {
		t.Errorf("the store's exclusion record was dropped while the home was kept: %+v", entries)
	}
	if runtime.GOOS == "darwin" && !w.tm.isExcluded(w.store) {
		t.Error("the kept store lost its exclusion; a retry wipes it, so it must stay out of backups until then")
	}

	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if code, again := w.uninstall(t); code != exitOK {
		t.Fatalf("the retry = %d:\n%s", code, again)
	}
	gone(t, "the OpenBox home", w.openboxHome)
	gone(t, "the activation record", activation.RecordPath(w.home))
}

func TestUninstallKeepsTheAppDataWhileTheAppRuns(t *testing.T) {
	w := newWipeMachine(t)
	prev := desktopAppRunningFn
	t.Cleanup(func() { desktopAppRunningFn = prev })
	desktopAppRunningFn = func(context.Context) (bool, bool) { return true, true }

	code, out := w.uninstall(t)
	if code != exitOK {
		t.Fatalf("uninstall = %d:\n%s", code, out)
	}
	for _, dir := range w.appData {
		if !dirExists(dir) {
			t.Errorf("deleted %s while the app was running", dir)
		}
		if !strings.Contains(out, "kept         "+dir) {
			t.Errorf("%s is not reported as kept:\n%s", dir, out)
		}
	}
	// The inventory, before the first removal step's heading.
	inventory := strings.Index(out, "quit it")
	if inventory < 0 || inventory > strings.Index(out, "\nRemoving ") {
		t.Errorf("uninstall did not ask to quit the app before deleting anything:\n%s", out)
	}
	gone(t, "the OpenBox home", w.openboxHome)
}

// The enforcement log and the advisories are dated segments beside their
// configured path, which can be outside the home; every segment goes.
func TestUninstallRemovesEverySinkSegment(t *testing.T) {
	w := newWipeMachine(t)
	sinks := t.TempDir()
	enforcement := filepath.Join(sinks, "enforcements.jsonl")
	advisories := filepath.Join(sinks, "advisories.jsonl")
	t.Setenv(devconfig.EnvEnforcementFile, enforcement)
	t.Setenv("OPENBOX_ADVISORY_FILE", advisories)
	segments := []string{
		enforcement,
		filepath.Join(sinks, "enforcements-2026-11-19.jsonl"),
		filepath.Join(sinks, "enforcements-2026-11-20.jsonl"),
		filepath.Join(sinks, "enforcements-2026-11-20.1.jsonl"),
		filepath.Join(sinks, "advisories-2026-11-20.jsonl"),
	}
	for _, p := range segments {
		writeFile(t, p, "{}\n")
	}
	mine := filepath.Join(sinks, "notes.txt")
	writeFile(t, mine, "the developer's own")

	if code, out := w.uninstall(t); code != exitOK {
		t.Fatalf("uninstall = %d:\n%s", code, out)
	}
	for _, p := range segments {
		gone(t, "a sink segment", p)
	}
	if !fileExists(mine) {
		t.Error("uninstall deleted a file beside the sinks that is not a segment")
	}
}

// OpenBox's config folder is swept by name: on Linux it is
// ~/.config/openbox, which the Openbox window manager also uses.
func TestUninstallKeepsWhatItDidNotPutInTheConfigFolder(t *testing.T) {
	w := newWipeMachine(t)
	foreign := filepath.Join(w.configDir, "rc.xml")
	writeFile(t, foreign, "<openbox_config/>")

	code, out := w.uninstall(t)
	if code != exitOK {
		t.Fatalf("uninstall = %d:\n%s", code, out)
	}
	if raw, err := os.ReadFile(foreign); err != nil || string(raw) != "<openbox_config/>" {
		t.Fatalf("uninstall changed a file it did not write: %v", err)
	}
	for _, rel := range []string{"findings-claude-code.cursor", "dev.json"} {
		gone(t, "OpenBox's "+rel, filepath.Join(w.configDir, rel))
	}
	if !strings.Contains(out, "kept         "+w.configDir) {
		t.Errorf("the kept config folder is not reported:\n%s", out)
	}
}
