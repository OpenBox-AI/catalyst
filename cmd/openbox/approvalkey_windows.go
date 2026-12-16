//go:build windows

package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

// On Windows the approval key never enters this process. The approval
// service (approvalservice_windows.go) runs the administrator-owned engine as
// the system account, keeps the private key sealed to the machine in a file
// only the system account can open, publishes its public key in a file only
// it can write, signs over a named pipe for the signed OpenBox binary alone,
// and draws the developer's consent window: for a change that is not a
// record (consent), and bound to the exact records it signs for a lasting
// one (consent_sign). This file is
// the client and the install: the signer that checks signatures with the
// published key and asks the service to sign, the read-only checks a
// standard user can run, and the elevated steps that install and remove the
// service.

// approvalCallTimeout bounds one sign, connect included: a stopped or stuck
// service fails the call (and the grant) instead of holding up the hook.
const approvalCallTimeout = 2 * time.Second

// approvalConsentTimeout bounds one consent: the window waits for the
// developer as long as the macOS prompt does.
const approvalConsentTimeout = oobConfirmTimeout + 30*time.Second

// approvalServiceAccount is the account the service runs as.
const approvalServiceAccount = "LocalSystem"

// approvalMaxPublicKeyFile bounds the public key file a client reads.
const approvalMaxPublicKeyFile = 4096

// errKeyInService is every key-store call on Windows: the key lives in the
// service and this program never reads or writes it.
var errKeyInService = errors.New("on Windows the approval key is held by the OpenBox approval service, never by this program")

func platformKeyStore() secretStore {
	if approvalKeyStoreForTest != "" {
		return testFileStore()
	}
	return serviceHeldKey{}
}

// keyHeldLocally reports whether this process keeps the approval key itself
// instead of in the service: a test build linked with a file store, or a test
// that swapped in its own store. A release build always uses the service, so
// an in-process test reaches no Windows service through it.
func keyHeldLocally() bool {
	_, inService := keyStoreFn().(serviceHeldKey)
	return !inService
}

// serviceHeldKey is the store on Windows: there is nothing to read here.
type serviceHeldKey struct{}

func (serviceHeldKey) Add(string, []byte, []string) error { return errKeyInService }
func (serviceHeldKey) Read(string) ([][]byte, error)      { return nil, errKeyInService }
func (serviceHeldKey) Exists(string) (bool, error)        { return false, errKeyInService }
func (serviceHeldKey) Accounts() ([]string, error)        { return nil, errKeyInService }
func (serviceHeldKey) Delete(string) error                { return errKeyInService }

func platformApprovalSigner() approvalsig.Signer {
	if keyHeldLocally() {
		return storeSigner(testLocalPin().Read)
	}
	return approvalClient{exchange: callApprovalService, pub: readServicePublicKey, declined: noteConsentDeclined}
}

// readServicePublicKey reads the key the service published, refusing a file
// that is a link, not a regular file, not owned by the system account or an
// administrator, or in a folder an administrator does not own: a standard
// user can create folders under ProgramData, and a key they planted there
// would let them sign nothing, but would make every check of theirs pass.
func readServicePublicKey() (ed25519.PublicKey, error) {
	path := devconfig.ApprovalServicePublicKeyFile()
	if err := checkAdminDir(filepath.Dir(path), false); err != nil {
		return nil, fmt.Errorf("the approval public key folder: %w", err)
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("the OpenBox approval service has not published its key; run openbox init again")
	}
	if err != nil {
		return nil, err
	}
	if err := checkSystemOwnedFile(path, fi, approvalMaxPublicKeyFile); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return approvalsig.ParsePublicKey(string(raw))
}

// checkSystemOwnedFile refuses a link, a file that is not regular or is
// larger than max, or one not owned by the system account or an
// administrator.
func checkSystemOwnedFile(path string, fi os.FileInfo, max int64) error {
	if fi.Size() > max {
		return fmt.Errorf("%s is larger than %d bytes", path, max)
	}
	return devconfig.CheckAdminFile(path)
}

// callApprovalService sends req to the service on a fresh connection, after
// checking that the pipe is served by the installed service's own process.
func callApprovalService(req approvalRequest) (approvalReply, error) {
	timeout := approvalCallTimeout
	if req.Op == approvalOpConsent || req.Op == approvalOpConsentSign {
		timeout = approvalConsentTimeout
	}
	deadline := time.Now().Add(timeout)
	return callApprovalServiceBefore(req, deadline)
}

