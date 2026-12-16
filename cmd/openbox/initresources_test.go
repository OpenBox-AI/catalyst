//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
)

func resourcesUnitOnDisk(t *testing.T) string {
	t.Helper()
	return resourcesUnitSpec().UnitPath(runtime.GOOS, os.Getenv("HOME"))
}

func resourcesStartCommand(t *testing.T, unitPath string) string {
	t.Helper()
	if runtime.GOOS == "darwin" {
		return "launchctl bootstrap gui/501 " + unitPath
	}
	return "systemctl --user enable --now " + laneservice.Resources("", false).SystemdUnitName()
}

func TestInitStandaloneInstallsAndStartsTheResourceLane(t *testing.T) {
	isolateStandaloneHome(t)
	h := newLaneHarness(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	out := initStandalone(t, "claude-code")

	unit := resourcesUnitOnDisk(t)
	if !h.units[unit] {
		t.Fatalf("resource lane unit %s was not installed; units = %v", unit, h.units)
	}
	if want := resourcesStartCommand(t, unit); !slices.Contains(h.commands, want) {
		t.Errorf("resource lane was not started: want %q in %q", want, h.commands)
	}
	raw, err := os.ReadFile(unit)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"resources", "serve", "--dir", resourcesDir(home)} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("resource lane unit lacks %q:\n%s", want, raw)
		}
	}
	if row := summaryRow(out, "resources"); !strings.Contains(row, "installed and started") {
		t.Errorf("summary does not report the resource lane as started:\n%s", out)
	}
}

// A lane that never answers is not left restart-looping, and its failure does
// not stop the rest of init.
func TestInitStandaloneRemovesAResourceLaneThatNeverAnswers(t *testing.T) {
	isolateStandaloneHome(t)
	h := newLaneHarness(t)
	h.resourcesDown = true
	out := initStandalone(t, "claude-code")

	row := summaryRow(out, "resources")
	if strings.Contains(row, "installed and started") || !strings.Contains(row, "NOT RUNNING") ||
		!strings.Contains(row, "did not answer") {
		t.Errorf("resource lane row = %q; full summary:\n%s", row, out)
	}
	if unit := resourcesUnitOnDisk(t); h.units[unit] {
		t.Errorf("the unit of a lane that never answered was left installed: %s", unit)
	}
	if !strings.Contains(summaryRow(out, "scanner"), "installed and started") {
		t.Errorf("a resource lane failure took the scanner down with it:\n%s", out)
	}
}

func TestUninstallRemovesTheResourceLane(t *testing.T) {
	h := newLaneHarness(t)
	spec := resourcesUnitSpec()
	unit := spec.UnitPath(runtime.GOOS, h.home)
	doctorWrite(t, unit, "resources unit")

	if err := removeResourcesService(uninstallInventory{home: h.home, resourcesUnit: unit}); err != nil {
		t.Fatalf("removeResourcesService: %v", err)
	}
	if fileExists(unit) {
		t.Errorf("resource lane unit survived uninstall: %s", unit)
	}
}

func TestUninstallResourceLaneStopFailureKeepsItsUnit(t *testing.T) {
	h := newLaneHarness(t)
	spec := resourcesUnitSpec()
	unit := spec.UnitPath(runtime.GOOS, h.home)
	doctorWrite(t, unit, "resources unit")
	run = func(string, ...string) error { return errors.New("supervisor refused to stop") }

	home := filepath.Join(h.home, ".openbox")
	dir := resourcesDir(home)
	state := filepath.Join(dir, "state")
	log := spec.LogPath(h.home)
	doctorWrite(t, state, "resource state")
	doctorWrite(t, log, "resource log")
	a, _, _ := testApp(map[string]string{"HOME": h.home})
	inv := uninstallInventory{home: h.home, openboxHome: home, resourcesUnit: unit, ownedDirs: []string{dir}, posture: []string{log}}
	st := &uninstallState{}
	a.removeStandalone(st, inv)
	a.removeArtifacts(st, inv)
	if !st.failed {
		t.Fatal("uninstall succeeded after the supervisor refused to stop")
	}
	for _, file := range []string{unit, state, log} {
		if !fileExists(file) {
			t.Errorf("deleted %s while the lane can still be running", file)
		}
	}
}
