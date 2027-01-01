package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
)

func TestDesktopRestartLanesPreservesUnitAndNoopsAfterVerification(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin", "openbox")
	lane, raw := writeUpgradeTestLaunchAgent(t, home, bin)
	pid := 71
	var mutations [][]string
	stubLaunchAgentUpgrade(t, lane, func() (string, int) { return bin, pid }, false)
	launchAgentReady = func(candidate int, _ string, _ []lanePlistString) (bool, error) { return candidate == 72, nil }
	run = func(name string, args ...string) error {
		mutations = append(mutations, append([]string{name}, args...))
		pid++
		return nil
	}
	absent := laneIdentity{unitPath: filepath.Join(home, "missing.plist"), launchdLabel: "missing"}
	if err := restartInstalledLanes("darwin", bin, []laneIdentity{absent, lane}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := restartInstalledLanes("darwin", bin, []laneIdentity{lane}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	job := "gui/" + currentUID() + "/" + lane.launchdLabel
	want := [][]string{{"launchctl", "kickstart", "-kp", job}}
	if !reflect.DeepEqual(mutations, want) {
		t.Fatalf("mutations = %v, want %v", mutations, want)
	}
	after, err := os.ReadFile(lane.unitPath)
	if err != nil || string(after) != raw {
		t.Fatalf("service definition changed: %v", err)
	}
}

func TestDesktopRestartLanesDoesNotAcceptAProcessThatChangesDuringReadback(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin", "openbox")
	lane, _ := writeUpgradeTestLaunchAgent(t, home, bin)
	pid := 71
	stubLaunchAgentUpgrade(t, lane, func() (string, int) { return bin, pid }, false)
	launchAgentReady = func(_ int, _ string, _ []lanePlistString) (bool, error) {
		pid++
		return true, nil
	}
	if _, err := reconcileLaunchAgent(bin, lane, false, time.Time{}); err == nil {
		t.Fatal("reported current after the launch agent changed during readback")
	}
}

func TestDesktopRestartLanesStopsDisabledJobWithoutRestartingIt(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin", "openbox")
	lane, _ := writeUpgradeTestLaunchAgent(t, home, bin)
	program, pid := bin, 71
	stubLaunchAgentUpgrade(t, lane, func() (string, int) { return program, pid }, true)
	run = func(_ string, args ...string) error {
		if args[0] != "bootout" {
			t.Fatalf("unexpected mutation: %v", args)
		}
		program, pid = "", 0
		return nil
	}
	if need, err := reconcileLaunchAgent(bin, lane, false, time.Time{}); err != nil || !need {
		t.Fatalf("disabled running job did not need reconciliation: %t, %v", need, err)
	}
	if _, err := reconcileLaunchAgent(bin, lane, true, time.Time{}); err != nil || pid != 0 {
		t.Fatalf("disabled job did not stop: PID %d, %v", pid, err)
	}
	if need, err := reconcileLaunchAgent(bin, lane, false, time.Time{}); err != nil || need {
		t.Fatalf("stopped job still needed reconciliation: %t, %v", need, err)
	}
}

func TestLaunchAgentImageRequiresTheExecutableTextRecord(t *testing.T) {
	if _, _, ok := launchAgentTextIdentity("p71\nftxt\nD0xff\nftxt\nD0xfa\ni321\n"); ok {
		t.Fatal("a matching library was accepted as the executable")
	}
	if device, inode, ok := launchAgentTextIdentity("p71\nftxt\ni321\nD0xfa\nftxt\nD0xff\ni111\n"); !ok || device != 0xfa || inode != "321" {
		t.Fatal("the matching executable text record was rejected")
	}
}

func TestDesktopStartupLetsScannerListenAfterTheOldDeadline(t *testing.T) {
	for _, delayed := range []string{"already starting", "after restart", "stuck current image"} {
		t.Run(delayed, func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, ".local", "bin", "openbox")
			socket := filepath.Join(home, "scanner.sock")
			spec := laneservice.Scanner(socket, filepath.Join(home, "settings.json"), false)
			lane := laneIdentity{unitPath: filepath.Join(home, "scanner.plist"), launchdLabel: spec.LaunchdLabel(home), serviceLabel: spec.Label, homeDir: home}
			if err := os.WriteFile(lane.unitPath, []byte(spec.LaunchdPlist(home, bin)), 0600); err != nil {
				t.Fatal(err)
			}
			pid := 71
			stubLaunchAgentUpgrade(t, lane, func() (string, int) { return bin, pid }, false)
			supervisor := readSupervisor
			restarts := 0
			synctest.Test(t, func(t *testing.T) {
				started := time.Now()
				listenAt := started.Add(12 * time.Second)
				if delayed == "stuck current image" {
					listenAt = started.Add(time.Hour)
				}
				readSupervisor = func(name string, args ...string) (string, error) {
					switch name {
					case "/usr/bin/stat":
						return "250 321\n", nil
					case "/usr/sbin/lsof":
						if args[3] == "-d" {
							if delayed == "after restart" && pid == 71 {
								return "p71\nftxt\nD0xfa\ni320\n", nil
							}
							return fmt.Sprintf("p%d\nftxt\nD0xfa\ni321\n", pid), nil
						}
						if !time.Now().Before(listenAt) {
							return "n" + socket + "\n", nil
						}
						return "", errors.New("the scanner's listener is still starting")
					default:
						return supervisor(name, args...)
					}
				}
				run = func(name string, args ...string) error {
					if name != "launchctl" || args[0] != "kickstart" || args[1] != "-kp" {
						t.Fatalf("unexpected supervisor mutation: %s %v", name, args)
					}
					restarts++
					pid++
					listenAt = time.Now().Add(12 * time.Second)
					return nil
				}
				if _, err := reconcileLaunchAgent(bin, lane, true, started.Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
				wantRestarts := 1
				if delayed == "already starting" {
					wantRestarts = 0
				}
				if elapsed := time.Since(started); elapsed <= gatewayReadyTimeout || restarts != wantRestarts {
					t.Fatalf("readiness after %v and %d restarts, want more than %v and %d restarts", elapsed, restarts, gatewayReadyTimeout, wantRestarts)
				}
				if pending, err := laneservice.ReadRestartIntent(laneservice.RestartIntent(home, lane.serviceLabel), spec.LaunchdPlist(home, bin)); err != nil || pending {
					t.Fatalf("verified scanner retained restart intent: pending=%v err=%v", pending, err)
				}
			})
		})
	}
}

func TestDesktopBootstrapStopsAfterLaunchdSigningFailure(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin", "openbox")
	lane, raw := writeUpgradeTestLaunchAgent(t, home, bin)
	def, err := readLaunchAgent([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	program := ""
	stubLaunchAgentUpgrade(t, lane, func() (string, int) { return program, 0 }, false)
	read := readSupervisor
	readSupervisor = func(name string, args ...string) (string, error) {
		out, err := read(name, args...)
		if args[0] == "print" && program != "" {
			out += "\truns = 1\n\tlast exit reason = OS_REASON_CODESIGNING\n"
		}
		return out, err
	}
	run = func(name string, args ...string) error {
		if name == "launchctl" && args[0] == "print" && program == "" {
			return errors.New("could not find specified service")
		}
		if name != "launchctl" || args[0] != "bootstrap" || program != "" {
			t.Fatalf("unexpected service operation after signing rejection: %s %v", name, args)
		}
		program = bin
		return nil
	}
	domain := "gui/1"
	err = bootstrapActiveLaunchAgent(domain, domain+"/"+lane.launchdLabel, lane, bin, 0, def, time.Time{})
	if err == nil || !strings.Contains(err.Error(), "code signature") {
		t.Fatalf("bootstrap signing rejection = %v", err)
	}
}

func TestDesktopRestartReportsNewLaunchdSigningFailure(t *testing.T) {
	originalRead, originalRun := readSupervisor, run
	t.Cleanup(func() { readSupervisor, run = originalRead, originalRun })
	runs := 9
	readSupervisor = func(_ string, _ ...string) (string, error) {
		return fmt.Sprintf("job = {\n\tpath = /fixture/agent.plist\n\tprogram = /fixture/openbox\n\truns = %d\n\tlast exit reason = OS_REASON_CODESIGNING\n}\n", runs), nil
	}
	kickstartFailure := errors.New("kickstart failed")
	run = func(_ string, _ ...string) error { return kickstartFailure }
	prior := launchAgentJob{runs: 9}
	restart := func() error {
		return kickstartLaunchAgent("-kp", "gui/1/test", "/fixture/agent.plist", "/fixture/openbox", prior, nil, time.Time{})
	}
	if err := restart(); !errors.Is(err, kickstartFailure) || strings.Contains(err.Error(), "code signature") {
		t.Fatalf("reported an old launch rejection as a new failure: %v", err)
	}
	runs++
	if err := restart(); !errors.Is(err, kickstartFailure) || !strings.Contains(err.Error(), "code signature") {
		t.Fatalf("did not report the new signing failure: %v", err)
	}
}

func TestDesktopRestartLanesMigratesStoppedAndDisabledDefinitions(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprint(disabled), func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, ".local", "bin", "openbox")
			legacy := filepath.Join(home, "Applications", "OpenBox.app", "Contents", "MacOS", "openbox")
			lane, raw := writeUpgradeTestLaunchAgent(t, home, legacy)
			pid := 0
			if disabled {
				pid = 71
			}
			loaded := legacy
			stubLaunchAgentUpgrade(t, lane, func() (string, int) { return loaded, pid }, disabled)
			var mutations [][]string
			run = func(name string, args ...string) error {
				mutations = append(mutations, append([]string{name}, args...))
				loaded, pid = "", 0
				return nil
			}
			if needed, err := reconcileLaunchAgent(bin, lane, false, time.Time{}); err != nil || !needed || len(mutations) != 0 {
				t.Fatalf("check = %t %v, mutations %v", needed, err, mutations)
			}
			if err := restartInstalledLanes("darwin", bin, []laneIdentity{lane}, time.Time{}); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(lane.unitPath)
			if err != nil || string(after) != strings.Replace(raw, legacy, bin, 1) {
				t.Fatalf("migration rewrote unrelated fields: %v", err)
			}
			if len(mutations) != 1 || mutations[0][1] != "bootout" {
				t.Fatalf("stopped or disabled job restarted: %v", mutations)
			}
			if needed, err := reconcileLaunchAgent(bin, lane, false, time.Time{}); err != nil || needed {
				t.Fatalf("second check = %t %v", needed, err)
			}
		})
	}
}

