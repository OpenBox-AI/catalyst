//go:build windows

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// The approval service: `openbox approval-service`, started by the service
// manager as OpenBoxApprovals under the system account, from the
// administrator-owned engine. It refuses to run unless its own binary is the
// signed release under Program Files, loads (or creates) the Ed25519 seed
// sealed to the machine, publishes the public key for clients to check
// signatures with, and answers requests on a named pipe for clients whose
// program passes the same signer check (approvalpipe.go). A consent shows
// the developer a Yes/No window on the secure (Winlogon) desktop of the
// client's session, drawn by a process the service starts as the system
// account, so no program in the developer's session can answer it. The
// signer check alone cannot tell the engine from same-user code injected
// into a signed openbox.exe, so a plain sign refuses a lasting kind: a
// lasting record is signed only by consent_sign, whose window shows the
// messages the request carries as their records read themselves (the
// client's summary at most a labelled heading) and whose yes signs exactly
// them, or resealed only by the change its kind allows. It never returns or
// logs the key, and never logs a message.

// Service-specific exit codes, which the service manager records.
const (
	approvalExitSelfCheck = 1
	approvalExitKey       = 2
	approvalExitPipe      = 3
)

// approvalPipeSDDL lets the system account do anything with the pipe and a
// signed-in user only connect, read, write and query it. It leaves out
// FILE_CREATE_PIPE_INSTANCE, which GENERIC_WRITE would include, so no user
// process can add an instance of its own under the service's name.
const approvalPipeSDDL = "D:P(A;;GA;;;SY)(A;;0x120183;;;AU)"

// approvalKeyFileSDDL lets the system account alone open the key file; an
// administrator can still take ownership, which is no less than the
// machine's own trust.
const approvalKeyFileSDDL = "D:P(A;;FA;;;SY)"

// approvalPublicKeyFileSDDL lets the system account and administrators
// write the public key file and every signed-in user read it.
const approvalPublicKeyFileSDDL = "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;AU)"

// Consent bounds: one window at a time on the machine, at most
// approvalConsentsPerMinute a minute, each waiting at most
// oobConfirmTimeout for the developer.
const approvalConsentsPerMinute = 3

// Exit codes of the consent process.
const (
	consentExitYes = 0
	consentExitNo  = 3
)

// approvalMaxKeyFile bounds the sealed key file the service reads.
const approvalMaxKeyFile = 4096

// approvalConnTimeout bounds one connection, so a client that connects and
// says nothing holds no slot for long.
const approvalConnTimeout = 5 * time.Second

// approvalMaxConns bounds the connections served at once.
const approvalMaxConns = 32

// approvalImageTrust is how long a client program that passed the signer
// check is trusted without checking it again (while its size and time stay
// the same). The check reaches out for revocation, which a hook should not
// wait on every call.
const approvalImageTrust = time.Hour

func (a *app) runApprovalService(args []string) int {
	if len(args) != 0 {
		return a.errorf("approval-service takes no arguments")
	}
	isService, err := svc.IsWindowsService()
	if err != nil {
		return a.errorf("cannot tell whether this runs as a Windows service: %v", err)
	}
	if !isService {
		return a.errorf("approval-service is started by Windows as the %s service, which the OpenBox install sets up", approvalServiceName)
	}
	if err := svc.Run(approvalServiceName, approvalService{}); err != nil {
		return a.errorf("the approval service: %v", err)
	}
	return 0
}

// approvalService is the service manager's handler.
type approvalService struct{}

func (approvalService) Execute(_ []string, r <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	srv, code, err := startApprovalServer()
	if err != nil {
		approvalServiceLog(err)
		return true, code
	}
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				srv.close()
				return false, 0
			}
		case err := <-srv.failed:
			approvalServiceLog(err)
			status <- svc.Status{State: svc.StopPending}
			srv.close()
			return true, approvalExitPipe
		}
	}
}

