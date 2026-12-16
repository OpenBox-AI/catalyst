package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// uninstallStandaloneMachine is a standalone install with every local store
// populated, a user rule file and a scanner unit. It returns the OpenBox
// home, the user's home and the scanner unit path.
func uninstallStandaloneMachine(t *testing.T) (home, userHome, unit string) {
	t.Helper()
	home, _ = runStandaloneInit(t, "claude-code")
	userHome = os.Getenv("HOME")
	safety := store.Dir(home)
	for path, body := range map[string]string{
		filepath.Join(safety, "allow.json"):                          `{}`,
		filepath.Join(safety, "pending", "s1.json"):                  `{}`,
		filepath.Join(store.FindingsDir(safety), "2026-11-09.jsonl"): "{}\n",
		filepath.Join(safety, "feedback.jsonl"):                      "{}\n",
		filepath.Join(home, "standalone", "acks.json"):               `{}`,
		filepath.Join(home, localcore.UserRuleFile):                  "version: 1\nrules: []\n",
	} {
		doctorWrite(t, path, body)
	}
	if _, err := store.EnsureDevice(safety); err != nil {
		t.Fatal(err)
	}
	unit = laneservice.Scanner("", "", false).UnitPath(runtime.GOOS, userHome)
	if unit == "" {
		t.Skipf("no scanner unit is packaged for %s", runtime.GOOS)
	}
	doctorWrite(t, unit, "unit")
	return home, userHome, unit
}

func uninstallStandaloneRun(t *testing.T, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: os.Getenv}
	if code := uninstallAtTerminal(a, args...); code != exitOK {
		t.Fatalf("uninstall exit = %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	return out.String()
}

// uninstallRemaining lists every file left under dir, relative to it.
func uninstallRemaining(t *testing.T, dir string) []string {
	t.Helper()
	var left []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			left = append(left, rel)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return left
}

func TestUninstallStandaloneLeavesNothing(t *testing.T) {
	home, _, unit := uninstallStandaloneMachine(t)
	out := uninstallStandaloneRun(t)
	if _, err := os.Lstat(home); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the OpenBox home survived uninstall (stat err %v); left: %v", err, uninstallRemaining(t, home))
	}
	if fileExists(unit) {
		t.Errorf("the scanner unit %s survived uninstall", unit)
	}
	rules := filepath.Join(home, localcore.UserRuleFile)
	for _, want := range []string{
		"rules        " + rules + " (your personal rule file)",
		filepath.Join(home, "safety"),
		filepath.Join(home, "standalone"),
	} {
		if !strings.Contains(out, want) {
			t.Errorf("uninstall output does not mention %q:\n%s", want, out)
		}
	}
}

// --purge-rules is accepted so old scripts keep working; the rule file goes
// either way.
func TestUninstallStandalonePurgeRulesLeavesNothing(t *testing.T) {
	home, _, _ := uninstallStandaloneMachine(t)
	uninstallStandaloneRun(t, "--purge-rules")
	if got := uninstallRemaining(t, home); len(got) != 0 {
		t.Errorf("left under the OpenBox home after --purge-rules: %v", got)
	}
}

func TestUninstallStandalonePurgeHomeRemovesTheWholeOpenBoxHome(t *testing.T) {
	home, _, _ := uninstallStandaloneMachine(t)
	unknown := filepath.Join(home, "future-version", "unrecognized.bin")
	doctorWrite(t, unknown, "unknown to this binary")

	uninstallStandaloneRun(t, "--purge-home")

	if _, err := os.Lstat(home); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("OpenBox home survived --purge-home (stat err %v); remaining files: %v",
			err, uninstallRemaining(t, home))
	}

	statusSeams(t)
	for _, args := range [][]string{
		{"status", "--json"},
		{"session", "list", "--all", "--json"},
	} {
		a, _, errb := testApp(nil)
		if code := a.run(args); code != exitOK {
			t.Fatalf("post-purge %v: exit = %d; stderr=%s", args, code, errb.String())
		}
		if _, err := os.Lstat(home); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("post-purge %v recreated the OpenBox home: %v", args, err)
		}
	}
}

