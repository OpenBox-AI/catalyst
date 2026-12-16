//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
)

func TestInitKeepsCurrentLanesAcrossProviders(t *testing.T) {
	for _, order := range []string{"claude-code codex muse", "claude-code muse codex", "codex claude-code muse", "codex muse claude-code", "muse claude-code codex", "muse codex claude-code"} {
		t.Run(order, func(t *testing.T) {
			h, writes := currentLaneHarness(t)
			tools := strings.Fields(order)
			for i, tool := range append(tools, tools[0]) {
				h.commands = nil
				out := initStandalone(t, tool)
				for _, lane := range []string{"scanner", "resources"} {
					if writes["ai.openbox."+lane] != 1 {
						t.Fatalf("%s writes = %v", tool, writes)
					}
					if i > 0 && (!strings.Contains(summaryRow(out, lane), "already running") || strings.Contains(strings.Join(h.commands, " "), lane)) {
						t.Fatalf("unexpected replacement on %s: %s %v", tool, summaryRow(out, lane), h.commands)
					}
				}
			}
		})
	}
}

func currentLaneHarness(t *testing.T) (*laneHarness, map[string]int) {
	t.Helper()
	isolateStandaloneHome(t)
	h := newLaneHarness(t)
	withMuseRunner(t, museVersion("1.4.0"))
	oldPID, oldSystemd := currentLanePID, systemdLanePID
	currentLanePID = installedLanePID
	systemdLanePID = func(laneIdentity, string, string) int { return 42 }
	oldReady, oldRead, oldScanner, oldResources := launchAgentReady, readSupervisor, doctorScannerStatus, fetchResourcesStatus
	t.Cleanup(func() {
		currentLanePID, systemdLanePID = oldPID, oldSystemd
		launchAgentReady, readSupervisor, doctorScannerStatus, fetchResourcesStatus = oldReady, oldRead, oldScanner, oldResources
	})
	launchAgentReady = func(pid int, bin string, argv []lanePlistString) (bool, error) { return pid == 42, nil }
	readSupervisor = func(name string, args ...string) (string, error) {
		unit := scannerUnitOnDisk(t)
		if strings.Contains(strings.Join(args, " "), "resources") {
			unit = resourcesUnitOnDisk(t)
		}
		bin, _ := executableFn()
		return "\tpath = " + unit + "\n\tprogram = " + bin + "\n\tpid = 42\n\truns = 1\n", nil
	}
	doctorScannerStatus = func(context.Context, string) (scanner.Status, error) {
		return scanner.Status{BinaryVersion: version, CorpusVersion: "atr-" + atr.RuntimeTag}, nil
	}
	fetchResourcesStatus = func(string, time.Duration) (api.Status, error) { return api.Status{}, nil }
	writes := map[string]int{}
	install := installLaneUnitFn
	installLaneUnitFn = func(s laneservice.Spec, goos, home, bin string) error {
		writes[s.Label]++
		return install(s, goos, home, bin)
	}
	return h, writes
}

func TestInitReplacesStaleLanes(t *testing.T) {
	for _, reason := range []string{"unit", "image or listener", "binary version", "corpus version", "unreachable"} {
		t.Run(reason, func(t *testing.T) {
			h, writes := currentLaneHarness(t)
			initStandalone(t, "claude-code")
			h.commands = nil
			switch reason {
			case "unit":
				for _, path := range []string{scannerUnitOnDisk(t), resourcesUnitOnDisk(t)} {
					if err := os.WriteFile(path, []byte("old definition"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			case "image or listener":
				launchAgentReady = func(int, string, []lanePlistString) (bool, error) { return false, nil }
				systemdLanePID = func(laneIdentity, string, string) int { return 0 }
			case "binary version", "corpus version":
				status := scanner.Status{BinaryVersion: version, CorpusVersion: "atr-" + atr.RuntimeTag}
				if reason == "binary version" {
					status.BinaryVersion = "old"
				} else {
					status.CorpusVersion = "old"
				}
				doctorScannerStatus = func(context.Context, string) (scanner.Status, error) { return status, nil }
			case "unreachable":
				doctorScannerStatus = func(context.Context, string) (scanner.Status, error) { return scanner.Status{}, scanner.ErrUnreachable }
				fetchResourcesStatus = func(string, time.Duration) (api.Status, error) { return api.Status{}, errors.New("refused") }
			}
			out := initStandalone(t, "codex")
			for _, lane := range []string{"scanner", "resources"} {
				if lane == "resources" && strings.HasSuffix(reason, "version") {
					continue
				}
				var stop, start bool
				for _, cmd := range h.commands {
					if !strings.Contains(cmd, lane) {
						continue
					}
					if strings.Contains(cmd, "bootout") || strings.Contains(cmd, "disable --now") {
						stop = true
					}
					if stop && (strings.Contains(cmd, "bootstrap") || strings.Contains(cmd, "enable --now")) {
						start = true
					}
				}
				if writes["ai.openbox."+lane] != 2 || !start || !strings.Contains(summaryRow(out, lane), "installed and started") {
					t.Fatalf("%s not replaced: %v %v %s", lane, h.commands, writes, summaryRow(out, lane))
				}
			}
		})
	}
}

func TestReuseLeavesSetupRollbackJournalUntouched(t *testing.T) {
	h, _ := currentLaneHarness(t)
	executableFn = func() (string, error) { return filepath.Join(os.Getenv("HOME"), ".local", "bin", "openbox"), nil }
	initStandalone(t, "codex")
	h.commands = nil
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := setuptransaction.Path(home, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(setuptransaction.Env, dir)
	a, _, _ := standaloneTestApp(t)
	if err := a.setupScanner(home); err != nil {
		t.Fatal(err)
	}
	if err := a.setupResources(home); err != nil {
		t.Fatal(err)
	}
	state, err := setuptransaction.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Services) != 0 || len(h.commands) != 0 {
		t.Fatalf("reuse captured or restarted services: %+v %v", state.Services, h.commands)
	}
}
