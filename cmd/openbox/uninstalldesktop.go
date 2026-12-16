package main

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

// An in-memory purpose used by the fixed elevated command only. A plan read
// from the user's account cannot request it.
const uninstallApprovalRepair = "prepare-uninstall-approval"

// Tests of the registered uninstaller replace the UAC round trip.
var requestUninstallApprovalRepair = platformUninstallApprovalRepair

// A stopped service uses the engine already installed. Only an absent engine
// needs a copy from the signed uninstaller. An ownership or filesystem error
// must not be mistaken for an unfinished installation.
func uninstallApprovalRepairOps(source string, engineErr error) ([]activation.AdminOp, error) {
	var ops []activation.AdminOp
	if engineErr != nil {
		if !errors.Is(engineErr, os.ErrNotExist) {
			return nil, engineErr
		}
		ops = append(ops, activation.AdminOp{Kind: activation.AdminOpInstallEngine, Args: map[string]string{"source": source}})
	}
	return append(ops, activation.AdminOp{Kind: activation.AdminOpInstallApprovalService}), nil
}

func desktopStopped() error {
	running, known := desktopAppRunningFn(context.Background())
	if !known {
		return errors.New("could not check whether the OpenBox app has closed")
	}
	if running {
		return errors.New("OpenBox is still closing. Wait a moment and retry")
	}
	return nil
}

// The interactive CLI prints the reason for a failed step on stderr. Keep
// one actionable line for a native window reading the final machine result.
type uninstallWarning struct{ message string }

func (w *uninstallWarning) Write(p []byte) (int, error) {
	if w.message == "" {
		for line := range strings.SplitSeq(string(p), "\n") {
			if reason, ok := strings.CutPrefix(strings.TrimSpace(line), "warning: "); ok {
				w.message = reason
				break
			}
		}
	}
	return len(p), nil
}

func (a *app) restoreUninstallSetup(home string) error {
	for {
		pending, err := setupPending()
		if err != nil || pending["recovery_required"] == false {
			return err
		}
		id, ok := pending["transaction"].(string)
		if !ok {
			return errors.New("the journal does not identify the interrupted setup")
		}
		dir, err := setuptransaction.Path(home, id)
		if err != nil {
			return err
		}
		state, err := setuptransaction.Read(dir)
		if err != nil {
			return err
		}
		if setupSameProcess(state.OwnerPID, state.OwnerIdentity) {
			return errors.New("setup is still running. Wait a moment and retry")
		}
		if err := a.rollbackSetup(dir); err != nil {
			return err
		}
	}
}

// A restore interrupted by an OS-initiated close owns the transfer lock.
// Finish that same recovery the desktop normally runs on startup before
// taking the ordinary uninstall locks. A recovery marker never grants consent.
func (a *app) prepareUninstallTransfer(home string) error {
	pending, err := transferExists(filepath.Join(home, transferTransactionDir))
	if err != nil || !pending {
		return err
	}
	if err := agentSessionRefusal(a.getenv); err != nil {
		return err
	}
	if err := desktopStopped(); err != nil {
		return err
	}
	in, err := readMachineInput(a.stdin)
	if err != nil {
		return err
	}
	a.machineIn = &in
	if !in.Confirm {
		return errors.New("uninstall was not confirmed")
	}
	dirs := desktopDataDirs(a.homeDir(), runtime.GOOS, a.getenv)
	if len(dirs) == 0 {
		return errors.New("could not find the desktop folder needed for restore recovery")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if code := a.recoverTransferOperation(ctx, home, dirs[0]); code != "" {
		return fmt.Errorf("the interrupted OpenBox restore could not finish (%s). Its recovery files were kept", code)
	}
	return nil
}

// Use the same owned configuration surfaces as uninstall. Running general
// status here would open the store we have just deleted.
func (a *app) verifyDesktopRemoval(inv uninstallInventory) error {
	if err := desktopStopped(); err != nil {
		return err
	}
	if listUninstallTasks != nil {
		tasks, err := listUninstallTasks(inv.home)
		if err != nil {
			return fmt.Errorf("check scheduled tasks: %w", err)
		}
		if len(tasks) != 0 {
			return fmt.Errorf("scheduled task %s is still installed", tasks[0].path)
		}
	}
	for _, path := range append(desktopDataDirs(inv.home, runtime.GOOS, a.getenv), inv.openboxHome) {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return fmt.Errorf("check %s: %w", path, err)
			}
			return fmt.Errorf("%s still exists", path)
		}
	}
	remaining := a.uninstallInventory(inv.home)
	for _, surface := range remaining.hookSurfaces {
		if surface.present {
			return fmt.Errorf("OpenBox hooks still exist in %s", surface.path)
		}
	}
	if remaining.codexOtelPresent || len(remaining.lanes) > 0 || remaining.unrecordedLane || remaining.scannerUnit != "" || remaining.resourcesUnit != "" || remaining.pluginDir != "" {
		return errors.New("an OpenBox background job, plugin, or agent connection is still installed")
	}
	return nil
}

