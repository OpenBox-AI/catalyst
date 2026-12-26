//go:build windows

package main

import (
	"crypto/sha1"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"golang.org/x/sys/windows"
)

// windowsAllowTestRoot, set to "1" at link time, accepts a signature whose
// chain ends in an untrusted root (a test certificate), for the developer's
// handoff run on a machine without a release certificate. The signer pin is
// still required. Never set for a release.
var windowsAllowTestRoot = ""

// elevateAdminApply verifies this binary, then runs it elevated with the UAC
// prompt: `openbox admin-apply --plan <plan>`. Windows has no pre-elevation
// script that could copy and re-verify the binary, so it must sit under
// Program Files, where only an administrator can replace it; a verified file
// in a folder the developer can write could be swapped before it runs.
func elevateAdminApply(a *app, plan string) (elevation, string) {
	exe, err := os.Executable()
	if err != nil {
		return elevationFailed, err.Error()
	}
	if err := verifySelfForElevation(exe); err != nil {
		return elevationFailed, err.Error()
	}
	params := `admin-apply --plan "` + plan + `"`
	switch out := runElevated(exe, params); out.outcome {
	case "ok":
		return elevationApplied, ""
	case "cancelled":
		if !tokenIsAdmin() {
			return elevationNotAdmin, ""
		}
		return elevationDeclined, ""
	default:
		return elevationFailed, out.detail
	}
}

// adminApplyPrivileged refuses a hooks plan unless this process is elevated
// and is itself the verified, pinned binary under Program Files, checked
// before the plan is read, so a binary started elevated by some other route
// still stops.
func (a *app) adminApplyPrivileged() error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("admin-apply must run elevated, from `openbox init` or the OpenBox app")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return verifySelfForElevation(exe)
}

func verifyDesktopEngineSource(exe string) error {
	if err := verifySelfForElevation(exe); err != nil {
		return err
	}
	if err := devconfig.CheckAdminDirChain(filepath.Dir(exe)); err != nil {
		return err
	}
	if err := devconfig.CheckAdminFile(exe); err != nil {
		return err
	}
	for dir := filepath.Dir(exe); underProgramFiles(dir); dir = filepath.Dir(dir) {
		if err := checkAdminOnlyNamed(dir); err != nil {
			return err
		}
	}
	return checkAdminOnlyNamed(exe)
}

func verifySelfForElevation(exe string) error {
	if !underProgramFiles(exe) {
		return fmt.Errorf("%s is not under Program Files; only a copy there can be raised to administrator safely. "+
			"Install OpenBox for all users, or use the OpenBox app", exe)
	}
	return verifyPinnedSigner(exe)
}

// HRESULTs WinVerifyTrust returns (winerror.h).
const (
	trustENoSignature       = 0x800B0100
	trustEBadDigest         = 0x80096010
	trustESubjectNotTrusted = 0x800B0004
	trustEExplicitDistrust  = 0x800B0111
	certEUntrustedRoot      = 0x800B0109
	certEChaining           = 0x800B010A
	certEExpired            = 0x800B0101
	certERevoked            = 0x800B010C
	cryptERevocationOffline = 0x80092013
	cryptENoRevocationCheck = 0x80092012
)

var (
	wintrust            = windows.NewLazySystemDLL("wintrust.dll")
	procTrustProvider   = wintrust.NewProc("WTHelperProvDataFromStateData")
	procTrustSigner     = wintrust.NewProc("WTHelperGetProvSignerFromChain")
	shell32             = windows.NewLazySystemDLL("shell32.dll")
	procShellExecuteExW = shell32.NewProc("ShellExecuteExW")
)

func verifyPinnedSigner(path string) error {
	return evaluateSignature(verifySignature(path), windowsSignerThumbprint, windowsSelfSignedSHA256, windowsAllowTestRoot == "1")
}