func TestDesktopRestartLanesRespectsDisableWhileBootingOutLegacyJob(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin", "openbox")
	legacy := "/Applications/OpenBox.app/Contents/MacOS/openbox"
	lane, raw := writeUpgradeTestLaunchAgent(t, home, legacy)
	loaded, pid := legacy, 71
	stubLaunchAgentUpgrade(t, lane, func() (string, int) { return loaded, pid }, false)
	read := readSupervisor
	var disabled bool
	readSupervisor = func(name string, args ...string) (string, error) {
		if args[0] == "print-disabled" && disabled {
			return fmt.Sprintf("\t%q => disabled\n", lane.launchdLabel), nil
		}
		return read(name, args...)
	}
	run = func(_ string, args ...string) error {
		switch args[0] {
		case "bootout":
			loaded, pid, disabled = "", 0, true
		case "print":
			return errors.New("could not find specified service")
		default:
			t.Fatalf("mutated a job disabled during migration: %v", args)
		}
		return nil
	}
	if needed, err := reconcileLaunchAgent(bin, lane, true, time.Time{}); err != nil || !needed {
		t.Fatalf("migration = %t, %v", needed, err)
	}
	after, err := os.ReadFile(lane.unitPath)
	if err != nil || string(after) != strings.Replace(raw, legacy, bin, 1) || loaded != "" || pid != 0 {
		t.Fatalf("did not preserve the disabled state and migrated definition: pid=%d %v", pid, err)
	}
	if needed, err := reconcileLaunchAgent(bin, lane, false, time.Time{}); err != nil || needed {
		t.Fatalf("second inspection = %t, %v", needed, err)
	}
}