func callApprovalServiceBefore(req approvalRequest, deadline time.Time) (approvalReply, error) {
	dialDeadline := time.Now().Add(approvalCallTimeout)
	if deadline.Before(dialDeadline) {
		dialDeadline = deadline
	}
	h, err := dialApprovalPipe(dialDeadline)
	if err != nil {
		return approvalReply{}, err
	}
	defer windows.CloseHandle(h)
	if err := checkApprovalServer(h); err != nil {
		return approvalReply{}, err
	}
	c, err := newPipeConn(h, deadline, 0)
	if err != nil {
		return approvalReply{}, err
	}
	defer c.Close()
	return exchangeApproval(c, req)
}

// serviceConsent shows summary in the approval service's consent window, on
// the secure desktop of this session.
func serviceConsent(summary string) error {
	return approvalClient{exchange: callApprovalService}.Consent(summary)
}

func serviceConsentForHook(ctx context.Context, summary string) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(approvalConsentTimeout)
	}
	return (approvalClient{exchange: func(req approvalRequest) (approvalReply, error) {
		req.DeadlineMillis = deadline.UnixMilli()
		return callApprovalServiceBefore(req, deadline)
	}}).Consent(summary)
}

// dialApprovalPipe opens the service's pipe, waiting while every instance is
// busy until deadline. The client asks for identification-level security
// only, so whoever serves the pipe cannot act as this user.
func dialApprovalPipe(deadline time.Time) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(approvalPipeName)
	if err != nil {
		return 0, err
	}
	const access = windows.FILE_READ_DATA | windows.FILE_WRITE_DATA | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE
	for {
		h, err := windows.CreateFile(name, access, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		switch {
		case err == nil:
			return h, nil
		case errors.Is(err, windows.ERROR_FILE_NOT_FOUND):
			return 0, errApprovalServiceNotRunning
		case errors.Is(err, windows.ERROR_PIPE_BUSY) && time.Now().Before(deadline):
			time.Sleep(20 * time.Millisecond)
		default:
			return 0, fmt.Errorf("open the approval pipe: %w", err)
		}
	}
}

// checkApprovalServer refuses a pipe that is not served by the running
// OpenBox approval service under the system account. A standard user cannot
// read a system process's token, so the check asks the service manager
// instead: the process serving the pipe must be the one the manager started
// as the service, and the service must be configured to run as the system
// account. Only an administrator can change either, so a pipe a user
// process created first under the same name is refused before anything is
// sent to it.
func checkApprovalServer(h windows.Handle) error {
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(h, &pid); err != nil {
		return fmt.Errorf("cannot tell which process serves the approval pipe: %w", err)
	}
	st, err := queryApprovalService()
	if err != nil {
		return err
	}
	if !st.exists || st.status.State != svc.Running || st.status.ProcessId != pid {
		return errors.New("the approval pipe is not served by the OpenBox approval service; nothing was sent to it")
	}
	if !strings.EqualFold(st.cfg.ServiceStartName, approvalServiceAccount) {
		return errors.New("the OpenBox approval service is not configured to run as the system account")
	}
	return nil
}

// approvalServiceState is what a read-only query sees of the service.
type approvalServiceState struct {
	exists bool
	cfg    mgr.Config
	status svc.Status
}

// installedFor reports the service configured to run engine at start-up as
// the system account.
func (s approvalServiceState) installedFor(engine string) bool {
	return s.usesEngine(engine) && s.cfg.StartType == mgr.StartAutomatic
}

func (s approvalServiceState) usesEngine(engine string) bool {
	return s.exists &&
		strings.EqualFold(s.cfg.BinaryPathName, approvalServiceCommand(engine)) &&
		strings.EqualFold(s.cfg.ServiceStartName, approvalServiceAccount)
}

// runningFor reports the service installed for engine and running.
func (s approvalServiceState) runningFor(engine string) bool {
	return s.installedFor(engine) && s.status.State == svc.Running
}

func (s approvalServiceState) describe() string {
	if !s.exists {
		return "the " + approvalServiceName + " service is not installed"
	}
	return fmt.Sprintf("the %s service runs %s as %s (start type %d, state %d)",
		approvalServiceName, s.cfg.BinaryPathName, s.cfg.ServiceStartName, s.cfg.StartType, s.status.State)
}