// verifySignature asks Windows whether path carries a valid Authenticode
// signature, checking revocation over the whole chain, then reads the signer
// certificate so the caller can pin it.
func verifySignature(path string) sigFacts {
	f := sigFacts{Path: path}
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		f.Status, f.Detail = "error", err.Error()
		return f
	}
	fileInfo := &windows.WinTrustFileInfo{Size: uint32(unsafe.Sizeof(windows.WinTrustFileInfo{})), FilePath: p16}
	data := &windows.WinTrustData{
		Size:                            uint32(unsafe.Sizeof(windows.WinTrustData{})),
		UIChoice:                        windows.WTD_UI_NONE,
		RevocationChecks:                windows.WTD_REVOKE_WHOLECHAIN,
		UnionChoice:                     windows.WTD_CHOICE_FILE,
		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(fileInfo),
		StateAction:                     windows.WTD_STATEACTION_VERIFY,
	}
	verr := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, data)
	defer func() {
		data.StateAction = windows.WTD_STATEACTION_CLOSE
		_ = windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, data)
		runtime.KeepAlive(fileInfo)
		runtime.KeepAlive(p16)
	}()
	f.Status, f.Detail = classifyTrust(verr)
	if f.Status == "trusted" || f.Status == "untrusted_root" {
		der, selfSigned := signerCertificate(data.StateData, verr)
		if len(der) == 0 {
			f.Status, f.Detail = "error", "could not identify the Authenticode signer verified by Windows"
			return f
		}
		f.Thumbprint = fmt.Sprintf("%X", sha1.Sum(der))
		if selfSigned {
			f.SelfSignedSHA256 = selfSignedCodeSigner(der)
		}
	}
	return f
}

func classifyTrust(err error) (status, detail string) {
	if err == nil {
		return "trusted", ""
	}
	code := uint32(0)
	if errno, ok := err.(syscall.Errno); ok {
		code = uint32(errno)
	}
	detail = fmt.Sprintf("0x%08X %v", code, err)
	switch code {
	case trustENoSignature:
		return "unsigned", detail
	case trustEBadDigest:
		return "altered", detail
	case certEUntrustedRoot, certEChaining:
		return "untrusted_root", detail
	case cryptERevocationOffline, cryptENoRevocationCheck:
		return "revocation_unknown", detail
	case trustESubjectNotTrusted, trustEExplicitDistrust, certEExpired, certERevoked:
		return "untrusted", detail
	}
	return "error", detail
}

// CRYPT_PROVIDER_SGNR from wintrust.h. The provider owns this structure
// and the certificate chain until WTD_STATEACTION_CLOSE.
type trustProviderSigner struct {
	size               uint32
	verifyAsOf         windows.Filetime
	certCount          uint32
	certs              uintptr
	signerType         uint32
	signerInfo         uintptr
	signerError        uint32
	counterSignerCount uint32
	counterSigners     uintptr
	chain              *windows.CertChainContext
}

// Read the signer from the same WinVerifyTrust operation that checked the
// file digest. Reopening the file and looking up a certificate by serial
// number can select a different certificate from the one Windows verified.
func signerCertificate(state windows.Handle, trustErr error) ([]byte, bool) {
	if state == 0 || procTrustProvider.Find() != nil || procTrustSigner.Find() != nil {
		return nil, false
	}
	provider, _, _ := procTrustProvider.Call(uintptr(state))
	if provider == 0 {
		return nil, false
	}
	addr, _, _ := procTrustSigner.Call(provider, 0, 0, 0)
	signer := *(**trustProviderSigner)(unsafe.Pointer(&addr))
	if signer == nil || uintptr(signer.size) < unsafe.Sizeof(*signer) || signer.chain == nil {
		return nil, false
	}
	chain := signer.chain
	if chain.ChainCount == 0 || chain.Chains == nil || *chain.Chains == nil {
		return nil, false
	}
	primary := *chain.Chains
	if primary.NumElements == 0 || primary.Elements == nil || *primary.Elements == nil {
		return nil, false
	}
	leaf := (*primary.Elements).CertContext
	if leaf == nil || leaf.EncodedCert == nil || leaf.Length == 0 {
		return nil, false
	}
	// Only an otherwise valid, single-certificate chain can qualify for
	// the self-signed release pin. Never accept a missing issuer, another
	// trust failure, or an additional error hidden by the top-level status.
	selfSigned := chain.ChainCount == 1 && primary.NumElements == 1 &&
		((trustErr == nil && chain.TrustStatus.ErrorStatus == 0) ||
			(trustErr == syscall.Errno(certEUntrustedRoot) &&
				chain.TrustStatus.ErrorStatus == windows.CERT_TRUST_IS_UNTRUSTED_ROOT))
	return unsafe.Slice(leaf.EncodedCert, leaf.Length), selfSigned
}

