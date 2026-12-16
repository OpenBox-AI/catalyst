package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// removeLMS stops the helper and removes its LaunchAgent and socket. Its
// recorded state, signature cache and every tool's session store are named
// in the inventory (lmsInventory) and go with the rest of posture and the
// owned directories.
func (a *app) removeLMS(st *uninstallState, home string) {
	sock, _ := lmsSocketPathFn()
	spec := laneservice.LegacyLMS()
	unitPath := spec.LaunchdPath(home)
	if fileExists(unitPath) {
		fmt.Fprintf(a.stdout, "\nRemoving the local model service\n")
		if err := lmsBootout(spec, home); err != nil {
			traceUnit("lms", "stop", err, map[string]any{"unit": unitPath})
			fmt.Fprintf(a.stderr, "warning: could not stop the local model service: %v\n", err)
			st.failed = true
			st.undeleted = appendUnique(st.undeleted, unitPath)
			return
		}
		traceUnit("lms", "stop", nil, map[string]any{"unit": unitPath})
		if err := uninstallLaneUnitFn(spec, "darwin", home); err != nil {
			fmt.Fprintf(a.stderr, "warning: could not remove %s: %v\n", unitPath, err)
			st.failed = true
			st.undeleted = appendUnique(st.undeleted, unitPath)
		} else {
			a.row("removed", "%s", unitPath)
		}
	}
	if sock != "" {
		if err := os.Remove(sock); err != nil && !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(a.stderr, "warning: could not delete %s: %v\n", sock, err)
			st.failed = true
			st.undeleted = appendUnique(st.undeleted, sock)
		}
	}
}

// lmsInventory is the local model service's share of uninstallInventory:
// files swept as posture (the unit, so an LMS-only machine is not reported
// clean; the recorded state and availability; the signature cache) and every tool's session
// store, swept as an owned directory.
func lmsInventory(home string) (posture, ownedDirs []string) {
	if p := laneservice.LegacyLMS().LaunchdPath(home); fileExists(p) {
		posture = append(posture, p)
	}
	for _, file := range []string{"lms-state.json", "lms-verified.json", "lms-availability.json", "inference.json", "inference-claude-code-availability.json", "inference-codex-availability.json", "inference-claude-code-last.json", "inference-codex-last.json"} {
		if p, err := legacyModelPath(file); err == nil && fileExists(p) {
			posture = append(posture, p)
		}
	}
	if p, err := legacyModelPath("inference-queue"); err == nil && dirExists(p) {
		ownedDirs = append(ownedDirs, p)
	}
	if p, err := lmstrace.ConfigPath(); err == nil && fileExists(p) {
		posture = append(posture, p)
	}
	for _, tool := range provider.Supported() {
		if dir, err := constraints.SessionsDir(tool); err == nil && dirExists(dir) {
			ownedDirs = append(ownedDirs, dir)
		}
	}
	return posture, ownedDirs
}

// runLMSMigrate retires only artifacts created by the former model service.
// The full uninstall inventory also contains sessions and must never be used here.
func (a *app) runLMSMigrate(args []string) int {
	if len(args) != 0 {
		return a.errorf("openbox lms migrate takes no arguments")
	}
	if lmsGOOS != "darwin" {
		return exitOK
	}
	exe, err := executableFn()
	if stable := setuptransaction.EnginePath(); stable != "" {
		exe = stable
		err = nil
	}
	if err != nil {
		return a.errorf("locate installed CLI: %v", err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return a.errorf("resolve installed CLI: %v", err)
	}
	dir := filepath.Dir(exe)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := verifyHelper(ctx, filepath.Join(dir, confirm.Binary)); err != nil {
		return a.errorf("verify installed confirmation helper: %v", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return a.errorf("locate LaunchAgent: %v", err)
	}
	// A partially removed installation can leave a running job without a plist.
	spec := laneservice.LegacyLMS()
	if !fileExists(spec.LaunchdPath(home)) && fileExists(filepath.Join(dir, laneservice.LMSBinary)) {
		if setuptransaction.Active() {
			return a.errorf("legacy model service has no restorable unit; recover it in Settings before setup")
		}
		if err := stopLaunchdJob(spec.LaunchdLabel(home), ""); err != nil {
			return a.errorf("stop legacy model service: %v", err)
		}
	}
	st := &uninstallState{}
	a.removeLMS(st, home)
	if st.failed {
		return exitError
	}
	paths := []string{filepath.Join(dir, laneservice.LMSBinary)}
	for _, name := range []string{"lms-state.json", "lms-verified.json", "lms-availability.json"} {
		path, err := legacyModelPath(name)
		if err != nil {
			return a.errorf("locate %s: %v", name, err)
		}
		paths = append(paths, path)
	}
	for _, path := range paths {
		if err := setuptransaction.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return a.errorf("remove %s: %v", path, err)
		}
	}
	return exitOK
}
