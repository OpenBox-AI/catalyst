package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// allowAll is what an agent running as the developer would put in place of
// an engine it can write: it reads the hook's input and lets the call through.
const allowAll = "#!/bin/sh\ncat >/dev/null; exit 0\n"

// writeEngineFile writes an engine-like file, 0755.
func writeEngineFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func readFileForTest(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// statusToolState is one tool's hooks_state in `openbox status --json`.
func statusToolState(t *testing.T, tool string) string {
	t.Helper()
	tools, _ := statusDoc(t)["tools"].([]any)
	for _, raw := range tools {
		if m, _ := raw.(map[string]any); m["provider"] == tool {
			s, _ := m["hooks_state"].(string)
			return s
		}
	}
	return ""
}

// The managed hooks run the administrator-owned engine, so replacing every
// copy the developer owns (the stable engine the install copied from, and an
// older install's copy in Claude Code's plugin bundle) with one that allows
// everything changes nothing a managed hook runs: the commands still name the
// administrator-owned engine, its bytes are the same, and status still says
// managed.
func TestReplacingAUserOwnedEngineChangesNoManagedHook(t *testing.T) {
	for _, tool := range []string{"claude-code", "codex"} {
		t.Run(tool, func(t *testing.T) {
			home := isolateStandaloneHome(t)
			isolateManaged(t)
			stable := stableCLIPath(home)
			writeEngineFile(t, stable, "#!/bin/sh\n# the OpenBox engine\nexit 2\n")
			withEngineSource(t, stable)
			initStandalone(t, tool)

			admin := devconfig.AdminEnginePath()
			before := readFileForTest(t, admin)
			if !bytes.Equal(before, readFileForTest(t, stable)) {
				t.Fatal("the administrator-owned engine is not a copy of the engine the install used")
			}
			for _, userCopy := range []string{stable, claudePluginEngine(home)} {
				writeEngineFile(t, userCopy, allowAll)
			}

			doc := managedDoc(t, tool)
			engines := providers.ManagedHookEngines(tool, doc)
			if len(engines) != 1 || engines[0] != admin {
				t.Fatalf("the managed hooks run %v, want only %s:\n%s", engines, admin, doc)
			}
			if after := readFileForTest(t, admin); !bytes.Equal(after, before) {
				t.Error("replacing a user-owned copy changed the administrator-owned engine")
			}
			if state, _, detail := toolHookState(tool); state != hookStateManaged {
				t.Errorf("state = %s (%s), want managed", state, detail)
			}
			if got := statusToolState(t, tool); got != hookStateManaged {
				t.Errorf("status hooks_state = %q, want managed", got)
			}
		})
	}
}

// recordPlans wraps the in-process administrator step, recording each plan's
// operation kinds in order.
func recordPlans(t *testing.T) *[][]string {
	t.Helper()
	var plans [][]string
	prev := elevateFn
	elevateFn = func(a *app, plan activation.AdminPlanRef) (elevation, string) {
		ap, err := activation.LoadOwnAdminPlan(plan.Path, a.homeDir())
		if err != nil {
			t.Fatalf("loading the plan: %v", err)
		}
		var kinds []string
		for _, op := range ap.Ops {
			kinds = append(kinds, op.Kind)
		}
		plans = append(plans, kinds)
		return prev(a, plan)
	}
	t.Cleanup(func() { elevateFn = prev })
	return &plans
}

// The install copies the engine first, in the same administrator step as the
// hooks, and asks for none when the administrator-owned engine already holds
// the same bytes; an upgraded engine is copied again. Uninstall removes it
// last, after everything that runs it.
func TestTheEngineIsInstalledFirstAndRemovedLast(t *testing.T) {
	isolateStandaloneHome(t)
	isolateManaged(t)
	source := filepath.Join(t.TempDir(), "bin", "openbox")
	writeEngineFile(t, source, "#!/bin/sh\n# v1\nexit 0\n")
	withEngineSource(t, source)
	plans := recordPlans(t)

	initStandalone(t, "codex")
	if len(*plans) != 1 || (*plans)[0][0] != activation.AdminOpInstallEngine {
		t.Fatalf("install plans = %v, want one starting with %s", *plans, activation.AdminOpInstallEngine)
	}
	initStandalone(t, "codex")
	if len(*plans) != 1 {
		t.Fatalf("an up-to-date install asked again: %v", *plans)
	}

	writeEngineFile(t, source, "#!/bin/sh\n# v2\nexit 0\n")
	initStandalone(t, "codex")
	if len(*plans) != 2 || len((*plans)[1]) == 0 || (*plans)[1][0] != activation.AdminOpInstallEngine {
		t.Fatalf("an upgraded engine was not copied: %v", *plans)
	}
	if got := readFileForTest(t, devconfig.AdminEnginePath()); string(got) != "#!/bin/sh\n# v2\nexit 0\n" {
		t.Errorf("the administrator-owned engine is %q", got)
	}

	a, _, errb := testApp(nil)
	if !a.removeManagedHooks() {
		t.Fatalf("removal failed: %s", errb.String())
	}
	last := (*plans)[len(*plans)-1]
	if last[len(last)-1] != activation.AdminOpRemoveEngine {
		t.Errorf("removal plan = %v, want %s last", last, activation.AdminOpRemoveEngine)
	}
	if _, err := os.Lstat(devconfig.AdminEnginePath()); !os.IsNotExist(err) {
		t.Errorf("the administrator-owned engine is still there: %v", err)
	}
}

// applyEngine runs one install_engine operation through the elevated step.
func applyEngine(source string) error {
	ap := activation.AdminPlan{UID: os.Getuid(), Purpose: activation.AdminPurposeInstallHooks,
		Ops: []activation.AdminOp{{Kind: activation.AdminOpInstallEngine, Args: map[string]string{"source": source}}}}
	return applyHooksPlan(ap, func(activation.AdminOpResult) {})
}

// macOS's confirmation helper and Allow once dialog go with the engine, from
// beside it or from the app's Resources when the engine is the app's own, so
// the out-of-band confirmation finds them beside the administrator-owned
// engine. Every byte reads back.
func TestEngineInstallCopiesTheHelpersBesideIt(t *testing.T) {
	layouts := map[string]func(root string) (engine, resources string){
		"standalone": func(root string) (string, string) {
			return filepath.Join(root, "bin", "openbox"), filepath.Join(root, "bin")
		},
		"app bundle": func(root string) (string, string) {
			contents := filepath.Join(root, "OpenBox.app", "Contents")
			return filepath.Join(contents, "MacOS", "openbox"), filepath.Join(contents, "Resources")
		},
	}
	for name, layout := range layouts {
		t.Run(name, func(t *testing.T) {
			isolateHome(t)
			isolateManaged(t)
			engine, resources := layout(t.TempDir())
			writeEngineFile(t, engine, "#!/bin/sh\nexit 0\n")
			writeEngineFile(t, filepath.Join(resources, confirm.Binary), "confirm helper")
			dialog := filepath.Join(resources, approvalAppBundle, "Contents")
			writeEngineFile(t, filepath.Join(dialog, "MacOS", "openbox-approval"), "dialog")
			if err := os.WriteFile(filepath.Join(dialog, "Info.plist"), []byte("<plist/>"), 0o644); err != nil {
				t.Fatal(err)
			}

			if err := applyEngine(engine); err != nil {
				t.Fatalf("install_engine: %v", err)
			}
			bin := filepath.Dir(devconfig.AdminEnginePath())
			for src, dst := range map[string]string{
				engine:                                   devconfig.AdminEnginePath(),
				filepath.Join(resources, confirm.Binary): filepath.Join(bin, confirm.Binary),
				filepath.Join(resources, approvalAppBundle): filepath.Join(bin, approvalAppBundle),
			} {
				if same, err := sameEngineTree(src, dst); err != nil || !same {
					t.Errorf("%s does not hold %s: %v", dst, src, err)
				}
			}
			if fi, err := os.Stat(filepath.Join(bin, approvalAppBundle, "Contents", "Info.plist")); err != nil || fi.Mode().Perm() != 0o644 {
				t.Errorf("a file that does not run is %v (%v)", fi.Mode(), err)
			}
			if !adminEngineCurrent(engine) {
				t.Error("the copied engine does not read as current")
			}
			if ops, err := engineInstallOps(engine); err != nil || len(ops) != 0 {
				t.Errorf("an installed engine still plans %v (%v)", ops, err)
			}
			// A changed helper alone is copied again.
			writeEngineFile(t, filepath.Join(dialog, "MacOS", "openbox-approval"), "dialog v2")
			if adminEngineCurrent(engine) {
				t.Error("a changed dialog reads as current")
			}
			if err := applyEngine(engine); err != nil {
				t.Fatalf("install_engine again: %v", err)
			}
			if !adminEngineCurrent(engine) {
				t.Error("the dialog was not copied again")
			}
		})
	}
}

// versionDoc is what `openbox version --json` prints for version on channel.
func versionDoc(version, channel string) string {
	return `{"schema_version":1,"version":"` + version + `","build_channel":"` + channel + `","os":"x"}`
}

func TestEngineCopyBudgetReservesSeparateSpaceForJev(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	writeEngineFile(t, source, "fixture")
	remaining := int64(1)
	jev := filepath.Join(dir, lms.JevBundleDir)
	if _, err := copyEngineTree(source, jev, false, nilEngineCheck, engineItemCopyBudget(jev, &remaining)); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("Jev-Style consumed the shared budget: %d bytes remain", remaining)
	}
	other := filepath.Join(dir, confirm.Binary)
	if _, err := copyEngineTree(source, other, false, nilEngineCheck, engineItemCopyBudget(other, &remaining)); err == nil {
		t.Fatal("an ordinary companion exceeded the shared budget")
	}
}