// approvalServiceLog records why the service stopped in the Application
// event log, best effort. Every error it is given is about files, the pipe
// or a signature: none carries the key or a request.
func approvalServiceLog(err error) {
	l, lerr := eventlog.Open(approvalServiceName)
	if lerr != nil {
		return
	}
	defer l.Close()
	_ = l.Error(1, "OpenBox approval service: "+err.Error())
}

// approvalServer serves the pipe with the key.
type approvalServer struct {
	engineIdentity string
	sk             ed25519.PrivateKey
	stopEv         windows.Handle
	stopping       chan struct{}
	failed         chan error
	slots          chan struct{}
	wg             sync.WaitGroup
	images         verifiedImages

	consentMu    sync.Mutex // held while a consent window is up
	consentTimes []time.Time
	consentLock  sync.Mutex // guards consentTimes
}

func startApprovalServer() (*approvalServer, uint32, error) {
	exe, err := os.Executable()
	if err == nil {
		err = verifySelfForElevation(exe)
	}
	if err != nil {
		return nil, approvalExitSelfCheck, fmt.Errorf("refusing to run: %w", err)
	}
	identity, err := engineTreeDigest(exe, checkAdminCopy)
	if err != nil {
		return nil, approvalExitSelfCheck, fmt.Errorf("read the service executable identity: %w", err)
	}
	seed, err := loadOrCreateApprovalKey(devconfig.ApprovalServiceKeyFile())
	if err != nil {
		return nil, approvalExitKey, err
	}
	sk, err := approvalsig.KeyFromSeed(seed)
	clear(seed)
	if err != nil {
		return nil, approvalExitKey, err
	}
	if err := publishApprovalPublicKey(devconfig.ApprovalServicePublicKeyFile(), sk.Public().(ed25519.PublicKey)); err != nil {
		clear(sk)
		return nil, approvalExitKey, err
	}
	first, err := createApprovalPipe(true)
	if err != nil {
		clear(sk)
		return nil, approvalExitPipe, fmt.Errorf("create the approval pipe (another program may hold its name): %w", err)
	}
	stopEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		windows.CloseHandle(first)
		clear(sk)
		return nil, approvalExitPipe, err
	}
	s := &approvalServer{
		engineIdentity: identity,
		sk:             sk,
		stopEv:         stopEv,
		stopping:       make(chan struct{}),
		failed:         make(chan error, 1),
		slots:          make(chan struct{}, approvalMaxConns),
	}
	s.wg.Add(1)
	go s.accept(first)
	return s, 0, nil
}

// close stops accepting, waits for the connections in flight (each bounded
// by approvalConnTimeout) and forgets the key.
func (s *approvalServer) close() {
	close(s.stopping)
	_ = windows.SetEvent(s.stopEv)
	s.wg.Wait()
	windows.CloseHandle(s.stopEv)
	clear(s.sk)
}

func (s *approvalServer) fail(err error) {
	select {
	case s.failed <- err:
	default:
	}
}

// accept waits for a client on the listening instance h, hands it to a
// goroutine, and listens on a new instance, until the service stops.
func (s *approvalServer) accept(h windows.Handle) {
	defer s.wg.Done()
	for {
		select {
		case s.slots <- struct{}{}:
		case <-s.stopping:
			windows.CloseHandle(h)
			return
		}
		if err := s.connect(h); err != nil {
			<-s.slots
			windows.CloseHandle(h)
			if !errors.Is(err, errPipeStopped) {
				s.fail(fmt.Errorf("wait for a client on the approval pipe: %w", err))
			}
			return
		}
		next, err := createApprovalPipe(false)
		s.wg.Add(1)
		go s.serve(h)
		if err != nil {
			s.fail(fmt.Errorf("create the next approval pipe instance: %w", err))
			return
		}
		h = next
	}
}

// connect waits, overlapped, for a client to connect to h or for the stop.
func (s *approvalServer) connect(h windows.Handle) error {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ev)
	ov := &windows.Overlapped{HEvent: ev}
	switch err := windows.ConnectNamedPipe(h, ov); {
	case err == nil, errors.Is(err, windows.ERROR_PIPE_CONNECTED):
		return nil
	case !errors.Is(err, windows.ERROR_IO_PENDING):
		return err
	}
	_, err = waitOverlapped(h, ov, time.Time{}, s.stopEv)
	return err
}

