//go:build !windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
)

// The test user stands for root: the managed files a test writes, and the
// folders under its sentinel, are the test user's own. The tests' stand-in
// engines carry no OpenBox signature; the signature check is exercised on its
// own (managedhooks_darwin_test.go) with verifyEngineSignature put back.
func init() {
	devconfig.SetAdminOwnerForTest(func(string) bool { return true })
	verifyEngineCopy = func(string) error { return nil }
	if runtime.GOOS == "linux" {
		verifyEngineCandidate = verifyEngineCopy
	}
}

// runAdminApplyShell runs the root script as this account, with stand-ins for
// the CLI and sudo, and returns what the CLI was given.
func runAdminApplyShell(t *testing.T, args []string) (string, error) {
	t.Helper()
	cmd := exec.Command("/bin/sh", args...)
	// A program the agent put first on PATH must not be reached.
	planted := t.TempDir()
	for _, tool := range []string{"cp", "mktemp", "chmod", "rm", "shasum", "sha256sum", "codesign"} {
		writeEngineFile(t, filepath.Join(planted, tool), "#!/bin/sh\necho planted "+tool+"\nexit 0\n")
	}
	cmd.Env = []string{"PATH=" + planted + ":/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if strings.Contains(string(out), "planted") {
		t.Fatalf("the root script ran a tool from PATH:\n%s", out)
	}
	return string(out), err
}

// Root runs a copy of the CLI that started the step, checked where only root
// can change it, and never the file in the developer's home. The file being
// replaced while sudo asks for the password stops the step.
func TestTheRootStepRunsOnlyTheCLIThatStartedIt(t *testing.T) {
	plan := activation.AdminPlanRef{Path: "/home/dev/.openbox/admin/plan-1.json", SHA256: strings.Repeat("a", 64), Purpose: activation.AdminPurposeInstallHooks}
	shell, err := adminApplyShell(plan)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	digest, err := runningEngineDigest()
	if err != nil {
		t.Fatal(err)
	}
	if shell[4] != self || shell[5] != digest || !slices.Equal(shell[7:], adminApplyArgs(plan)) {
		t.Fatalf("command line = %q", shell[2:])
	}

	// A folder with a space, as the app's can have.
	home, work := filepath.Join(t.TempDir(), "my home"), t.TempDir()
	exe := filepath.Join(home, "openbox")
	writeEngineFile(t, exe, "#!/bin/sh\necho \"ran $0\"\nfor a in \"$@\"; do echo \"<$a>\"; done\nls \"$(dirname \"$0\")\"\n")
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	writeEngineFile(t, filepath.Join(home, "libopenbox-relay.dylib"), "library")
	sum := sha256.Sum256(raw)
	shell[3], shell[4], shell[5], shell[6] = work, exe, hex.EncodeToString(sum[:]), ""
	out, err := runAdminApplyShell(t, shell)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.HasPrefix(out, "ran "+work+"/openbox-admin.") || !strings.Contains(out, "<--purpose>\n<install_hooks>\n") ||
		!strings.Contains(out, "libopenbox-relay.dylib") {
		t.Fatalf("the copy did not run with the plan's arguments:\n%s", out)
	}

	writeEngineFile(t, exe, "#!/bin/sh\necho ran the replacement\n")
	out, err = runAdminApplyShell(t, shell)
	if err == nil || strings.Contains(out, "ran the replacement") || !strings.Contains(out, "changed after you started it") {
		t.Fatalf("a replaced CLI: %v\n%s", err, out)
	}
	if left, _ := os.ReadDir(work); len(left) != 0 {
		t.Fatalf("the step left %v behind", left)
	}
}

// Ctrl-C or a closed terminal must not leave a copy of the CLI in the
// administrator's folder. dash, the /bin/sh of Debian and Ubuntu, runs no EXIT
// trap when a signal kills it.
func TestAStoppedRootStepLeavesNothingBehind(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "openbox")
	for _, sh := range []string{"/bin/sh", "/bin/dash"} {
		if _, err := os.Stat(sh); err != nil {
			continue
		}
		for _, signal := range []string{"HUP", "INT", "TERM"} {
			t.Run(filepath.Base(sh)+" "+signal, func(t *testing.T) {
				body := "#!/bin/sh\necho started\nkill -" + signal + " $PPID\n"
				writeEngineFile(t, exe, body)
				sum, work := sha256.Sum256([]byte(body)), t.TempDir()
				out, err := exec.Command(sh, "-c", adminApplyScript, "openbox-admin", work, exe, hex.EncodeToString(sum[:]), "").CombinedOutput()
				if err == nil || !strings.Contains(string(out), "started") {
					t.Fatalf("the step was not stopped while the CLI ran: %v\n%s", err, out)
				}
				if left, _ := os.ReadDir(work); len(left) != 0 {
					t.Fatalf("the step left %v behind", left)
				}
			})
		}
	}
}

func TestTheRootStepRequiresTheReleaseSignature(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("code signatures are macOS only")
	}
	previous := confirm.TeamID
	t.Cleanup(func() { confirm.TeamID = previous })
	confirm.TeamID = "ABCDE12345"
	shell, err := adminApplyShell(activation.AdminPlanRef{Purpose: activation.AdminPurposeUpdateEngine})
	if err != nil {
		t.Fatal(err)
	}
	if want := `identifier "ai.openbox.cli" and anchor apple generic and certificate leaf[subject.OU] = "ABCDE12345"`; shell[6] != want {
		t.Fatalf("requirement = %q", shell[6])
	}
	if self, _ := os.Executable(); !slices.Equal(shell[len(shell)-2:], []string{"--desktop-bundle", self}) {
		t.Fatalf("an engine update does not name its package: %q", shell[7:])
	}
	// The right bytes without the signature do not run.
	shell[3] = t.TempDir()
	if out, err := runAdminApplyShell(t, shell); err == nil {
		t.Fatalf("an unsigned CLI ran as the administrator:\n%s", out)
	}
}

func TestSudoIsNeverLookedUpOnPATH(t *testing.T) {
	previous := sudoPaths
	t.Cleanup(func() { sudoPaths = previous })
	for _, path := range sudoPaths {
		if !filepath.IsAbs(path) {
			t.Errorf("%s is not a fixed path", path)
		}
	}
	bin := t.TempDir()
	writeEngineFile(t, filepath.Join(bin, "sudo"), "#!/bin/sh\n")
	t.Setenv("PATH", bin)
	sudoPaths = []string{filepath.Join(t.TempDir(), "sudo")}
	if got, err := sudoPath(); err == nil {
		t.Fatalf("sudo = %s", got)
	}
}

// Without code signatures the engine that is installed must be the program
// the administrator step runs.
func TestAnotherProgramIsNotInstalledAsTheEngine(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRunningEngine(self); err != nil {
		t.Errorf("the running program was refused: %v", err)
	}
	other := filepath.Join(t.TempDir(), "openbox")
	writeEngineFile(t, other, "#!/bin/sh\nexit 0\n")
	if err := checkRunningEngine(other); err == nil {
		t.Error("another program was accepted")
	}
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