// underProgramFiles reports path below a Program Files folder, where only an
// administrator can replace a file.
func underProgramFiles(path string) bool {
	p := strings.ToLower(filepath.Clean(path))
	for _, id := range []*windows.KNOWNFOLDERID{windows.FOLDERID_ProgramFiles, windows.FOLDERID_ProgramFilesX86} {
		root, err := windows.KnownFolderPath(id, 0)
		if err != nil {
			continue
		}
		if strings.HasPrefix(p, strings.ToLower(filepath.Clean(root))+`\`) {
			return true
		}
	}
	return false
}

// tokenIsAdmin reports an account that can approve the UAC prompt itself: an
// administrator, elevated or filtered.
func tokenIsAdmin() bool {
	token := windows.GetCurrentProcessToken()
	if token.IsElevated() {
		return true
	}
	if linked, err := token.GetLinkedToken(); err == nil {
		defer linked.Close()
		if sid, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid); err == nil {
			if in, err := linked.IsMember(sid); err == nil && in {
				return true
			}
		}
	}
	return false
}

type elevated struct {
	outcome, detail string
}

// shellExecuteInfo is SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	cbSize       uint32
	fMask        uint32
	hwnd         windows.Handle
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     windows.Handle
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    windows.Handle
	dwHotKey     uint32
	hIcon        windows.Handle
	hProcess     windows.Handle
}

const (
	seeMaskNoCloseProcess = 0x00000040
	seeMaskNoAsync        = 0x00000100
	swHide                = 0
)

// runElevated raises file with the "runas" verb (the UAC prompt) and waits
// up to ten minutes for the administrator step. A declined prompt is ERROR_CANCELLED.
func runElevated(file, params string) elevated {
	const timeout = 10 * time.Minute
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	_ = windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE)
	defer windows.CoUninitialize()

	verb, _ := windows.UTF16PtrFromString("runas")
	f16, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return elevated{"error", err.Error()}
	}
	p16, err := windows.UTF16PtrFromString(params)
	if err != nil {
		return elevated{"error", err.Error()}
	}
	dir16, _ := windows.UTF16PtrFromString(filepath.Dir(file))
	sei := shellExecuteInfo{fMask: seeMaskNoCloseProcess | seeMaskNoAsync, lpVerb: verb, lpFile: f16,
		lpParameters: p16, lpDirectory: dir16, nShow: swHide}
	sei.cbSize = uint32(unsafe.Sizeof(sei))
	r, _, e := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	runtime.KeepAlive(&sei)
	if r == 0 {
		if errno, ok := e.(syscall.Errno); ok && errno == windows.ERROR_CANCELLED {
			return elevated{"cancelled", "the UAC prompt was declined"}
		}
		return elevated{"error", fmt.Sprintf("ShellExecuteEx failed: %v", e)}
	}
	if sei.hProcess == 0 {
		return elevated{"error", "ShellExecuteEx returned no process handle"}
	}
	defer windows.CloseHandle(sei.hProcess)
	ev, err := windows.WaitForSingleObject(sei.hProcess, uint32(timeout.Milliseconds()))
	if err != nil {
		return elevated{"error", err.Error()}
	}
	if ev == uint32(windows.WAIT_TIMEOUT) {
		return elevated{"error", "the elevated step did not finish in time"}
	}
	var code uint32
	if err := windows.GetExitCodeProcess(sei.hProcess, &code); err != nil {
		return elevated{"error", err.Error()}
	}
	if code != 0 {
		return elevated{"failed", fmt.Sprintf("the elevated step exited %d", code)}
	}
	return elevated{"ok", ""}
}

func isReparsePoint(path string) bool {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	attrs, err := windows.GetFileAttributes(p16)
	return err == nil && attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// checkAdminEngine requires the administrator-owned engine every managed hook
// runs to be a regular file, no link, owned by an administrator and writable
// by administrators alone, in a folder only they can change: the hooks run it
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
	if isReparsePoint(engine) || !fi.Mode().IsRegular() {
		return fmt.Errorf("the administrator-owned engine %s is a link or not a regular file", engine)
	}
	return checkAdminOnlyNamed(engine)
}

// checkAdminEngineDir requires the engine's folder to be no link, owned by an
// administrator and writable by administrators alone.
func checkAdminEngineDir(dir string) error {
	if _, err := os.Lstat(dir); err != nil {
		return fmt.Errorf("the administrator-owned engine folder %s: %w", dir, err)
	}
	if err := checkAdminDir(dir, false); err != nil {
		return err
	}
	return checkAdminOnlyNamed(dir)
}

// checkAdminOnlyNamed requires path to be owned by an administrator and its
// access list to let nobody else change it.
func checkAdminOnlyNamed(path string) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("reading the owner and permissions of %s: %w", path, err)
	}
	return checkAdminOnly(path, sd)
}

// checkAdminOnly is checkAdminOnlyNamed on a security descriptor already read.
func checkAdminOnly(path string, sd *windows.SECURITY_DESCRIPTOR) error {
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if !devconfig.AdminOwner(owner.String()) {
		return fmt.Errorf("%s is owned by %s, not an administrator", path, owner)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if dacl == nil {
		return fmt.Errorf("%s has no access list, so every account can change it", path)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		if !devconfig.AdminOwner(sid) && uint32(ace.Mask)&nonAdminWriteRights != 0 {
			return fmt.Errorf("%s lets %s change it, so it is no administrator-owned location", path, sid)
		}
	}
	return nil
}

// nonAdminWriteRights are the rights that let an account change a file or a
// folder's contents, or who may.
const nonAdminWriteRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
	windows.FILE_WRITE_ATTRIBUTES | 0x40 /* FILE_DELETE_CHILD */ | windows.DELETE | windows.WRITE_DAC |
	windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL

// ensureAdminEngineDir creates the engine's folder with a protected access
// list (administrators in full control, users reading and running), or puts
// that list on the existing administrator-owned folder.
func ensureAdminEngineDir(dir string) error {
	return ensureProtectedAdminDir(dir, protectedDirSDDL(sddlUsersReadExecute))
}

// ensureProtectedAdminDir creates dir with the protected access list sddl,
// or, when it exists, requires it to be no link and owned by an
// administrator (a standard user can create a folder under ProgramData, and
// one they made first must not hold what root writes) and puts sddl on it.
func ensureProtectedAdminDir(dir, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if err := checkAdminDir(filepath.Dir(dir), true); err != nil {
			return err
		}
		p16, err := windows.UTF16PtrFromString(dir)
		if err != nil {
			return err
		}
		sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
		if err := windows.CreateDirectory(p16, sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return fmt.Errorf("creating %s: %w", dir, err)
		}
	} else if err != nil {
		return err
	}
	if err := checkAdminDir(dir, false); err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("protecting %s: %w", dir, err)
	}
	return nil
}

// openEngineFile opens path for reading without following a link, and
// returns what the open file is.
func openEngineFile(path string) (*os.File, os.FileInfo, error) {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, nil, err
	}
	h, err := windows.CreateFile(p16, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("opening %s: %w", path, err)
	}
	f := os.NewFile(uintptr(h), path)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		f.Close()
		return nil, nil, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		f.Close()
		return nil, nil, fmt.Errorf("%s is a link or not a regular file", path)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// isLinkLike reports a reparse point (a junction or symbolic link) Lstat may
// not show as a link.
func isLinkLike(path string) bool { return isReparsePoint(path) }

// checkEngineSource accepts a file the install copies into the
// administrator-owned engine when the plan's owner or an administrator owns
// it.
func checkEngineSource(f *os.File, _ os.FileInfo, ap activation.AdminPlan) error {
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("reading the owner of %s: %w", f.Name(), err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if !strings.EqualFold(owner.String(), ap.SID) && !devconfig.AdminOwner(owner.String()) {
		return fmt.Errorf("%s is owned by %s, not the plan's owner or an administrator", f.Name(), owner)
	}
	return nil
}

// checkAdminCopy accepts a file in the administrator-owned engine folder
// only when an administrator owns it and nobody else can change it.
func checkAdminCopy(f *os.File, _ os.FileInfo) error {
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("reading the owner and permissions of %s: %w", f.Name(), err)
	}
	return checkAdminOnly(f.Name(), sd)
}

// verifyEngineCopy requires a copied engine to carry the pinned Authenticode
// signature before it is put where the hooks, and the approval service, run
// it. A seam so a test's unsigned stand-in can be copied.
var verifyEngineCopy = verifyPinnedSigner

// runAsPlanOwner leaves an engine's version run elevated, without a window:
// an elevated step holds no token of the plan's owner to drop to. What it
// runs is an engine in the administrator-only folder that carries the pinned
// Authenticode signature (verifyEngineCopy, checked first), whose version
// the developer's account cannot stop or change.
func runAsPlanOwner(cmd *exec.Cmd, _ activation.AdminPlan) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return nil
}

// badExecutable reports an engine Windows cannot run at all (not a program,
// or one for another machine).
func badExecutable(err error) bool {
	return errors.Is(err, windows.ERROR_BAD_EXE_FORMAT) || errors.Is(err, windows.ERROR_EXE_MACHINE_TYPE_MISMATCH)
}

// engineProbeEnv is the whole environment of an engine's version run, with
// SystemRoot read from Windows itself, never from an environment the
// developer's account can set.
func engineProbeEnv(scratch string) []string {
	env := append(engineProbeBaseEnv(scratch), "USERPROFILE="+scratch, "APPDATA="+scratch,
		"LOCALAPPDATA="+scratch, "TEMP="+scratch, "TMP="+scratch)
	if root, err := windows.GetSystemWindowsDirectory(); err == nil {
		env = append(env, "SystemRoot="+root)
	}
	return env
}

// removeLater has Windows remove path at the next restart: a running engine
// cannot be deleted.
func removeLater(path string) error {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(p16, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT); err != nil {
		return fmt.Errorf("scheduling %s for removal: %w", path, err)
	}
	return nil
}

// prepareApprovalOp readies what an approval-key operation needs: the
// approval service keeps its key in %ProgramData%\OpenBox, which the
// elevated step makes first with a protected access list (administrators in
// full control, users reading the public key), so no user can plant a key
// file or folder there.
func prepareApprovalOp(op activation.AdminOp) error {
	if op.Kind != activation.AdminOpInstallApprovalService {
		return nil
	}
	return ensureProtectedAdminDir(filepath.Dir(devconfig.ApprovalServiceKeyFile()), protectedDirSDDL(sddlUsersRead))
}

// readManagedFile reads a managed file elevated. An absent file is empty; a
// link, or a file or folder not owned by an administrator, is refused.
func readManagedFile(path string) ([]byte, bool, error) {
	if err := checkAdminDir(filepath.Dir(path), false); err != nil {
		return nil, false, err
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if err := devconfig.CheckAdminFile(path); err != nil {
		return nil, false, err
	}
	if fi.Size() > maxManagedFile {
		return nil, false, fmt.Errorf("%s is larger than %d bytes", path, maxManagedFile)
	}
	raw, err := os.ReadFile(path)
	return raw, true, err
}

// writeManagedFile writes data to path elevated, through a temporary file in
// the same folder, creating missing folders (which then inherit Program
// Files' or ProgramData's administrator-only permissions).
func writeManagedFile(path string, data []byte) error {
	if err := checkAdminDir(filepath.Dir(path), true); err != nil {
		return err
	}
	return hookflow.AtomicWriteFile(path, data, 0o644)
}

// checkAdminDir requires dir not to be a link and to be owned by an
// administrator (devconfig.CheckAdminDir, the one implementation of that
// rule): a standard user can create a folder under ProgramData, and one they
// pre-created would let them swap the file under the write. A folder this
// call creates is the elevated process's own; one that is missing passes when
// create is not set.
func checkAdminDir(dir string, create bool) error {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if !create {
			return nil
		}
		if err := checkAdminDir(filepath.Dir(dir), true); err != nil {
			return err
		}
		return os.Mkdir(dir, 0o755)
	} else if err != nil {
		return err
	}
	return devconfig.CheckAdminDir(dir)
}

func desktopApprovalUpdateOps(_ string) ([]activation.AdminOp, error) {
	ops, err := approvalKeyInstallOps(devconfig.AdminEnginePath())
	if err != nil || len(ops) != 0 || keyHeldLocally() {
		return ops, err
	}
	want, err := engineTreeDigest(devconfig.AdminEnginePath(), checkAdminCopy)
	if err != nil {
		return []activation.AdminOp{{Kind: activation.AdminOpInstallApprovalService}}, nil
	}
	reply, err := callApprovalService(approvalRequest{Op: approvalOpEngineIdentity})
	if err != nil || reply.Error != "" || reply.Detail != want {
		return []activation.AdminOp{{Kind: activation.AdminOpInstallApprovalService}}, nil
	}
	return nil, nil
}

func verifyPlatformDesktopCompanion(string, string) error { return nil }

func desktopEngineVerifier(staged, pin string) (func(string) error, func() error, error) {
	if pin != "" {
		return nil, nil, errors.New("a development engine pin is not supported on Windows")
	}
	if err := verifyDesktopEngineSource(staged); err != nil {
		return nil, nil, err
	}
	return desktopCandidateVerifier(staged, verifyEngineCopy), func() error { return nil }, nil
}
