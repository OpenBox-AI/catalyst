package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/google/uuid"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// standaloneInventory is the standalone and safety share of
// uninstallInventory: the local identity and acknowledgement directory, the
// safety directory (settings, pending replies, allow grants, feedback log,
// findings, the malicious-package bundle and the device key), the rule
// packs and per-session rule bookkeeping, the scanner unit and its log, and
// the developer's personal rule file. The safety directory exists
// in both modes, because the safety check is on in both.
func standaloneInventory(inv *uninstallInventory) {
	openboxHome, err := devconfig.Home()
	if err != nil {
		return
	}
	// Include unsafe or unreadable paths in the inventory too; removal reports
	// the failure instead of declaring an unexamined ledger absent.
	finopsDir := filepath.Join(openboxHome, "finops")
	if _, err := os.Lstat(finopsDir); !os.IsNotExist(err) {
		inv.finopsDir = finopsDir
	}
	for _, dir := range []string{filepath.Dir(identity.Path(openboxHome)), store.Dir(openboxHome),
		filepath.Join(openboxHome, "org-sessions"), filepath.Join(openboxHome, "constraint-packs"),
		resourcesDir(openboxHome)} {
		if dirExists(dir) {
			inv.ownedDirs = appendUnique(inv.ownedDirs, filepath.Clean(dir))
		}
	}
	// The scanner's and the model helper's logs and the config writers' lock
	// file sit in an OpenBox home, which is never removed recursively, so
	// they are named.
	for _, p := range []string{scannerUnitSpec().LogPath(inv.home), resourcesUnitSpec().LogPath(inv.home),
		laneservice.LegacyLMS().LogPath(inv.home),
		filepath.Join(openboxHome, ".config.lock")} {
		if fileExists(p) {
			inv.posture = appendUnique(inv.posture, p)
		}
	}
	if spec := scannerUnitSpec(); laneInstalled(spec, inv.home) {
		inv.scannerUnit = spec.UnitPath(runtime.GOOS, inv.home)
	}
	if spec := resourcesUnitSpec(); laneInstalled(spec, inv.home) {
		inv.resourcesUnit = spec.UnitPath(runtime.GOOS, inv.home)
	}
	if rules := filepath.Join(openboxHome, localcore.UserRuleFile); fileExists(rules) {
		inv.userRules = rules
	}
	// The empty lock files `openbox rules` keeps outside any repository.
	if dir := ruleLocksDir(); dir != "" && dirExists(dir) {
		inv.ownedDirs = appendUnique(inv.ownedDirs, dir)
	}
	// And the ones `openbox lms login` keeps, one per coding tool.
	if dir := lms.LoginLocksDir(); dir != "" && dirExists(dir) {
		inv.ownedDirs = appendUnique(inv.ownedDirs, dir)
	}
}

// ruleLocksDir is where `openbox rules` keeps the file locks of repository
// lockfiles: <user cache dir>/openbox/rule-locks. "" when there is no cache
// directory.
func ruleLocksDir() string {
	cache, err := os.UserCacheDir()
	if err != nil || cache == "" || !filepath.IsAbs(cache) {
		return ""
	}
	return filepath.Join(cache, "openbox", "rule-locks")
}

// scannerUnitSpec names the scanner's unit; removal needs only its label.
func scannerUnitSpec() laneservice.Spec { return laneservice.Scanner("", "", false) }

// resourcesUnitSpec names the resource lane's unit; removal needs only its label.
func resourcesUnitSpec() laneservice.Spec { return laneservice.Resources("", false) }

func (a *app) printStandaloneInventory(inv uninstallInventory) {
	switch {
	case inv.finopsDir == "":
	case inv.keepData:
		a.row("finops", "%s (folded into the local store, which --keep-data keeps)", inv.finopsDir)
	default:
		a.row("finops", "%s (measurements, labels, corrections, jobs and backups deleted)", inv.finopsDir)
		if !inv.wipeHome {
			a.row("kept", "content-free FinOps epoch fence and reset bookkeeping (rejects late writes)")
		}
	}
	if inv.scannerUnit != "" {
		a.row("scanner", "%s (unit stopped and removed)", inv.scannerUnit)
	}
	if inv.resourcesUnit != "" {
		a.row("resources", "%s (unit stopped and removed)", inv.resourcesUnit)
	}
	if inv.userRules != "" {
		a.row("rules", "%s (your personal rule file)", inv.userRules)
	}
}