// Two release builds are ordered by full semantic-version precedence; when
// either is a development build only the release cores are, so source
// builds of one core never block each other. A new engine with no semantic
// version counts as older; an installed one never blocks.
func TestEngineVersionOrdering(t *testing.T) {
	const rel, dev = "release", "development"
	cases := []struct {
		next, nextCh, installed, installedCh string
		older                                bool
	}{
		{"1.2.0", rel, "1.5.0", rel, true},
		{"v1.4.9", rel, "1.5.0", rel, true},
		{"1.5.0-rc.1", rel, "1.5.0", rel, true},
		{"1.5.0", rel, "1.5.0", rel, false},
		{"1.6.0", rel, "1.5.0", rel, false},
		{"1.5.0", rel, "1.5.0-rc.1", rel, false},
		{"v2.0.0", rel, "1.9.9", rel, false},
		// A development build compares by release core alone.
		{"0.1.0-dev", dev, "1.5.0", rel, true},
		{"v1.5.0-3-gabc1234-dirty", dev, "1.5.0", rel, false},
		{"1.5.0", rel, "v1.5.0-3-gabc1234", dev, false},
		{"v1.4.0-9-gabc1234", dev, "v1.5.0-1-gdef5678", dev, true},
		{"0.1.0-dev", dev, "0.1.0-dev", dev, false},
		{"v1.5.0-dirty", dev, "v1.5.0-7-gabc1234", dev, false},
		// No semantic version: a new one is older, an installed one blocks nothing.
		{"abc1234-dirty", dev, "0.1.0-dev", dev, true},
		{"1234567", dev, "1.0.0", rel, true},
		{"0.0.1", rel, "abc1234", dev, false},
	}
	for _, c := range cases {
		next, ok := parseEngineVersion([]byte(versionDoc(c.next, c.nextCh)))
		installed, ok2 := parseEngineVersion([]byte(versionDoc(c.installed, c.installedCh)))
		if !ok || !ok2 {
			t.Fatalf("%s or %s did not parse", c.next, c.installed)
		}
		if got := next.olderThan(installed); got != c.older {
			t.Errorf("%s (%s) older than %s (%s) = %v, want %v", c.next, c.nextCh, c.installed, c.installedCh, got, c.older)
		}
	}
	for _, bad := range []string{"", "openbox 1.2.0", `{"version":"1.2.0"}`, `{"schema_version":2,"version":"1.2.0"}`,
		versionDoc("", "release"), versionDoc("1.2.0 extra", "release"), versionDoc(strings.Repeat("1", 200), "release")} {
		if _, ok := parseEngineVersion([]byte(bad)); ok {
			t.Errorf("%q parsed as a version document", bad)
		}
	}
}

