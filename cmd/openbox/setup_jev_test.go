package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestSetupDefersOneHooksPlanUntilAllAgentsArePrepared(t *testing.T) {
	home := isolateStandaloneHome(t)
	withMuseRunner(t, museVersion("1.4.0"))
	id := prepareCombinedSetup(t, home, []string{"claude-code", "codex", "muse"})
	remaining := setupRollbackDocument(t, id)["admin_cleanup_required"].([]any)
	if len(remaining) < 2 {
		t.Fatalf("rollback lost administrator changes: %v", remaining)
	}
}

// Capture before TestMain isolates subprocesses. Only the opt-in version probe may run.
var setupMuseRunner = providers.MuseRunner

func TestSetupWithVerifiedLocalMuse(t *testing.T) {
	bin := os.Getenv("OPENBOX_TEST_MUSE_BIN_DIR")
	if bin == "" || runtime.GOOS != "darwin" {
		t.Skip("set OPENBOX_TEST_MUSE_BIN_DIR to a signed Muse installation on macOS")
	}
	previous := providers.MuseRunner
	t.Cleanup(func() { providers.MuseRunner = previous })
	providers.MuseRunner = func(ctx context.Context, dir string, args ...string) (providers.MuseRunResult, error) {
		if len(args) != 1 || args[0] != "--version" {
			t.Fatalf("unexpected Muse command: %v", args)
		}
		return setupMuseRunner(ctx, dir, args...)
	}
	pinDesktopManifest(t)
	home := isolateStandaloneHome(t)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	discovered, err := devconfig.PreferredProviderRuntime("muse")
	if err != nil || discovered.Source != devconfig.RuntimeExternalVerified {
		t.Fatalf("Muse discovery: %+v, %v", discovered, err)
	}
	t.Logf("verified local Muse %s", discovered.Version)
	tools := []string{"codex", "muse", "claude-code"}
	id := prepareCombinedSetup(t, home, tools)
	if _, err := devconfig.BundledProviderRuntime("muse"); err == nil {
		t.Fatal("Muse was selected before setup verification")
	}
	portOccupied = func(string) (bool, string) { return true, "" }
	for _, op := range []string{"verify", "commit"} {
		a, out, errb := testApp(nil)
		if op == "verify" {
			input, _ := json.Marshal(map[string]any{"providers": tools})
			a.stdin = strings.NewReader(string(input))
		}
		if code := a.run([]string{"setup", op, "--transaction", id, "--json"}); code != exitOK {
			t.Fatalf("%s: %d %s %s", op, code, out, errb)
		}
	}
	if rt, err := devconfig.BundledProviderRuntime("muse"); err != nil || rt.Source != devconfig.RuntimeExternalVerified || rt.Path != discovered.Path {
		t.Fatalf("saved Muse: %+v, %v", rt, err)
	}
}

func prepareCombinedSetup(t *testing.T, home string, tools []string) string {
	t.Helper()
	engine := filepath.Join(os.Getenv("HOME"), ".local", "bin", "openbox")
	writeEngineFile(t, engine, "#!/bin/sh\nexit 0\n")
	withEngineSource(t, engine)
	withEngineSourceCheck(t, nil)
	withElevation(t, elevationNeedsApp)
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := setuptransaction.Path(home, id)
	if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error { s.Selected = tools; return nil }); err != nil {
		t.Fatal(err)
	}
	run := func(input string, wantOK bool) string {
		a, out, errb := testApp(nil)
		a.stdin = strings.NewReader(input)
		if code := a.run([]string{"setup", "run", "--transaction", id, "--json"}); (code == exitOK) != wantOK {
			t.Fatalf("%s: %d %s %s", input, code, out, errb)
		}
		return out.String()
	}
	const hooks = `{"args":["admin-hooks-plan"]}`
	run(hooks, false)
	for _, tool := range tools {
		out := run(fmt.Sprintf(`{"args":["init","--provider","%s","--standalone"]}`, tool), true)
		if strings.Contains(out, "needs_admin") {
			t.Fatalf("early plan: %s", out)
		}
	}
	out := run(hooks, true)
	if lastMachineEvent(t, out)["needs_admin"] != true {
		t.Fatal(out)
	}
	plans, _ := filepath.Glob(filepath.Join(activation.AdminDir(os.Getenv("HOME")), "plan-*.json"))
	if len(plans) != 1 {
		t.Fatalf("expected one combined plan, got %d: %s", len(plans), out)
	}
	ap, err := activation.LoadOwnAdminPlan(plans[0], os.Getenv("HOME"))
	if err != nil || ap.SetupID != id {
		t.Fatalf("attempt binding %q: %v", ap.SetupID, err)
	}
	state, err := setuptransaction.Read(dir)
	if err != nil || state.HooksConfirmed {
		t.Fatalf("unapproved plan cannot pass verification: %v", err)
	}
	for _, name := range []string{"claude-code", "codex"} {
		if !strings.Contains(out, name) {
			t.Fatalf("missing agent %s: %s", name, out)
		}
	}
	if err := applyHooksPlan(ap, func(activation.AdminOpResult) {}); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"args": []string{"admin-finalize", "--plan", ap.Path}})
	if err != nil {
		t.Fatal(err)
	}
	run(string(payload), true)
	state, err = setuptransaction.Read(dir)
	if err != nil || !state.HooksConfirmed {
		t.Fatalf("combined approval was not recorded: %v", err)
	}
	return id
}