// removeStandalone stops and removes the scanner before removeArtifacts
// takes its directory, and deletes the personal rule file.
func (a *app) removeStandalone(st *uninstallState, inv uninstallInventory) {
	if runtime.GOOS == "darwin" {
		a.removeFinops(st, inv)
	}
	if err := removeScannerService(inv, st.tasks); err != nil {
		traceUnit("scanner", "remove", err, map[string]any{"unit": inv.scannerUnit})
		reason := "Scanner cleanup could not finish. " + err.Error()
		if a.lastError != "" {
			reason = a.lastError + "\n" + reason
		}
		a.errorf("%v", &machineInputError{code: "lane_cleanup_failed", exit: exitError, message: reason})
		st.failed = true
		if inv.scannerUnit != "" {
			st.undeleted = appendUnique(st.undeleted, inv.scannerUnit)
		}
		st.undeleted = appendUnique(st.undeleted, scannerUnitSpec().LogPath(inv.home))
		if dir, err := devconfig.Home(); err == nil {
			st.undeleted = appendUnique(st.undeleted, store.Dir(dir))
		}
	} else if inv.scannerUnit != "" {
		traceUnit("scanner", "remove", nil, map[string]any{"unit": inv.scannerUnit})
		a.row("removed", "%s", inv.scannerUnit)
	}
	if err := removeResourcesService(inv); err != nil {
		traceUnit("resources", "remove", err, map[string]any{"unit": inv.resourcesUnit})
		reason := "Resource lane cleanup could not finish. " + err.Error()
		if a.lastError != "" {
			reason = a.lastError + "\n" + reason
		}
		a.errorf("%v", &machineInputError{code: "lane_cleanup_failed", exit: exitError, message: reason})
		st.failed = true
		st.undeleted = appendUnique(st.undeleted, inv.resourcesUnit)
		st.undeleted = appendUnique(st.undeleted, resourcesUnitSpec().LogPath(inv.home))
		if inv.openboxHome != "" {
			st.undeleted = appendUnique(st.undeleted, resourcesDir(inv.openboxHome))
		}
	} else if inv.resourcesUnit != "" {
		traceUnit("resources", "remove", nil, map[string]any{"unit": inv.resourcesUnit})
		a.row("removed", "%s", inv.resourcesUnit)
	}
	if runtime.GOOS != "darwin" {
		a.removeFinops(st, inv)
	}
	if inv.userRules != "" {
		a.deletePath(st, inv.userRules, os.Remove)
	}
}

func removeScannerService(inv uninstallInventory, tasks []uninstallTask) error {
	if listUninstallTasks != nil {
		if err := removeLaneTasks(tasks, "scanner"); err != nil {
			return err
		}
		remaining, err := listUninstallTasks(inv.home)
		if err != nil {
			return fmt.Errorf("verify Windows scheduled scanner task: %w", err)
		}
		for _, task := range remaining {
			if task.lane == "scanner" {
				return fmt.Errorf("scheduled scanner task %s is still registered", task.path)
			}
		}
	}
	if inv.scannerUnit == "" {
		return nil
	}
	id := identityOf(scannerUnitSpec(), inv.home)
	if err := stopUnit(id); err != nil {
		return err
	}
	return uninstallLaneUnitFn(scannerUnitSpec(), runtime.GOOS, inv.home)
}

// removeResourcesService stops the resource lane and removes its unit, before
// removeArtifacts takes its directory. There is no Windows lane to remove.
func removeResourcesService(inv uninstallInventory) error {
	if inv.resourcesUnit == "" {
		return nil
	}
	id := identityOf(resourcesUnitSpec(), inv.home)
	if err := stopUnit(id); err != nil {
		return err
	}
	return uninstallLaneUnitFn(resourcesUnitSpec(), runtime.GOOS, inv.home)
}

// removeFinops follows uninstall's default deletion of generated local history.
// It retains only content-free reset state; the final wipe of the OpenBox home
// removes that too, after all steps succeed, while this dispatcher lease is
// still held. A running worker is an explicit retryable blocker, not permission
// to erase a fence underneath an execution that can still commit.
//
// With --keep-data nothing is cleared: preserveHistory already folded the
// ledger into the store, with the authority marker a reinstalled ledger
// adopts, and the folder goes with the home.
func (a *app) removeFinops(st *uninstallState, inv uninstallInventory) {
	if inv.finopsDir == "" {
		return
	}
	if inv.keepData {
		if inv.wipeHome {
			a.row("kept", "FinOps history, settings and project labels in %s (--keep-data); %s goes with the home",
				devconfig.StoreDir(inv.openboxHome), inv.finopsDir)
		} else {
			a.row("kept", "%s (FinOps history; --keep-data, and the home is kept)", inv.finopsDir)
			st.kept = appendUnique(st.kept, inv.finopsDir)
		}
		return
	}
	fail := func(err error) {
		fmt.Fprintf(a.stderr, "warning: could not clear local FinOps history at %s: %v; history may remain; retry uninstall\n", inv.finopsDir, err)
		if a.lastError == "" {
			a.lastError = fmt.Sprintf("Could not clear local usage history in %s: %v", inv.finopsDir, err)
		}
		st.failed = true
		st.undeleted = appendUnique(st.undeleted, inv.finopsDir)
		st.kept = appendUnique(st.kept, inv.finopsDir)
	}
	ledger, err := finops.Open(filepath.Dir(inv.finopsDir))
	if err != nil {
		fail(err)
		return
	}
	defer ledger.Close()
	if err = a.holdFinopsDispatcher(st, ledger); err != nil {
		fail(err)
		return
	}
	status, err := ledger.Status()
	if err != nil {
		fail(err)
		return
	}
	_, err = ledger.Configure(finops.SettingsRequest{OperationID: uuid.NewString(), Epoch: status.Epoch, ExpectedRevision: status.Revision, Clear: true})
	if err != nil {
		fail(err)
		return
	}
	st.deleted++
	a.row("deleted", "%s (FinOps measurements, labels, corrections, jobs and backups; nothing records usage once the hooks are removed)", inv.finopsDir)
	if !inv.wipeHome {
		a.row("kept", "%s (content-free epoch fence, locks and reset bookkeeping; late writes are rejected)", inv.finopsDir)
		st.kept = appendUnique(st.kept, inv.finopsDir)
	}
}