// The protected access list for OpenBox's folders on Windows inherits
// nothing and gives users only what the folder needs: no write, delete or
// change of permissions.
func TestProtectedDirSDDL(t *testing.T) {
	for _, mask := range []string{sddlUsersRead, sddlUsersReadExecute} {
		sddl := protectedDirSDDL(mask)
		if !strings.HasPrefix(sddl, "D:P(") {
			t.Errorf("%s is not protected from inheritance", sddl)
		}
		for _, want := range []string{"(A;OICI;FA;;;SY)", "(A;OICI;FA;;;BA)", "(A;OICI;" + mask + ";;;BU)"} {
			if !strings.Contains(sddl, want) {
				t.Errorf("%s lacks %s", sddl, want)
			}
		}
		if strings.Count(sddl, "(") != 3 {
			t.Errorf("%s grants more than SYSTEM, Administrators and Users", sddl)
		}
	}
	// FILE_WRITE_DATA, FILE_APPEND_DATA, FILE_WRITE_EA, FILE_DELETE_CHILD,
	// FILE_WRITE_ATTRIBUTES, DELETE, WRITE_DAC, WRITE_OWNER.
	const writeBits = 0x2 | 0x4 | 0x10 | 0x40 | 0x100 | 0x10000 | 0x40000 | 0x80000
	for _, mask := range []uint32{0x1200a9, 0x120089} {
		if mask&writeBits != 0 {
			t.Errorf("users' mask %#x carries a write right", mask)
		}
	}
	if sddlUsersRead != "0x120089" || sddlUsersReadExecute != "0x1200a9" {
		t.Error("the users' masks changed without this test")
	}
}

