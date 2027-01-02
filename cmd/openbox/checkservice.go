//go:build !windows

package main

import (
	"bufio"
	"context"
	"debug/macho"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// The check update service puts a newer release of the protected engine and
// its companions in place without an administrator prompt. An administrator
// allows it once: the step that installs or updates the engine also installs
// this root service. launchd starts it, from the administrator-owned engine,
// when something connects to its socket.
//
// Any program of any local account can connect, the governed agent included.
// A request names an app and nothing else, so the most it can cause is an
// upgrade to a newer release that OpenBox signed. Root copies the app to a
// folder nobody else can enter and decides everything on that copy
// (stageSignedUpdate). Repairs, key recovery, equal or older versions and
// development builds still need the administrator prompt.
// docs/architecture.md

const (
	checkServiceCommand      = "check-update-service"
	checkServiceApplyCommand = "check-update-apply"

	maxCheckUpdateMessage = 4 << 10

	// checkServiceIdle is how long the service waits for a request.
	checkServiceIdle = 15 * time.Second
	// checkRequestTimeout bounds reading one request, so a silent client
	// cannot hold the service.
	checkRequestTimeout = 5 * time.Second
	// checkServiceStart is how long the client waits for the service to
	// answer at all. launchd can hold a restart back for ten seconds.
	checkServiceStart = 30 * time.Second
	checkUpdateLimit  = 10 * time.Minute
	// checkSignatureLimit bounds the codesign runs over a whole app.
	checkSignatureLimit = 2 * time.Minute
	// checkStageLimit bounds copying and checking an app. A read can block on
	// a volume its owner controls, so the process ends when it is over.
	checkStageLimit = 5 * time.Minute
	// maxCheckUpdateFiles is far above what a release holds.
	maxCheckUpdateFiles = 20000

	checkWorkRoot   = "/private/tmp"
	checkWorkPrefix = "openbox-checks-"
)

// checkUpdateRequest is all a client can say.
type checkUpdateRequest struct {
	App string `json:"app"`
}

// checkUpdateReply is sent twice: Started once the request is read, then the
// outcome, whose empty Error is success.
type checkUpdateReply struct {
	Started bool   `json:"started,omitempty"`
	Error   string `json:"error,omitempty"`
}

// checkServiceAvailable reports a build that may install or run the service:
// a signed macOS release. A development build has no team to require.
func checkServiceAvailable() bool {
	return runtime.GOOS == "darwin" && confirm.TeamIDLinked() && devconfig.BuildChannel == devconfig.ReleaseChannel
}

// checkServiceInstalled reports the service's definition on disk.
func checkServiceInstalled() bool {
	path := devconfig.AdminCheckServicePath()
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return err == nil
}

// runCheckService is the root half. launchd passes the listening socket as
// standard input and starts one process at a time.
func runCheckService() int {
	if err := checkServiceIdentity(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return exitError
	}
	listener, err := net.FileListener(os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: the update service has no socket: %v\n", err)
		return exitError
	}
	unixListener, ok := listener.(*net.UnixListener)
	if !ok {
		return exitError
	}
	defer unixListener.Close()
	// The socket's path belongs to launchd.
	unixListener.SetUnlinkOnClose(false)
	removeStaleCheckWork(checkWorkRoot)
	for {
		if err := unixListener.SetDeadline(time.Now().Add(checkServiceIdle)); err != nil {
			return exitError
		}
		conn, err := unixListener.AcceptUnix()
		if err != nil {
			return exitOK
		}
		updated := serveCheckUpdate(conn, checkPeerUID, updateChecksFromApp)
		conn.Close()
		if updated {
			// This process is the engine that was just replaced.
			return exitOK
		}
	}
}

// checkServiceIdentity requires root and the verified administrator-owned
// engine, so a copy started some other way does nothing.
func checkServiceIdentity() error {
	if !checkServiceAvailable() || os.Geteuid() != 0 {
		return errors.New("the update service runs only as root in a signed macOS release")
	}
	exe, err := os.Executable()
	if err != nil || exe != devconfig.AdminEnginePath() {
		return errors.New("the update service runs only from the administrator-owned engine")
	}
	if err := checkAdminEngine(); err != nil {
		return err
	}
	return verifyEngineCopy(exe)
}

// serveCheckUpdate answers one client and reports whether it updated the
// engine.
func serveCheckUpdate(conn net.Conn, peer func(net.Conn) (int, error), update func(app string, uid int) error) bool {
	reply := func(r checkUpdateReply) error {
		if err := conn.SetWriteDeadline(time.Now().Add(checkRequestTimeout)); err != nil {
			return err
		}
		return json.NewEncoder(conn).Encode(r)
	}
	if err := conn.SetReadDeadline(time.Now().Add(checkRequestTimeout)); err != nil {
		return false
	}
	line, err := bufio.NewReader(io.LimitReader(conn, maxCheckUpdateMessage)).ReadBytes('\n')
	// Read first: a client that is still writing would miss the refusal.
	uid, peerErr := peer(conn)
	if peerErr != nil || uid <= 0 {
		_ = reply(checkUpdateReply{Error: "the update request has no user account"})
		return false
	}
	var request checkUpdateRequest
	if err != nil || json.Unmarshal(line, &request) != nil {
		_ = reply(checkUpdateReply{Error: "the update request could not be read"})
		return false
	}
	if err := reply(checkUpdateReply{Started: true}); err != nil {
		return false
	}
	if err := update(request.App, uid); err != nil {
		_ = reply(checkUpdateReply{Error: err.Error()})
		return false
	}
	_ = reply(checkUpdateReply{})
	return true
}

// updateChecksFromApp installs the engine and companions of app, for the
// account that asked.
func updateChecksFromApp(app string, uid int) error {
	if !filepath.IsAbs(app) || filepath.Clean(app) != app || filepath.Ext(app) != ".app" {
		return errors.New("the update request does not name an app")
	}
	work, err := os.MkdirTemp(checkWorkRoot, checkWorkPrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	probe, err := os.MkdirTemp(checkWorkRoot, checkWorkPrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(probe)
	// The next start of the service removes the folders this leaves.
	stuck := time.AfterFunc(checkStageLimit, func() { os.Exit(exitError) })
	engine, err := stageSignedUpdate(app, work, probe, activation.AdminPlan{UID: uid})
	stuck.Stop()
	if err != nil {
		return err
	}
	// The new release installs itself: it knows its own companions and pins.
	ctx, cancel := context.WithTimeout(context.Background(), checkUpdateLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, engine, checkServiceApplyCommand, strconv.Itoa(uid))
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C"}
	cmd.WaitDelay = time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		if detail := strings.TrimPrefix(strings.TrimSpace(string(out)), "error: "); detail != "" && len(detail) < maxCheckUpdateMessage/2 {
			return errors.New(detail)
		}
		return fmt.Errorf("installing the update: %w", err)
	}
	return nil
}

// removeStaleCheckWork removes the folders of a service that was stopped
// before it could. launchd runs one service at a time, so none is in use.
func removeStaleCheckWork(root string) {
	folders, _ := filepath.Glob(filepath.Join(root, checkWorkPrefix+"*"))
	for _, folder := range folders {
		// Any account can make a folder with this name, but not as root.
		if fi, err := os.Lstat(folder); err == nil && fi.IsDir() && ownedByThisProcess(fi) {
			_ = os.RemoveAll(folder)
		}
	}
}

func ownedByThisProcess(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}

// errCheckUpdateApp is all a client learns about an app that is not a signed
// release. Root can read files the client cannot, so the reason, which can
// name them, stays out of the reply.
var errCheckUpdateApp = errors.New("the app is not a complete OpenBox release")

// stageSignedUpdate copies app into work and returns the engine in the copy
// once the copy has proved to be one whole, newer OpenBox release. Everything
// is checked on the copy, which the developer's account cannot change.
//
// work must be a folder that only this process's account can enter, and stays
// one. The developer can swap a folder of app for a link while root copies
// it, so before the signature check the copy can hold any file root can read.
// The version check runs as the developer, from probe instead.
func stageSignedUpdate(app, work, probe string, ap activation.AdminPlan) (string, error) {
	staged := filepath.Join(work, "Catalyst.app")
	budget := int64(maxEngineBytes + maxJevBundleBytes)
	files := 0
	owned := func(f *os.File, fi os.FileInfo) error {
		if files++; files > maxCheckUpdateFiles {
			return errors.New("the app has too many files")
		}
		return checkEngineSource(f, fi, ap)
	}
	if _, err := copyEngineTree(app, staged, false, owned, &budget); err != nil {
		return "", errCheckUpdateApp
	}
	engine := filepath.Join(staged, "Contents", "MacOS", "openbox")
	ctx, cancel := context.WithTimeout(context.Background(), checkSignatureLimit)
	defer cancel()
	requirement, err := confirm.DesktopRequirement()
	if err != nil {
		return "", err
	}
	if err := confirm.VerifyRequirement(ctx, engineCodesign, staged, requirement); err != nil {
		return "", errCheckUpdateApp
	}
	if err := checkStagedModes(staged); err != nil {
		return "", err
	}
	if err := checkEngineMachine(engine); err != nil {
		return "", err
	}
	if err := verifyEngineCopy(engine); err != nil {
		return "", err
	}
	// codesign accepts any engine of the same team inside the app. Bind this
	// one to the app's own seal, so an engine and companions of different
	// releases cannot be combined.
	if err := confirm.CheckSealedCode(ctx, engineCodesign, staged, "MacOS/openbox"); err != nil {
		return "", err
	}
	return engine, checkNewerRelease(engine, probe, ap)
}

// checkStagedModes refuses what codesign does not seal but the install would
// keep: a folder that holds nothing, and a companion that cannot run.
func checkStagedModes(staged string) error {
	resources := filepath.Join(staged, "Contents", "Resources")
	dialog := filepath.Join(resources, approvalAppBundle, "Contents", "MacOS")
	jev := filepath.Join(resources, lms.JevBundleDir)
	return filepath.WalkDir(staged, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entries, err := os.ReadDir(path); err != nil || len(entries) == 0 {
				return errCheckUpdateApp
			}
			return nil
		}
		dir := filepath.Dir(path)
		program := dir == dialog || dir == jev && filepath.Ext(path) != ".gguf" || path == filepath.Join(resources, confirm.Binary)
		if fi, err := entry.Info(); err != nil || program && fi.Mode().Perm()&0o111 == 0 {
			return errCheckUpdateApp
		}
		return nil
	})
}

