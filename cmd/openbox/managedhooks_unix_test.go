//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

// The test user stands for root: the managed files a test writes, and the
// folders under its sentinel, are the test user's own. The tests' stand-in
// engines carry no OpenBox signature; the signature check is exercised on its
// own (managedhooks_darwin_test.go) with verifyEngineSignature put back.
func init() {
	devconfig.SetAdminOwnerForTest(func(string) bool { return true })
	verifyEngineCopy = func(string) error { return nil }
}

// An administrator-owned engine that stops being one (owned by the developer,
// or writable by other users) is not managed any more: status says so, and
// the next install puts an administrator-owned copy back.
func TestAnEngineTheDeveloperCanChangeIsNotManaged(t *testing.T) {
	for _, how := range []string{"writable by other users", "owned by the developer"} {
		t.Run(how, func(t *testing.T) {
			isolateStandaloneHome(t)
			isolateManaged(t)
			initStandalone(t, "codex")
			if state, _, _ := toolHookState("codex"); state != hookStateManaged {
				t.Fatalf("after the install: state = %s", state)
			}
			admin := devconfig.AdminEnginePath()
			if how == "writable by other users" {
				if err := os.Chmod(admin, 0o777); err != nil {
					t.Fatal(err)
				}
			} else {
				// The test user stands for root elsewhere; here only root counts,
				// and the engine is the test user's own.
				t.Cleanup(devconfig.SetAdminOwnerForTest(func(owner string) bool { return owner == "0" }))
			}
			state, path, detail := toolHookState("codex")
			if state != hookStateNeedsMigration || path != devconfig.ManagedHooksFileHere("codex").Path ||
				!strings.Contains(detail, "not the administrator-owned one") {
				t.Fatalf("state = %s at %s (%s), want needs_migration naming the engine", state, path, detail)
			}
			if got := statusToolState(t, "codex"); got == hookStateManaged {
				t.Error("status says managed")
			}
			if how == "writable by other users" {
				initStandalone(t, "codex")
				if fi, err := os.Stat(admin); err != nil || fi.Mode().Perm() != 0o755 {
					t.Errorf("the reinstall left the engine %v (%v)", fi.Mode(), err)
				}
				if state, _, _ := toolHookState("codex"); state != hookStateManaged {
					t.Errorf("after the reinstall: state = %s", state)
				}
			}
		})
	}
}

// The elevated step checks what it copies and where: a source that is a link,
// a folder, or owned by somebody other than the plan's owner, and a
// destination folder other users can write, are refused, and nothing is put
// where the hooks run.
func TestEngineInstallRefusesWhatItCannotTrust(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	dir := t.TempDir()
	real := filepath.Join(dir, "real", "openbox")
	writeEngineFile(t, real, "#!/bin/sh\n")
	link := filepath.Join(dir, "link", "openbox")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "folder", "openbox")
	writeEngineFile(t, filepath.Join(folder, "inside"), "x")
	for name, source := range map[string]string{"a link": link, "a folder": folder} {
		if err := applyEngine(source); err == nil {
			t.Errorf("a source that is %s was copied", name)
		}
	}
	// Owned by the test user, which is neither the plan's owner nor root here.
	ap := activation.AdminPlan{UID: os.Getuid() + 1, Purpose: activation.AdminPurposeInstallHooks,
		Ops: []activation.AdminOp{{Kind: activation.AdminOpInstallEngine, Args: map[string]string{"source": real}}}}
	restore := devconfig.SetAdminOwnerForTest(func(owner string) bool { return owner == "0" })
	err := applyHooksPlan(ap, func(activation.AdminOpResult) {})
	restore()
	if err == nil {
		t.Error("a source owned by another account was copied")
	}
	if _, err := os.Lstat(devconfig.AdminEnginePath()); !os.IsNotExist(err) {
		t.Fatalf("a refused source left an engine: %v", err)
	}

	bin := filepath.Dir(devconfig.AdminEnginePath())
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bin, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := applyEngine(real); err == nil {
		t.Error("an engine was copied into a folder other users can write")
	}
}