// serve answers one connected client. A client whose program fails the
// signer check is answered "refused" without the key being touched.
func (s *approvalServer) serve(h windows.Handle) {
	defer s.wg.Done()
	defer func() { <-s.slots }()
	defer windows.CloseHandle(h)
	c, err := newPipeConn(h, time.Now().Add(approvalConnTimeout), s.stopEv)
	if err != nil {
		return
	}
	defer c.Close()
	refusal := ""
	client, pid, err := s.checkClient(h)
	if err != nil {
		refusal = "only the signed OpenBox program may use the approval service: " + err.Error()
	}
	if client != 0 {
		// Held for the whole connection: while it is open, Windows gives pid to no
		// other process, so every later lookup by pid is of the client checked here.
		defer windows.CloseHandle(client)
	}
	handle := func(req approvalRequest) approvalReply {
		if req.Op == approvalOpEngineIdentity {
			return approvalReply{Detail: s.engineIdentity}
		}
		if req.Op == approvalOpConsent || req.Op == approvalOpConsentSign {
			// The developer has as long to answer as the window waits.
			c.deadline = time.Now().Add(approvalConsentTimeout)
		}
		if req.Op == approvalOpGenerations {
			return serveGenerations(client, req)
		}
		return answerApprovalRequest(s.sk, req, func(text string) (bool, error) { return s.consent(pid, text, req.consentDeadline(time.Now())) })
	}
	if err := serveApprovalConn(c, refusal, handle); err != nil {
		return
	}
	// Wait for the client to read the reply and close its end, so closing
	// this end does not discard the reply.
	var b [1]byte
	_, _ = c.Read(b[:])
}

// checkClient requires the program at the other end of h to be the signed
// OpenBox release under Program Files: the signer check the elevation uses.
// It returns a handle to the client process, which the caller holds for the
// connection and closes, and its process id. The pid is looked up once; what
// is checked is read through the handle.
//
// What this does not close: the pipe records the client's pid when it
// connects, so a client that hands its pipe handle to another process and
// exits leaves a pid Windows may give to another program (a genuine
// openbox.exe) before it is opened here; and a same-account process can
// inject into a genuine client. The signer check is a filter, not a
// boundary: the consent window and the per-kind checks are.
func (s *approvalServer) checkClient(h windows.Handle) (windows.Handle, uint32, error) {
	var pid uint32
	if err := windows.GetNamedPipeClientProcessId(h, &pid); err != nil {
		return 0, 0, fmt.Errorf("cannot identify the client process: %w", err)
	}
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, 0, fmt.Errorf("cannot open the client process: %w", err)
	}
	image, err := processImage(p)
	if err != nil {
		return p, pid, err
	}
	return p, pid, s.images.check(image)
}

