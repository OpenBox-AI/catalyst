package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewayservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

const gatewayReadyTimeout = 10 * time.Second

func gatewayIdentity(homeDir string) laneIdentity {
	return laneIdentity{
		unitPath:     gatewayservice.UnitPath(runtime.GOOS, homeDir),
		launchdLabel: laneservice.QualifiedLabel(gatewayservice.LaunchdLabel, homeDir),
		systemdUnit:  gatewayservice.SystemdUnitName,
		homeDir:      homeDir,
		serviceLabel: laneservice.GatewayLabel,
	}
}

// selfPath is the binary a supervisor unit will name. It refuses a temporary
// build, which is the one shape that produces a unit pointing at a file that
// will not exist.
//
// `go run` compiles to a temp directory and deletes the binary on exit. The
// hooks are safe -- they name the stable copy in the plugin bundle -- but a
// lane unit names THIS path, with KeepAlive and Restart=always. So the daemon
// comes up, passes its readiness check, gets the proxy and CA env keys written
// behind it, and then vanishes: on the next login the supervisor restart-loops
// a missing file while every model call fails closed against a dead port. It
// was reachable only through an opt-in flag before; an install brings the lanes
// up by default now, so it is the default path for anyone running from source.
func (a *app) selfPath() (string, error) {
	binPath, err := executableFn()
	if stable := setuptransaction.EnginePath(); stable != "" {
		binPath = stable
		err = nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot resolve this binary's path for the service unit: %w", err)
	}
	if reason := temporaryBuild(binPath); reason != "" {
		return "", fmt.Errorf("refusing to install a supervisor unit that points at %s: %s.\n"+
			"  The unit would outlive that file, and a supervisor cannot restart a binary that is\n"+
			"  gone -- every model call would then fail against a dead port.\n"+
			"  Build it somewhere that survives first:  go build -o ./openbox ./cmd/openbox && ./openbox init …",
			binPath, reason)
	}
	return binPath, nil
}

// executable is a seam only so a test can present a temporary path without
// building one.
var executableFn = os.Executable