// checkEngineMachine requires a program for this service's processor alone.
// codesign describes one part of a universal program, so the seal and version
// checks would miss an older release in another part. A seam because the
// tests' stand-in engines are scripts.
var checkEngineMachine = func(engine string) error {
	want := map[string]macho.Cpu{"arm64": macho.CpuArm64, "amd64": macho.CpuAmd64}[runtime.GOARCH]
	program, err := macho.Open(engine)
	if err != nil {
		return errors.New("the app's engine is not a program for one processor")
	}
	defer program.Close()
	if want == 0 || program.Cpu != want {
		return errors.New("the app is for another kind of Mac")
	}
	return nil
}

// checkNewerRelease requires the engine to be a release newer than the
// installed one. An equal version is a repair, which stays with the prompt.
// Both run as the developer, so they and all they write are in probe: a
// folder left beside the installed engine would stop an uninstall.
func checkNewerRelease(engine, probe string, ap activation.AdminPlan) error {
	next, err := probeStagedVersion(engine, probe, ap)
	if err != nil {
		return fmt.Errorf("reading the version of the update: %w", err)
	}
	scratch := filepath.Join(probe, "installed")
	if err := os.Mkdir(scratch, 0o755); err != nil {
		return err
	}
	installed, err := probeEngineVersion(devconfig.AdminEnginePath(), ap, scratch)
	if err != nil {
		return fmt.Errorf("reading the version of the installed checks: %w", err)
	}
	if !next.release || !installed.release || next.sem == nil || installed.sem == nil || !next.sem.GreaterThan(installed.sem) {
		return fmt.Errorf("version %s is not a newer release than the installed %s", next.raw, installed.raw)
	}
	return nil
}

