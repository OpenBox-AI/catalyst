package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/desktopapproval"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

func withDesktopCompanionSignatures(t *testing.T, helper func(context.Context, string) error) {
	t.Helper()
	oldHelper, oldTeam, oldHash := verifyHelper, desktopapproval.TeamID, desktopapproval.DialogCDHash
	verifyHelper, desktopapproval.TeamID, desktopapproval.DialogCDHash = helper, "", strings.Repeat("b", 40)
	t.Cleanup(func() {
		verifyHelper, desktopapproval.TeamID, desktopapproval.DialogCDHash = oldHelper, oldTeam, oldHash
	})
}

func withDesktopEngineExecutable(t *testing.T, source string) {
	t.Helper()
	old := desktopEngineExecutable
	desktopEngineExecutable = func() (string, error) { return source, nil }
	t.Cleanup(func() { desktopEngineExecutable = old })
}

func TestMacEngineRemovalWaitsForDesktopUpdate(t *testing.T) {
	for _, name := range []string{"current lock", "legacy lock", "unrelated file"} {
		t.Run(name, func(t *testing.T) {
			isolateHome(t)
			engine := writeAdminEngineForTest(t)
			bin := filepath.Dir(engine)
			helper := filepath.Join(bin, confirm.Binary)
			writeHelper(t, helper, "exit 0")
			hooks := devconfig.ManagedHooksFileHere("codex").Path
			doc, err := providers.MergeManagedHooks("codex", nil, engine, "")
			if err != nil {
				t.Fatal(err)
			}
			writeManagedForTest(t, hooks, doc)
			var clearBlocker func()
			switch name {
			case "current lock":
				clearBlocker, err = lockDesktopEngineUpdate()
				if err == nil {
					if !exists(filepath.Join(filepath.Dir(bin), desktopUpdateLockName)) ||
						exists(filepath.Join(bin, desktopUpdateLockName)) {
						t.Fatal("protection update did not lock outside the engine folder")
					}
				}
			case "legacy lock":
				clearBlocker, err = lockDesktopEngineFile(filepath.Join(bin, desktopUpdateLockName))
			case "unrelated file":
				path := filepath.Join(bin, "unrelated")
				writeManagedForTest(t, path, []byte("keep"))
				clearBlocker = func() {
					t.Helper()
					if string(readFileForTest(t, path)) != "keep" {
						t.Fatal("uninstall changed the unrelated file")
					}
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			plan := activation.AdminPlan{
				Purpose: activation.AdminPurposeRemoveHooks,
				Ops: []activation.AdminOp{
					{Kind: activation.ManagedHookOp("codex", true)},
					{Kind: activation.AdminOpRemoveEngine},
				},
			}
			report := func(activation.AdminOpResult) {}
			if err := applyHooksPlan(plan, report); err == nil {
				t.Error("the elevated plan ran while removal was blocked")
			}
			clearBlocker()
			if !exists(engine) || !exists(helper) || string(readFileForTest(t, hooks)) != string(doc) {
				t.Fatal("failed removal changed hooks, engine, or confirmation helper")
			}
			if err := applyHooksPlan(plan, report); err != nil {
				t.Fatalf("retry of the elevated plan: %v", err)
			}
			if unlock, err := lockDesktopEngineUpdate(); err == nil {
				unlock()
				t.Error("a stale Desktop update was admitted after removing the managed hooks")
			}
			gone(t, "administrator-owned engine folder", bin)
		})
	}
}

func TestMacRemovalPlanAccountsForAnEngineRepairedBeforeApproval(t *testing.T) {
	isolateHome(t)
	home := os.Getenv("HOME")
	engine := devconfig.AdminEnginePath()
	hooks := devconfig.ManagedHooksFileHere("codex").Path
	doc, err := providers.MergeManagedHooks("codex", nil, engine, "")
	if err != nil {
		t.Fatal(err)
	}
	writeManagedForTest(t, hooks, doc)
	withElevation(t, elevationNeedsApp)
	a, _, errOut := testApp(map[string]string{"HOME": home})
	if !a.removeManagedHooks() || !a.adminPending {
		t.Fatalf("expected a pending administrator plan: %s", errOut)
	}
	plans, err := filepath.Glob(filepath.Join(activation.AdminDir(home), "plan-*.json"))
	if err != nil || len(plans) != 1 {
		t.Fatalf("expected one removal plan: %v %v", plans, err)
	}
	plan, err := activation.LoadOwnAdminPlan(plans[0], home)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := lockDesktopEngineUpdate()
	if err != nil {
		t.Fatal(err)
	}
	writeAdminEngineForTest(t)
	report := func(activation.AdminOpResult) {}
	if err := applyHooksPlan(plan, report); err == nil {
		t.Error("the elevated plan ran during the repair")
	}
	unlock()
	if err := applyHooksPlan(plan, report); err != nil {
		t.Fatalf("retry of the elevated plan: %v", err)
	}
	gone(t, "repaired administrator-owned engine folder", filepath.Dir(engine))
}

func TestDesktopManagedEngineReadback(t *testing.T) {
	withDesktopCompanionSignatures(t, func(context.Context, string) error { return nil })
	isolateHome(t)
	isolateManaged(t)
	source := sourceEngineForTest(t, versionedEngine(version, "development", "packaged"))
	withEngineSource(t, source)
	writePin(t, testPlan())
	withEngineCheck(t, func(_ context.Context, args ...string) ([]byte, []byte, error) {
		switch {
		case args[0] == "--verify":
			if strings.HasSuffix(args[len(args)-1], "/unsigned/openbox") {
				return nil, nil, errors.New("invalid signature")
			}
		case args[1] == "--entitlements":
		default:
			return nil, []byte("CodeDirectory flags=0x10000(runtime)\n"), nil
		}
		return nil, nil, nil
	}, "")

	assertState := func(want string) {
		t.Helper()
		if got, _ := inspectManagedEngine(source); got.State != want {
			t.Fatalf("got %+v, want %q", got, want)
		}
	}
	dest := devconfig.AdminEnginePath()
	assertState("unmanaged")
	for _, tool := range []string{"codex", "claude-code"} {
		doc, err := providers.MergeManagedHooks(tool, nil, dest, "")
		if err != nil {
			t.Fatal(err)
		}
		writeManagedForTest(t, devconfig.ManagedHooksFileHere(tool).Path, doc)
	}
	for _, item := range engineHelperNames {
		for _, dir := range []string{filepath.Dir(source), filepath.Dir(dest)} {
			if item == approvalAppBundle {
				writeManagedForTest(t, filepath.Join(dir, item, "Info.plist"), []byte("app"))
			} else {
				writeManagedForTest(t, filepath.Join(dir, item), []byte("helper"))
			}
		}
	}
	assertState("recovery")
	writeDevFlag(t, strings.Repeat("a", 40), 0o644)
	installedEngineForTest(t, versionedEngine(version, "development", "previous"))
	assertState("available")
	if got, _ := inspectManagedEngine(source); !slices.Contains(got.Components, managedEngineComponent{"openbox", "stale"}) {
		t.Fatalf("stale installed engine missing from component inventory: %+v", got)
	}
	installedEngineForTest(t, string(readFileForTest(t, source)))
	assertState("current")
	if got, _ := inspectManagedEngine(source); len(got.Components) != 2+len(engineHelperNames) {
		t.Fatalf("expected the engine, its helpers, and the hook targets: %+v", got)
	}
	if err := writeManagedFile(desktopEngineUpdateMarker(), []byte("pending\n")); err != nil {
		t.Fatal(err)
	}
	assertState("recovery")
	if _, _, err := installDesktopEngineFiles(source, activation.AdminPlan{UID: os.Getuid()}, desktopCandidateVerifier(source, func(string) error { return nil }), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertState("recovery")
	if err := finishDesktopEngineUpdate(); err != nil {
		t.Fatal(err)
	}
	assertState("current")
	previousSource := source
	source = filepath.Join(t.TempDir(), "unsigned", "openbox")
	assertState("blocked")
	source = previousSource

	installedEngineForTest(t, versionedEngine("999.0.0", "release", "newer"))
	assertState("blocked")
	installedEngineForTest(t, string(readFileForTest(t, source)))
	writeManagedForTest(t, filepath.Join(filepath.Dir(dest), engineHelperNames[0]), []byte("old helper"))
	assertState("available")

	foreign := filepath.Join(filepath.Dir(source), "openbox")
	doc, err := providers.MergeManagedHooks("codex", nil, foreign, "")
	if err != nil {
		t.Fatal(err)
	}
	path := devconfig.ManagedHooksFileHere("codex").Path
	writeManagedForTest(t, path, doc)
	assertState("blocked")
	writeManagedForTest(t, path, []byte("broken = ["))
	assertState("blocked")
}

func TestDesktopCandidateChecksExactBytesBeforeSignature(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	source := sourceEngineForTest(t, versionedEngine("1.0.0", "development", "new"))
	target := installedEngineForTest(t, versionedEngine("1.0.0", "development", "old"))
	signer := errors.New("signature refused")
	verify := desktopCandidateVerifier(source, func(string) error { return signer })
	if err := verify(target); err == nil || errors.Is(err, signer) {
		t.Fatalf("candidate with different bytes: %v", err)
	}
	if err := os.WriteFile(target, readFileForTest(t, source), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := verify(target); !errors.Is(err, signer) {
		t.Fatalf("matching candidate without trust: %v", err)
	}
}

func TestDesktopInstallChecksDowngradeUsingPriorTrust(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	old := versionedEngine("2.0.0", "development", "previous")
	target := installedEngineForTest(t, old)
	source := sourceEngineForTest(t, versionedEngine("1.0.0", "development", "packaged"))
	_, _, err := installAdminEngineChecked(source, activation.AdminPlan{UID: os.Getuid()}, desktopCandidateVerifier(source, func(string) error { return nil }))
	if err == nil || !strings.Contains(err.Error(), "older") {
		t.Fatalf("expected downgrade refusal, got %v", err)
	}
	if string(readFileForTest(t, target)) != old {
		t.Fatal("the previously trusted engine changed")
	}
}

func TestDesktopEngineFileUpdateRollsBackOnPinFailure(t *testing.T) {
	withDesktopCompanionSignatures(t, func(context.Context, string) error { return nil })
	isolateHome(t)
	isolateManaged(t)
	withEngineCheck(t, func(_ context.Context, args ...string) ([]byte, []byte, error) {
		switch {
		case args[0] == "--verify" || args[1] == "--entitlements":
			return nil, nil, nil
		default:
			return nil, []byte("CodeDirectory flags=0x10000(runtime)\n"), nil
		}
	}, "")
	writeDevFlag(t, strings.Repeat("a", 40), 0o644)
	source := sourceEngineForTest(t, versionedEngine("2.0.0", "development", "new"))
	dest := installedEngineForTest(t, versionedEngine("1.0.0", "development", "old"))
	helper := filepath.Join(filepath.Dir(dest), engineHelperNames[0])
	bundle := filepath.Join(filepath.Dir(dest), approvalAppBundle, "Info.plist")
	writeManagedForTest(t, helper, []byte("old helper"))
	writeManagedForTest(t, bundle, []byte("old dialog"))
	writeManagedForTest(t, filepath.Join(filepath.Dir(source), engineHelperNames[0]), []byte("new helper"))
	newBundle := filepath.Join(filepath.Dir(source), approvalAppBundle)
	writeManagedForTest(t, filepath.Join(newBundle, "Info.plist"), []byte("new dialog"))
	oldEngine := string(readFileForTest(t, dest))
	oldPin := string(readFileForTest(t, devconfig.AdminDevEngineFlagPath()))
	ap := activation.AdminPlan{UID: os.Getuid()}
	verify := desktopCandidateVerifier(source, func(string) error { return nil })
	pinFailed := errors.New("could not write the new pin")
	commits := 0
	commit := func() error {
		commits++
		if !adminEngineCurrent(source) {
			t.Fatal("the pin commit must follow complete publication and readback")
		}
		return pinFailed
	}
	assertOld := func() {
		t.Helper()
		for path, want := range map[string]string{
			dest: oldEngine, helper: "old helper", bundle: "old dialog", devconfig.AdminDevEngineFlagPath(): oldPin,
		} {
			if got := string(readFileForTest(t, path)); got != want {
				t.Errorf("%s contains %q, want %q", path, got, want)
			}
		}
		if _, err := os.Lstat(desktopEngineUpdateMarker()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("recovery marker after clean rollback: %v", err)
		}
	}

	badCompanion := filepath.Join(newBundle, "broken")
	if err := os.Symlink(helper, badCompanion); err != nil {
		t.Fatal(err)
	}
	if _, _, err := installDesktopEngineFiles(source, ap, verify, commit); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("preflight accepted an invalid companion: %v", err)
	}
	if commits != 0 {
		t.Fatal("preflight failure reached the pin commit")
	}
	assertOld()
	if err := os.Remove(badCompanion); err != nil {
		t.Fatal(err)
	}

	if _, _, err := installDesktopEngineFiles(source, ap, verify, commit); !errors.Is(err, pinFailed) {
		t.Fatalf("install returned %v, want %v", err, pinFailed)
	}
	if commits != 1 {
		t.Fatalf("pin commits = %d, want 1", commits)
	}
	assertOld()
}

func TestDesktopEngineUpdatePreservesApprovalIdentity(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	source := sourceEngineForTest(t, versionedEngine(version, "development", "packaged"))
	dest := installedEngineForTest(t, versionedEngine(version, "development", "installed"))
	withDesktopEngineExecutable(t, source)
	writePin(t, testPlan())
	noKeyChild(t)
	pinPath := devconfig.ApprovalKeyPinFor("darwin")
	oldPin := readFileForTest(t, pinPath)
	record := keyEngineRecordPath()
	oldRequirement := readFileForTest(t, record)
	hash := strings.Repeat("a", 40)
	writeDevFlag(t, hash, 0o644)

	// Each guard can fail independently. The development pin by itself
	// cannot establish compatibility with the protected approval key.
	denyRequirement := false
	failProtectedCopy := false
	copyChecked := false
	withEngineCheck(t, func(_ context.Context, args ...string) ([]byte, []byte, error) {
		if args[0] != "--verify" && args[1] != "--entitlements" {
			return nil, []byte("CodeDirectory flags=0x10000(runtime)\n"), nil
		}
		if !slices.Contains(args, "-R="+strings.TrimSpace(string(oldRequirement))) {
			return nil, nil, nil
		}
		path := args[len(args)-1]
		staged := filepath.Dir(path) == filepath.Dir(dest) && path != dest
		copyChecked = copyChecked || staged
		if denyRequirement || (failProtectedCopy && staged) {
			return nil, nil, errors.New("approval signing requirement refused")
		}
		return nil, nil, nil
	}, "")
	failHelper := false
	withDesktopCompanionSignatures(t, func(_ context.Context, path string) error {
		if failHelper && filepath.Dir(path) == filepath.Dir(dest) {
			return errors.New("helper signature refused")
		}
		return nil
	})
	doc, err := providers.MergeManagedHooks("codex", nil, dest, "")
	if err != nil {
		t.Fatal(err)
	}
	writeManagedForTest(t, devconfig.ManagedHooksFileHere("codex").Path, doc)
	writeManagedForTest(t, filepath.Join(filepath.Dir(source), confirm.Binary), []byte("helper"))
	writeManagedForTest(t, filepath.Join(filepath.Dir(source), approvalAppBundle, "Info.plist"), []byte("dialog"))

	sign := storeSigner(readApprovalPinKey)
	seals := make(map[string]string)
	for _, kind := range []string{"approval", "settings"} {
		msg, err := approvalsig.Message(kind, struct{ Enabled bool }{true})
		if err != nil {
			t.Fatal(err)
		}
		sig, err := sign.Sign(msg)
		if err != nil {
			t.Fatal(err)
		}
		seals[string(msg)] = sig
	}
	oldEngine := readFileForTest(t, dest)
	assertUnchanged := func() {
		t.Helper()
		for path, want := range map[string][]byte{dest: oldEngine, pinPath: oldPin, record: oldRequirement} {
			if got := readFileForTest(t, path); !slices.Equal(got, want) {
				t.Errorf("%s changed", path)
			}
		}
		if _, err := os.Stat(desktopEngineUpdateMarker()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unexpected recovery marker: %v", err)
		}
	}
	a, out, stderr := testApp(nil)
	withElevation(t, elevationDeclined)
	prompts := countElevations(t)
	denyRequirement = true
	if status := a.desktopManagedEngine(true); status != exitOK || *prompts != 0 ||
		!strings.Contains(out.String(), `"state":"blocked"`) || !strings.Contains(out.String(), "Approval recovery") ||
		!strings.Contains(out.String(), `{"name":"openbox","state":"stale"}`) ||
		!strings.Contains(out.String(), `{"name":"Approval continuity","state":"unverified"}`) {
		t.Fatalf("incompatible approval key: exit %d, prompts %d, out %s, stderr %s", status, *prompts, out, stderr)
	}
	assertUnchanged()
	denyRequirement = false
	out.Reset()
	if status := a.desktopManagedEngine(true); status != exitOK || *prompts != 1 ||
		!strings.Contains(out.String(), `"declined":true`) {
		t.Fatalf("declined update: exit %d, prompts %d, out %s, stderr %s", status, *prompts, out, stderr)
	}
	assertUnchanged()

	state, ops := inspectManagedEngine(source)
	if state.State != "available" || len(ops) != 1 || ops[0].Kind != activation.AdminOpInstallEngine {
		t.Fatalf("compatible approval identity: %+v, %+v", state, ops)
	}
	ap := testPlan()
	ap.Purpose, ap.Ops = activation.AdminPurposeUpdateEngine, ops
	apply := func() error { return applyDesktopEngineUpdate(ap, hash, source, func(activation.AdminOpResult) {}) }
	if err := os.Remove(pinPath); err != nil {
		t.Fatal(err)
	}
	if err := apply(); err == nil || !strings.Contains(err.Error(), "approval key pin") {
		t.Fatalf("elevated update accepted a missing approval pin: %v", err)
	}
	writeManagedForTest(t, pinPath, oldPin)
	assertUnchanged()
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	if err := apply(); err == nil || !strings.Contains(err.Error(), "signing requirement") {
		t.Fatalf("elevated update accepted a missing signing requirement: %v", err)
	}
	if state, ops := inspectManagedEngine(source); state.State != "blocked" || len(ops) != 0 {
		t.Fatalf("missing signing requirement: %+v, %+v", state, ops)
	}
	writeManagedForTest(t, record, oldRequirement)
	assertUnchanged()
	t.Run("missing Keychain item", func(t *testing.T) {
		withKeyStore(t)
		state, ops := inspectManagedEngine(source)
		if state.State != "blocked" || len(ops) != 0 || !strings.Contains(state.Message, "Keychain") {
			t.Fatalf("missing Keychain item: %+v, %+v", state, ops)
		}
	})
	for _, kind := range []string{activation.AdminOpWriteApprovalPin, activation.AdminOpInstallApprovalService} {
		forbidden := ap
		forbidden.Ops = append(slices.Clone(ops), activation.AdminOp{Kind: kind})
		if err := applyDesktopEngineUpdate(forbidden, hash, source, func(activation.AdminOpResult) {}); err == nil ||
			!strings.Contains(err.Error(), kind) {
			t.Fatalf("elevated update accepted operation %s: %v", kind, err)
		}
		assertUnchanged()
	}
	failHelper = true
	if err := apply(); err == nil || !strings.Contains(err.Error(), "helper signature refused") {
		t.Fatalf("elevated update accepted a companion with the wrong identity: %v", err)
	}
	failHelper = false
	assertUnchanged()
	failProtectedCopy = true
	if err := apply(); err == nil || !strings.Contains(err.Error(), "signing requirement") || !copyChecked {
		t.Fatalf("elevated update accepted an incompatible staged copy: %v (checked copy: %v)", err, copyChecked)
	}
	failProtectedCopy = false
	assertUnchanged()
	previousElevation := elevateFn
	t.Cleanup(func() { elevateFn = previousElevation })
	var appliedPlan string
	elevateFn = func(a *app, path activation.AdminPlanRef) (elevation, string) {
		plan, err := activation.LoadOwnAdminPlan(path.Path, a.homeDir())
		if err == nil {
			err = applyDesktopEngineUpdate(plan, hash, source, func(activation.AdminOpResult) {})
		}
		if err != nil {
			return elevationFailed, err.Error()
		}
		appliedPlan = path.Path
		return elevationApplied, ""
	}
	out.Reset()
	if status := a.desktopManagedEngine(true); status != exitOK || appliedPlan == "" {
		t.Fatalf("approved update: exit %d, plan %q, out %s, stderr %s", status, appliedPlan, out, stderr)
	}
	if _, err := os.Stat(appliedPlan); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("finalized plan remains: %v", err)
	}
	if state, _ := inspectManagedEngine(source); state.State != "current" {
		t.Fatalf("update readback: %+v", state)
	}
	if !slices.Equal(oldPin, readFileForTest(t, pinPath)) || !slices.Equal(oldRequirement, readFileForTest(t, record)) {
		t.Fatal("existing approval identity changed")
	}
	for msg, sig := range seals {
		if err := sign.Verify([]byte(msg), sig); err != nil {
			t.Fatalf("existing approval or settings seal could not be verified: %v", err)
		}
		if got, err := sign.Sign([]byte(msg)); err != nil || got != sig {
			t.Fatalf("existing Keychain identity could not sign after the update: %v", err)
		}
	}
}

func TestDesktopApprovalIdentityChecksNativeCodeSignature(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	writePin(t, testPlan())
	withEngineCheck(t, confirm.ExecCodesign, "")
	// Use the native, single-architecture test binary. A universal
	// executable has a different CDHash for each slice.
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw := readFileForTest(t, testBinary)
	signFixture := func(identifier string) (string, string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "openbox")
		if err := os.WriteFile(path, raw, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", "--options", "runtime", "--identifier", identifier, path)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		cmd = exec.Command("/usr/bin/codesign", "--display", "--verbose=4", path)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if hash, ok := strings.CutPrefix(line, "CDHash="); ok && confirm.ValidCDHash(hash) {
				return path, hash
			}
		}
		t.Fatal("codesign did not report the fixture hash")
		return "", ""
	}
	candidate, hash := signFixture("ai.openbox.test.compatible")
	writeManagedForTest(t, keyEngineRecordPath(), []byte(devRequirement(hash)+"\n"))
	if ops, err := desktopApprovalUpdateOps(candidate); err != nil || len(ops) != 0 {
		t.Fatalf("compatible signature: operations %v, error %v", ops, err)
	}
	incompatible, otherHash := signFixture("ai.openbox.test.incompatible")
	if _, _, err := desktopEngineVerifier(incompatible, otherHash); err == nil || !strings.Contains(err.Error(), "signing requirement") {
		t.Fatalf("an exact development pin accepted an incompatible approval identity: %v", err)
	}
	verify, _, err := desktopEngineVerifier(candidate, hash)
	if err != nil {
		t.Fatalf("compatible staged signature: %v", err)
	}
	dir := filepath.Dir(devconfig.AdminEnginePath())
	if err := ensureAdminEngineDir(dir); err != nil {
		t.Fatal(err)
	}
	protected := filepath.Join(dir, "staged-openbox")
	if err := os.WriteFile(protected, readFileForTest(t, candidate), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := verify(protected); err != nil {
		t.Fatalf("compatible protected signature: %v", err)
	}
	writeManagedForTest(t, keyEngineRecordPath(), []byte(devRequirement(otherHash)+"\n"))
	if err := verify(protected); err == nil || !strings.Contains(err.Error(), "signing requirement") {
		t.Fatalf("elevated copy accepted a changed signing requirement: %v", err)
	}
}

func TestDesktopApprovalRecoveryCommitAndRetry(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	packaged := versionedEngine(version, "development", "packaged")
	previous := versionedEngine(version, "development", "previous")
	source := sourceEngineForTest(t, packaged)
	staged := sourceEngineForTest(t, packaged)
	// The bundle's source file may be developer-owned; only the native copy
	// and installation copies have to be administrator-owned.
	if err := os.Chmod(source, 0o775); err != nil {
		t.Fatal(err)
	}
	dest := installedEngineForTest(t, previous)
	withDesktopEngineExecutable(t, source)
	writePin(t, testPlan())
	oldPin, err := readApprovalPin()
	if err != nil {
		t.Fatal(err)
	}
	kc := newMemKeychain()
	prevKC := choiceRecoveryKeychain
	choiceRecoveryKeychain = func() genKeychain { return kc }
	t.Cleanup(func() { choiceRecoveryKeychain = prevKC })
	t.Cleanup(weakening.SetStore(keychainGenerations{kc: kc}))
	t.Cleanup(approvalsig.SetSigner(storeSigner(readApprovalPinKey)))
	approvalsigtest.Confirmed(t, false)
	choiceHome := t.TempDir()
	scout := rulechoice.Choice{Source: "/repo/rules.yaml", Rule: "repo:scout", TextHash: strings.Repeat("a", 64), Setting: rulechoice.Setting{Mode: "reminder", Moment: "first_change"}}
	if err := rulechoice.Put(t.Context(), choiceHome, scout); err != nil {
		t.Fatal(err)
	}
	oldPublic, err := approvalsig.ParsePublicKey(oldPin)
	if err != nil {
		t.Fatal(err)
	}
	message, err := approvalsig.Message("approval", struct{ Allowed bool }{true})
	if err != nil {
		t.Fatal(err)
	}
	signer := storeSigner(readApprovalPinKey)
	oldSignature, err := signer.Sign(message)
	if err != nil {
		t.Fatal(err)
	}
	oldHash, newHash := strings.Repeat("a", 40), strings.Repeat("c", 40)
	writeDevFlag(t, oldHash, 0o644)
	oldRequirement := devRequirement(oldHash)
	writeManagedForTest(t, keyEngineRecordPath(), []byte(oldRequirement+"\n"))
	exit := exec.Command("/bin/sh", "-c", "exit 3").Run()
	releaseRequirement := `identifier "ai.openbox.cli" and anchor apple generic and certificate leaf[subject.OU] = "ABCDE12345"`
	withEngineCheck(t, func(_ context.Context, args ...string) ([]byte, []byte, error) {
		if args[0] == "--verify" && len(args) == 4 {
			path := args[len(args)-1]
			if filepath.Base(path) == confirm.Binary || strings.HasSuffix(path, ".app") ||
				strings.Contains(args[2], "openbox-approval") {
				return nil, nil, nil
			}
			if args[2] == "-R="+releaseRequirement {
				return nil, nil, exit
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return nil, nil, err
			}
			hash := newHash
			if string(body) == previous {
				hash = oldHash
			}
			if args[2] != "-R="+devRequirement(hash) {
				return nil, nil, exit
			}
		}
		if args[0] != "--verify" && args[1] != "--entitlements" {
			return nil, []byte("CodeDirectory flags=0x10000(runtime)\n"), nil
		}
		return nil, nil, nil
	}, "")
	assertDevPin := func(want string) {
		t.Helper()
		got, err := readDevEngineFlag()
		if err != nil || got != want {
			t.Fatalf("development pin = %q, %v; want %q", got, err, want)
		}
	}
	withDesktopCompanionSignatures(t, func(context.Context, string) error { return nil })
	doc, err := providers.MergeManagedHooks("codex", nil, dest, "")
	if err != nil {
		t.Fatal(err)
	}
	writeManagedForTest(t, devconfig.ManagedHooksFileHere("codex").Path, doc)
	writeManagedForTest(t, filepath.Join(filepath.Dir(source), confirm.Binary), []byte("helper"))
	writeManagedForTest(t, filepath.Join(filepath.Dir(source), approvalAppBundle, "Info.plist"), []byte("dialog"))
	writeManagedForTest(t, keyEngineRecordPath(), []byte(releaseRequirement+"\n"))
	if state, ops := inspectManagedEngine(source); state.State != "blocked" || len(ops) != 0 {
		t.Fatalf("a development bundle offered to replace an existing release approval key: %+v, %v", state, ops)
	}
	writeManagedForTest(t, keyEngineRecordPath(), []byte(oldRequirement+"\n"))
	state, ops := inspectManagedEngine(source)
	if state.State != "recovery" || state.RecoveryImpact == "" || len(ops) != 2 {
		t.Fatalf("expected an explicit recovery: %+v, %v", state, ops)
	}
	a, out, stderr := testApp(nil)
	withElevation(t, elevationDeclined)
	prompts := countElevations(t)
	if a.desktopManagedEngine(true) != exitOK || *prompts != 0 {
		t.Fatalf("routine update proposed key rotation: %s, %s", out, stderr)
	}
	if a.desktopManagedEngineAction(false, true) != exitOK || *prompts != 1 || !strings.Contains(out.String(), `"declined":true`) {
		t.Fatalf("declining recovery: %s, %s", out, stderr)
	}

	assertDevPin(oldHash)
	if pending, err := desktopApprovalRecoveryPending(); err != nil || pending {
		t.Fatalf("decline created a recovery journal: %v, %v", pending, err)
	}
	withDesktopEngineExecutable(t, staged)
	ap := testPlan()
	ap.Purpose, ap.Ops = activation.AdminPurposeRecoverEngine, ops
	report := func(activation.AdminOpResult) {}
	apply := func() error { return applyDesktopApprovalRecovery(ap, source, newHash, report) }
	if err := os.Chmod(staged, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := apply(); err == nil || !strings.Contains(err.Error(), "writable by users other than root") {
		t.Fatalf("recovery accepted a writable staged engine: %v", err)
	}
	if err := os.Chmod(staged, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := applyDesktopApprovalRecovery(ap, source, "", report); err == nil || !strings.Contains(err.Error(), "valid staged identity") {
		t.Fatalf("recovery without the native development identity: %v", err)
	}
	if err := applyDesktopApprovalRecovery(ap, source, oldHash, report); err == nil || !strings.Contains(err.Error(), "does not satisfy") {
		t.Fatalf("a staged development engine accepted the old hash: %v", err)
	}
	writeEngineFile(t, source, versionedEngine(version, "development", "replaced bundle"))
	if err := apply(); err == nil || !strings.Contains(err.Error(), "differs from") {
		t.Fatalf("a bundle replacement redirected an authorized recovery: %v", err)
	}
	writeEngineFile(t, source, packaged)
	assertDevPin(oldHash)
	t.Run("legacy engine without a handoff", func(t *testing.T) {
		withKeyChild(t, func(ap activation.AdminPlan, verb string) ([]byte, error) {
			if verb == "export-rule-choices" {
				return nil, errors.New("unknown approval-key operation")
			}
			t.Fatal("advanced past failed handoff")
			return nil, nil
		})
		if err := apply(); err == nil || !strings.Contains(err.Error(), "authenticated rule choices") {
			t.Fatalf("legacy recovery: %v", err)
		}
		if got, _ := readApprovalPin(); got != oldPin || string(readFileForTest(t, dest)) != previous {
			t.Fatal("legacy refusal changed installed protection")
		}
		if pending, err := desktopApprovalRecoveryPending(); pending || err != nil {
			t.Fatalf("legacy refusal left a pending installation: %v", err)
		}
	})
	t.Run("incomplete outgoing Keychain read", func(t *testing.T) {
		accounts, err := kc.list()
		if err != nil || len(accounts) == 0 {
			t.Fatalf("missing protected generations: %v", err)
		}
		kc.unreadable = map[string]bool{accounts[0]: true}
		defer func() { kc.unreadable = nil }()
		if err := apply(); err == nil || !strings.Contains(err.Error(), "authenticate all protected generations") {
			t.Fatalf("incomplete export: %v", err)
		}
		if got, _ := readApprovalPin(); got != oldPin {
			t.Fatal("retired a key after partial export")
		}
	})
	provisioningFailure := errors.New("login Keychain became unavailable")
	verifyFailure := errors.New("interrupted after commit")
	stageFailure, readbackFailure := true, true
	provisions, retirements := 0, 0
	withKeyChild(t, func(ap activation.AdminPlan, verb string) ([]byte, error) {
		switch verb {
		case "provision-recovery":
			provisions++
			assertDevPin(oldHash)
			if stageFailure {
				return nil, provisioningFailure
			}
		case "verify-recovery":
			if readbackFailure {
				return nil, verifyFailure
			}
		case "retire-recovery":
			retirements++
		}
		return keyChildInProcess(ap, verb)
	})
	if err := apply(); !errors.Is(err, provisioningFailure) {
		t.Fatalf("precommit failure: %v", err)
	}
	assertDevPin(oldHash)
	if got, err := readApprovalPin(); err != nil || got != oldPin {
		t.Fatalf("precommit recovery changed the pin: %s, %v", got, err)
	}
	if got := readFileForTest(t, dest); string(got) != previous {
		t.Fatal("precommit recovery did not restore the previous engine")
	}
	if ok, err := keyStoreFn().Exists(keyAccount(oldPublic)); err != nil || !ok {
		t.Fatalf("precommit recovery removed the old key: %v", err)
	}
	// Simulate an interruption after publishing the engine and development pin,
	// before committing the approval key pin, with the rollback copy on disk.
	writeDevFlag(t, newHash, 0o644)
	if err := os.WriteFile(dest, []byte(packaged), 0o755); err != nil {
		t.Fatal(err)
	}
	stageFailure = false
	anchorChild := runChoiceAnchorChild
	abortAfterAnchors := errors.New("interrupted while enrolling native rule choices")
	runChoiceAnchorChild = func(ap activation.AdminPlan, raw []byte) ([]byte, error) {
		if _, err := anchorChild(ap, raw); err != nil {
			return nil, err
		}
		return nil, abortAfterAnchors
	}
	t.Cleanup(func() { runChoiceAnchorChild = anchorChild })
	if err := apply(); !errors.Is(err, abortAfterAnchors) {
		t.Fatalf("interruption after writing anchors: %v", err)
	}
	if got, _ := readApprovalPin(); got != oldPin {
		t.Fatal("precommit anchor write changed the active pin")
	}
	runChoiceAnchorChild = anchorChild
	if err := apply(); !errors.Is(err, verifyFailure) {
		t.Fatalf("postcommit interruption: %v", err)
	}
	assertDevPin(newHash)
	newPin, err := readApprovalPin()
	if err != nil || newPin == oldPin || retirements != 0 {
		t.Fatalf("commit or early retirement: pin=%s err=%v retirements=%d", newPin, err, retirements)
	}
	journal, err := readDesktopApprovalRecovery()
	if err != nil || journal == nil || journal.NextPin != newPin || journal.Verified {
		t.Fatalf("interrupted readback must remain pending: %+v, %v", journal, err)
	}
	if got, _ := inspectManagedEngine(source); got.State != "recovery" {
		t.Fatalf("interrupted readback looked complete: %+v", got)
	}
	different := versionedEngine(version, "development", "different")
	writeEngineFile(t, staged, different)
	writeEngineFile(t, source, different)
	if err := apply(); err == nil || !strings.Contains(err.Error(), "same OpenBox Desktop build") {
		t.Fatalf("a different build took over committed recovery: %v", err)
	}
	writeEngineFile(t, staged, packaged)
	writeEngineFile(t, source, packaged)
	helper := filepath.Join(filepath.Dir(source), confirm.Binary)
	if err := os.WriteFile(helper, []byte("different helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := apply(); err == nil || !strings.Contains(err.Error(), "same OpenBox Desktop build") {
		t.Fatalf("a different companion took over committed recovery: %v", err)
	}
	if err := os.WriteFile(helper, []byte("helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	readbackFailure = false
	if err := apply(); err != nil {
		t.Fatalf("retrying committed recovery: %v", err)
	}
	if got, err := readApprovalPin(); err != nil || got != newPin || provisions != 3 || retirements != 1 {
		t.Fatalf("retry replaced a committed key: %s, %v, provisions=%d retirements=%d", got, err, provisions, retirements)
	}
	t.Cleanup(approvalsig.SetSigner(storeSigner(readApprovalPinKey)))
	t.Cleanup(rulechoice.SetRecoveryStore(macChoiceRecovery{pin: newPin}))
	got := rulechoice.Load(choiceHome).Resolve(scout.Source, scout.Rule, scout.TextHash, rulechoice.Setting{Mode: "enforcement", Scope: "all"})
	if got.From != "choice" || got.Mode != "reminder" || got.Moment != "first_change" || got.Reconfirm {
		t.Fatalf("committed recovery lost scout: %+v", got)
	}
	// Each managed hook starts a new signer and loads the active pin.
	if storeSigner(readApprovalPinKey).Verify(message, oldSignature) == nil {
		t.Fatal("a decision signed with the previous Keychain key still counts")
	}
	if ok, err := keyStoreFn().Exists(keyAccount(oldPublic)); err != nil || ok {
		t.Fatalf("verified recovery did not retire the previous key: %v", err)
	}
	if got, _ := inspectManagedEngine(source); got.State != "current" {
		t.Fatalf("verified recovery did not become current: %+v", got)
	}
}