// temporaryBuild names why a path is not durable, or "" when it is.
//
// The signal is a go-build cache segment, which is precisely what `go run`
// produces and deletes. Refusing everything under the temp directory instead
// would be both too broad and self-contradicting: `go build -o /tmp/openbox` is
// the remedy this refusal recommends, and it lands there.
func temporaryBuild(path string) string {
	for _, seg := range strings.Split(filepath.Clean(path), string(filepath.Separator)) {
		if strings.HasPrefix(seg, "go-build") {
			return "it is a `go run` build, deleted when the command exits"
		}
	}
	return ""
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (a *app) removeGateway(homeDir string, tasks ...uninstallTask) error {
	return a.removeLane(laneRemoval{
		label:         "gateway",
		tasks:         tasks,
		laneIdentity:  gatewayIdentity(homeDir),
		uninstallUnit: func() error { return uninstallUnitFn(runtime.GOOS, homeDir) },
		deactivate:    func() error { return a.deactivateGateway(homeDir) },
	})
}

// deactivateGateway takes the gateway's base URL out of Claude Code's
// settings, restoring the value that was there before OpenBox. With nothing
// of OpenBox's there, it changes nothing and reports nothing.
func (a *app) deactivateGateway(homeDir string) error {
	removed, restored, err := gatewayservice.RemoveEnvDetailed(homeDir)
	if err != nil {
		return err
	}
	for _, key := range removed {
		a.row("removed", "%s from %s", key, gatewayservice.SettingsPath(homeDir))
	}
	if restored != "" {
		a.row("restored", "%s = %s (the value that was there before OpenBox)",
			gatewayservice.EnvKey, restored)
	}
	return nil
}

// loadUnit best-effort by design on the unload side, strict here: if the
// supervisor will not take it, the caller must not proceed to the env write.
func (a *app) loadUnit(id laneIdentity) error {
	if err := captureSetupService(id); err != nil {
		return err
	}
	switch runtime.GOOS {
	case "darwin":
		// The legacy load is a fallback for a non-race bootstrap failure that
		// load still accepts; when both refuse, both reasons are returned,
		// since the first is usually the one that explains it. Race-classified
		// failures retry below because load can falsely succeed without a job.
		domain := "gui/" + currentUID()
		bootErr := run("launchctl", "bootstrap", domain, id.unitPath)
		if bootErr == nil {
			return nil
		}
		// bootout is asynchronous: the daemon can release its port before
		// launchd finishes removing the old label. A same-label bootstrap in
		// that window returns code 37. `launchctl print` can report the label
		// absent before the transaction will accept another bootstrap, so the
		// bootstrap itself is the readiness probe; the legacy load would hit
		// the same race.
		if launchdBootstrapRetryableAfterStop(bootErr) {
			retryErr, waitErr := retryLaunchdBootstrapAfterStop(domain, id, gatewayStopTimeout)
			if waitErr != nil {
				return fmt.Errorf("%w; waiting for the previous launchd job to finish stopping: %w", bootErr, waitErr)
			}
			if retryErr == nil {
				return nil
			}
			bootErr = fmt.Errorf("%w; bootstrap retry after the previous job stopped: %w", bootErr, retryErr)
		}
		if loadErr := run("launchctl", "load", "-w", id.unitPath); loadErr != nil {
			return fmt.Errorf("%w; %w", bootErr, loadErr)
		}
		return nil
	case "linux":
		if err := run("systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
		return run("systemctl", "--user", "enable", "--now", id.systemdUnit)
	case "windows":
		return startLaneTask(id)
	default:
		return fmt.Errorf("no supervisor integration for %s", runtime.GOOS)
	}
}

func (a *app) unloadUnit(id laneIdentity) {
	_ = stopUnit(id)
}

// Windows registration is independent of the descriptor. Keep the prior
// descriptor intact when the scheduler cannot verify that the task stopped.
func (a *app) stopForReplacement(id laneIdentity) error {
	if runtime.GOOS == "windows" {
		return stopUnit(id)
	}
	a.unloadUnit(id)
	return nil
}

// stopUnit stops a persistent supervisor job without removing its unit. Setup
// and rollback use unloadUnit's best-effort wrapper; uninstall calls stopUnit
// directly so a real stop failure can keep the unit for a retry.
func stopUnit(id laneIdentity) error {
	if err := captureSetupService(id); err != nil {
		return err
	}
	switch runtime.GOOS {
	case "darwin":
		return stopLaunchdJob(id.launchdLabel, id.unitPath)
	case "linux":
		if err := run("systemctl", "--user", "disable", "--now", id.systemdUnit); err != nil && !supervisorJobAbsent(err) {
			return err
		}
		return run("systemctl", "--user", "daemon-reload")
	case "windows":
		return stopLaneTask(id)
	}
	return nil
}

func stopLaunchdJob(label, unitPath string) error {
	bootErr := run("launchctl", "bootout", "gui/"+currentUID()+"/"+label)
	if bootErr == nil || supervisorJobAbsent(bootErr) {
		return nil
	}
	if unitPath == "" {
		return bootErr
	}
	loadErr := run("launchctl", "unload", unitPath)
	if loadErr == nil || supervisorJobAbsent(loadErr) {
		return nil
	}
	return errors.Join(bootErr, loadErr)
}

const launchdJobPollInterval = 25 * time.Millisecond

func launchdBootstrapRetryableAfterStop(err error) bool {
	if err == nil {
		return false
	}
	if strings.Contains(strings.ToLower(err.Error()), "operation already in progress") {
		return true
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	// launchd reports the same post-bootout transaction window as either
	// EINPROGRESS (37) or EIO (5). Both are transient here: the bootstrap is
	// the readiness probe, and the shared deadline keeps a persistent EIO
	// from being mistaken for success.
	return exitErr.ExitCode() == 37 || exitErr.ExitCode() == 5
}

// launchdPrintSaysAbsent is intentionally separate from supervisorJobAbsent:
// a nil `launchctl print` result means the job is still present, while the
// generic idempotency helper treats a nil stop result as success.
func launchdPrintSaysAbsent(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return supervisorJobAbsent(err) || strings.Contains(msg, "could not find service")
}

// retryLaunchdBootstrapAfterStop closes the gap between a successful
// asynchronous bootout and a same-label bootstrap. launchd can report a job
// absent before the old transaction is quiescent, so absence permits an
// attempt but only a successful bootstrap proves readiness. A non-race
// bootstrap failure is returned separately so loadUnit may retain its legacy
// fallback; polling failures and timeouts fail closed.
func retryLaunchdBootstrapAfterStop(domain string, id laneIdentity, timeout time.Duration) (bootstrapErr, waitErr error) {
	target := domain + "/" + id.launchdLabel
	deadline := time.Now().Add(timeout)
	if err := waitForLaunchdJobAbsent(target, deadline); err != nil {
		return nil, err
	}

	for {
		retryErr := run("launchctl", "bootstrap", domain, id.unitPath)
		if retryErr == nil {
			return nil, nil
		}
		if !launchdBootstrapRetryableAfterStop(retryErr) {
			return retryErr, nil
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("%s still rejected bootstrap after %s: %w", target, timeout, retryErr)
		}
		wait := time.Until(deadline)
		if wait > launchdJobPollInterval {
			wait = launchdJobPollInterval
		}
		if wait > 0 {
			time.Sleep(wait)
		}
	}
}

func waitForLaunchdJobAbsent(target string, deadline time.Time) error {
	for {
		printErr := run("launchctl", "print", target)
		if launchdPrintSaysAbsent(printErr) {
			return nil
		}
		if printErr != nil {
			return fmt.Errorf("checking %s: %w", target, printErr)
		}
		wait := time.Until(deadline)
		if wait <= 0 {
			return fmt.Errorf("%s was still loaded at the shutdown deadline", target)
		}
		if wait > launchdJobPollInterval {
			wait = launchdJobPollInterval
		}
		time.Sleep(wait)
	}
}

// supervisorJobAbsent recognizes the supervisor's ordinary idempotent result:
// the unit file may exist even though no corresponding job is loaded.
func supervisorJobAbsent(err error) bool {
	if err == nil || laneservice.IsNotInstalled(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, fragment := range []string{
		"no such process",
		"could not find specified service",
		"service not loaded",
		"not loaded",
	} {
		if strings.Contains(msg, fragment) {
			return true
		}
	}
	return false
}

var installUnitFn = gatewayservice.Reinstall

var uninstallUnitFn = gatewayservice.Uninstall

var waitForListenerFn = waitForListener

func waitForListener(addr string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err == nil {
			conn.Close()
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

// run runs a supervisor command. A failure carries the command and what it
// wrote to stderr, which is the only place launchctl and systemctl say why
// ("Bootstrap failed: 5: Input/output error" alone is not a cause, but the
// exit status alone is less).
var run = func(name string, args ...string) error {
	return runSupervisor(name, nil, args...)
}

var readSupervisor = func(name string, args ...string) (string, error) {
	var stdout bytes.Buffer
	err := runSupervisor(name, &stdout, args...)
	return stdout.String(), err
}

func runSupervisor(name string, stdout io.Writer, args ...string) error {
	return runSupervisorContext(context.Background(), name, stdout, args...)
}

func runSupervisorContext(ctx context.Context, name string, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	if _, bounded := ctx.Deadline(); bounded {
		cmd.WaitDelay = 100 * time.Millisecond
	}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return supervisorError(name, args, err, stderr.String())
	}
	return nil
}

// supervisorError names the failed command and its stderr, trimmed to one
// line.
func supervisorError(name string, args []string, err error, stderr string) error {
	verb := name
	if len(args) > 0 {
		verb += " " + args[0]
	}
	msg := strings.Join(strings.Fields(stderr), " ")
	if msg == "" {
		return fmt.Errorf("%s: %w", verb, err)
	}
	return fmt.Errorf("%s: %s (%w)", verb, msg, err)
}

var currentUID = func() string { return fmt.Sprint(os.Getuid()) }

func (a *app) homeDir() string {
	if h := a.getenv("HOME"); h != "" {
		return h
	}
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}

// portOccupied is a var like installUnitFn: it reaches the real network, which the
// machine running this suite has its own lanes on.
var portOccupied = func(addr string) (bool, string) {
	conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false, ""
	}
	conn.Close()
	return true, " (something is already listening there)"
}

// gatewayHome refusing is the only safe answer: a home the process cannot name
// is not a home it may guess.
func (a *app) gatewayHome() (string, int) {
	home := a.homeDir()
	if home == "" {
		return "", a.errorf("cannot resolve a home directory for the gateway configuration: " +
			"set HOME to an absolute path. Refusing to write to paths relative to the current " +
			"directory, which would put " + gatewayservice.EnvKey + " in this project's own settings file")
	}
	if !filepath.IsAbs(home) {
		return "", a.errorf("HOME is %q, which is not absolute; the gateway's unit and settings paths would resolve against the current directory", home)
	}
	return home, exitOK
}

const gatewayStopTimeout = 5 * time.Second

var waitForPortFreeFn = waitForPortFree

func waitForPortFree(addr string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for {
		if occupied, _ := portOccupied(addr); !occupied {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func unitDescribesAddr(unitPath, addr string) bool {
	if unitPath == "" || addr == "" {
		return false
	}
	body, err := os.ReadFile(unitPath)
	if err != nil {
		return false
	}
	return containsAddrToken(string(body), addr)
}

func containsAddrToken(body, addr string) bool {
	for i := 0; ; {
		j := strings.Index(body[i:], addr)
		if j < 0 {
			return false
		}
		start := i + j
		end := start + len(addr)
		if !addrByte(body, start-1) && !addrByte(body, end) {
			return true
		}
		i = start + 1
	}
}

func addrByte(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return false
	}
	c := s[i]
	return c >= '0' && c <= '9' ||
		c >= 'a' && c <= 'z' ||
		c >= 'A' && c <= 'Z' ||
		c == '.' || c == ':' || c == '-' || c == '_' || c == '[' || c == ']'
}
