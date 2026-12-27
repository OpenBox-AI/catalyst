//go:build !windows

package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/desktopapproval"
	"golang.org/x/term"
)

// adminOwner reports a uid an administrator-owned file or folder may have:
// root. It is devconfig's rule, the same one its checks read; a test, which
// cannot be root, stands in through devconfig.SetAdminOwnerForTest.
func adminOwner(uid int) bool { return devconfig.AdminOwner(strconv.Itoa(uid)) }

// canAdminister reports whether this account can become root here: on macOS
// a member of the admin group; elsewhere sudo decides.
var canAdminister = func() bool {
	if os.Geteuid() == 0 {
		return true
	}
	if runtime.GOOS != "darwin" {
		return true
	}
	u, err := user.Current()
	if err != nil {
		return false
	}
	groups, err := u.GroupIds()
	return err == nil && slices.Contains(groups, "80") // admin
}

// sudoPaths are where the system keeps sudo. PATH is never asked: a program
// earlier on it would be given the developer's password.
var sudoPaths = []string{"/usr/bin/sudo", "/run/wrappers/bin/sudo"}

func sudoPath() (string, error) {
	for _, path := range sudoPaths {
		if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
			return path, nil
		}
	}
	return "", errors.New("this system has no sudo at " + strings.Join(sudoPaths, " or "))
}

// adminApplyScript is what root runs from a terminal. The running CLI is
// usually ~/.local/bin/openbox, which the governed agent can replace while
// sudo asks for the password, so root copies it into a folder only root can
// change, checks the copy, and runs that.
//
// Arguments: the folder to work in, the CLI, its SHA-256, the code
// requirement it must meet (empty for none), then the CLI's own arguments.
const adminApplyScript = `set -eu
PATH=/usr/bin:/bin:/usr/sbin:/sbin
export PATH
umask 077
work=$1 exe=$2 want=$3 requirement=$4
shift 4
d=
# A shell that a signal kills skips its EXIT trap in dash, so a signal exits.
trap '[ -z "$d" ] || rm -rf "$d"' EXIT
trap 'exit 1' HUP INT TERM
d=$(mktemp -d "$work/openbox-admin.XXXXXX")
cp "$exe" "$d/openbox"
chmod 700 "$d/openbox"
if [ -x /usr/bin/shasum ]; then got=$(/usr/bin/shasum -a 256 < "$d/openbox"); else got=$(sha256sum < "$d/openbox"); fi
if [ "${got%% *}" != "$want" ]; then
  echo "error: $exe changed after you started it, so it was not run as an administrator" >&2
  exit 1
fi
if [ -n "$requirement" ]; then
  /usr/bin/codesign --verify --strict -R="$requirement" "$d/openbox"
fi
for lib in "${exe%/*}/libopenbox-relay.dylib" "${exe%/*}/../Resources/libopenbox-relay.dylib"; do
  if [ -f "$lib" ] && [ ! -L "$lib" ]; then cp -P "$lib" "$d/libopenbox-relay.dylib"; break; fi
done
"$d/openbox" "$@"
`

// adminApplyShell is the /bin/sh command line that applies plan as root with a
// checked copy of the running CLI.
func adminApplyShell(plan activation.AdminPlanRef) ([]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	digest, err := runningEngineDigest()
	if err != nil {
		return nil, fmt.Errorf("reading the running CLI: %w", err)
	}
	work, requirement := "/var/lib", ""
	if runtime.GOOS == "darwin" {
		work = "/private/tmp"
		// A development build has no team to require. Its hash still binds the
		// copy, and install_engine asks for the administrator's pin.
		if confirm.TeamIDLinked() {
			if requirement, err = confirm.EngineRequirement(""); err != nil {
				return nil, err
			}
		}
	}
	args := append([]string{"-c", adminApplyScript, "openbox-admin", work, exe, digest, requirement}, adminApplyArgs(plan)...)
	if plan.Purpose == activation.AdminPurposeUpdateEngine {
		// Root runs a copy, so it is told which package the plan's engine is from.
		args = append(args, "--desktop-bundle", exe)
	}
	return args, nil
}