func TestPreparedJevCopyChecksIdentityAndContent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses Unix owner identity")
	}
	ap := activation.AdminPlan{Home: t.TempDir(), UID: os.Getuid(), SetupID: strings.Repeat("a", 32)}
	path, err := setuptransaction.JevPath(ap.Home, ap.SetupID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	w := lms.JevWeight{Name: "model", Size: 4, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("good")))}
	dst := t.TempDir()
	for _, body := range []string{"bad", "evil", "good!"} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if copyPreparedJev(ap, dst, w) == nil || validPreparedJev(path, w) {
			t.Fatal("accepted invalid data")
		}
	}
	if err := os.WriteFile(path, []byte("good"), 0600); err != nil {
		t.Fatal(err)
	}
	if !validPreparedJev(path, w) {
		t.Fatal("verified retry not recognized")
	}
	if err := copyPreparedJev(ap, dst, w); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dst, w.Name), path); err != nil {
		t.Fatal(err)
	}
	if copyPreparedJev(ap, t.TempDir(), w) == nil {
		t.Fatal("accepted link")
	}
}

func TestSetupReusesVerifiedJevArtifactAndCleansUp(t *testing.T) {
	assets := os.Getenv("OPENBOX_TEST_JEV_BUNDLE")
	if assets == "" || runtime.GOOS != "darwin" {
		t.Skip("requires packaged model assets on macOS")
	}
	scorer, err := os.ReadFile(filepath.Join(assets, "openbox-jev"))
	if err != nil {
		t.Fatal(err)
	}
	oldPin := lms.JevScorerSHA256
	t.Cleanup(func() { lms.JevScorerSHA256 = oldPin })
	lms.JevScorerSHA256 = fmt.Sprintf("%x", sha256.Sum256(scorer))
	files, err := os.ReadDir(assets)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, file := range files {
		model, err := lms.PinnedJevWeight(file.Name())
		if err != nil {
			continue
		}
		found = true
		t.Run(model.Name, func(t *testing.T) {
			testSetupJevHandoff(t, assets, model)
		})
	}
	if !found {
		t.Skip("requires a local copy of a pinned model")
	}
}

func testSetupJevHandoff(t *testing.T, assets string, model lms.JevWeight) {
	home := isolateStandaloneHome(t)
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := setuptransaction.Path(home, id)
	if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error { s.JevModel = model.Name; return nil }); err != nil {
		t.Fatal(err)
	}
	path, _ := setuptransaction.JevPath(os.Getenv("HOME"), id)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(assets, model.Name), path); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"setup", "prepare-jev", "--transaction", id, "--json"}); code != exitOK || !strings.Contains(out.String(), `"event":"jev_progress"`) || lastMachineEvent(t, out.String())["ok"] != true {
		t.Fatalf("%d: %s %s", code, out, errb)
	}
	ap := activation.AdminPlan{Home: os.Getenv("HOME"), UID: os.Getuid(), SetupID: id, JevModel: model.Name}
	stage := t.TempDir()
	if err := os.Link(filepath.Join(assets, "openbox-jev"), filepath.Join(stage, "openbox-jev")); err != nil {
		t.Fatal(err)
	}
	if err := stageJevWeight(filepath.Join(t.TempDir(), "fresh"), stage, ap); err != nil {
		t.Fatal(err)
	}
	if err := lms.VerifyStagedJevBundle(stage); err != nil {
		t.Fatal(err)
	}
	if err := setuptransaction.Finish(dir, "rolled_back"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("abandoned model")
	}
}

func TestSetupKeepsEngineRepairWhenManagedHooksAreCurrent(t *testing.T) {
	isolateStandaloneHome(t)
	withEngineSourceCheck(t, nil)
	initStandalone(t, "claude-code")
	if !managedUpToDate("claude-code") || userHooksLeft("claude-code") {
		t.Fatal("expected current hooks")
	}
	if err := os.Remove(devconfig.AdminEnginePath()); err != nil {
		t.Fatal(err)
	}
	withElevation(t, elevationNeedsApp)
	a, out, errb := standaloneTestApp(t)
	a.desktopSetup = &setuptransaction.State{ID: strings.Repeat("b", 32), JevModel: lms.InitialJevWeight().Name}
	if code := a.run([]string{adminHooksPlanCommand, "--providers", "claude-code", "--json"}); code != exitOK || lastMachineEvent(t, out.String())["needs_admin"] != true {
		t.Fatalf("%d: %s %s", code, out, errb)
	}
	paths, _ := filepath.Glob(filepath.Join(activation.AdminDir(a.homeDir()), "plan-*.json"))
	if len(paths) != 1 {
		t.Fatalf("expected one engine plan, got %d", len(paths))
	}
	plan, err := activation.LoadOwnAdminPlan(paths[0], a.homeDir())
	if err != nil || plan.Ops[0].Kind != activation.AdminOpInstallEngine || plan.JevModel != a.desktopSetup.JevModel || plan.SetupID != a.desktopSetup.ID {
		t.Fatalf("missing setup engine binding: %v", err)
	}
}

func TestSetupRejectsDuplicateJevWorker(t *testing.T) {
	dir := t.TempDir()
	lock := flock.New(filepath.Join(dir, "jev.lock"))
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	a, _, _ := testApp(nil)
	err := a.prepareSetupJev(dir, setuptransaction.State{JevModel: lms.JevLargeFile})
	if err == nil || !strings.Contains(err.Error(), "download lock") {
		t.Fatalf("duplicate worker: %v", err)
	}
}

func TestSetupJevSpaceIncludesBothCopies(t *testing.T) {
	dir := t.TempDir()
	if err := checkJevSpace(dir, 1); err != nil {
		t.Fatal(err)
	}
	if err := checkJevSpace(dir, 1<<60); err == nil || !strings.Contains(err.Error(), "disk space") {
		t.Fatalf("oversized download: %v", err)
	}
}