// probeStagedVersion runs a copy of the checked engine from probe, which it
// opens to every account.
func probeStagedVersion(engine, probe string, ap activation.AdminPlan) (engineVersion, error) {
	if err := os.Chmod(probe, 0o755); err != nil {
		return engineVersion{}, err
	}
	copied := filepath.Join(probe, "openbox")
	budget := int64(maxEngineBytes)
	if _, err := copyEngineTree(engine, copied, true, func(*os.File, os.FileInfo) error { return nil }, &budget); err != nil {
		return engineVersion{}, err
	}
	scratch := filepath.Join(probe, "update")
	if err := os.Mkdir(scratch, 0o755); err != nil {
		return engineVersion{}, err
	}
	return probeEngineVersion(copied, ap, scratch)
}

// runCheckServiceApply is the staged release installing itself as root, with
// the same steps as an update an administrator approved.
func runCheckServiceApply(account string) int {
	err := func() error {
		uid, err := strconv.Atoi(account)
		if err != nil || uid <= 0 || !checkServiceAvailable() || os.Geteuid() != 0 {
			return errors.New("only the update service can run this step")
		}
		source, err := desktopEngineExecutable()
		if err != nil {
			return err
		}
		return applyDesktopEngineUpdate(activation.AdminPlan{
			UID:     uid,
			Purpose: activation.AdminPurposeUpdateEngine,
			Ops:     []activation.AdminOp{{Kind: activation.AdminOpInstallEngine, Args: map[string]string{"source": source}}},
		}, "", source, func(activation.AdminOpResult) {})
	}()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return exitError
	}
	return exitOK
}