// queryApprovalService reads the service's configuration and state with
// the rights a standard user has: connect to the manager, query the
// service. A service that does not exist, or is being deleted, is absent.
func queryApprovalService() (approvalServiceState, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return approvalServiceState{}, fmt.Errorf("connect to the service manager: %w", err)
	}
	defer windows.CloseServiceHandle(scm)
	name, err := windows.UTF16PtrFromString(approvalServiceName)
	if err != nil {
		return approvalServiceState{}, err
	}
	h, err := windows.OpenService(scm, name, windows.SERVICE_QUERY_CONFIG|windows.SERVICE_QUERY_STATUS)
	if serviceGone(err) {
		return approvalServiceState{}, nil
	}
	if err != nil {
		return approvalServiceState{}, fmt.Errorf("open the %s service: %w", approvalServiceName, err)
	}
	s := &mgr.Service{Name: approvalServiceName, Handle: h}
	defer s.Close()
	cfg, err := s.Config()
	if err != nil {
		return approvalServiceState{}, fmt.Errorf("read the %s service's configuration: %w", approvalServiceName, err)
	}
	status, err := s.Query()
	if err != nil {
		return approvalServiceState{}, fmt.Errorf("read the %s service's state: %w", approvalServiceName, err)
	}
	return approvalServiceState{exists: true, cfg: cfg, status: status}, nil
}

func serviceGone(err error) bool {
	return errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) || errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE)
}

// platformApprovalInstallOps asks for the elevated step unless the service
// runs the administrator-owned engine and has published its key.
func platformApprovalInstallOps(string) ([]activation.AdminOp, error) {
	if keyHeldLocally() {
		if err := provisionLocal(keyStoreFn(), testLocalPin()); err != nil {
			return nil, fmt.Errorf("cannot set up the approval key: %w", err)
		}
		return nil, nil
	}
	if st, err := queryApprovalService(); err == nil && st.runningFor(devconfig.AdminEnginePath()) {
		if _, err := readServicePublicKey(); err == nil {
			return nil, nil
		}
	}
	return []activation.AdminOp{{Kind: activation.AdminOpInstallApprovalService}}, nil
}

func platformApplyApprovalOp(op activation.AdminOp, ap activation.AdminPlan) (string, string, error) {
	switch op.Kind {
	case activation.AdminOpInstallApprovalService:
		return installApprovalService(ap.Purpose)
	case activation.AdminOpRemoveApprovalService:
		return removeApprovalService()
	}
	err := fmt.Errorf("%s does not apply on Windows", op.Kind)
	return "failed", err.Error(), err
}

func platformApprovalOpConfirmed(op activation.AdminOp) (bool, string) {
	st, err := queryApprovalService()
	if err != nil {
		return false, err.Error()
	}
	switch op.Kind {
	case activation.AdminOpInstallApprovalService:
		if !st.runningFor(devconfig.AdminEnginePath()) {
			return false, st.describe()
		}
		if _, err := readServicePublicKey(); err != nil {
			return false, err.Error()
		}
		return true, st.describe()
	case activation.AdminOpRemoveApprovalService:
		if st.exists {
			return false, st.describe()
		}
		for _, path := range []string{devconfig.ApprovalServiceKeyFile(), devconfig.ApprovalServicePublicKeyFile()} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return false, path + " is still there"
			}
		}
		return true, ""
	}
	return false, op.Kind + " does not apply on Windows"
}

func platformApprovalRemoval() ([]activation.AdminOp, error) {
	if keyHeldLocally() {
		return nil, removeLocal(keyStoreFn(), testLocalPin())
	}
	st, err := queryApprovalService()
	_, keyErr := os.Lstat(devconfig.ApprovalServiceKeyFile())
	_, pubErr := os.Lstat(devconfig.ApprovalServicePublicKeyFile())
	if err == nil && !st.exists && errors.Is(keyErr, os.ErrNotExist) && errors.Is(pubErr, os.ErrNotExist) {
		return nil, nil
	}
	return []activation.AdminOp{{Kind: activation.AdminOpRemoveApprovalService}}, nil
}

func platformApprovalKeyCommand(string, io.Writer) error {
	return errors.New("on Windows the approval key is the approval service's")
}

// approvalServiceAccessSDDL is the service object's access list: the system
// account and administrators manage it; every signed-in user may read its
// configuration and state (the client's server check, the install's
// read-back), which the default list grants interactive users alone.
const approvalServiceAccessSDDL = "D:(A;;CCLCSWRPWPDTLOCRRC;;;SY)(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;BA)(A;;CCLCSWLORC;;;AU)"

