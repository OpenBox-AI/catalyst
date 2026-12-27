//go:build darwin

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// No test runs launchctl or sudo: the provisioning child runs in process, as
// the test user, against the test's key store. The tests' stand-in engines
// carry no signature, so the key's engine check is stood in for too, except
// where a test puts it back (withKeyEngine).
func init() {
	runKeyChild = keyChildInProcess
	engineReadsPinnedKey = func(string) bool { return true }
	keyEngineRequirement = func() (string, error) { return devRequirement("0"), nil }
}

// keyChildInProcess is `approval-key <verb>` run in this process, its output
// captured the way the elevated step reads the child's pipe.
func keyChildInProcess(_ activation.AdminPlan, verb string) ([]byte, error) {
	var out bytes.Buffer
	if err := platformApprovalKeyCommand(verb, &out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// platformLocalPinPath is unused on macOS: the pin is administrator-owned.
func platformLocalPinPath() string { return "" }

// Doctor asks the installed engine whether its Jev worker can read the key,
// and says Jev is off, and why, when it cannot. A key file no one may read
// stands in for a locked Keychain: the key is still listed. An engine from
// before the worker signed does not know the question and needs no key.
func TestDoctorSaysWhyJevIsOff(t *testing.T) {
	built := buildHookIntegrationCLI(t, "openbox")
	runStandaloneInit(t, "claude-code")
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	engine := devconfig.AdminEnginePath()
	bundle := filepath.Join(filepath.Dir(engine), lms.JevBundleDir)
	if err := os.MkdirAll(bundle, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"openbox-jev", lms.JevLargeFile} {
		if err := os.WriteFile(filepath.Join(bundle, name), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if reason := lms.ResolveActionJudge("").Checker.Reason; reason != "" {
		t.Fatalf("the test's Jev is not selected: %s", reason)
	}
	find := func() map[string]any { return findingByID(doctorJSON(t), "jev.key_unavailable") }
	if f := find(); f != nil {
		t.Fatalf("an engine that needs no key: %v", f)
	}
	if err := os.Remove(engine); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(built, engine); err != nil {
		t.Fatal(err)
	}
	if err := provisionLocal(testFileStore(), testLocalPin()); err != nil {
		t.Fatal(err)
	}
	if f := find(); f != nil {
		t.Fatalf("with a readable key: %v", f)
	}
	keys, err := filepath.Glob(filepath.Join(openboxHomeOrTemp(), "approval-test-keys", "*.key"))
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys = %v, %v", keys, err)
	}
	if err := os.Chmod(keys[0], 0); err != nil {
		t.Fatal(err)
	}
	f := find()
	if f == nil || !strings.Contains(f["detail"].(string), "permission denied") || f["fix"] == nil {
		t.Fatalf("with a key that cannot be read: %v", f)
	}
	a, out, _ := testApp(nil)
	a.run([]string{"doctor"})
	if !strings.Contains(out.String(), "OFF: Jev") {
		t.Fatalf("the report does not say Jev is off:\n%s", out)
	}
}

// withKeyChild replaces the provisioning child for one test.
func withKeyChild(t *testing.T, fn func(activation.AdminPlan, string) ([]byte, error)) {
	t.Helper()
	prev := runKeyChild
	runKeyChild = fn
	t.Cleanup(func() { runKeyChild = prev })
}

// removePinForTest clears the administrator-owned pin a test leaves.
func removePinForTest(t *testing.T) {
	t.Helper()
	path := devconfig.ApprovalKeyPinFor("darwin")
	_ = os.Remove(path)
	t.Cleanup(func() { _ = os.Remove(path) })
}

func writePin(t *testing.T, ap activation.AdminPlan) {
	t.Helper()
	op := activation.AdminOp{Kind: activation.AdminOpWriteApprovalPin}
	if status, detail, err := applyApprovalOp(op, ap); err != nil || status != "applied" {
		t.Fatalf("write_approval_pin = %s %s %v", status, detail, err)
	}
}

func testPlan() activation.AdminPlan {
	return activation.AdminPlan{UID: os.Getuid(), Home: os.TempDir()}
}

// The Security and CoreFoundation calls resolve in this build (no cgo), and
// CoreFoundation round-trips the key's bytes. Nothing here reads or writes
// a keychain: the real item is checked by the developer's handoff run.
func TestSecurityFrameworkCallsResolve(t *testing.T) {
	s, err := loadSecurity()
	if err != nil {
		t.Fatalf("loadSecurity: %v", err)
	}
	for name, v := range map[string]uintptr{"kSecClass": s.class, "kSecClassGenericPassword": s.genericPassword,
		"kSecAttrAccess": s.access, "kCFBooleanTrue": s.cfTrue, "kCFTypeDictionaryKeyCallBacks": s.dictKeyCB,
		"kSecMatchLimitAll": s.matchAll, "kSecReturnPersistentRef": s.returnRef, "kSecValuePersistentRef": s.valueRef,
		"kSecReturnAttributes": s.returnAttributes} {
		if v == 0 {
			t.Errorf("%s did not resolve", name)
		}
	}
	key := []byte("openbox-approval-test-key-32byte")
	var r refs
	defer func() { s.releaseAll(r) }()
	d := r.add(s.dataCreate(0, &key[0], len(key)))
	if n := s.dataLength(d); n != len(key) {
		t.Fatalf("CFDataGetLength = %d", n)
	}
	got := make([]byte, len(key))
	copy(got, unsafeBytes(s.dataBytes(d), len(key)))
	if !bytes.Equal(got, key) {
		t.Fatal("CFData did not round-trip the key")
	}
	if q := s.query(&r, approvalKeyItem, "openbox-0123456789abcdef", s.returnData, s.cfTrue); q == 0 {
		t.Fatal("CFDictionaryCreate returned nothing")
	}
	if got := s.goString(s.str(&r, "openbox-0123456789abcdef")); got != "openbox-0123456789abcdef" {
		t.Fatalf("CFString round trip = %q", got)
	}
}

func TestKeychainErrorsSayWhatToDo(t *testing.T) {
	for _, prompts := range []bool{false, true} {
		if !errors.Is(keychainError("read", errSecItemNotFound, prompts), errNoKey) {
			t.Fatal("a missing item is no key")
		}
		if msg := keychainError("add", errSecDuplicateItem, prompts).Error(); !strings.Contains(msg, "nothing was replaced") {
			t.Fatalf("a duplicate: %q", msg)
		}
	}
	// With interaction off nobody was asked: a refusal says this build is not
	// on the key's access list and that init makes it a key, never "declined".
	for _, status := range []int32{errSecAuthFailed, errSecInteractionNotAllowed, errSecUserCanceled} {
		msg := keychainError("read", status, false).Error()
		if strings.Contains(msg, "declined") || !strings.Contains(msg, "access list") ||
			!strings.Contains(msg, "no prompt was shown") || !strings.Contains(msg, "openbox init") {
			t.Fatalf("a read refused with interaction off (%d): %q", status, msg)
		}
	}
	// Each kind of item says what mends it: init makes a new approval key, and
	// for the generations it says what happens to them.
	if msg := keychainError("read", errSecAuthFailed, false).Error(); !strings.Contains(msg, "makes a new approval key for this build") {
		t.Fatalf("the approval key's remedy: %q", msg)
	}
	gen := itemError(sealGenItem, "read", errSecAuthFailed, false).Error()
	if !strings.Contains(gen, "access list of the settings seal generations") ||
		!strings.Contains(gen, "confirmed again") || !strings.Contains(gen, "Catalyst needs setting up again") {
		t.Fatalf("the settings seal generations' remedy: %q", gen)
	}
	// A call that could show a prompt keeps "declined" for a prompt refused.
	for _, status := range []int32{errSecAuthFailed, errSecUserCanceled} {
		if msg := keychainError("remove", status, true).Error(); !strings.Contains(msg, "declined") {
			t.Fatalf("a declined prompt (%d): %q", status, msg)
		}
	}
	if msg := keychainError("add", errSecInteractionNotAllowed, true).Error(); !strings.Contains(msg, "would ask") || !strings.Contains(msg, "openbox init") {
		t.Fatalf("an add that would ask: %q", msg)
	}
}

// devRequirement is a development build's requirement: its exact code
// directory hash.
func devRequirement(build string) string {
	return `cdhash H"` + strings.Repeat(build, 40/len(build)) + `"`
}

// keyEngineFake stands in for codesign in the key's engine check: an engine
// file holds the requirement it satisfies, or "team:" for any requirement
// naming OpenBox's team (a release build). An engine that does not satisfy
// the requirement fails with codesign's exit status 3, as the real tool does.
func keyEngineFake(t *testing.T, failWith error) func(context.Context, ...string) ([]byte, []byte, error) {
	unmet := exec.Command("/bin/sh", "-c", "exit 3").Run()
	var exit *exec.ExitError
	if !errors.As(unmet, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("cannot make an exit status 3: %v", unmet)
	}
	return func(_ context.Context, args ...string) ([]byte, []byte, error) {
		if failWith != nil {
			return nil, nil, failWith
		}
		req, _ := strings.CutPrefix(args[2], "-R=")
		raw, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			return nil, nil, err
		}
		body := string(raw)
		if body == req || (body == "team:" && strings.Contains(req, "subject.OU")) {
			return nil, nil, nil
		}
		return nil, []byte("test-requirement: code failed to satisfy specified code requirement(s)"), exit
	}
}

// withKeyEngine puts the real engine check back for one test, with engine
// as the engine source, the engine the elevated step makes keys with
// satisfying *made, and codesign standing in.
func withKeyEngine(t *testing.T, made *string, failWith error) (source string) {
	t.Helper()
	source = filepath.Join(t.TempDir(), "openbox")
	prevReads, prevReq, prevRun, prevSource := engineReadsPinnedKey, keyEngineRequirement, engineCodesign, engineSourceFn
	engineReadsPinnedKey = recordedEngineServes
	keyEngineRequirement = func() (string, error) { return *made, nil }
	engineCodesign = keyEngineFake(t, failWith)
	engineSourceFn = func() (string, error) { return source, nil }
	t.Cleanup(func() {
		engineReadsPinnedKey, keyEngineRequirement, engineCodesign, engineSourceFn = prevReads, prevReq, prevRun, prevSource
		_ = os.Remove(keyEngineRecordPath())
	})
	_ = os.Remove(keyEngineRecordPath())
	return source
}

func setEngine(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A rebuilt development engine is not the program the key's access list
// names: the install that puts it in place asks for the administrator step,
// which makes it a fresh key, pins it and prunes the old one. Re-running init
// with the same build then asks nothing.
func TestARebuiltDevelopmentEngineGetsAFreshKey(t *testing.T) {
	prevTeam := confirm.TeamID
	confirm.TeamID = ""
	t.Cleanup(func() { confirm.TeamID = prevTeam })
	st := withKeyStore(t)
	removePinForTest(t)
	made := devRequirement("a")
	source := withKeyEngine(t, &made, nil)
	setEngine(t, source, made)
	writePin(t, testPlan())
	old, _ := readApprovalPinKey()
	if ops, err := platformApprovalInstallOps(""); err != nil || len(ops) != 0 {
		t.Fatalf("the same build again: ops %+v, %v", ops, err)
	}

	made = devRequirement("b")
	setEngine(t, source, made)
	ops, err := platformApprovalInstallOps("")
	if err != nil || len(ops) != 1 || ops[0].Kind != activation.AdminOpWriteApprovalPin {
		t.Fatalf("a rebuilt engine: ops %+v, %v", ops, err)
	}
	removedBefore := sealGenerationsRemoved
	if status, detail, err := applyApprovalOp(ops[0], testPlan()); err != nil || status != "applied" {
		t.Fatalf("write_approval_pin = %s %s %v", status, detail, err)
	}
	now, err := readApprovalPinKey()
	if err != nil || now.Equal(old) {
		t.Fatalf("the rebuilt engine kept the old key: %v", err)
	}
	if !st.only(t).Equal(now) {
		t.Fatal("the old key was not pruned")
	}
	if sealGenerationsRemoved != removedBefore+1 {
		t.Fatal("the settings seal generations the old key signed were not removed with it")
	}
	if raw, _ := os.ReadFile(keyEngineRecordPath()); strings.TrimSpace(string(raw)) != made {
		t.Fatalf("record = %q, want %q", raw, made)
	}
	if ops, err := platformApprovalInstallOps(""); err != nil || len(ops) != 0 {
		t.Fatalf("after the new key: ops %+v, %v", ops, err)
	}
}

// A release engine is matched by OpenBox's team, so a newer release still
// reads the key: an upgrade keeps it and asks nothing. A check that cannot
// run keeps the key too.
func TestAReleaseEngineKeepsItsKeyAcrossUpgrades(t *testing.T) {
	prevTeam := confirm.TeamID
	confirm.TeamID = "ABCDE12345"
	t.Cleanup(func() { confirm.TeamID = prevTeam })
	withKeyStore(t)
	removePinForTest(t)
	made := `identifier "ai.openbox.cli" and anchor apple generic and certificate leaf[subject.OU] = "ABCDE12345"`
	source := withKeyEngine(t, &made, nil)
	setEngine(t, source, "team:")
	writePin(t, testPlan())
	setEngine(t, source, "team:") // the next release, signed by the same team
	if ops, err := platformApprovalInstallOps(""); err != nil || len(ops) != 0 {
		t.Fatalf("an upgrade between releases: ops %+v, %v", ops, err)
	}
	engineCodesign = keyEngineFake(t, errors.New("codesign timed out"))
	if ops, err := platformApprovalInstallOps(""); err != nil || len(ops) != 0 {
		t.Fatalf("a check that could not run: ops %+v, %v", ops, err)
	}
}

// A key made before the record was kept: a development build gets a new key
// once, which mends an engine that was replaced without one; a release build
// keeps its key.
func TestAKeyWithNoEngineRecord(t *testing.T) {
	for _, tc := range []struct {
		team   string
		wantOp bool
	}{{"", true}, {"ABCDE12345", false}} {
		t.Run("team "+tc.team, func(t *testing.T) {
			prevTeam := confirm.TeamID
			confirm.TeamID = tc.team
			t.Cleanup(func() { confirm.TeamID = prevTeam })
			withKeyStore(t)
			removePinForTest(t)
			made := devRequirement("c")
			source := withKeyEngine(t, &made, nil)
			setEngine(t, source, made)
			writePin(t, testPlan())
			if err := os.Remove(keyEngineRecordPath()); err != nil {
				t.Fatal(err)
			}
			if ops, _ := platformApprovalInstallOps(""); (len(ops) == 1) != tc.wantOp {
				t.Errorf("no record: ops %+v, want an op: %v", ops, tc.wantOp)
			}
		})
	}
}

// The pin is the public key the provisioning child printed, whatever the
// plan carries: root takes no key material from the plan.
func TestThePinComesOnlyFromTheProvisioningChild(t *testing.T) {
	withKeyStore(t)
	removePinForTest(t)
	child := otherKey(t).Public().(ed25519.PublicKey)
	planted := otherKey(t).Public().(ed25519.PublicKey)
	var verbs []string
	withKeyChild(t, func(_ activation.AdminPlan, verb string) ([]byte, error) {
		verbs = append(verbs, verb)
		if verb == "provision" {
			return []byte(approvalsig.EncodePublicKey(child) + "\n"), nil
		}
		return nil, nil
	})
	op := activation.AdminOp{Kind: activation.AdminOpWriteApprovalPin, Args: map[string]string{
		"key_id": approvalsig.KeyID(planted), "public_key": approvalsig.EncodePublicKey(planted)}}
	if status, _, err := applyApprovalOp(op, testPlan()); err != nil || status != "applied" {
		t.Fatalf("write_approval_pin = %s %v", status, err)
	}
	got, err := readApprovalPinKey()
	if err != nil || !got.Equal(child) {
		t.Fatalf("pin = %v, %v; want the child's key", got, err)
	}
	if strings.Join(verbs, ",") != "provision,prune" {
		t.Fatalf("child verbs = %v; prune must come after the pin", verbs)
	}
	// A child that prints anything but one public key pins nothing.
	removePinForTest(t)
	withKeyChild(t, func(activation.AdminPlan, string) ([]byte, error) { return []byte("ed25519:short\n"), nil })
	if status, _, err := applyApprovalOp(activation.AdminOp{Kind: activation.AdminOpWriteApprovalPin}, testPlan()); err == nil || status != "failed" {
		t.Fatalf("a bad child output was pinned: %s", status)
	}
	if _, err := os.Lstat(devconfig.ApprovalKeyPinFor("darwin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a pin was written from a bad child output")
	}
}

// A planted item, under OpenBox's service with another account or under
// the pinned account itself, is never adopted and signs nothing.
func TestPlantedKeychainItemSignsNothing(t *testing.T) {
	st := withKeyStore(t)
	removePinForTest(t)
	writePin(t, testPlan())
	pub, err := readApprovalPinKey()
	if err != nil {
		t.Fatal(err)
	}
	planted := otherKey(t)
	st.plant("openbox", planted.Seed())
	st.plant(keyAccount(planted.Public().(ed25519.PublicKey)), planted.Seed())
	st.plant(keyAccount(pub), planted.Seed())
	msg := []byte(approvalMessagePrefix + "m")
	sig, err := storeSigner(readApprovalPinKey).Sign(msg)
	if err != nil || approvalsig.VerifyWith(pub, msg, sig) != nil {
		t.Fatalf("the pinned key with planted items beside it: %v", err)
	}
	if err := st.Delete(keyAccount(pub)); err != nil {
		t.Fatal(err)
	}
	st.plant(keyAccount(pub), planted.Seed())
	if _, err := storeSigner(readApprovalPinKey).Sign(msg); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("a planted key signed: %v", err)
	}
	// The install sees the pinned account occupied and asks nothing, but
	// the planted key still signs nothing; a fresh pin and item mend it.
	writePin(t, testPlan())
	if _, err := storeSigner(readApprovalPinKey).Sign(msg); err != nil {
		t.Fatalf("after a fresh provisioning: %v", err)
	}
}

// A failed Keychain add leaves the old item and the old pin as they were:
// nothing is deleted before the new pin stands.
func TestFailedKeychainAddKeepsTheOldKeyAndPin(t *testing.T) {
	st := withKeyStore(t)
	removePinForTest(t)
	writePin(t, testPlan())
	old, _ := readApprovalPinKey()
	st.addErr = errors.New("the Keychain refused the add")
	if status, _, err := applyApprovalOp(activation.AdminOp{Kind: activation.AdminOpWriteApprovalPin}, testPlan()); err == nil || status != "failed" {
		t.Fatalf("a failed add was applied: %s", status)
	}
	if now, err := readApprovalPinKey(); err != nil || !now.Equal(old) {
		t.Fatal("a failed add changed the pin")
	}
	if !st.only(t).Equal(old) {
		t.Fatal("a failed add lost the old item")
	}
	if _, err := storeSigner(readApprovalPinKey).Sign([]byte(approvalMessagePrefix + "m")); err != nil {
		t.Fatalf("the old key stopped signing: %v", err)
	}
}

// With the pin and its item in place, a re-run of init asks nothing; with the
// item gone, it asks for the administrator step.
func TestReinitAsksOnlyWhenThePinnedItemIsGone(t *testing.T) {
	st := withKeyStore(t)
	removePinForTest(t)
	if ops, err := platformApprovalInstallOps(""); err != nil || len(ops) != 1 || len(ops[0].Args) != 0 {
		t.Fatalf("no pin: ops %+v, %v", ops, err)
	}
	writePin(t, testPlan())
	if ops, err := platformApprovalInstallOps(""); err != nil || len(ops) != 0 {
		t.Fatalf("pin and item in place: ops %+v, %v", ops, err)
	}
	pub, _ := readApprovalPinKey()
	if err := st.Delete(keyAccount(pub)); err != nil {
		t.Fatal(err)
	}
	if ops, _ := platformApprovalInstallOps(""); len(ops) != 1 {
		t.Fatalf("item gone: ops %+v", ops)
	}
}

// Uninstall removes the pin in the administrator step first; the Keychain
// items go only when the developer's read-back finds the pin gone.
func TestUninstallRemovesThePinBeforeTheKeychainItems(t *testing.T) {
	st := withKeyStore(t)
	removePinForTest(t)
	writePin(t, testPlan())
	ops, err := approvalKeyRemoval()
	if err != nil || len(ops) != 1 || ops[0].Kind != activation.AdminOpRemoveApprovalPin {
		t.Fatalf("removal ops = %+v, %v", ops, err)
	}
	if accounts, _ := st.Accounts(); len(accounts) != 1 {
		t.Fatalf("the item was removed before the administrator step: %v", accounts)
	}
	// The administrator step did not run (declined): the item stays.
	if ok, _ := approvalOpConfirmed(ops[0]); ok {
		t.Fatal("the removal was confirmed with the pin still there")
	}
	if accounts, _ := st.Accounts(); len(accounts) != 1 {
		t.Fatalf("the item was removed while the pin stands: %v", accounts)
	}
	if _, err := os.Lstat(keyEngineRecordPath()); err != nil {
		t.Fatalf("the install recorded no engine for the key: %v", err)
	}
	if status, _, err := applyApprovalOp(ops[0], testPlan()); err != nil || status != "applied" {
		t.Fatalf("remove_approval_pin = %s %v", status, err)
	}
	if _, err := os.Lstat(keyEngineRecordPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record of the key's engine outlived the pin: %v", err)
	}
	if ok, detail := approvalOpConfirmed(ops[0]); !ok {
		t.Fatalf("removal not confirmed: %s", detail)
	}
	if accounts, _ := st.Accounts(); len(accounts) != 0 {
		t.Fatalf("items left after the confirmed removal: %v", accounts)
	}
}

// The provisioning child refuses to run as root, whose Keychain is not the
// developer's.
func TestKeyChildRefusesRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("runs as root only")
	}
	if err := platformApprovalKeyCommand("provision", &bytes.Buffer{}); err == nil {
		t.Fatal("provisioned as root")
	}
}

