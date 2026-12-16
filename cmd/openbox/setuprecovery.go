package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/usageanalytics"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

var quiesceSetupWindowsLane = quiesceWindowsLane

func resumeSetupWindowsLanes(resumes []func() error) error {
	var failures []error
	for i := len(resumes) - 1; i >= 0; i-- {
		if err := resumes[i](); err != nil {
			failures = append(failures, fmt.Errorf("resume Windows task after incomplete recovery: %w", err))
		}
	}
	return errors.Join(failures...)
}

func captureSetupService(id laneIdentity) error {
	if !setuptransaction.Active() || id.unitPath == "" {
		return nil
	}
	if runtime.GOOS == "windows" {
		return captureLaneTask(id)
	}
	running := false
	if !fileExists(id.unitPath) {
		return setuptransaction.CaptureService(setuptransaction.Service{Path: id.unitPath, Label: id.launchdLabel, Unit: id.systemdUnit})
	}
	switch runtime.GOOS {
	case "darwin":
		running = run("launchctl", "print", "gui/"+currentUID()+"/"+id.launchdLabel) == nil
	case "linux":
		running = run("systemctl", "--user", "is-active", "--quiet", id.systemdUnit) == nil
	}
	return setuptransaction.CaptureService(setuptransaction.Service{Path: id.unitPath, Label: id.launchdLabel, Unit: id.systemdUnit, Running: running})
}
func (a *app) rollbackSetup(dir string) error {
	guard := flock.New(filepath.Join(dir, "operation.lock"))
	if err := guard.Lock(); err != nil {
		return err
	}
	defer guard.Unlock()
	s, err := setuptransaction.Read(dir)
	if err != nil {
		return err
	}
	if s.WorkerPID != 0 && s.WorkerPID != os.Getpid() && setupSameProcess(s.WorkerPID, s.WorkerIdentity) {
		return errors.New("setup operation must stop before recovery")
	}
	return a.rollbackSetupLocked(dir)
}
func (a *app) rollbackSetupLocked(dir string) error {
	s, err := setuptransaction.Read(dir)
	if err != nil {
		return err
	}
	if s.Status == "rolled_back" {
		return nil
	}
	if s.Status == "committed" {
		return errors.New("setup was already committed")
	}
	if err := cleanEarlierSetupTasks(a.homeDir(), s.Services); err != nil {
		return err
	}
	previous := os.Getenv(setuptransaction.Env)
	_ = os.Unsetenv(setuptransaction.Env)
	defer os.Setenv(setuptransaction.Env, previous)
	// Quiesce attempt services before restoring routing. A failed stop retains
	// dependencies and the journal rather than racing a writer during recovery.
	var resumes []func() error
	for _, svc := range s.Services {
		if svc.Registered != nil {
			continue
		}
		if svc.Windows != nil {
			resume, err := quiesceSetupWindowsLane(a.homeDir(), svc)
			if resume != nil {
				resumes = append(resumes, resume)
			}
			if err != nil {
				return errors.Join(fmt.Errorf("setup recovery cannot stop %s: %w", svc.Label, err), resumeSetupWindowsLanes(resumes))
			}
			continue
		}
		if err := stopUnit(laneIdentity{unitPath: svc.Path, launchdLabel: svc.Label, systemdUnit: svc.Unit}); err != nil {
			return errors.Join(fmt.Errorf("setup recovery cannot stop %s: %w", svc.Label, err), resumeSetupWindowsLanes(resumes))
		}
	}
	for _, backup := range s.Backups {
		ctx, cancel := context.WithTimeout(context.Background(), backupTimeout)
		_, e := activation.RestoreBackupFolder(ctx, backupRunner, activation.BackupExclusion{Path: backup.Path, PriorExcluded: backup.PriorExcluded})
		cancel()
		if e != nil {
			return errors.Join(e, resumeSetupWindowsLanes(resumes))
		}
	}
	err = rollbackSetupFiles(dir, s.Entries)
	var restoreErrors []error
	if err != nil {
		restoreErrors = append(restoreErrors, err)
		if resumeErr := resumeSetupWindowsLanes(resumes); resumeErr != nil {
			restoreErrors = append(restoreErrors, resumeErr)
		}
	}
	for _, svc := range s.Services {
		if svc.Registered != nil {
			continue
		}
		if svc.Windows != nil {
			if err == nil {
				if e := restoreWindowsLane(a.homeDir(), svc); e != nil {
					restoreErrors = append(restoreErrors, e)
				}
			}
			continue
		}
		if svc.Running || (err != nil && fileExists(svc.Path)) {
			if e := a.loadUnit(laneIdentity{unitPath: svc.Path, launchdLabel: svc.Label, systemdUnit: svc.Unit}); e != nil {
				restoreErrors = append(restoreErrors, e)
			}
		}
	}
	if len(restoreErrors) > 0 {
		_ = setuptransaction.Update(dir, func(s *setuptransaction.State) error { s.Status = "recovering"; return nil })
	}
	if len(restoreErrors) == 0 {
		return setuptransaction.Finish(dir, "rolled_back")
	}
	return errors.Join(restoreErrors...)
}