const approvalServiceDescription = "Signs and checks OpenBox approvals for the signed OpenBox program. " +
	"While it is stopped, approvals are not granted."

// installApprovalService is the elevated install: the administrator-owned
// engine (the install copied it first) is checked as a file and as a signed
// release under Program Files (the service runs it as the system account),
// then the service is created or brought to the wanted configuration, given
// restart-on-failure recovery and started. The binary path is fixed: no
// plan names it.
func installApprovalService(purpose string) (string, string, error) {
	fail := func(err error) (string, string, error) { return "failed", err.Error(), err }
	engine := devconfig.AdminEnginePath()
	if err := checkAdminEngine(); err != nil {
		return fail(err)
	}
	if err := verifySelfForElevation(engine); err != nil {
		return fail(fmt.Errorf("the hook engine cannot run as the approval service: %w", err))
	}
	m, err := mgr.Connect()
	if err != nil {
		return fail(fmt.Errorf("connect to the service manager: %w", err))
	}
	defer m.Disconnect()
	want := mgr.Config{
		ServiceType:      windows.SERVICE_WIN32_OWN_PROCESS,
		StartType:        mgr.StartAutomatic,
		ErrorControl:     mgr.ErrorNormal,
		BinaryPathName:   approvalServiceCommand(engine),
		ServiceStartName: approvalServiceAccount,
		DisplayName:      "OpenBox approvals",
		Description:      approvalServiceDescription,
	}
	created := false
	s, err := m.OpenService(approvalServiceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		s, err = m.CreateService(approvalServiceName, engine, want, "approval-service")
		created = err == nil
		if errors.Is(err, windows.ERROR_SERVICE_EXISTS) {
			s, err = m.OpenService(approvalServiceName)
		}
	}
	if errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return fail(errors.New("the approval service is still being removed; close any Services window and run the install again"))
	}
	if err != nil {
		return fail(fmt.Errorf("open or create the %s service: %w", approvalServiceName, err))
	}
	defer s.Close()
	cfg, err := s.Config()
	if err != nil {
		return fail(err)
	}
	status, err := s.Query()
	if err != nil {
		return fail(err)
	}
	current := approvalServiceState{exists: true, cfg: cfg, status: status}
	if purpose == uninstallApprovalRepair && !created {
		// Recheck on the handle we will actually start or configure. Another
		// installer may have registered a service since the initial inspection.
		if err := current.checkUninstallRepair(engine); err != nil {
			return fail(err)
		}
	}
	if current.runningFor(engine) {
		if purpose != activation.AdminPurposeUpdateEngine {
			return "skipped", current.describe(), nil
		}
		if err := stopService(s); err != nil {
			return fail(err)
		}
		status.State = svc.Stopped
	}
	if !current.installedFor(engine) {
		if status.State != svc.Stopped {
			if err := stopService(s); err != nil {
				return fail(err)
			}
		}
		if err := s.UpdateConfig(want); err != nil {
			return fail(fmt.Errorf("configure the %s service: %w", approvalServiceName, err))
		}
	}
	if err := setServiceAccess(s.Handle); err != nil {
		return fail(err)
	}
	recovery := []mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
		{Type: mgr.ServiceRestart, Delay: time.Minute},
	}
	if err := s.SetRecoveryActions(recovery, uint32((24 * time.Hour).Seconds())); err != nil {
		return fail(fmt.Errorf("set the %s service's recovery: %w", approvalServiceName, err))
	}
	if err := startService(s); err != nil {
		return fail(err)
	}
	return "applied", approvalServiceName + " runs " + want.BinaryPathName, nil
}

func setServiceAccess(h windows.Handle) error {
	sd, err := windows.SecurityDescriptorFromString(approvalServiceAccessSDDL)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetSecurityInfo(h, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("set the %s service's access list: %w", approvalServiceName, err)
	}
	return nil
}

// serviceWait bounds a start or a stop.
const serviceWait = 30 * time.Second

func startService(s *mgr.Service) error {
	status, err := s.Query()
	if err != nil {
		return err
	}
	if status.State == svc.StopPending {
		if _, err := waitServiceState(s, svc.Stopped); err != nil {
			return err
		}
	}
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return fmt.Errorf("start the %s service: %w", approvalServiceName, err)
	}
	_, err = waitServiceState(s, svc.Running)
	return err
}

