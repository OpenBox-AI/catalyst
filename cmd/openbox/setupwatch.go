package main

import (
	"errors"
	"fmt"
	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/selflaunch"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

func setupSameProcess(pid int, identity string) bool {
	return setupProcessAlive(pid) && (identity == "" || setupProcessIdentity(pid) == identity)
}
func startSetupWatchdog(id string) error {
	exe, err := selflaunch.Path()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "setup-watch", id)
	configureSetupWatch(cmd)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := startSelf(cmd); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	home, err := devconfig.Home()
	if err != nil {
		return err
	}
	dir, _ := setuptransaction.Path(home, id)
	until := time.Now().Add(5 * time.Second)
	for time.Now().Before(until) {
		if _, err := os.Stat(filepath.Join(dir, "watching")); err == nil {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("setup recovery process did not become ready")
}
func (a *app) runSetupWatch(args []string) int {
	if len(args) != 1 {
		return exitUsage
	}
	home, err := devconfig.Home()
	if err != nil {
		return exitError
	}
	dir, err := setuptransaction.Path(home, args[0])
	if err != nil {
		return exitError
	}
	if err := os.WriteFile(filepath.Join(dir, "watching"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		return exitError
	}
	for {
		s, err := setuptransaction.Read(dir)
		if err != nil {
			return exitError
		}
		if s.Status == "committed" || s.Status == "rolled_back" {
			_ = setuptransaction.Prune(dir)
			return exitOK
		}
		failed := !setupSameProcess(s.OwnerPID, s.OwnerIdentity) || (s.WorkerPID > 0 && !setupSameProcess(s.WorkerPID, s.WorkerIdentity))
		if s.Status == "recovering" {
			return exitError
		}
		if failed {
			if s.WorkerPID > 0 && setupSameProcess(s.WorkerPID, s.WorkerIdentity) {
				terminateSetupWorker(s.WorkerPID, false)
				until := time.Now().Add(3 * time.Second)
				for setupProcessAlive(s.WorkerPID) && time.Now().Before(until) {
					time.Sleep(25 * time.Millisecond)
				}
				if setupProcessAlive(s.WorkerPID) {
					terminateSetupWorker(s.WorkerPID, true)
				}
				// A PID with no dedicated process group is never killed indiscriminately.
				if setupProcessAlive(s.WorkerPID) {
					time.Sleep(100 * time.Millisecond)
					continue
				}
			}
			recovered, err := a.rollbackAbandonedSetup(dir)
			if err != nil {
				_ = os.WriteFile(filepath.Join(dir, "recovery-error"), []byte(fmt.Sprint(err)), 0600)
				return exitError
			}
			if recovered {
				return exitOK
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (a *app) rollbackAbandonedSetup(dir string) (bool, error) {
	guard := flock.New(filepath.Join(dir, "operation.lock"))
	if err := guard.Lock(); err != nil {
		return false, err
	}
	defer guard.Unlock()
	// A successful worker clears its PID before exiting. Recheck the journal
	// under the operation lock so an earlier observation cannot undo success.
	s, err := setuptransaction.Read(dir)
	if err != nil {
		return false, err
	}
	if s.Status == "committed" || s.Status == "rolled_back" {
		return true, nil
	}
	if s.Status == "recovering" {
		return false, errors.New("setup recovery requires attention")
	}
	workerAlive := s.WorkerPID > 0 && setupSameProcess(s.WorkerPID, s.WorkerIdentity)
	if setupSameProcess(s.OwnerPID, s.OwnerIdentity) && (s.WorkerPID == 0 || workerAlive) {
		return false, nil
	}
	// The next watch pass must stop a newly observed abandoned worker before
	// recovery; never restore files while a live worker can still write them.
	if workerAlive {
		return false, nil
	}
	return true, a.rollbackSetupLocked(dir)
}