// runningEngineDigest is the SHA-256 of the program this process runs. Linux
// names the running file itself, whatever has since been put at its path;
// macOS has only the path.
func runningEngineDigest() (string, error) {
	path := "/proc/self/exe"
	if runtime.GOOS != "linux" {
		var err error
		if path, err = os.Executable(); err != nil {
			return "", err
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum, err := fileSum(f)
	return hex.EncodeToString(sum), err
}

// elevateAdminApply applies plan as root with sudo, in the developer's own
// terminal. Without a terminal on macOS the desktop app's administrator
// dialog runs it instead.
func elevateAdminApply(a *app, plan activation.AdminPlanRef) (elevation, string) {
	in, isFile := a.stdin.(*os.File)
	if a.machine || !isFile || !term.IsTerminal(int(in.Fd())) {
		// The app's administrator dialog takes any administrator's name and
		// password, so an account outside the admin group can have IT approve
		// it there.
		if runtime.GOOS == "darwin" {
			return elevationNeedsApp, ""
		}
		return elevationNotAdmin, ""
	}
	// sudo in this terminal works only for an administrator of this machine.
	if !canAdminister() {
		return elevationNotAdmin, ""
	}
	sudo, err := sudoPath()
	if err != nil {
		return elevationFailed, err.Error()
	}
	shell, err := adminApplyShell(plan)
	if err != nil {
		return elevationFailed, err.Error()
	}
	fmt.Fprintln(a.stderr, "OpenBox installs its hooks in files only an administrator can change. sudo asks for your password:")
	cmd := exec.Command(sudo, append([]string{"-p", "Password for %u: ", "--", "/bin/sh"}, shell...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, a.stderr, a.stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return elevationFailed, fmt.Sprintf("the elevated step exited %d", exit.ExitCode())
		}
		return elevationFailed, err.Error()
	}
	return elevationApplied, ""
}

// adminApplyPrivileged refuses a hooks plan unless this process is root.
func (a *app) adminApplyPrivileged() error {
	if a.euid() != 0 {
		return errors.New("admin-apply must run as root, from `openbox init` or the OpenBox app's administrator step")
	}
	return nil
}

// checkAdminEngine requires the administrator-owned engine every managed hook
// runs to be a regular file, no link, owned by root, writable by root alone
// and executable, in a folder chain only root can change: the hooks run it
// for every governed call.
func checkAdminEngine() error {
	engine := devconfig.AdminEnginePath()
	if engine == "" {
		return errors.New("this system has no administrator-owned engine location")
	}
	if err := checkAdminEngineDir(filepath.Dir(engine)); err != nil {
		return err
	}
	fi, err := os.Lstat(engine)
	if err != nil {
		return fmt.Errorf("the administrator-owned engine %s: %w", engine, err)
	}
	if err := devconfig.CheckAdminFileInfo(engine, fi); err != nil {
		return err
	}
	if fi.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("the administrator-owned engine %s is not executable", engine)
	}
	return nil
}

// checkAdminEngineDir requires the engine's folder, and every folder above
// it, to be one only root can change.
func checkAdminEngineDir(dir string) error {
	if _, err := os.Lstat(dir); err != nil {
		return fmt.Errorf("the administrator-owned engine folder %s: %w", dir, err)
	}
	return checkAdminDirChain(dir, false)
}

// ensureAdminEngineDir creates the engine's folder root-owned and 0755 where
// it is missing, and checks the whole chain.
func ensureAdminEngineDir(dir string) error { return checkAdminDirChain(dir, true) }

// openEngineFile opens path for reading without following a link or
// blocking on a pipe, and returns what the open file is.
func openEngineFile(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// isLinkLike reports a link Lstat does not already show; none on Unix.
func isLinkLike(string) bool { return false }

// checkEngineSource accepts a file the install copies into the
// administrator-owned engine when the plan's owner or root owns it.
func checkEngineSource(f *os.File, fi os.FileInfo, ap activation.AdminPlan) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot read the owner of %s", f.Name())
	}
	if int(st.Uid) != ap.UID && !adminOwner(int(st.Uid)) {
		return fmt.Errorf("%s is owned by uid %d, not the plan's owner or root", f.Name(), st.Uid)
	}
	return nil
}

// checkAdminCopy accepts a file in the administrator-owned engine folder
// only when root owns it and nobody else can write it.
func checkAdminCopy(f *os.File, fi os.FileInfo) error {
	return devconfig.CheckAdminFileInfo(f.Name(), fi)
}

// verifyEngineCopy checks an engine in the administrator-owned folder: a
// copy before it is swapped into place, and the engine in place before the
// approval key is made with it. A seam so a test's unsigned stand-in can be
// copied.
var verifyEngineCopy = verifyEngineSignature

// verifyEngineCandidate checks an engine copy before it is put in place. On
// Linux, which has no code signatures, the copy must be the very program root
// is running, whose hash was taken from the CLI the developer started
// (adminApplyScript): a file the plan names, or one swapped in its place, is
// not installed. That does not show who published it. install.sh checks the
// release attestation when it downloads the CLI, and the install trusts the
// CLI as far as that.
var verifyEngineCandidate = func(path string) error {
	if runtime.GOOS == "linux" {
		return checkRunningEngine(path)
	}
	return verifyEngineCopy(path)
}