type installedDesktopFile struct {
	path string
	info os.FileInfo
}

// Root.Lstat reads the identity from a file handle on Windows. Plain os.Lstat
// can defer that lookup until SameFile and then see a later file at the path.
func desktopRuntimeFileInfo(path string) (os.FileInfo, error) {
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.Lstat(filepath.Base(path))
}

// Capture file identity before cleanup. A binary belonging to another program
// in the user's shared bin folder must never be executed or removed.
func desktopRuntimeFiles(home string) ([]installedDesktopFile, error) {
	dir := filepath.Join(home, ".local", "bin")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	const cli = "openbox.exe"
	var files []installedDesktopFile
	for _, entry := range entries {
		name := entry.Name()
		base := name
		if strings.HasPrefix(name, ".") {
			before, pid, ok := strings.Cut(name[1:], ".old.")
			if _, err := strconv.ParseUint(pid, 10, 32); !ok || err != nil {
				continue
			}
			base = before
		}
		if base != cli && base != "openbox-lane.exe" {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := desktopRuntimeFileInfo(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("cannot verify the owner of %s", path)
		}
		build, err := buildinfo.ReadFile(path)
		if err != nil || build.Path != "github.com/openbox-ai/openbox-shift-left/cmd/openbox" {
			return nil, fmt.Errorf("cannot verify that %s belongs to OpenBox", path)
		}
		if name == cli {
			if err := verifyUninstallVersion(path); err != nil {
				return nil, fmt.Errorf("checking %s: %w", path, err)
			}
		}
		files = append(files, installedDesktopFile{path, info})
	}
	return files, nil
}

func verifyUninstallVersion(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out versionProbeOutput
	cmd := exec.CommandContext(ctx, path, "version", "--json")
	cmd.WaitDelay = 100 * time.Millisecond
	cmd.Stdout, cmd.Stderr = &out, io.Discard
	if cmd.Run() != nil {
		// The package metadata already identified this file as OpenBox. An
		// older broken installation can be removed by the bundled engine.
		return nil
	}
	return checkRemovalVersion(out.Bytes(), version)
}

func checkRemovalVersion(output []byte, bundledVersion string) error {
	var doc struct {
		Schema     int             `json:"schema_version"`
		Version    string          `json:"version"`
		Protection json.RawMessage `json:"session_protection_version"`
	}
	if json.Unmarshal(output, &doc) != nil || doc.Schema != 1 {
		return errors.New("the installed command-line tool returned an unknown version format")
	}
	installed, err := semver.StrictNewVersion(strings.TrimPrefix(doc.Version, "v"))
	bundled, bundleErr := semver.StrictNewVersion(strings.TrimPrefix(bundledVersion, "v"))
	switch string(doc.Protection) {
	case "", "0", "1":
	default:
		return errors.New("use an uninstaller that supports the protection version of the installed command-line tool")
	}
	if err != nil || bundleErr != nil || installed.GreaterThan(bundled) {
		return errors.New("use an OpenBox uninstaller at least as new as the installed command-line tool")
	}
	return nil
}

func removeDesktopRuntime(files []installedDesktopFile) error {
	for _, file := range files {
		info, err := desktopRuntimeFileInfo(file.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !os.SameFile(file.info, info) || file.info.Size() != info.Size() || !file.info.ModTime().Equal(info.ModTime()) {
			return fmt.Errorf("%s changed while OpenBox was closing. Retry to check the new copy", file.path)
		}
		if err := os.Remove(file.path); err != nil {
			return err
		}
	}
	return nil
}

// The registered Windows uninstaller supplies the machine confirmation on
// stdin. Expose just the final message to the native window. The same CLI
// entry, locks, agent-session refusal and cleanup checks still run.
func (a *app) desktopUninstallReport() int {
	output := a.stdout
	deadline := time.Now().Add(15 * time.Second)
	for {
		running, known := desktopAppRunningFn(context.Background())
		if !known {
			fmt.Fprintln(output, "Windows could not check whether OpenBox has closed.")
			return exitError
		}
		if !running {
			break
		}
		if time.Now().After(deadline) {
			fmt.Fprintln(output, "OpenBox is still finishing an operation. Wait a moment and retry.")
			return exitError
		}
		time.Sleep(250 * time.Millisecond)
	}
	var diagnostics bytes.Buffer
	a.stdout, a.stderr = io.Discard, &diagnostics
	code := a.transferEntry([]string{"uninstall", "--desktop", "--json"})
	if code == exitOK && a.resultFields["desktop_removed"] == true {
		return exitOK
	}
	message := a.lastError
	if a.machineFail != nil {
		message = a.machineFail.message
	}
	if message == "" {
		for _, line := range strings.Split(diagnostics.String(), "\n") {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "warning:") || strings.HasPrefix(line, "error:") {
				message = line
				break
			}
		}
	}
	if message == "" {
		message = strings.TrimSpace(diagnostics.String())
		if message == "" || len(message) > 700 {
			message = "OpenBox could not verify removal of its background jobs and local data."
		}
	}
	fmt.Fprintln(output, message)
	return exitError
}