func TestDesktopRestartLanesRestoresLegacyDefinitionAfterFailedBootstrap(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin", "openbox")
	legacy := "/Applications/OpenBox.app/Contents/MacOS/openbox"
	lane, raw := writeUpgradeTestLaunchAgent(t, home, legacy)
	loaded, pid := legacy, 71
	stubLaunchAgentUpgrade(t, lane, func() (string, int) { return loaded, pid }, false)
	launchAgentReady = func(_ int, path string, _ []lanePlistString) (bool, error) { return path == legacy, nil }
	var bootstraps int
	run = func(_ string, args ...string) error {
		switch args[0] {
		case "bootout":
			loaded, pid = "", 0
		case "print":
			if loaded == "" {
				return errors.New("could not find specified service")
			}
		case "bootstrap":
			bootstraps++
			if bootstraps == 1 {
				return errors.New("invalid application runtime")
			}
			loaded, pid = legacy, 72
		}
		return nil
	}
	if _, err := reconcileLaunchAgent(bin, lane, true, time.Time{}); err == nil || !strings.Contains(err.Error(), "invalid application runtime") {
		t.Fatalf("failure = %v", err)
	}
	after, err := os.ReadFile(lane.unitPath)
	if err != nil || string(after) != raw || bootstraps != 2 || loaded != legacy {
		t.Fatalf("rollback did not restore old job: %v, bootstraps %d, loaded %s", err, bootstraps, loaded)
	}
}

