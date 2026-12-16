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
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// scannerStartCommand is the supervisor command that starts the scanner unit
// on this platform, as the lane harness records it.
func scannerStartCommand(t *testing.T, unitPath string) string {
	t.Helper()
	switch runtime.GOOS {
	case "darwin":
		return "launchctl bootstrap gui/501 " + unitPath
	case "linux":
		return "systemctl --user enable --now " + laneservice.Scanner("", "", false).SystemdUnitName()
	default:
		t.Skipf("no supervisor integration on %s", runtime.GOOS)
		return ""
	}
}

// summaryRow is the init summary line for label, or "" when there is none.
func summaryRow(out, label string) string {
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == label {
			return line
		}
	}
	return ""
}

func scannerUnitOnDisk(t *testing.T) string {
	t.Helper()
	return laneservice.Scanner("", "", false).UnitPath(runtime.GOOS, os.Getenv("HOME"))
}

// scannerInit runs a standalone init whose supervisor calls are recorded.
func scannerInit(t *testing.T, startFails bool) (home, out string, h *laneHarness) {
	t.Helper()
	isolateStandaloneHome(t)
	h = newLaneHarness(t) // moves the OpenBox home under the harness
	h.startFails = startFails
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	return home, initStandalone(t, "claude-code"), h
}

func TestInitStandaloneInstallsAndStartsTheScanner(t *testing.T) {
	home, out, h := scannerInit(t, false)

	unit := scannerUnitOnDisk(t)
	if !h.units[unit] {
		t.Fatalf("scanner unit %s was not installed; units = %v", unit, h.units)
	}
	if want := scannerStartCommand(t, unit); !slices.Contains(h.commands, want) {
		t.Errorf("scanner unit was not started: want %q in %q", want, h.commands)
	}
	raw, err := os.ReadFile(unit)
	if err != nil {
		t.Fatal(err)
	}
	dir := store.Dir(home)
	for _, want := range []string{"scanner", "--socket", store.SocketPath(dir), "--safety-dir", dir} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("scanner unit lacks %q:\n%s", want, raw)
		}
	}
	if !strings.Contains(out, "scanner") || !strings.Contains(out, "installed and started") {
		t.Errorf("summary does not report the scanner:\n%s", out)
	}
}

func TestInitStandaloneReinstallsTheScannerIdempotently(t *testing.T) {
	home, _, h := scannerInit(t, false)
	unit := scannerUnitOnDisk(t)
	h.commands = nil

	out := initStandalone(t, "claude-code")
	// The scanner, the telemetry lane and, for a tool with a relay arm, the
	// relay: standalone keeps every lane a tool supports, recording on this
	// machine.
	// The resource lane joins them wherever lanes are supervised.
	want := 2
	if hasTransportArm(provider.ClaudeCode) {
		want++
	}
	if runtime.GOOS != "windows" {
		want++
	}
	if !h.units[unit] || len(h.units) != want {
		t.Fatalf("units after a second init = %v, want %d with %s", h.units, want, unit)
	}
	start := scannerStartCommand(t, unit)
	stopAt, startAt := -1, slices.Index(h.commands, start)
	for i, c := range h.commands {
		if !strings.Contains(c, "scanner") {
			continue
		}
		if strings.Contains(c, "bootout") || strings.Contains(c, "disable --now") {
			stopAt = i
			break
		}
	}
	if stopAt < 0 || startAt < 0 || stopAt > startAt {
		t.Errorf("a second init must stop the running scanner before starting the new unit; commands = %q", h.commands)
	}
	if !strings.Contains(out, "installed and started") {
		t.Errorf("second summary does not report the scanner:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, "claude-code", "dev.json")); err != nil {
		t.Errorf("second init lost dev.json: %v", err)
	}
}

func TestInitStandaloneReportsAScannerThatWillNotStart(t *testing.T) {
	_, out, _ := scannerInit(t, true)

	if !strings.Contains(out, "scanner") || !strings.Contains(out, "NOT RUNNING") ||
		!strings.Contains(out, "supervisor refused the unit") {
		t.Errorf("summary does not report the failed scanner start with its reason:\n%s", out)
	}
	if !strings.Contains(out, "No OpenBox account is used in standalone mode.") ||
		!strings.Contains(out, "inference provider") {
		t.Errorf("a scanner failure cut the rest of init short:\n%s", out)
	}
}

// A supervisor that takes the unit has not proved the scanner runs. When
// nothing answers on the socket the summary says NOT RUNNING with the remedy,
// never "installed and started", and the unit is not left restart-looping.
func TestInitStandaloneReportsAScannerThatNeverAnswers(t *testing.T) {
	isolateStandaloneHome(t)
	h := newLaneHarness(t)
	h.scannerDown = true
	out := initStandalone(t, "claude-code")

	if strings.Contains(summaryRow(out, "scanner"), "installed and started") {
		t.Errorf("summary claims the scanner started although it never answered:\n%s", out)
	}
	for _, want := range []string{"NOT RUNNING", "did not answer", "openbox scanner"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
	if unit := scannerUnitOnDisk(t); h.units[unit] {
		t.Errorf("the unit of a scanner that never answered was left installed: %s", unit)
	}
}

// When bootstrap is refused but the legacy load claims success, only the
// readiness probe can tell; it, not the load's exit status, decides the row.
func TestInitStandaloneDoesNotTrustALegacyLoadAlone(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchctl only")
	}
	isolateStandaloneHome(t)
	h := newLaneHarness(t)
	h.scannerDown = true
	run = func(name string, args ...string) error {
		h.commands = append(h.commands, name+" "+strings.Join(args, " "))
		if len(args) > 0 && args[0] == "bootstrap" {
			return errors.New("launchctl bootstrap: Bootstrap failed: 5: Input/output error (exit status 5)")
		}
		return nil
	}
	out := initStandalone(t, "claude-code")
	if row := summaryRow(out, "scanner"); strings.Contains(row, "installed and started") || !strings.Contains(row, "NOT RUNNING") {
		t.Errorf("a load that exits 0 without a running scanner was reported as running:\n%s", out)
	}
}

// A refused start names launchctl's own reason, not just an exit status.
func TestSupervisorErrorCarriesStderr(t *testing.T) {
	err := supervisorError("launchctl", []string{"bootstrap", "gui/501", "/p.plist"}, errors.New("exit status 5"),
		"Bootstrap failed: 5: Input/output error\nTry re-running the command as root.\n")
	want := "launchctl bootstrap: Bootstrap failed: 5: Input/output error Try re-running the command as root. (exit status 5)"
	if err.Error() != want {
		t.Fatalf("got %q\nwant %q", err, want)
	}
	if got := supervisorError("systemctl", []string{"--user"}, errors.New("exit status 1"), "  ").Error(); got != "systemctl --user: exit status 1" {
		t.Fatalf("no stderr: %q", got)
	}
}