// The elevated side checks the engine the managed entries run: an
// administrator-owned engine that is a link, or that other users can write,
// is refused before any managed file is written, and a managed file that is a
// link is never written through.
func TestElevatedApplyRefusesWhatItCannotTrust(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	dir := t.TempDir()
	admin := devconfig.AdminEnginePath()
	plan := activation.AdminPlan{UID: os.Getuid(), Purpose: activation.AdminPurposeInstallHooks,
		Ops: []activation.AdminOp{{Kind: activation.AdminOpWriteManagedCodex}}}

	real := filepath.Join(dir, "real-openbox")
	writeEngineFile(t, real, "#!/bin/sh\n")
	if err := os.MkdirAll(filepath.Dir(admin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, admin); err != nil {
		t.Fatal(err)
	}
	if err := applyHooksPlan(plan, func(activation.AdminOpResult) {}); err == nil {
		t.Error("an administrator-owned engine that is a link was accepted")
	}
	if err := os.Remove(admin); err != nil {
		t.Fatal(err)
	}
	writeEngineFile(t, admin, "#!/bin/sh\n")
	if err := os.Chmod(admin, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := applyHooksPlan(plan, func(activation.AdminOpResult) {}); err == nil {
		t.Error("an administrator-owned engine other users can write was accepted")
	}
	if _, err := os.Stat(devconfig.ManagedHooksFileHere("codex").Path); !os.IsNotExist(err) {
		t.Errorf("a refused plan wrote the managed file: %v", err)
	}

	if err := os.Chmod(admin, 0o755); err != nil {
		t.Fatal(err)
	}
	managed := devconfig.ManagedHooksFileHere("codex").Path
	if err := os.MkdirAll(filepath.Dir(managed), 0o755); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(dir, "elsewhere.toml")
	if err := os.WriteFile(elsewhere, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, managed); err != nil {
		t.Fatal(err)
	}
	if err := applyHooksPlan(plan, func(activation.AdminOpResult) {}); err == nil {
		t.Error("the elevated step wrote through a link at the managed path")
	}
	if raw, _ := os.ReadFile(elsewhere); len(raw) != 0 {
		t.Error("the link's target was written")
	}
}

// A folder its group can write (root:admin 0775 on macOS, where the admin
// group holds the developer's own account) is no administrator-owned
// location: the folder itself, a folder above a managed file, and the
// engine's folder are all refused. A sticky folder (/tmp, 1777) is still
// accepted: nobody else can rename or remove what root put in it.
func TestAFolderItsGroupCanWriteIsNotAdministratorOwned(t *testing.T) {
	isolateManaged(t)
	dir := filepath.Join(t.TempDir(), "admin")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	check := func() error {
		return devconfig.CheckAdminDirChain(dir)
	}
	if err := check(); err != nil {
		t.Fatalf("a 0755 folder: %v", err)
	}
	if err := os.Chmod(dir, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil {
		t.Fatal("a 0775 folder was accepted")
	}
	if _, _, err := readManagedFile(filepath.Join(dir, "managed.json")); err == nil {
		t.Fatal("a file in a 0775 folder was read as administrator-owned")
	}
	if err := writeManagedFile(filepath.Join(dir, "sub", "managed.json"), []byte("{}")); err == nil {
		t.Fatal("a file was written below a 0775 folder")
	}
	if err := os.Chmod(dir, os.ModeSticky|0o777); err != nil {
		t.Fatal(err)
	}
	if err := check(); err != nil {
		t.Fatalf("a sticky folder: %v", err)
	}

	bin := filepath.Dir(devconfig.AdminEnginePath())
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bin, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := checkAdminEngineDir(bin); err == nil {
		t.Fatal("an engine folder its group can write was accepted")
	}
}