func TestDesktopRestartLanesRejectsUnknownInstalledAndLoadedTargets(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin", "openbox")
	foreign := filepath.Join(home, "Downloads", "OpenBox.app", "Contents", "MacOS", "openbox")
	lane, _ := writeUpgradeTestLaunchAgent(t, home, foreign)
	if _, err := reconcileLaunchAgent(bin, lane, true, time.Time{}); err == nil {
		t.Fatal("accepted unknown definition")
	}
	lane, _ = writeUpgradeTestLaunchAgent(t, home, bin)
	stubLaunchAgentUpgrade(t, lane, func() (string, int) { return foreign, 71 }, false)
	run = func(_ string, _ ...string) error { t.Fatal("mutated unknown job"); return nil }
	if _, err := reconcileLaunchAgent(bin, lane, true, time.Time{}); err == nil {
		t.Fatal("accepted unknown loaded target")
	}
}

func writeUpgradeTestLaunchAgent(t *testing.T, home, bin string) (laneIdentity, string) {
	t.Helper()
	spec := laneservice.Telemetry("127.0.0.1:4318", filepath.Join(home, "my settings.json"), false).WithEnv(map[string]string{"OPENBOX_HOME": filepath.Join(home, "data & files")})
	unit := filepath.Join(home, "telemetry.plist")
	definition := strings.Replace(spec.LaunchdPlist(home, bin), "</dict>\n</plist>", "<key>Custom</key><dict><key>Label</key><string>nested</string></dict><!-- preserve -->\n</dict>\n</plist>", 1)
	if err := os.WriteFile(unit, []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}
	return laneIdentity{unitPath: unit, launchdLabel: spec.LaunchdLabel(home), serviceLabel: spec.Label, homeDir: home}, definition
}

func stubLaunchAgentUpgrade(t *testing.T, lane laneIdentity, state func() (string, int), disabled bool) {
	t.Helper()
	stubSupervisor(t, "", false)
	originalReader, originalReady := readSupervisor, launchAgentReady
	t.Cleanup(func() { readSupervisor, launchAgentReady = originalReader, originalReady })
	readSupervisor = func(name string, args ...string) (string, error) {
		if name != "launchctl" {
			t.Fatalf("unexpected supervisor: %s", name)
		}
		switch args[0] {
		case "print-disabled":
			if disabled {
				return fmt.Sprintf("\t%q => disabled\n", lane.launchdLabel), nil
			}
			return "", nil
		case "print":
			program, pid := state()
			if program == "" {
				return "", errors.New("could not find specified service")
			}
			path := fmt.Sprintf("\tpath = %s\n\tprogram = %s\n", lane.unitPath, program)
			if pid != 0 {
				path += fmt.Sprintf("\tpid = %d\n", pid)
			}
			return path, nil
		default:
			t.Fatalf("unexpected launchctl command %v", args)
			return "", nil
		}
	}
}