func rollbackSetupFiles(dir string, entries []setuptransaction.Entry) error {
	path, err := consentPath(analyticsConsentFile)
	if err != nil || !slices.ContainsFunc(entries, func(e setuptransaction.Entry) bool { return e.Path == path }) {
		return setuptransaction.Rollback(dir)
	}
	home := filepath.Dir(path)
	lock := flock.New(filepath.Join(home, usageanalytics.ConsentLock))
	if err := lock.Lock(); err != nil {
		return err
	}
	defer lock.Unlock()
	restoreErr := setuptransaction.Rollback(dir)
	return errors.Join(restoreErr, syncAnalyticsQueue(home, usageanalytics.Read(home)))
}

// The earlier setup recorded existence and running state but no XML. A fresh
// registration can be removed after checking the live definition. Recreating
// a previous registration requires the installer that wrote it.
func cleanEarlierSetupTasks(home string, services []setuptransaction.Service) error {
	var lanes []string
	for _, svc := range services {
		if svc.Registered == nil {
			continue
		}
		lane := strings.TrimPrefix(svc.Label, "ai.openbox.")
		if (svc.Label != laneservice.ScannerLabel && svc.Label != laneservice.TelemetryLabel) ||
			svc.Unit != "openbox-"+lane+".service" || !strings.EqualFold(filepath.Clean(svc.Path), laneservice.WindowsTaskPath(home, svc.Label)) {
			return errors.New("earlier setup journal does not identify a Windows service in this profile")
		}
		if *svc.Registered {
			return fmt.Errorf("use the earlier Windows installer to finish recovery: %s existed before setup and its prior definition was not recorded", svc.Label)
		}
		if listEarlierSetupTasks == nil {
			return errors.New("recover earlier Windows setup tasks on the Windows account that installed them")
		}
		current, err := inspectLaneTask(home, svc.Label)
		if err != nil {
			return fmt.Errorf("inspect current Windows service before restoring %s: %w", svc.Label, err)
		}
		if current.Exists {
			return fmt.Errorf("a newer Windows task now uses %s; the earlier setup cannot restore its descriptor", svc.Path)
		}
		lanes = append(lanes, lane)
	}
	if len(lanes) == 0 {
		return nil
	}
	tasks, err := listEarlierSetupTasks(home)
	if err != nil {
		return fmt.Errorf("inspect earlier Windows tasks for recovery: %w", err)
	}
	for _, lane := range lanes {
		if err := removeLaneTasks(tasks, lane); err != nil {
			return err
		}
	}
	return nil
}

// adminHooksEntries is what the setup journal records about a hooks plan
// before its administrator step: each agent's managed file as it stood.
func adminHooksEntries(plan string, tools []string) []setuptransaction.AdminHooks {
	entries := make([]setuptransaction.AdminHooks, 0, len(tools))
	for _, tool := range tools {
		before, _ := managedFileDigest(tool)
		entries = append(entries, setuptransaction.AdminHooks{Provider: tool, Plan: plan, Before: before})
	}
	return entries
}

// managedFileDigest is the SHA-256 of tool's administrator-owned hooks file,
// "" when it does not exist, and whether OpenBox's hooks are in it.
func managedFileDigest(tool string) (string, bool) {
	raw, err := os.ReadFile(devconfig.ManagedHooksFileHere(tool).Path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		// Unreadable is reported as changed and still holding OpenBox's hooks:
		// recovery never calls a file it cannot read restored.
		return "unreadable", true
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), providers.ManagedHooksMentioned(tool, raw)
}

// adminCleanupRequired names the agents whose administrator-owned hooks an
// attempt installed and that are still there: setup's rollback restores only
// the files the developer owns.
func adminCleanupRequired(s setuptransaction.State) []string {
	out := []string{}
	for _, h := range s.AdminHooks {
		if slices.Contains(out, h.Provider) {
			continue
		}
		digest, mentioned := managedFileDigest(h.Provider)
		if mentioned && (h.Applied || digest != h.Before) {
			out = append(out, h.Provider)
		}
	}
	return out
}