func TestUninstallPurgeHomeInventoriesUnknownOnlyHomeAndIsIdempotent(t *testing.T) {
	// Install only the supervisor fakes from this fixture, then point the
	// configured OpenBox home at a fresh directory. That keeps this genuinely
	// unknown-file-only: fakeSupervisor's CA belongs to the fixture's original
	// home, not this target.
	isolateHomeUnbound(t)
	root := t.TempDir()
	home := filepath.Join(root, "openbox-home")
	userHome := filepath.Join(root, "user-home")
	t.Setenv("HOME", userHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("OPENBOX_HOME", home)
	unknown := filepath.Join(home, "from-a-newer-version.dat")
	doctorWrite(t, unknown, "not in this binary's inventory")

	first := uninstallStandaloneRun(t, "--purge-home")
	if strings.Contains(first, "nothing to remove") {
		t.Fatalf("an unknown-file-only OpenBox home was reported clean:\n%s", first)
	}
	if !strings.Contains(first, home) {
		t.Errorf("the purge inventory did not name the configured OpenBox home %s:\n%s", home, first)
	}
	if _, err := os.Lstat(home); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unknown-file-only OpenBox home survived purge: %v", err)
	}

	// Absence is already the desired state. Repeating the explicit operation
	// must remain a successful no-op rather than turning a desktop retry into
	// an error.
	uninstallStandaloneRun(t, "--purge-home")
}

func TestUninstallScannerStopFailureKeepsItsUnitAndFails(t *testing.T) {
	skipUnlessSupervised(t)
	h := newLaneHarness(t)
	spec := scannerUnitSpec()
	unit := spec.UnitPath(runtime.GOOS, h.home)
	if unit == "" {
		t.Skipf("no scanner unit is packaged for %s", runtime.GOOS)
	}
	doctorWrite(t, unit, "scanner unit")
	run = func(string, ...string) error { return errors.New("supervisor refused to stop scanner") }

	a, out, _ := testApp(map[string]string{"HOME": h.home})
	st := &uninstallState{}
	a.removeStandalone(st, uninstallInventory{home: h.home, scannerUnit: unit})

	if !st.failed {
		t.Fatal("scanner removal reported success after its supervisor stop failed")
	}
	if !fileExists(unit) {
		t.Fatalf("scanner unit was deleted after the supervisor failed to stop it:\n%s", out.String())
	}
	if strings.Contains(out.String(), "removed       "+unit) {
		t.Fatalf("scanner stop failure was reported as a successful unit removal:\n%s", out.String())
	}
}

// A rule file alone still sits in the OpenBox home, which uninstall deletes
// as a whole; the inventory names it before anything goes.
func TestUninstallStandaloneRuleFileAloneGoesWithTheHome(t *testing.T) {
	home := isolateHomeUnbound(t)
	rules := filepath.Join(home, localcore.UserRuleFile)
	doctorWrite(t, rules, "version: 1\nrules: []\n")
	out := uninstallStandaloneRun(t)
	if strings.Contains(out, "nothing to remove") || !strings.Contains(out, rules) {
		t.Errorf("uninstall output:\n%s", out)
	}
	if _, err := os.Lstat(home); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the OpenBox home survived: %v", err)
	}
}

func TestUninstallPurgeHomeClearsConsentAndHistoryButPreservesRepositoryRules(t *testing.T) {
	home, _, _ := uninstallStandaloneMachine(t)
	root := seedDemoSession(t, "uninstall-history")
	rulePath := filepath.Join(root, ".openbox", "constraints.yaml")
	rules := "version: 1\nrules: []\n"
	doctorWrite(t, rulePath, rules)
	if err := writeRelayConsent(relayGranted); err != nil {
		t.Fatal(err)
	}
	if err := writeConsent(analyticsConsentFile, analyticsGranted); err != nil {
		t.Fatal(err)
	}
	if err := intervention.Append(home, intervention.Entry{ID: "before-uninstall", SessionID: "uninstall-history", Provider: "claude-code", Cause: "drift", Outcome: intervention.Notify, At: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	read := func(args ...string) map[string]any {
		t.Helper()
		a, out, errb := testApp(nil)
		if code := a.run(args); code != exitOK {
			t.Fatalf("%v: %d %s", args, code, errb.String())
		}
		var result map[string]any
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := read("session", "list", "--all", "--json")["sessions"].([]any); len(got) == 0 {
		t.Fatal("history fixture has no session")
	}
	if got := read("activity", "--since", "7d", "--json")["groups"].([]any); len(got) == 0 {
		t.Fatal("history fixture has no activity")
	}

	uninstallStandaloneRun(t, "--purge-home")
	if readRelayConsent(os.Getenv("HOME")) != relayNotAsked || readAnalyticsConsent() != analyticsNotAsked {
		t.Fatal("old consent survived purge")
	}
	for range 2 {
		if got := read("session", "list", "--all", "--json")["sessions"].([]any); len(got) != 0 {
			t.Fatalf("old sessions returned: %v", got)
		}
		if got := read("activity", "--since", "7d", "--json")["groups"].([]any); len(got) != 0 {
			t.Fatalf("old activity returned: %v", got)
		}
	}
	after, err := os.ReadFile(rulePath)
	if err != nil || string(after) != rules {
		t.Fatalf("repository rules changed: %v", err)
	}
}