// consent shows text, which answerApprovalRequest drew up (for a
// consent_sign, from the records it signs), to the developer of the
// client's session and reports whether they answered yes. One window is up
// at a time, and a few a minute at most: a request beyond that is
// errConsentBusy, which records nothing.
func (s *approvalServer) consent(pid uint32, text string, deadline time.Time) (bool, error) {
	if time.Until(deadline) <= 0 {
		return false, nil
	}
	if !s.consentMu.TryLock() {
		return false, errConsentBusy
	}
	defer s.consentMu.Unlock()
	now := time.Now()
	s.consentLock.Lock()
	recent := s.consentTimes[:0]
	for _, t := range s.consentTimes {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	s.consentTimes = recent
	if len(recent) >= approvalConsentsPerMinute {
		s.consentLock.Unlock()
		return false, errConsentBusy
	}
	s.consentTimes = append(s.consentTimes, now)
	s.consentLock.Unlock()
	var session uint32
	if err := windows.ProcessIdToSessionId(pid, &session); err != nil {
		return false, fmt.Errorf("cannot tell the client's session: %w", err)
	}
	return runConsentWindow(session, text, deadline)
}

// runConsentWindow starts `approval-consent` from this service's own binary
// as the system account in session, on its Winlogon desktop, showing text,
// and waits for the developer's answer.
func runConsentWindow(session uint32, text string, deadline time.Time) (bool, error) {
	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	var self windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_ADJUST_SESSIONID|windows.TOKEN_ADJUST_DEFAULT, &self); err != nil {
		return false, err
	}
	defer self.Close()
	var tok windows.Token
	if err := windows.DuplicateTokenEx(self, windows.MAXIMUM_ALLOWED, nil, windows.SecurityImpersonation, windows.TokenPrimary, &tok); err != nil {
		return false, err
	}
	defer tok.Close()
	if err := windows.SetTokenInformation(tok, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), uint32(unsafe.Sizeof(session))); err != nil {
		return false, err
	}
	exe16, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return false, err
	}
	cmd16, err := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{exe, "approval-consent",
		base64.RawURLEncoding.EncodeToString([]byte(boundConsentText(text)))}))
	if err != nil {
		return false, err
	}
	desktop, err := windows.UTF16PtrFromString(`winsta0\Winlogon`)
	if err != nil {
		return false, err
	}
	si := &windows.StartupInfo{Desktop: desktop}
	si.Cb = uint32(unsafe.Sizeof(*si))
	var pi windows.ProcessInformation
	if err := windows.CreateProcessAsUser(tok, exe16, cmd16, nil, nil, false,
		windows.CREATE_NO_WINDOW|windows.CREATE_UNICODE_ENVIRONMENT, nil, nil, si, &pi); err != nil {
		return false, err
	}
	defer windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)
	ev, err := windows.WaitForSingleObject(pi.Process, uint32(max(0, time.Until(deadline).Milliseconds())))
	if err != nil || ev != windows.WAIT_OBJECT_0 {
		_ = windows.TerminateProcess(pi.Process, consentExitNo)
		return false, nil
	}
	var code uint32
	if err := windows.GetExitCodeProcess(pi.Process, &code); err != nil {
		return false, err
	}
	switch code {
	case consentExitYes:
		return true, nil
	case consentExitNo:
		return false, nil
	}
	return false, fmt.Errorf("the consent window exited with %d", code)
}