// requestCheckUpdate asks the service at socket to install app's checks.
var requestCheckUpdate = func(app string) error {
	return requestCheckUpdateAt(checkServiceSocket, app, checkServiceStart, checkUpdateLimit)
}

func requestCheckUpdateAt(socket, app string, start, limit time.Duration) error {
	conn, err := net.DialTimeout("unix", socket, start)
	if err != nil {
		return fmt.Errorf("the update service did not answer: %w", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(start)); err != nil {
		return err
	}
	if err := json.NewEncoder(conn).Encode(checkUpdateRequest{App: app}); err != nil {
		return fmt.Errorf("the update service did not answer: %w", err)
	}
	replies := json.NewDecoder(io.LimitReader(conn, 2*maxCheckUpdateMessage))
	next := func() (checkUpdateReply, error) {
		var r checkUpdateReply
		if err := replies.Decode(&r); err != nil {
			return r, fmt.Errorf("the update service did not answer: %w", err)
		}
		if r.Error != "" {
			return r, errors.New(r.Error)
		}
		return r, nil
	}
	if r, err := next(); err != nil {
		return err
	} else if !r.Started {
		return errors.New("the update service gave an unexpected answer")
	}
	if err := conn.SetDeadline(time.Now().Add(limit)); err != nil {
		return err
	}
	_, err = next()
	return err
}

// autoUpdateManagedEngine updates the protected checks through the service
// when it is installed, and never opens an administrator prompt. It prints
// the status that remains, so a failed update is offered the usual way.
func (a *app) autoUpdateManagedEngine() int {
	if code, stop := a.refuseInAgentSession("openbox setup"); stop {
		return code
	}
	source, err := desktopEngineExecutable()
	if err != nil {
		return a.errorf("%v", err)
	}
	status, _ := inspectManagedEngine(source)
	if app, ok := enclosingApp(source); ok && status.State == "available" && checkServiceInstalled() {
		if pending, err := setupPending(); err != nil || pending["recovery_required"] == true {
			return a.errorf("finish recovering setup before updating protection")
		}
		failure := requestCheckUpdate(app)
		status, _ = inspectManagedEngine(source)
		if failure != nil && status.State != "current" {
			status.Message = fmt.Sprintf("Catalyst could not update its checks by itself: %v. Approve the update to finish it.", failure)
		}
	}
	return a.printDocument(map[string]any{"event": "result", "ok": true, "managed_engine": status})
}

// enclosingApp is the macOS app whose Contents/MacOS holds the engine.
func enclosingApp(engine string) (string, bool) {
	macOS := filepath.Dir(engine)
	contents := filepath.Dir(macOS)
	app := filepath.Dir(contents)
	return app, filepath.Base(macOS) == "MacOS" && filepath.Base(contents) == "Contents" && filepath.Ext(app) == ".app"
}
