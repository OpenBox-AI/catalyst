package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	safetystore "github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func desktopTransferLockPath(home string) string {
	return filepath.Join(home, ".transfer.lock")
}

func openDesktopTransferLock(path string) (*flock.Flock, error) {
	flags := os.O_RDWR
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		flags |= os.O_CREATE
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0:
		return nil, errors.New("invalid backup lock")
	}
	return flock.New(path, flock.SetPermissions(0o600), flock.SetFlag(flags)), nil
}

func acquireDesktopTransferLock(path string, try func(*flock.Flock) (bool, error)) (func(), error) {
	lock, err := openDesktopTransferLock(path)
	if err != nil {
		return nil, err
	}
	acquired, err := try(lock)
	if err != nil || !acquired {
		_ = lock.Close()
		return nil, errors.New("backup writers are busy")
	}
	return func() { _ = lock.Close() }, nil
}

func lockDesktopTransfer(ctx context.Context, home string, exclusive bool) (func(), error) {
	return acquireDesktopTransferLock(desktopTransferLockPath(home), func(lock *flock.Flock) (bool, error) {
		if exclusive {
			return lock.TryLockContext(ctx, 25*time.Millisecond)
		}
		return lock.TryRLockContext(ctx, 25*time.Millisecond)
	})
}

func tryDesktopTransferReadLock(home string) (func(), error) {
	return acquireDesktopTransferLock(desktopTransferLockPath(home), (*flock.Flock).TryRLock)
}

// transferEntry wraps finite CLI commands at the real process boundary.
// Network lanes keep their lease through shutdown.
func (a *app) transferEntry(args []string) int {
	if len(args) > 0 && slices.Contains([]string{"telemetry", "transport", "gateway"}, args[0]) && (len(args) == 1 || args[1] != "status") {
		return a.withTransferLaneLease(args)
	}
	if len(args) == 0 || slices.Contains([]string{
		"desktop-transfer", "help", "-h", "--help", "version", "-v", "--version",
		"setup-watch", "launch", "lane-run", "scanner", "admin-apply", "approval-service",
		"approval-confirm", "approval-consent", "approval-key",
	}, args[0]) {
		return a.run(args)
	}
	home, err := devconfig.Home()
	if args[0] == "hook" {
		validHookHome := true
		if len(args) >= 3 && args[2] == "--home" {
			if path, _, parseErr := splitHookHome(args[2:]); parseErr == nil {
				home, err = path, nil
			} else {
				validHookHome = false
			}
		}
		if len(args) >= 3 && validHookHome && err == nil && protectionSuspendsHooks(home) {
			// Provider callbacks have a payload pipe. Git's hooks can inherit
			// a terminal and must return without waiting for input.
			if args[1] != "git" && a.stdin != nil {
				_, _ = io.CopyN(io.Discard, a.stdin, hookflow.MaxHookPayload)
			}
			return exitOK
		}
		if code, handled := a.tryFailClosed(args[1:]); handled {
			return code
		}
	}
	if err != nil {
		return a.run(args)
	}
	if _, err := os.Lstat(home); errors.Is(err, os.ErrNotExist) {
		return a.run(args)
	}
	if runtime.GOOS == "windows" && len(args) == 3 && args[0] == "uninstall" && slices.Contains(args, "--desktop") && slices.Contains(args, "--json") {
		if err := a.prepareUninstallTransfer(home); err != nil {
			a.enterMachineMode()
			return a.finishMachine(a.errorf("%v", err))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	release, err := lockDesktopTransfer(ctx, home, false)
	cancel()
	if err == nil {
		release = a.trackUninstallLock(args, desktopTransferLockPath(home), release)
		defer release()
		if pending, err := transferExists(filepath.Join(home, transferTransactionDir)); err == nil && !pending {
			return a.runWithProtectionLock(home, args)
		}
	}
	const message = "OpenBox data restore is in progress or needs recovery. Retry after it finishes."
	fmt.Fprintln(a.stderr, message)
	if len(args) >= 3 && args[0] == "hook" {
		if engine, e := hookEngineFn(args[1]); e == nil {
			_, rest, _ := splitHookHome(args[2:])
			if len(rest) > 0 {
				if refuser, ok := engine.(provider.MaintenanceRefuser); ok {
					return refuser.RefuseMaintenance(rest[0], message, a.stdout)
				}
				if runner, ok := engine.(provider.FailClosedRunner); ok {
					return runner.RunFailClosed(rest[0], a.stderr)
				}
			}
		}
		return 2
	}
	return exitError
}

func transferMaintenance(home string) (func(), bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	release, err := lockDesktopTransfer(ctx, home, false)
	if err != nil {
		return nil, false
	}
	pending, err := transferExists(filepath.Join(home, transferTransactionDir))
	if err != nil || pending {
		release()
		return nil, false
	}
	return release, true
}

func drainTransferScanner(ctx context.Context, home string) error {
	path := safetystore.SocketPath(scannerLaneDir(home))
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return errors.New("invalid scanner endpoint")
	}
	client := scanner.Client{Socket: path, Deadline: 200 * time.Millisecond}
	err = client.Drain(ctx, "", 1200*time.Millisecond)
	if errors.Is(err, scanner.ErrUnreachable) {
		return nil
	}
	return err
}

// A network lane may keep background deliveries or enrichments alive after
// its request returns. Hold its lease until every lane writer has shut down.
func (a *app) withTransferLaneLease(args []string) int {
	home, err := devconfig.Home()
	if err != nil {
		return a.run(args)
	}
	release, ok := transferMaintenance(home)
	if !ok {
		return a.errorf("OpenBox backup or recovery is in progress")
	}
	defer release()
	return a.run(args)
}