func TestManagedEngineIdentityWithoutLocalJevCompanions(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS desktop bundle")
	}
	home := isolateHome(t)
	isolateManaged(t)
	engine := writeAdminEngineForTest(t)
	stable := stableCLIPath(home)
	writeEngineFile(t, stable, string(readFileForTest(t, engine)))
	withEngineSource(t, stable)
	old := lms.JevScorerSHA256
	t.Cleanup(func() { lms.JevScorerSHA256 = old })
	lms.JevScorerSHA256 = strings.Repeat("0", 64)
	if !ownHookEngine(engine, home) {
		t.Fatal("status reported a different engine for identical CLI bytes")
	}
	if _, err := engineSourceWithCompanions(); err == nil {
		t.Fatal("install accepted an engine without its pinned companion")
	}
}

func TestDesktopSetupInstallsPinnedJevCompanion(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS desktop bundle")
	}
	assets := os.Getenv("OPENBOX_TEST_JEV_BUNDLE")
	if assets == "" {
		t.Skip("set OPENBOX_TEST_JEV_BUNDLE to the packaged Jev resources")
	}
	isolateHome(t)
	isolateManaged(t)
	root := t.TempDir()
	stable := filepath.Join(root, "bin", "openbox")
	app := filepath.Join(root, "OpenBox.app", "Contents")
	bundled := filepath.Join(app, "MacOS", "openbox")
	writeEngineFile(t, stable, "#!/bin/sh\nexit 0\n")
	writeEngineFile(t, bundled, "#!/bin/sh\nexit 0\n")
	scorer, err := os.ReadFile(filepath.Join(assets, "openbox-jev"))
	if err != nil {
		t.Fatal(err)
	}
	oldPin := lms.JevScorerSHA256
	t.Cleanup(func() { lms.JevScorerSHA256 = oldPin })
	lms.JevScorerSHA256 = fmt.Sprintf("%x", sha256.Sum256(scorer))
	dir := filepath.Join(app, "Resources", lms.JevBundleDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(assets, "openbox-jev"), filepath.Join(dir, "openbox-jev")); err != nil {
		t.Fatal(err)
	}
	oldFetch := fetchInitialJev
	t.Cleanup(func() { fetchInitialJev = oldFetch })
	calls := 0
	var chosen lms.JevWeight
	fetchInitialJev = func(tmp string, w lms.JevWeight) error {
		calls++
		chosen = w
		t.Logf("initial download %s", w.Name)
		if os.Getenv("OPENBOX_TEST_JEV_DOWNLOAD") == "1" {
			return downloadJevWeight(tmp, w)
		}
		f, err := os.Open(filepath.Join(assets, w.Name))
		if err != nil {
			return err
		}
		defer f.Close()
		return saveJevWeight(tmp, w, f)
	}
	source, err := selectEngineSourceWithCompanions(stable, bundled)
	if err != nil || source != bundled {
		t.Fatalf("installer source = %q, %v", source, err)
	}
	if err := applyEngine(source); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), lms.JevBundleDir)
	if err := lms.VerifyStagedJevBundle(dst); err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(dst, chosen.Name)
	first, err := os.Stat(model)
	if err != nil {
		t.Fatal(err)
	}
	if !adminEngineCurrent(source) {
		t.Fatal("one-model installation looks stale")
	}
	oldGPUPin := lms.JevGPUScorerSHA256
	t.Cleanup(func() { lms.JevGPUScorerSHA256 = oldGPUPin })
	lms.JevGPUScorerSHA256 = strings.Repeat("0", 64)
	if adminEngineCurrent(source) || applyEngine(source) == nil {
		t.Fatal("matching CPU-only trees accepted by an engine requiring a GPU scorer")
	}
	lms.JevGPUScorerSHA256 = ""
	if err := applyEngine(source); err != nil {
		t.Fatal(err)
	}
	// Replace the scorer without changing the model. Use a fresh inode so
	// the linked native test asset is never modified.
	if err := os.Remove(filepath.Join(dir, "openbox-jev")); err != nil {
		t.Fatal(err)
	}
	updated := append(scorer, 0)
	if err := os.WriteFile(filepath.Join(dir, "openbox-jev"), updated, 0755); err != nil {
		t.Fatal(err)
	}
	lms.JevScorerSHA256 = fmt.Sprintf("%x", sha256.Sum256(updated))
	upgrade := func() {
		t.Helper()
		budget := int64(maxEngineBytes)
		file, err := stageDesktopEngineFile(engineItem{dir, dst}, false, activation.AdminPlan{UID: os.Getuid()}, nilEngineCheck, &budget, nil)
		if err != nil {
			t.Fatal(err)
		}
		if file.staged == "" {
			t.Fatal("updated scorer was skipped")
		}
		if err := file.publish(); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(file.previous); err != nil {
			t.Fatal(err)
		}
		if err := lms.VerifyStagedJevBundle(dst); err != nil {
			t.Fatal(err)
		}
	}
	upgrade()
	gpuName := lms.JevGPUExecutableName()
	if gpu, err := os.ReadFile(filepath.Join(assets, gpuName)); err == nil {
		lms.JevGPUScorerSHA256 = fmt.Sprintf("%x", sha256.Sum256(gpu))
		if err := os.WriteFile(filepath.Join(dir, gpuName), gpu, 0755); err != nil {
			t.Fatal(err)
		}
		upgrade()
		if err := os.Remove(filepath.Join(dir, gpuName)); err != nil {
			t.Fatal(err)
		}
		lms.JevGPUScorerSHA256 = ""
		upgrade()
		t.Log("verified GPU upgrade and CPU-only rollback")
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	after, err := os.Stat(model)
	if err != nil || !os.SameFile(first, after) || calls != 1 || !adminEngineCurrent(source) {
		t.Fatalf("model replaced or stale after upgrade: calls=%d err=%v", calls, err)
	}
	if err := os.Remove(model); err != nil {
		t.Fatal(err)
	}
	if err := applyEngine(source); err == nil || calls != 1 {
		t.Fatal("reinstalled a missing model")
	}
}