// checkRunningEngine requires the file at path to hold the program this
// process runs.
func checkRunningEngine(path string) error {
	want, err := runningEngineDigest()
	if err != nil {
		return fmt.Errorf("reading the running CLI: %w", err)
	}
	f, _, err := openEngineFile(path)
	if err != nil {
		return err
	}
	defer f.Close()
	got, err := fileSum(f)
	if err != nil {
		return err
	}
	if hex.EncodeToString(got) != want {
		return errors.New("refusing the engine: it is not the OpenBox CLI the administrator step runs")
	}
	return nil
}

// engineCodesign is the codesign the engine checks run; a seam so a test can
// stand in for the tool.
var engineCodesign confirm.Codesign = confirm.ExecCodesign

// engineCheckTimeout bounds the codesign runs of one engine check.
const engineCheckTimeout = time.Minute

// verifyEngineSignature requires, on macOS, the engine at path to carry a
// code signature that satisfies OpenBox's engine requirement (its signing
// team, or the development build an administrator pinned) and the hardened
// runtime with no entitlement that lets another process run code in it. The
// file checked is the one in the administrator-owned folder, which only root
// can change, so whatever the plan named as the source, and whatever the
// developer's account did to it meanwhile, only an engine OpenBox signed is
// put where the hooks run it.
//
// Linux has no code signatures, so there it proves nothing; see
// verifyEngineCandidate for what an install checks instead.
func verifyEngineSignature(path string) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	dev := ""
	if !confirm.TeamIDLinked() {
		var err error
		if dev, err = readDevEngineFlag(); err != nil {
			return err
		}
	}
	return verifyEngineWithPin(path, dev)
}