func unsafeBytes(p *byte, n int) []byte { return unsafe.Slice(p, n) }

// The approval key is made only with an engine signed with the hardened
// runtime and none of the entitlements that let another process run code in
// it, and only such a binary is named in its Keychain access list: without
// that, DYLD_INSERT_LIBRARIES or a debugger runs the agent's code as the
// binary the Keychain trusts. Nothing here reaches the Keychain: the access
// list is checked before the Security framework is loaded, and the check is
// called directly.
func TestApprovalKeyIsMadeOnlyWithAHardenedEngine(t *testing.T) {
	withKeyStore(t)
	removePinForTest(t)
	engine := devconfig.AdminEnginePath()
	for _, tc := range []struct{ name, flags, ents string }{
		{"no hardened runtime", "0x20002(adhoc,linker-signed)", ""},
		{"dyld variables", "0x10000(runtime)", entitlementsPlist("com.apple.security.cs.allow-dyld-environment-variables")},
		{"library validation off", "0x10000(runtime)", entitlementsPlist("com.apple.security.cs.disable-library-validation")},
		{"debuggable", "0x10000(runtime)", entitlementsPlist("com.apple.security.get-task-allow")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs := &engineCodesignFake{flags: tc.flags, ents: tc.ents}
			withEngineCheck(t, func(ctx context.Context, args ...string) ([]byte, []byte, error) {
				if args[0] == "--verify" {
					return nil, nil, nil // the requirement holds; only the runtime is at issue
				}
				return cs.run(ctx, args...)
			}, "ABCDE12345")
			noKeyChild(t)
			status, _, err := applyApprovalOp(activation.AdminOp{Kind: activation.AdminOpWriteApprovalPin}, testPlan())
			if err == nil || status != "failed" {
				t.Fatalf("the key was provisioned with an engine that has %s: %s", tc.name, status)
			}
			if _, err := os.Lstat(devconfig.ApprovalKeyPinFor("darwin")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a pin was written")
			}
			if err := checkAccessList([]string{engine}); err == nil {
				t.Fatalf("an engine with %s was named in the access list", tc.name)
			}
		})
	}
	cs := &engineCodesignFake{flags: "0x10000(runtime)",
		ents: entitlementsPlist("com.apple.security.network.client")}
	withEngineCheck(t, func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		if args[0] == "--verify" {
			return nil, nil, nil
		}
		return cs.run(ctx, args...)
	}, "ABCDE12345")
	if err := checkAccessList([]string{engine}); err != nil {
		t.Fatalf("a hardened engine was refused for the access list: %v", err)
	}
	writePin(t, testPlan())
}

// entitlementsPlist is codesign's --xml output granting name.
func entitlementsPlist(name string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" ` +
		`"https://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>` + name +
		`</key><true/></dict></plist>`
}