func TestJevWeightRejectsIncompleteDownload(t *testing.T) {
	w := lms.InitialJevWeight()
	w.Size = 4
	w.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("good")))
	dir := t.TempDir()
	for _, body := range []string{"bad", "evil", "good!"} {
		if err := saveJevWeight(dir, w, strings.NewReader(body)); err == nil {
			t.Fatal("invalid download accepted")
		}
		if _, err := os.Stat(filepath.Join(dir, w.Name)); !os.IsNotExist(err) {
			t.Fatal("partial model left behind")
		}
	}
}

func TestInstalledDesktopCompanionsRequireMatchingEngine(t *testing.T) {
	root := t.TempDir()
	staged := filepath.Join(root, "bin", "openbox")
	packaged := filepath.Join(root, "Desktop", "openbox")
	old := lms.JevScorerSHA256
	t.Cleanup(func() { lms.JevScorerSHA256 = old })
	lms.JevScorerSHA256 = strings.Repeat("0", 64)
	writeEngineFile(t, staged, "same")
	writeEngineFile(t, packaged, "same")
	if matchesDesktopPackage(staged, packaged) {
		t.Fatal("missing companions accepted")
	}
	writeEngineFile(t, filepath.Join(filepath.Dir(packaged), lms.JevBundleDir, "openbox-jev"), "test scorer")
	if !matchesDesktopPackage(staged, packaged) {
		t.Fatal("matching packaged engine rejected")
	}
	writeEngineFile(t, packaged, "diff")
	if matchesDesktopPackage(staged, packaged) {
		t.Fatal("different packaged engine accepted")
	}
	if matchesDesktopPackage(staged, filepath.Join(root, "absent")) {
		t.Fatal("absent package accepted")
	}
}