func verifyDesktopEngineSource(path string) error {
	if confirm.TeamIDLinked() {
		return verifyEngineWithPin(path, "")
	}
	ctx, cancel := context.WithTimeout(context.Background(), engineCheckTimeout)
	defer cancel()
	if _, stderr, err := engineCodesign(ctx, "--verify", "--strict", path); err != nil {
		return fmt.Errorf("the bundled engine signature could not be verified: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return confirm.CheckHardenedRuntime(ctx, engineCodesign, path)
}

func verifyEngineWithPin(path, dev string) error {
	req, err := confirm.EngineRequirement(dev)
	if errors.Is(err, confirm.ErrEngineNotPinned) {
		return fmt.Errorf("%w, so it cannot tell OpenBox's engine from another program and installs none; "+
			"install a signed OpenBox release, or, for a source build, have an administrator pin it in %s "+
			"(see Development builds in docs/getting-started.md)", err, devconfig.AdminDevEngineFlagPath())
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), engineCheckTimeout)
	defer cancel()
	if err := confirm.VerifyRequirement(ctx, engineCodesign, path, req); err != nil {
		return fmt.Errorf("refusing the engine: %w", err)
	}
	if err := confirm.CheckHardenedRuntime(ctx, engineCodesign, path); err != nil {
		return fmt.Errorf("refusing the engine: %w", err)
	}
	return nil
}

// runAsPlanOwner makes cmd, an engine's version run, run as the plan's owner
// when this process is root, with that account's primary group and no other:
// on Linux the engine is whatever the developer's install put on their PATH,
// and nothing it runs gets root from that. Run by anyone else, cmd keeps this
// process's own account.
func runAsPlanOwner(cmd *exec.Cmd, ap activation.AdminPlan) error {
	if os.Geteuid() != 0 {
		return nil
	}
	if ap.UID <= 0 {
		return errors.New("the plan's owner is not a user account")
	}
	gid, err := planOwnerGID(ap)
	if err != nil {
		return fmt.Errorf("the plan owner's group: %w", err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(ap.UID), Gid: gid, Groups: []uint32{}}}
	return nil
}

// planOwnerGID is the plan owner's primary group, or, for an account the
// system's user database does not list here, the group of the plan file
// they own.
func planOwnerGID(ap activation.AdminPlan) (uint32, error) {
	if u, err := user.LookupId(strconv.Itoa(ap.UID)); err == nil {
		if gid, err := strconv.ParseUint(u.Gid, 10, 32); err == nil {
			return uint32(gid), nil
		}
	}
	fi, err := os.Lstat(ap.Path)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != ap.UID {
		return 0, fmt.Errorf("cannot read the group of the plan %s", ap.Path)
	}
	return st.Gid, nil
}

// badExecutable reports an engine the system cannot run at all (not a
// program for this machine).
func badExecutable(err error) bool { return errors.Is(err, syscall.ENOEXEC) }

// engineProbeEnv is the whole environment of an engine's version run.
func engineProbeEnv(scratch string) []string {
	return append(engineProbeBaseEnv(scratch), "PATH=/usr/bin:/bin:/usr/sbin:/sbin")
}

// readDevEngineFlag reads the code directory hash an administrator pinned for
// a development engine, "" when there is no pin. The pin must be a regular
// file root owns, in a folder chain only root can change, that nobody else
// can write: the governed agent runs as the developer and must not be able to
// make one.
func readDevEngineFlag() (string, error) {
	path := devconfig.AdminDevEngineFlagPath()
	if path == "" {
		return "", nil
	}
	raw, ok, err := readManagedFile(path)
	if err != nil {
		return "", fmt.Errorf("the development engine pin: %w", err)
	}
	if !ok {
		return "", nil
	}
	hash := strings.ToLower(strings.TrimSpace(string(raw)))
	if !confirm.ValidCDHash(hash) {
		return "", fmt.Errorf("the development engine pin %s holds no code directory hash (40 hex digits)", path)
	}
	return hash, nil
}

// removeLater removes what could not be removed now; on Unix nothing is
// held open against removal, so it is an error.
func removeLater(path string) error { return fmt.Errorf("could not remove %s", path) }

// prepareApprovalOp readies what an approval-key operation needs; nothing on
// Unix.
func prepareApprovalOp(activation.AdminOp) error { return nil }

// readManagedFile reads a managed file as root. An absent file is empty; a
// link, a non-regular file, a file not owned by root, or one other users can
// write is refused: it would be no administrator-owned location.
func readManagedFile(path string) ([]byte, bool, error) {
	if err := checkAdminDirChain(filepath.Dir(path), false); err != nil {
		return nil, false, err
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if err := devconfig.CheckAdminFileInfo(path, fi); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	raw := make([]byte, maxManagedFile+1)
	n, err := f.Read(raw)
	if err != nil && n == 0 && fi.Size() > 0 {
		return nil, false, err
	}
	if n > maxManagedFile {
		return nil, false, fmt.Errorf("%s is larger than %d bytes", path, maxManagedFile)
	}
	return raw[:n], true, nil
}

// writeManagedFile writes data to path as root, 0644 and root-owned, through
// a temporary file in the same folder, creating the folder (0755) when it is
// missing.
func writeManagedFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := checkAdminDirChain(dir, true); err != nil {
		return err
	}
	return hookflow.AtomicWriteFile(path, data, 0o644)
}

// checkAdminDirChain requires dir, and every folder above it, to be an
// administrator-owned real folder (devconfig.CheckAdminDirChain, the one
// implementation of that rule), creating dir (and missing parents) root's and
// 0755 when create is set. A dir that does not exist passes when create is
// not set: there is nothing in it to trust or to read. A folder another user
// owns or can write, at any level, could have the file swapped under the
// write.
func checkAdminDirChain(dir string, create bool) error {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if !create {
			return nil
		}
		if err := checkAdminDirChain(filepath.Dir(dir), true); err != nil {
			return err
		}
		if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return devconfig.CheckAdminDirChain(dir)
}

func desktopEngineVerifier(staged, pin string) (func(string) error, func() error, error) {
	commit := func() error { return nil }
	if runtime.GOOS != "darwin" {
		return nil, nil, errors.New("Desktop engine updates are unavailable on this system")
	}
	if err := checkDesktopApprovalIdentity(staged); err != nil {
		return nil, nil, err
	}
	verify := verifyEngineCopy
	if confirm.TeamIDLinked() {
		if pin != "" {
			return nil, nil, errors.New("a signed release cannot change the development pin")
		}
	} else {
		if pin == "" {
			return nil, nil, errors.New("the approved Desktop development engine has no staged identity")
		}
		verify = func(path string) error { return verifyEngineWithPin(path, pin) }
		commit = func() error {
			return writeManagedFile(devconfig.AdminDevEngineFlagPath(), []byte(pin+"\n"))
		}
	}
	if err := verify(staged); err != nil {
		return nil, nil, err
	}
	return desktopCandidateVerifier(staged, func(candidate string) error {
		if err := checkDesktopApprovalIdentity(candidate); err != nil {
			return err
		}
		return verify(candidate)
	}), commit, nil
}

func verifyPlatformDesktopCompanion(dest, candidate string) error {
	ctx, cancel := context.WithTimeout(context.Background(), engineCheckTimeout)
	defer cancel()
	switch filepath.Base(dest) {
	case confirm.Binary:
		return verifyHelper(ctx, candidate)
	case approvalAppBundle:
		return confirm.VerifyRequirement(ctx, engineCodesign, candidate, desktopapproval.DialogSigningRequirement())
	}
	return nil
}

func restoreDesktopApprovalService() (func() error, error) { return nil, nil }
