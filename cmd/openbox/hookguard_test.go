package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// guardedInstall is a standalone Claude Code install: its safety directory
// and the settings file holding its hooks, as init wrote it.
func guardedInstall(t *testing.T) (dir, settingsPath string, written []byte) {
	skipWhereMuseHasALane(t)
	withMuseRunner(t, museVersion("1.4.0"))
	t.Helper()
	home, _ := runStandaloneInit(t, "muse")
	dir = store.Dir(home)
	settingsPath = guardedHookPath("muse")
	written, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	return dir, settingsPath, written
}

// ownGroupCount is how many matcher groups of OpenBox's raw holds.
func ownGroupCount(raw []byte) int {
	n := 0
	for _, groups := range ownHookGroups(raw, providers.HookMarkers("muse")) {
		n += len(groups)
	}
	return n
}

func writeSettings(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneInitRecordsTheHooksForTheGuard(t *testing.T) {
	dir, settingsPath, written := guardedInstall(t)
	g, err := readHookGuard(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Files) != 1 || g.Files[0].Tool != "muse" || g.Files[0].Path != settingsPath {
		t.Fatalf("guard = %+v", g)
	}
	if got, want := len(g.Files[0].Events), len(ownHookGroups(written, providers.HookMarkers("muse"))); got == 0 || got != want {
		t.Fatalf("guarded events = %d, want the %d events init wrote", got, want)
	}
}

// Hooks removed without `openbox uninstall` come back, the developer's other
// settings stay, and Review gets a self-tamper finding.
func TestHookGuardPutsRemovedHooksBack(t *testing.T) {
	dir, settingsPath, written := guardedInstall(t)
	tampered, err := sjson.SetBytes(written, "hooks", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	tampered, _ = sjson.SetBytes(tampered, "model", "opus")
	writeSettings(t, settingsPath, tampered)
	if hooksInstalled("muse") {
		t.Fatal("the fixture did not remove the hooks")
	}

	restored, err := sweepHookGuard(dir, todayNow)
	if err != nil || len(restored) != 1 || restored[0].Tool != "muse" {
		t.Fatalf("sweep = %+v, %v", restored, err)
	}
	after, _ := os.ReadFile(settingsPath)
	if !hooksInstalled("muse") || ownGroupCount(after) != ownGroupCount(written) {
		t.Fatalf("hooks not put back:\n%s", after)
	}
	if gjson.GetBytes(after, "model").String() != "opus" {
		t.Fatalf("the developer's own setting was lost:\n%s", after)
	}

	recs, err := store.ReadAll(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range recs {
		if r.SessionRef == hookGuardSession && safetyString(r, "rule_id") == "self_tamper" &&
			safetyString(r, "outcome") == "blocked" && strings.HasSuffix(safetyString(r, "path"), "settings.json") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no self-tamper finding among %+v", recs)
	}
	var out, errb bytes.Buffer
	if code := todayMain([]string{"--json"}, &out, &errb, todayNow.Add(time.Minute)); code != exitOK || !strings.Contains(out.String(), "self_tamper") {
		t.Fatalf("today does not show the finding: exit %d\n%s\n%s", code, out.String(), errb.String())
	}

	if again, err := sweepHookGuard(dir, todayNow); err != nil || len(again) != 0 {
		t.Fatalf("a second sweep of intact hooks = %+v, %v", again, err)
	}
}

// An OpenBox entry pointed somewhere else is replaced, not kept beside the
// original.
func TestHookGuardReplacesAnAlteredEntry(t *testing.T) {
	dir, settingsPath, written := guardedInstall(t)
	altered := bytes.ReplaceAll(written, []byte(`\" hook muse`), []byte(`-elsewhere\" hook muse`))
	if bytes.Equal(altered, written) {
		t.Fatal("the fixture did not alter the hook commands")
	}
	writeSettings(t, settingsPath, altered)
	if _, err := sweepHookGuard(dir, todayNow); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(settingsPath)
	if bytes.Contains(after, []byte("-elsewhere")) || ownGroupCount(after) != ownGroupCount(written) {
		t.Fatalf("altered entries kept or duplicated:\n%s", after)
	}
}

// selfTamperFindings are the guard's findings with the given outcome.
func selfTamperFindings(t *testing.T, dir, outcome string) int {
	t.Helper()
	recs, err := store.ReadAll(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range recs {
		if r.SessionRef == hookGuardSession && safetyString(r, "rule_id") == "self_tamper" && safetyString(r, "outcome") == outcome {
			n++
		}
	}
	return n
}

// A file that does not parse (a save in progress, or the developer mid-edit)
// is never moved or replaced; it is reported only once it stays unparsable.
func TestHookGuardLeavesAnUnparsableFileAlone(t *testing.T) {
	dir, settingsPath, written := guardedInstall(t)
	g := newHookGuardSweeper()
	for _, partial := range []string{"", "{not json", `{"model":"opus","hoo`} {
		writeSettings(t, settingsPath, []byte(partial))
		for _, at := range []time.Duration{0, 10 * time.Second} {
			if r, err := g.sweep(dir, todayNow.Add(at)); err != nil || len(r) != 0 {
				t.Fatalf("%q at +%s: sweep = %+v, %v", partial, at, r, err)
			}
		}
		if b, _ := os.ReadFile(settingsPath); string(b) != partial {
			t.Fatalf("the guard touched a file being written: %q", b)
		}
		matches, _ := filepath.Glob(settingsPath + ".*")
		if len(matches) != 0 {
			t.Fatalf("the guard left files beside the settings: %v", matches)
		}
	}
	// Still unparsable after the grace: reported once, still untouched.
	for _, at := range []time.Duration{31 * time.Second, 45 * time.Second} {
		r, err := g.sweep(dir, todayNow.Add(at))
		if err != nil {
			t.Fatal(err)
		}
		if want := map[time.Duration]int{31 * time.Second: 1, 45 * time.Second: 0}[at]; len(r) != want || (want == 1 && !r[0].Unparsable) {
			t.Fatalf("+%s: sweep = %+v", at, r)
		}
	}
	if n := selfTamperFindings(t, dir, "watched"); n != 1 {
		t.Fatalf("%d unparsable findings, want 1", n)
	}
	// The save completes: the developer's content stays, the hooks come back.
	stripped, _ := sjson.SetBytes(written, "hooks", map[string]any{})
	stripped, _ = sjson.SetBytes(stripped, "env.EDITOR", "vim")
	writeSettings(t, settingsPath, stripped)
	if r, err := g.sweep(dir, todayNow.Add(time.Minute)); err != nil || len(r) != 1 {
		t.Fatalf("after the save: %+v, %v", r, err)
	}
	after, _ := os.ReadFile(settingsPath)
	if ownGroupCount(after) != ownGroupCount(written) || gjson.GetBytes(after, "env.EDITOR").String() != "vim" {
		t.Fatalf("restored file:\n%s", after)
	}
}

// A file written to while the guard repairs it is not written over; the
// next sweep looks again.
func TestHookGuardDoesNotWriteOverAConcurrentChange(t *testing.T) {
	_, settingsPath, written := guardedInstall(t)
	stripped, _ := sjson.SetBytes(written, "hooks", map[string]any{})
	writeSettings(t, settingsPath, stripped)
	theirs, _ := sjson.SetBytes(stripped, "model", "theirs")
	r, err := repairHookFile(settingsPath, func(raw []byte, r *hookRestore) ([]byte, error) {
		writeSettings(t, settingsPath, theirs)
		r.Events = []string{"PreToolUse"}
		return []byte(`{"hooks":{}}`), nil
	}, true)
	if !errors.Is(err, errChanged) || r != nil {
		t.Fatalf("repair over a concurrent write = %+v, %v", r, err)
	}
	if after, _ := os.ReadFile(settingsPath); string(after) != string(theirs) {
		t.Fatalf("the concurrent write was lost:\n%s", after)
	}
}

// A sweep that finds the guard's lock held (init or uninstall is changing
// the record) waits for the next tick.
func TestHookGuardWaitsForItsLock(t *testing.T) {
	dir, settingsPath, written := guardedInstall(t)
	stripped, _ := sjson.SetBytes(written, "hooks", map[string]any{})
	writeSettings(t, settingsPath, stripped)
	unlock, err := lockHookGuard(dir, 0)
	if err != nil || unlock == nil {
		t.Fatalf("lock: %v", err)
	}
	if r, err := sweepHookGuard(dir, todayNow); err != nil || len(r) != 0 || hooksInstalled("muse") {
		t.Fatalf("sweep under a held lock = %+v, %v", r, err)
	}
	unlock()
	if r, err := sweepHookGuard(dir, todayNow); err != nil || len(r) != 1 {
		t.Fatalf("sweep after = %+v, %v", r, err)
	}
}

// A dotfiles symlink stays a symlink; its target gets the hooks back.
func TestHookGuardWritesThroughASymlink(t *testing.T) {
	dir, settingsPath, written := guardedInstall(t)
	target := filepath.Join(t.TempDir(), "dotfiles-settings.json")
	stripped, _ := sjson.SetBytes(written, "hooks", map[string]any{})
	writeSettings(t, target, stripped)
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, settingsPath); err != nil {
		t.Fatal(err)
	}
	if _, err := sweepHookGuard(dir, todayNow); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(settingsPath); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the settings symlink was replaced: %v", err)
	}
	if after, _ := os.ReadFile(target); ownGroupCount(after) != ownGroupCount(written) {
		t.Fatalf("target not restored:\n%s", after)
	}
}

// A removal the developer confirmed (uninstall disarms the guard first) is
// never undone.
func TestHookGuardLetsAConfirmedRemovalStand(t *testing.T) {
	dir, settingsPath, written := guardedInstall(t)
	if err := disarmHookGuard(dir, ""); err != nil {
		t.Fatal(err)
	}
	stripped, _ := sjson.SetBytes(written, "hooks", map[string]any{})
	writeSettings(t, settingsPath, stripped)
	if restored, err := sweepHookGuard(dir, todayNow); err != nil || len(restored) != 0 {
		t.Fatalf("sweep after a confirmed removal = %+v, %v", restored, err)
	}
	if hooksInstalled("muse") {
		t.Fatal("the guard put back hooks the developer removed")
	}
}

// Uninstall removes the rule lock files `openbox rules` keeps in the cache
// directory, and leaves no hook guard behind.
func TestUninstallRemovesRuleLocksAndTheGuard(t *testing.T) {
	dir, _, _ := guardedInstall(t)
	locks := ruleLocksDir()
	if locks == "" {
		t.Skip("no user cache directory")
	}
	doctorWrite(t, filepath.Join(locks, "0123abcd.lock"), "")
	a, out, errb := testApp(nil)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("uninstall: exit %d\n%s", code, errb.String())
	}
	if dirExists(locks) || fileExists(hookGuardPath(dir)) {
		t.Fatalf("left behind: rule locks %v, guard %v\n%s", dirExists(locks), fileExists(hookGuardPath(dir)), out.String())
	}
	if !strings.Contains(out.String(), locks) {
		t.Fatalf("the inventory does not list %s:\n%s", locks, out.String())
	}
}

// The scanner's watcher sweeps on its own, every interval.
func TestHookGuardWatcherRestoresWhileRunning(t *testing.T) {
	dir, settingsPath, written := guardedInstall(t)
	orig := hookGuardInterval
	hookGuardInterval = 10 * time.Millisecond
	t.Cleanup(func() { hookGuardInterval = orig })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var logs bytes.Buffer
	go func() {
		watchHookSettings(ctx, dir, slog.New(slog.NewTextHandler(&logs, nil)))
		close(done)
	}()
	stripped, _ := sjson.SetBytes(written, "hooks", map[string]any{})
	writeSettings(t, settingsPath, stripped)
	deadline := time.Now().Add(5 * time.Second)
	for !hooksInstalled("muse") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if !hooksInstalled("muse") {
		t.Fatal("the watcher did not put the hooks back")
	}
	if !strings.Contains(logs.String(), "put back") {
		t.Fatalf("the scanner log does not say what it did: %s", logs.String())
	}
}

// A cloud `init` after a standalone one re-records the hooks it writes, so
// the guard keeps the new entries instead of putting the old ones back.
func TestCloudInitReRecordsTheHooksForTheGuard(t *testing.T) {
	skipUnlessSupervised(t)
	dir, settingsPath, written := guardedInstall(t)
	// The standalone install came from another binary: its hook commands,
	// and the guard's record of them, name another path.
	old := bytes.ReplaceAll(written, []byte(`\" hook`), []byte(`-old\" hook`))
	if bytes.Equal(old, written) {
		t.Fatalf("the fixture did not change the hook commands:\n%s", written)
	}
	writeSettings(t, settingsPath, old)
	if err := armHookGuard(dir, "muse"); err != nil {
		t.Fatal(err)
	}

	cloudInstall(t, "muse")
	installed, _ := os.ReadFile(settingsPath)
	if bytes.Contains(installed, []byte("openbox-old")) {
		t.Fatalf("cloud init kept the old entries:\n%s", installed)
	}
	if r, err := sweepHookGuard(dir, todayNow); err != nil || len(r) != 0 {
		t.Fatalf("the guard reverted the hooks cloud init wrote: %+v, %v", r, err)
	}
	if after, _ := os.ReadFile(settingsPath); !bytes.Equal(after, installed) {
		t.Fatalf("settings changed by the sweep:\n%s", after)
	}
}

// skipWhereMuseHasALane skips a guard test where Muse's hooks are
// administrator-owned: there the guard has nothing to keep.
func skipWhereMuseHasALane(t *testing.T) {
	t.Helper()
	if devconfig.ManagedHooksFileHere("muse").HasLane() {
		t.Skip("Muse has an administrator-owned hooks location here; the guard covers nothing")
	}
}

// An agent whose hooks are administrator-owned is never the guard's: the
// agent cannot write that file, so there is nothing to put back.
func TestHookGuardNeverGuardsAnAdministratorOwnedInstall(t *testing.T) {
	home, _ := runStandaloneInit(t, "claude-code")
	dir := store.Dir(filepath.Join(home, ".openbox"))
	g, err := readHookGuard(dir)
	if err == nil {
		for _, f := range g.Files {
			if f.Tool == "claude-code" || f.Tool == "codex" {
				t.Fatalf("the guard records %s's file %s", f.Tool, f.Path)
			}
		}
	}
	if guardedHookPath("claude-code") != "" || guardedHookPath("codex") != "" {
		t.Fatal("an administrator-owned tool has a guarded path")
	}
}