func stopService(s *mgr.Service) error {
	if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return fmt.Errorf("stop the %s service: %w", approvalServiceName, err)
	}
	_, err := waitServiceState(s, svc.Stopped)
	return err
}

// waitServiceState polls until the service reaches want. A service that
// stops while it should be starting has refused to run; its exit codes and
// the Application event log say why.
func waitServiceState(s *mgr.Service, want svc.State) (svc.Status, error) {
	deadline := time.Now().Add(serviceWait)
	for {
		status, err := s.Query()
		if err != nil {
			return status, err
		}
		if status.State == want {
			return status, nil
		}
		if want == svc.Running && status.State == svc.Stopped {
			return status, fmt.Errorf("the %s service stopped while starting (exit code %d, service code %d); the Application event log has the reason",
				approvalServiceName, status.Win32ExitCode, status.ServiceSpecificExitCode)
		}
		if time.Now().After(deadline) {
			return status, fmt.Errorf("the %s service did not reach state %d within %s", approvalServiceName, want, serviceWait)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// removeApprovalService is the elevated removal: stop and delete the
// service, then delete its key files.
func removeApprovalService() (string, string, error) {
	fail := func(err error) (string, string, error) { return "failed", err.Error(), err }
	var done []string
	m, err := mgr.Connect()
	if err != nil {
		return fail(fmt.Errorf("connect to the service manager: %w", err))
	}
	defer m.Disconnect()
	s, err := m.OpenService(approvalServiceName)
	switch {
	case err == nil:
		err = stopAndDelete(s)
		s.Close()
		if err != nil {
			return fail(err)
		}
		done = append(done, "removed the "+approvalServiceName+" service")
	case serviceGone(err):
	default:
		return fail(fmt.Errorf("open the %s service: %w", approvalServiceName, err))
	}
	for _, path := range []string{devconfig.ApprovalServiceKeyFile(), devconfig.ApprovalServicePublicKeyFile()} {
		removed, err := removeServiceFile(path)
		if err != nil {
			return fail(err)
		}
		if removed {
			done = append(done, "removed "+path)
		}
	}
	if len(done) == 0 {
		return "skipped", "no approval service or key files", nil
	}
	return "applied", strings.Join(done, "; "), nil
}

func stopAndDelete(s *mgr.Service) error {
	status, err := s.Query()
	if err != nil {
		return err
	}
	if status.State != svc.Stopped {
		if err := stopService(s); err != nil {
			return err
		}
	}
	if err := s.Delete(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return fmt.Errorf("delete the %s service: %w", approvalServiceName, err)
	}
	return nil
}

// removeServiceFile deletes one of the service's key files, refusing to
// work through a folder that is a link or not administrator-owned.
func removeServiceFile(path string) (bool, error) {
	if err := checkAdminDir(filepath.Dir(path), false); err != nil {
		return false, err
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if err := os.Remove(path); err != nil {
		return false, fmt.Errorf("remove %s: %w", path, err)
	}
	return true, nil
}

// errPipeTimeout and errPipeStopped end a pipe operation that did not
// finish: the deadline passed, or the service is stopping.
var (
	errPipeTimeout = errors.New("the approval pipe did not answer in time")
	errPipeStopped = errors.New("the approval service is stopping")
)

// pipeConn is an overlapped pipe handle as an io.ReadWriter, every
// operation bounded by a deadline and, on the service's side, by its stop
// event. It does not own the pipe handle; Close releases its event.
type pipeConn struct {
	h        windows.Handle
	ev       windows.Handle
	stop     windows.Handle
	deadline time.Time
}

func newPipeConn(h windows.Handle, deadline time.Time, stop windows.Handle) (*pipeConn, error) {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	return &pipeConn{h: h, ev: ev, stop: stop, deadline: deadline}, nil
}

func (c *pipeConn) Close() error { return windows.CloseHandle(c.ev) }

func (c *pipeConn) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	n, err := c.do(func(ov *windows.Overlapped) error {
		var done uint32
		return windows.ReadFile(c.h, b, &done, ov)
	})
	if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
		return n, io.EOF
	}
	return n, err
}

func (c *pipeConn) Write(b []byte) (int, error) {
	written := 0
	for written < len(b) {
		n, err := c.do(func(ov *windows.Overlapped) error {
			var done uint32
			return windows.WriteFile(c.h, b[written:], &done, ov)
		})
		written += n
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

func (c *pipeConn) do(op func(*windows.Overlapped) error) (int, error) {
	ov := &windows.Overlapped{HEvent: c.ev}
	if err := op(ov); err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}
	n, err := waitOverlapped(c.h, ov, c.deadline, c.stop)
	return int(n), err
}

// waitOverlapped waits for the overlapped operation ov on h until deadline
// (none when zero) or until stop is signalled (none when zero). An
// operation that does not finish is cancelled and waited out, so ov and
// its buffer are free when this returns.
func waitOverlapped(h windows.Handle, ov *windows.Overlapped, deadline time.Time, stop windows.Handle) (uint32, error) {
	wait := uint32(windows.INFINITE)
	if !deadline.IsZero() {
		wait = 0
		if d := time.Until(deadline); d > 0 {
			wait = uint32(d.Milliseconds())
		}
	}
	handles := []windows.Handle{ov.HEvent}
	if stop != 0 {
		handles = append(handles, stop)
	}
	ev, werr := windows.WaitForMultipleObjects(handles, false, wait)
	var n uint32
	if werr == nil && ev == windows.WAIT_OBJECT_0 {
		err := windows.GetOverlappedResult(h, ov, &n, false)
		return n, err
	}
	_ = windows.CancelIoEx(h, ov)
	_ = windows.GetOverlappedResult(h, ov, &n, true)
	switch {
	case werr != nil:
		return 0, werr
	case ev == windows.WAIT_OBJECT_0+1:
		return 0, errPipeStopped
	}
	return 0, errPipeTimeout
}

// restoreDesktopApprovalService snapshots the mutable service settings before
// Desktop can stop a running OpenBox service. Its rollback runs after the
// previous engine has been restored and starts only that verified executable.
func restoreDesktopApprovalService() (func() error, error) {
	engine := devconfig.AdminEnginePath()
	prior, err := queryApprovalService()
	if err != nil || !prior.runningFor(engine) {
		return nil, err
	}
	if err := verifyEngineCopy(engine); err != nil {
		return nil, nil
	}
	digest, err := engineTreeDigest(engine, checkAdminCopy)
	if err != nil {
		return nil, err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return nil, err
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(approvalServiceName)
	if err != nil {
		return nil, err
	}
	defer service.Close()
	descriptor, err := windows.GetSecurityInfo(service.Handle, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return nil, err
	}
	recovery, err := service.RecoveryActions()
	if err != nil {
		return nil, err
	}
	resetPeriod, err := service.ResetPeriod()
	if err != nil {
		return nil, err
	}
	return func() error {
		if err := verifyEngineItemReadback(engine, digest); err != nil {
			return err
		}
		if err := verifyEngineCopy(engine); err != nil {
			return err
		}
		m, err := mgr.Connect()
		if err != nil {
			return err
		}
		defer m.Disconnect()
		s, err := m.OpenService(approvalServiceName)
		if err != nil {
			return err
		}
		defer s.Close()
		cfg, err := s.Config()
		if err != nil {
			return err
		}
		status, err := s.Query()
		if err != nil {
			return err
		}
		expected := approvalServiceState{exists: true, cfg: cfg, status: status}
		if !expected.installedFor(engine) || cfg.ServiceType != prior.cfg.ServiceType {
			return errors.New("the OpenBox approval service configuration changed during recovery")
		}
		restoreAccess := windows.SetSecurityInfo(s.Handle, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
		runtime.KeepAlive(descriptor)
		var restoreActions error
		if len(recovery) == 0 {
			restoreActions = s.ResetRecoveryActions()
		} else {
			restoreActions = s.SetRecoveryActions(recovery, resetPeriod)
		}
		if status.State == svc.Running {
			// After rolling files back, the running image may still be the
			// failed candidate until SCM restarts it.
			if err := stopService(s); err != nil {
				return errors.Join(restoreAccess, restoreActions, err)
			}
		}
		if err := startService(s); err != nil {
			return errors.Join(restoreAccess, restoreActions, err)
		}
		reply, err := callApprovalService(approvalRequest{Op: approvalOpEngineIdentity})
		if err != nil || reply.Error != "" || reply.Detail != digest {
			err = errors.Join(errors.New("could not verify the restored OpenBox approval service"), err)
		}
		return errors.Join(restoreAccess, restoreActions, err)
	}, nil
}