// publishApprovalPublicKey writes pub where clients read it. An existing
// file a standard user could have planted (a link, or one not owned by the
// system account or an administrator) is refused, not overwritten.
func publishApprovalPublicKey(path string, pub ed25519.PublicKey) error {
	if err := requireAdminFolder(filepath.Dir(path)); err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil {
		if err := checkSystemOwnedFile(path, fi, approvalMaxPublicKeyFile); err != nil {
			return fmt.Errorf("the approval public key: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeProtectedFile(path, []byte(approvalsig.EncodePublicKey(pub)+"\n"), approvalPublicKeyFileSDDL)
}

// requireAdminFolder requires dir to exist (the install made it), not be a
// link, and be owned by the system account or an administrator: a standard
// user can create folders under ProgramData.
func requireAdminFolder(dir string) error {
	if _, err := os.Lstat(dir); err != nil {
		return fmt.Errorf("the approval key folder %s: %w; run openbox init again", dir, err)
	}
	if err := checkAdminDir(dir, false); err != nil {
		return fmt.Errorf("the approval key folder: %w", err)
	}
	return nil
}

// processImage is the full path of the program process p runs.
func processImage(p windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(p, 0, &buf[0], &n); err != nil {
		return "", fmt.Errorf("cannot read the client's program path: %w", err)
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// verifiedImages remembers client programs that passed the signer check.
// An entry is dropped when the file's size or time changes; only an
// administrator can change a file under Program Files.
type verifiedImages struct {
	mu sync.Mutex
	m  map[string]verifiedImage
}

type verifiedImage struct {
	size  int64
	mod   time.Time
	until time.Time
}

func (v *verifiedImages) check(image string) error {
	fi, err := os.Stat(image)
	if err != nil {
		return err
	}
	key := strings.ToLower(filepath.Clean(image))
	now := time.Now()
	v.mu.Lock()
	e, ok := v.m[key]
	v.mu.Unlock()
	if ok && now.Before(e.until) && e.size == fi.Size() && e.mod.Equal(fi.ModTime()) {
		return nil
	}
	if err := verifySelfForElevation(image); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.m == nil || len(v.m) >= 64 {
		v.m = map[string]verifiedImage{}
	}
	v.m[key] = verifiedImage{size: fi.Size(), mod: fi.ModTime(), until: now.Add(approvalImageTrust)}
	return nil
}

// createApprovalPipe creates one listening instance of the pipe; the first
// fails if any instance already exists, so a squatter is found at start-up.
func createApprovalPipe(first bool) (windows.Handle, error) {
	sd, err := windows.SecurityDescriptorFromString(approvalPipeSDDL)
	if err != nil {
		return 0, err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	name, err := windows.UTF16PtrFromString(approvalPipeName)
	if err != nil {
		return 0, err
	}
	mode := uint32(windows.PIPE_ACCESS_DUPLEX | windows.FILE_FLAG_OVERLAPPED)
	if first {
		mode |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	return windows.CreateNamedPipe(name, mode,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		windows.PIPE_UNLIMITED_INSTANCES, 4096, 4096, 0, sa)
}

// loadOrCreateApprovalKey reads the sealed key at path, or makes, seals and
// writes a new one. The folder must not be a link and must be owned by an
// administrator (a standard user can create folders under ProgramData); the
// file must be a regular file owned by the system or an administrator, so a
// key a user planted there is refused. A file that cannot be unsealed is an
// error, not a reason to make a new key quietly.
func loadOrCreateApprovalKey(path string) ([]byte, error) {
	if err := requireAdminFolder(filepath.Dir(path)); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return createApprovalKey(path)
	}
	if err != nil {
		return nil, err
	}
	if err := checkSystemOwnedFile(path, fi, approvalMaxKeyFile); err != nil {
		return nil, fmt.Errorf("the approval key: %w", err)
	}
	if err := restrictToSystem(path); err != nil {
		return nil, err
	}
	blob, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := dpapiUnseal(blob)
	if err != nil {
		return nil, fmt.Errorf("unseal the approval key %s: %w", path, err)
	}
	if len(key) != approvalsig.KeySize {
		clear(key)
		return nil, fmt.Errorf("the approval key %s does not hold a %d-byte key", path, approvalsig.KeySize)
	}
	return key, nil
}

func createApprovalKey(path string) ([]byte, error) {
	sk, err := approvalsig.NewKey()
	if err != nil {
		return nil, err
	}
	key := sk.Seed()
	clear(sk)
	blob, err := dpapiSeal(key)
	if err == nil {
		err = writeProtectedFile(path, blob, approvalKeyFileSDDL)
	}
	if err != nil {
		clear(key)
		return nil, fmt.Errorf("store a new approval key: %w", err)
	}
	return key, nil
}

// writeProtectedFile writes data to path through a new temporary file
// created with the access list sddl, so no other account can open it more
// widely at any point, then renames it into place.
func writeProtectedFile(path string, data []byte, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%x.tmp", path, suffix)
	tmp16, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(tmp16, windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
	f := os.NewFile(uintptr(h), tmp)
	_, werr := f.Write(data)
	serr := f.Sync()
	if err := errors.Join(werr, serr, f.Close()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// restrictToSystem puts the system-only access list back on path, in case
// it was widened.
func restrictToSystem(path string) error {
	sd, err := windows.SecurityDescriptorFromString(approvalKeyFileSDDL)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("restrict the approval key %s to the system account: %w", path, err)
	}
	return nil
}

// dpapiSeal encrypts plain with DPAPI in machine scope: only this machine
// can unseal it. The file's access list is what keeps other accounts on the
// machine from reading it.
func dpapiSeal(plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errors.New("nothing to seal")
	}
	in := windows.DataBlob{Size: uint32(len(plain)), Data: &plain[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil,
		windows.CRYPTPROTECT_LOCAL_MACHINE|windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("CryptProtectData: %w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}

// dpapiUnseal decrypts a blob dpapiSeal made, wiping DPAPI's copy of the
// plaintext before it is freed.
func dpapiUnseal(blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errors.New("the sealed key is empty")
	}
	in := windows.DataBlob{Size: uint32(len(blob)), Data: &blob[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("CryptUnprotectData: %w", err)
	}
	plain := unsafe.Slice(out.Data, out.Size)
	defer func() {
		clear(plain)
		windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	}()
	return append([]byte(nil), plain...), nil
}

// user32 calls the consent window needs beyond x/sys/windows.
var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	procOpenDesktop  = user32.NewProc("OpenDesktopW")
	procSwitchDesk   = user32.NewProc("SwitchDesktop")
	procSetThreadDsk = user32.NewProc("SetThreadDesktop")
	procCloseDesktop = user32.NewProc("CloseDesktop")
)

// desktopAccess is what the consent process needs of a desktop: to draw on
// it and to make it the one the developer sees.
// (DESKTOP_READOBJECTS, DESKTOP_CREATEWINDOW, DESKTOP_WRITEOBJECTS,
// DESKTOP_SWITCHDESKTOP).
const desktopAccess = 0x0001 | 0x0002 | 0x0080 | 0x0100

// runApprovalConsent is `openbox approval-consent <text>`, the window the
// approval service starts as the system account on the Winlogon desktop of
// the developer's session: it switches the screen to that desktop (where no
// program of the developer's session can draw or send input), shows the
// text the service drew up (for records it signs, the records as they read
// themselves), asks Yes or No, and switches back. It exits consentExitYes
// on yes and consentExitNo on anything else. Run by anything but the system
// account it refuses.
func (a *app) runApprovalConsent(args []string) int {
	if len(args) != 1 {
		return a.errorf("approval-consent is started by the OpenBox approval service")
	}
	if !runningAsSystem() {
		return a.errorf("approval-consent is started by the OpenBox approval service")
	}
	raw, err := base64.RawURLEncoding.DecodeString(args[0])
	if err != nil || len(raw) == 0 {
		return a.errorf("approval-consent: malformed text")
	}
	shown := boundConsentText(string(raw))
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	secure, err := openDesktop("Winlogon")
	if err != nil {
		return a.errorf("approval-consent: %v", err)
	}
	defer procCloseDesktop.Call(uintptr(secure))
	if r, _, err := procSetThreadDsk.Call(uintptr(secure)); r == 0 {
		return a.errorf("approval-consent: use the secure desktop: %v", err)
	}
	if r, _, err := procSwitchDesk.Call(uintptr(secure)); r == 0 {
		return a.errorf("approval-consent: show the secure desktop: %v", err)
	}
	defer func() {
		if def, err := openDesktop("Default"); err == nil {
			procSwitchDesk.Call(uintptr(def))
			procCloseDesktop.Call(uintptr(def))
		}
	}()
	text, _ := windows.UTF16PtrFromString("OpenBox was asked to make a change that lowers protection or lasts beyond one call:\n\n" +
		shown + "\n\nAllow it? Choose No unless you asked for this yourself.")
	caption, _ := windows.UTF16PtrFromString("OpenBox: confirm a change")
	const flags = windows.MB_YESNO | windows.MB_ICONWARNING | windows.MB_DEFBUTTON2 | windows.MB_SYSTEMMODAL |
		windows.MB_SETFOREGROUND | windows.MB_TOPMOST
	const idYes = 6 // IDYES
	if ret, _ := windows.MessageBox(0, text, caption, flags); ret == idYes {
		return consentExitYes
	}
	return consentExitNo
}

func openDesktop(name string) (windows.Handle, error) {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	h, _, err := procOpenDesktop.Call(uintptr(unsafe.Pointer(n)), 0, 0, desktopAccess)
	if h == 0 {
		return 0, fmt.Errorf("open the %s desktop: %w", name, err)
	}
	return windows.Handle(h), nil
}

// runningAsSystem reports whether this process runs as the system account.
func runningAsSystem() bool {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	return u.User.Sid.IsWellKnown(windows.WinLocalSystemSid)
}
