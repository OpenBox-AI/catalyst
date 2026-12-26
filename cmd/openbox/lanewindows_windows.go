package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func captureWindowsLane(id laneIdentity) error {
	s, err := laneservice.WindowsSnapshotTask(id.homeDir, id.serviceLabel)
	if err != nil {
		return fmt.Errorf("read prior Windows task state: %w", err)
	}
	return setuptransaction.CaptureService(setuptransaction.Service{
		Path: id.unitPath, Label: id.serviceLabel, Unit: id.systemdUnit, Running: s.Running,
		Windows: &setuptransaction.WindowsTask{Name: s.Name, Exists: s.Exists, XML: s.XML, Enabled: s.Enabled},
	})
}

func startWindowsLane(id laneIdentity) error {
	if setuptransaction.Active() {
		xml, err := laneservice.WindowsTaskDefinition(id.homeDir, id.serviceLabel)
		if err != nil {
			return err
		}
		if err := setuptransaction.ExpectWindowsTask(id.unitPath, xml); err != nil {
			return err
		}
		s, err := windowsLaneJournal(id)
		if err != nil {
			return err
		}
		prior, err := windowsRecoveryState(id.homeDir, s)
		if err != nil {
			return err
		}
		return laneservice.WindowsStartTaskForSetup(id.homeDir, id.serviceLabel, prior, s.Windows.Expected, xml)
	}
	return laneservice.WindowsStartTask(id.homeDir, id.serviceLabel)
}

func stopWindowsLane(id laneIdentity) error {
	if setuptransaction.Active() {
		s, err := windowsLaneJournal(id)
		if err != nil {
			return err
		}
		resume, err := quiesceWindowsLane(id.homeDir, s)
		if err != nil && resume != nil {
			return errors.Join(err, resume())
		}
		return err
	}
	return laneservice.WindowsStopTask(id.homeDir, id.serviceLabel)
}

func windowsLaneJournal(id laneIdentity) (setuptransaction.Service, error) {
	s, err := setuptransaction.Read(os.Getenv(setuptransaction.Env))
	if err != nil {
		return setuptransaction.Service{}, err
	}
	for _, entry := range s.Services {
		if entry.Path == id.unitPath && entry.Label == id.serviceLabel && entry.Windows != nil {
			return entry, nil
		}
	}
	return setuptransaction.Service{}, errors.New("previous Windows task state was not recorded")
}

func windowsRecoveryState(home string, s setuptransaction.Service) (laneservice.WindowsTaskState, error) {
	var state laneservice.WindowsTaskState
	if s.Windows == nil || !filepath.IsAbs(home) {
		return state, errors.New("missing Windows task recovery identity")
	}
	expectedPath := (laneservice.Spec{Label: s.Label}).UnitPath("windows", home)
	if expectedPath == "" || !strings.EqualFold(filepath.Clean(s.Path), expectedPath) {
		return state, errors.New("Windows setup journal refers to a task outside this account's configuration")
	}
	return laneservice.WindowsTaskState{
		Name: s.Windows.Name, Exists: s.Windows.Exists, XML: s.Windows.XML,
		Enabled: s.Windows.Enabled, Running: s.Running,
	}, nil
}

func quiesceWindowsLane(home string, s setuptransaction.Service) (func() error, error) {
	state, err := windowsRecoveryState(home, s)
	if err != nil {
		return nil, err
	}
	observed, err := laneservice.WindowsQuiesceTaskForRecovery(home, s.Label, state, s.Windows.Expected)
	if !observed.Exists {
		return nil, err
	}
	return func() error { return laneservice.WindowsResumeTask(home, s.Label, observed) }, err
}

func restoreWindowsLane(home string, s setuptransaction.Service) error {
	state, err := windowsRecoveryState(home, s)
	if err != nil {
		return err
	}
	return laneservice.WindowsRestoreTask(home, s.Label, state, s.Windows.Expected)
}

// The scheduler action runs its lane directly in this process. Ending the
// scheduler instance cannot leave a separate daemon listening on the port.
func (a *app) runWindowsLane(args []string) int {
	if len(args) != 2 || args[0] != "--config" {
		return a.errorf("lane-run requires --config and its Windows task descriptor")
	}
	cfg, err := laneservice.ReadWindowsTaskConfig(args[1])
	if err != nil {
		return a.errorf("read Windows task descriptor: %v", err)
	}
	for name, value := range cfg.Env {
		if err := os.Setenv(name, value); err != nil {
			return a.errorf("set Windows task environment %s: %v", name, err)
		}
	}
	trace.SetDir(resolveTraceDir(os.Getenv))
	path := (laneservice.Spec{LogFile: strings.TrimPrefix(cfg.Label, "ai.openbox.") + ".log"}).LogPath(cfg.Home)
	log, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return a.errorf("open Windows lane log: %v", err)
	}
	defer log.Close()
	beforeOut, beforeErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = log, log
	defer func() { os.Stdout, os.Stderr = beforeOut, beforeErr }()
	fmt.Fprintln(log, "Starting", cfg.Label)
	lane := defaultApp()
	if cfg.Label == laneservice.ScannerLabel {
		lane.storageTaskHome = cfg.Env["OPENBOX_HOME"]
	}
	return lane.transferEntry(cfg.Args)
}