func TestDesktopRestartLanesChecksLoadedSystemdCommand(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "local bin", "openbox")
	unit := filepath.Join(home, "telemetry.service")
	spec := laneservice.Telemetry("127.0.0.1:4318", "", false)
	if err := os.WriteFile(unit, []byte(spec.SystemdUnit(bin)), 0600); err != nil {
		t.Fatal(err)
	}
	lane := laneIdentity{unitPath: unit, systemdUnit: spec.SystemdUnitName(), serviceLabel: spec.Label}
	stubSupervisor(t, "", false)
	originalReader := readSupervisor
	t.Cleanup(func() { readSupervisor = originalReader })
	loadedProgram := bin + "-stale"
	shows, restarts := 0, 0
	readSupervisor = func(name string, args ...string) (string, error) {
		want := []string{"--user", "show", "--property=ExecStart", "--value", lane.systemdUnit}
		if name != "systemctl" || !reflect.DeepEqual(args, want) {
			t.Fatalf("read supervisor %s %v, want systemctl %v", name, args, want)
		}
		shows++
		return fmt.Sprintf("{ path=%s ; argv[]=%s telemetry ; }\n", loadedProgram, loadedProgram), nil
	}
	run = func(name string, args ...string) error {
		want := []string{"--user", "try-restart", lane.systemdUnit}
		if name != "systemctl" || !reflect.DeepEqual(args, want) {
			t.Fatalf("run supervisor %s %v, want systemctl %v", name, args, want)
		}
		restarts++
		return nil
	}
	if err := restartInstalledLanes("linux", bin, []laneIdentity{lane}, time.Time{}); err == nil || shows != 1 || restarts != 0 {
		t.Fatalf("stale loaded job: reads=%d restarts=%d err=%v", shows, restarts, err)
	}
	loadedProgram = bin
	if err := restartInstalledLanes("linux", bin, []laneIdentity{lane}, time.Time{}); err != nil || shows != 2 || restarts != 1 {
		t.Fatalf("matching loaded job: reads=%d restarts=%d err=%v", shows, restarts, err)
	}
}

func TestDesktopRestartLanesRetriesInterruptedActiveJobAndRespectsDisable(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprint(disabled), func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, ".local", "bin", "openbox")
			lane, raw := writeUpgradeTestLaunchAgent(t, home, bin)
			pid := 7
			stubLaunchAgentUpgrade(t, lane, func() (string, int) { return bin, pid }, disabled)
			launchAgentReady = func(candidate int, _ string, _ []lanePlistString) (bool, error) { return candidate == 8, nil }
			var attempts int
			run = func(_ string, _ ...string) error {
				attempts++
				if attempts == 1 {
					pid = 0
					return errors.New("interrupted after stopping")
				}
				pid = 8
				return nil
			}
			marker := laneservice.RestartIntent(home, lane.serviceLabel)
			if disabled {
				pid = 0
				if err := laneservice.WriteRestartIntent(marker, raw, raw); err != nil {
					t.Fatal(err)
				}
			} else if _, err := reconcileLaunchAgent(bin, lane, true, time.Time{}); err == nil {
				t.Fatal("interrupted restart succeeded")
			}
			if needed, err := reconcileLaunchAgent(bin, lane, false, time.Time{}); err != nil || !needed {
				t.Fatalf("interrupted check = %t %v", needed, err)
			}
			if _, err := reconcileLaunchAgent(bin, lane, true, time.Time{}); err != nil {
				t.Fatal(err)
			}
			if disabled && (attempts != 0 || pid != 0) || !disabled && (attempts != 2 || pid != 8) {
				t.Fatalf("attempts=%d PID=%d", attempts, pid)
			}
			if needed, err := reconcileLaunchAgent(bin, lane, false, time.Time{}); err != nil || needed {
				t.Fatalf("final check = %t %v", needed, err)
			}
		})
	}
}

// The app checks its services on every start. That also repairs a config.toml
// an earlier version damaged, unless something else holds the setup.
func TestCheckLanesRepairsDamagedCodexConfig(t *testing.T) {
	home := isolateHome(t)
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("OPENBOX_HOME", home)
	const ours = "[otel]\nenvironment = \"openbox-shift-left\"\n\n[otel.exporter.otlp-http]\nendpoint = \"http://127.0.0.1:1/v1/logs\"\n"
	path := filepath.Join(codexHome, "config.toml")
	seed := "model = \"o3\"\n\n" + ours + "\n" + ours
	if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	storeHome, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(storeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	a, _, _ := testApp(nil)
	unlock, err := lockProtection(storeHome)
	if err != nil {
		t.Fatal(err)
	}
	a.repairCodexConfig()
	if raw, _ := os.ReadFile(path); string(raw) != seed {
		t.Fatalf("changed while the setup was locked:\n%s", raw)
	}
	unlock()
	a.repairCodexConfig()
	raw, _ := os.ReadFile(path)
	if providers.NeedsCodexOtelRepair(path) || !providers.HasOwnedCodexOtel(path) || strings.Count(string(raw), "[otel]\n") != 1 || !strings.Contains(string(raw), "model = \"o3\"") {
		t.Fatalf("not repaired:\n%s", raw)
	}
}
