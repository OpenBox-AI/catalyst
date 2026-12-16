//go:build darwin

package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
)

// Exercise the actual CLI dispatcher, since the service helpers by themselves
// cannot detect accidentally acquiring a second instance of the lifecycle lock.
func TestDesktopRestartLanesDispatchAcquiresProtectionLockOnlyOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OPENBOX_HOME", home)
	for _, key := range []string{"CODEX_THREAD_ID", "CLAUDE_CODE", "MUSE_SESSION_ID", "OPENBOX_GOVERNED_SESSION"} {
		t.Setenv(key, "")
	}
	executable := executableFn
	t.Cleanup(func() { executableFn = executable })
	executableFn = func() (string, error) { return filepath.Join(home, ".local", "bin", "openbox"), nil }
	a := defaultApp()
	if code := a.runWithProtectionLock(home, []string{"setup", "restart-lanes", "--json"}); code != exitOK {
		t.Fatalf("restart-lanes exited with code %d: %s", code, a.lastError)
	}
}

func TestDesktopCheckLanesReturnsMachineResultWithoutTouchingPausedLanes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OPENBOX_HOME", home)
	if err := (&protectionRecord{Version: 1, Phase: "preparing"}).save(home); err != nil {
		t.Fatal(err)
	}
	original := executableFn
	t.Cleanup(func() { executableFn = original })
	executableFn = func() (string, error) {
		t.Fatal("lane inspection proceeded during a protection operation")
		return "", nil
	}
	var stdout bytes.Buffer
	a := defaultApp()
	a.stdout = &stdout
	if code := a.runWithProtectionLock(home, []string{"setup", "check-lanes", "--json"}); code != exitOK {
		t.Fatalf("check-lanes exited with code %d: %s", code, a.lastError)
	}
	if got, want := stdout.String(), "{\"schema_version\":1,\"event\":\"result\",\"needs_reconcile\":false,\"ok\":true}\n"; got != want {
		t.Fatalf("check-lanes returned %q, want %q", got, want)
	}
}

func TestDesktopRestartLanesLeavesAnInFlightProtectionOperationAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OPENBOX_HOME", home)
	if err := (&protectionRecord{Version: 1, Phase: "preparing"}).save(home); err != nil {
		t.Fatal(err)
	}
	original := executableFn
	t.Cleanup(func() { executableFn = original })
	executableFn = func() (string, error) {
		t.Fatal("lane restart proceeded during a protection operation")
		return "", nil
	}
	a := defaultApp()
	if err := a.restartDesktopLanes(time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func TestDesktopRestartLanesReadsActualRunningImageAcrossReplacement(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lane-probe")
	body, err := os.ReadFile("/bin/sleep")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, body, 0700); err != nil {
		t.Fatal(err)
	}
	// The copy still carries Apple's platform signature, and macOS 27 kills a
	// platform binary launched from outside the system volume. Sign it ad hoc
	// so the probe actually runs; the .new replacement below is never run.
	if out, err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", bin).CombinedOutput(); err != nil {
		t.Fatalf("ad-hoc signing the probe: %v: %s", err, out)
	}
	cmd := exec.Command(bin, "15")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	image, err := exec.Command("/usr/sbin/lsof", "-a", "-p", strconv.Itoa(cmd.Process.Pid), "-d", "txt", "-FfDi").Output()
	if err != nil {
		t.Fatal(err)
	}
	matches := func() bool {
		t.Helper()
		info, err := exec.Command("/usr/bin/stat", "-f", "%d %i", bin).Output()
		if err != nil {
			t.Fatal(err)
		}
		ids := strings.Fields(string(info))
		dev, err := strconv.ParseUint(ids[0], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		device, inode, ok := launchAgentTextIdentity(string(image))
		return ok && device == dev && inode == ids[1]
	}
	if !matches() {
		t.Fatalf("live executable identity absent: %q", image)
	}
	if err := os.WriteFile(bin+".new", body, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(bin+".new", bin); err != nil {
		t.Fatal(err)
	}
	image, err = exec.Command("/usr/sbin/lsof", "-a", "-p", strconv.Itoa(cmd.Process.Pid), "-d", "txt", "-FfDi").Output()
	if err != nil {
		t.Fatal(err)
	}
	if matches() {
		t.Fatal("obsolete executable vnode passed for the stable pathname")
	}
}

func TestDesktopRestartLanesChecksLiveListenerOwnership(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "openbox-lane-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	socket := filepath.Join(root, "scanner.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	old := readSupervisor
	t.Cleanup(func() { readSupervisor = old })
	readSupervisor = func(name string, args ...string) (string, error) {
		output, err := exec.Command(name, args...).Output()
		return string(output), err
	}
	argv := []lanePlistString{{value: bin}, {value: "scanner"}, {value: "--socket"}, {value: socket}}
	if ready, err := launchAgentReady(os.Getpid(), bin, argv); err != nil || !ready {
		t.Fatalf("native scanner socket: ready=%t %v", ready, err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if ready, err := launchAgentReady(os.Getpid(), bin, argv); err != nil || ready {
		t.Fatalf("closed scanner socket: ready=%t %v", ready, err)
	}
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tcp.Close() })
	argv = []lanePlistString{{value: bin}, {value: "telemetry"}, {value: "--addr"}, {value: tcp.Addr().String()}}
	if ready, err := launchAgentReady(os.Getpid(), bin, argv); err != nil || !ready {
		t.Fatalf("native TCP listener: ready=%t %v", ready, err)
	}
	_, port, err := net.SplitHostPort(tcp.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	argv[3].value = net.JoinHostPort("127.0.0.2", port)
	if ready, err := launchAgentReady(os.Getpid(), bin, argv); err != nil || ready {
		t.Fatalf("different TCP address: ready=%t %v", ready, err)
	}
}

func TestResourceLaunchAgentProvesItsOwnSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "obx-res-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	def, err := readLaunchAgent([]byte(laneservice.Resources(dir, false).LaunchdPlist(dir, "/tmp/openbox")))
	if err != nil {
		t.Fatal(err)
	}
	old := readSupervisor
	t.Cleanup(func() { readSupervisor = old })
	readSupervisor = func(name string, args ...string) (string, error) {
		output, err := exec.Command(name, args...).Output()
		return string(output), err
	}
	ln, err := net.Listen("unix", lane.SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	id := strconv.Itoa(os.Getpid())
	if ready, err := launchAgentOwnsListener(id, def.argv); !ready || err != nil {
		t.Fatalf("open resource socket: ready=%v, err=%v", ready, err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if ready, err := launchAgentOwnsListener(id, def.argv); ready || err != nil {
		t.Fatalf("closed resource socket: ready=%v, err=%v", ready, err)
	}
}

// Supply a previous runtime and a distinct packaged runtime on an interactive
// macOS login session. The fixture uses a qualified label and a scratch home.
// OPENBOX_NATIVE_LANE_MANAGED=1 registers the unique test plist under the
// account's LaunchAgents directory and requires launchd to report managed LWCR.
// Set OPENBOX_NATIVE_LANE_SLOW=1 with a scanner delayed past ten seconds
// to exercise startup's longer deadline with the real listener and supervisor.
func TestDesktopRestartLanesNativeScannerUpgrade(t *testing.T) {
	nativeLaneUpgrade(t, "scanner")
}

func TestDesktopRestartLanesNativeTelemetryUpgrade(t *testing.T) {
	nativeLaneUpgrade(t, "telemetry")
}

func nativeLaneUpgrade(t *testing.T, name string) {
	t.Helper()
	before, after := os.Getenv("OPENBOX_NATIVE_LANE_BEFORE"), os.Getenv("OPENBOX_NATIVE_LANE_AFTER")
	if before == "" || after == "" {
		t.Skip("set OPENBOX_NATIVE_LANE_BEFORE and OPENBOX_NATIVE_LANE_AFTER to test with native launchd")
	}
	oldImage, err := os.ReadFile(before)
	if err != nil {
		t.Fatal(err)
	}
	newImage, err := os.ReadFile(after)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(oldImage, newImage) {
		t.Fatal("native upgrade fixture requires different binaries")
	}
	slow := os.Getenv("OPENBOX_NATIVE_LANE_SLOW") == "1"
	if slow && name != "scanner" {
		t.Skip("delayed-start fixture implements the scanner protocol")
	}
	for _, state := range []string{"active", "disabled", "disabled-legacy-path"} {
		t.Run(state, func(t *testing.T) {
			testNativeLaneUpgrade(t, name, oldImage, newImage, state, slow)
		})
	}
}

func testNativeLaneUpgrade(t *testing.T, name string, oldImage, newImage []byte, state string, slow bool) {
	t.Helper()
	home, err := os.MkdirTemp("/private/tmp", "obox-lane-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	accountHome := laneservice.IsAccountHome
	t.Cleanup(func() { laneservice.IsAccountHome = accountHome })
	laneservice.IsAccountHome = func(candidate string) bool { return candidate != home }
	data := filepath.Join(home, ".openbox")
	safety := filepath.Join(data, "safety")
	socket := filepath.Join(safety, "scanner.sock")
	spec := laneservice.Scanner(socket, safety, false)
	if name == "telemetry" {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := listener.Addr().String()
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		spec = laneservice.Telemetry(address, filepath.Join(home, ".claude", "settings.json"), false)
	}
	spec = spec.WithEnv(map[string]string{
		"HOME": home, "OPENBOX_HOME": data,
	})
	lane := identityOf(spec, home)
	if lane.launchdLabel == spec.Label || lane.unitPath != spec.LaunchdPath(home) {
		t.Fatal("unsafe native test lane scope")
	}
	managed := os.Getenv("OPENBOX_NATIVE_LANE_MANAGED") == "1"
	if managed {
		account, err := user.Current()
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(account.HomeDir, "Library", "LaunchAgents")
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("expected existing LaunchAgents directory: %v", err)
		}
		lane.unitPath = filepath.Join(dir, lane.launchdLabel+".plist")
	}
	currentUIDFn := currentUID
	t.Cleanup(func() { currentUID = currentUIDFn })
	currentUID = func() string { return strconv.Itoa(os.Getuid()) }
	domain := "gui/" + currentUID()
	job := domain + "/" + lane.launchdLabel
	originalRun, originalRead := run, readSupervisor
	t.Cleanup(func() { run, readSupervisor = originalRun, originalRead })
	kicks := 0
	run = func(name string, args ...string) error {
		switch {
		case name == "launchctl" && len(args) == 2 && (args[0] == "print" || args[0] == "bootout") && args[1] == job:
		case name == "launchctl" && len(args) == 3 && args[0] == "bootstrap" && args[1] == domain && args[2] == lane.unitPath:
		case name == "launchctl" && len(args) == 3 && args[0] == "kickstart" && args[2] == job:
			kicks++
		default:
			t.Fatalf("out-of-scope native supervisor action: %s %v", name, args)
		}
		return runSupervisor(name, nil, args...)
	}
	readSupervisor = func(name string, args ...string) (string, error) {
		switch {
		case name == "launchctl" && len(args) == 2 && args[0] == "print" && args[1] == job:
		case name == "launchctl" && len(args) == 2 && args[0] == "print-disabled" && args[1] == domain:
		case name == "/usr/bin/stat", name == "/usr/sbin/lsof":
		default:
			t.Fatalf("out-of-scope native supervisor read: %s %v", name, args)
		}
		var stdout bytes.Buffer
		err := runSupervisor(name, &stdout, args...)
		return stdout.String(), err
	}
	if loaded, err := readLaunchAgentJob(job); err != nil || loaded.pid != 0 || loaded.program != "" {
		t.Fatalf("fixture launchd label already in use or inaccessible: %+v, %v", loaded, err)
	}

	bin := filepath.Join(home, ".local", "bin", "openbox")
	disabled := state != "active"
	priorPath := bin
	if state == "disabled-legacy-path" {
		priorPath = filepath.Join(home, "Applications", "OpenBox.app", "Contents", "MacOS", "openbox")
	}
	for _, dir := range []string{filepath.Dir(bin), filepath.Dir(priorPath), filepath.Dir(lane.unitPath), data} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(priorPath, oldImage, 0700); err != nil {
		t.Fatal(err)
	}
	raw := spec.LaunchdPlist(home, priorPath)
	if disabled {
		raw = strings.Replace(raw, "</dict>\n</plist>", "<key>Disabled</key><true/>\n</dict>\n</plist>", 1)
	}
	unit, err := os.OpenFile(lane.unitPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(lane.unitPath); err != nil && !os.IsNotExist(err) {
			t.Errorf("remove test plist: %v", err)
		}
	})
	if _, err := unit.WriteString(raw); err != nil {
		unit.Close()
		t.Fatal(err)
	}
	if err := unit.Close(); err != nil {
		t.Fatal(err)
	}
	def, err := readLaunchAgent([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	recordImage := func(stage string, state launchAgentJob) {
		t.Helper()
		fileID, current, err := launchAgentImage(state.pid, bin)
		if err != nil || !current {
			t.Fatalf("%s: pid %d image differs from %s: %v", stage, state.pid, bin, err)
		}
		// Background Task Management can deliver its managed requirement
		// after launchd has started the service and opened the listener.
		deadline := time.Now().Add(time.Minute)
		var hasManaged bool
		for {
			output, err := readSupervisor("launchctl", "print", job)
			if err != nil {
				t.Fatal(err)
			}
			hasManaged = strings.Contains(output, "managed LWCR")
			if !managed || hasManaged || time.Now().After(deadline) {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Logf("%s: %s pid=%d device/inode=%s managed LWCR=%t", stage, job, state.pid, strings.TrimSpace(fileID), hasManaged)
		if managed && !hasManaged {
			t.Fatalf("%s: launchd did not apply a managed LWCR to the fixture", stage)
		}
	}
	var prior launchAgentJob
	if !disabled {
		t.Cleanup(func() {
			if err := run("launchctl", "bootout", job); err != nil && !supervisorJobAbsent(err) {
				t.Errorf("clean up native test job: %v", err)
			}
			if err := waitForLaunchdJobAbsent(job, time.Now().Add(gatewayReadyTimeout)); err != nil {
				t.Errorf("native test job remained loaded: %v", err)
			}
		})
		if err := run("launchctl", "bootstrap", domain, lane.unitPath); err != nil {
			t.Fatal(err)
		}
		if err := waitForLaunchAgent(job, lane.unitPath, bin, launchAgentJob{}, def.argv, time.Time{}); err != nil {
			state, stateErr := readLaunchAgentJob(job)
			log, _ := os.ReadFile(spec.LogPath(home))
			t.Fatalf("original service did not start: %v (launchd: %+v, %v)\n%s", err, state, stateErr, log)
		}
		prior, err = readLaunchAgentJob(job)
		if err != nil || prior.pid == 0 {
			t.Fatalf("original native job: %+v, %v", prior, err)
		}
		recordImage("original", prior)
	}
	if err := os.WriteFile(bin+".next", newImage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(bin+".next", bin); err != nil {
		t.Fatal(err)
	}
	wantChange := !disabled || priorPath != bin
	if needed, err := reconcileLaunchAgent(bin, lane, false, time.Time{}); err != nil || needed != wantChange {
		t.Fatalf("reconciliation after atomic replacement: needed=%t want=%t err=%v", needed, wantChange, err)
	}
	var deadline time.Time
	start := time.Now()
	if slow {
		deadline = start.Add(time.Minute)
	}
	if changed, err := reconcileLaunchAgent(bin, lane, true, deadline); err != nil || changed != wantChange {
		t.Fatalf("native reconciliation: changed=%t want=%t err=%v", changed, wantChange, err)
	}
	loaded, err := readLaunchAgentJob(job)
	if err != nil {
		t.Fatal(err)
	}
	if disabled {
		if loaded.pid != 0 || loaded.program != "" {
			t.Fatalf("disabled native job was loaded: %+v", loaded)
		}
		raw = strings.Replace(raw, priorPath, bin, 1)
	} else {
		if loaded.pid == prior.pid || loaded.pid == 0 {
			t.Fatalf("fresh %s PID %d, previous %d", name, loaded.pid, prior.pid)
		}
		recordImage("upgraded", loaded)
		if name == "scanner" {
			client := scanner.Client{Socket: socket, Deadline: time.Second, AckWait: time.Second}
			if _, err := client.Status(context.Background()); err != nil {
				t.Fatalf("new scanner status: %v", err)
			}
		}

		if slow {
			elapsed := time.Since(start)
			if elapsed <= gatewayReadyTimeout || kicks != 1 {
				t.Fatalf("slow scanner took %v with %d kickstarts, want more than %v and exactly one kickstart", elapsed, kicks, gatewayReadyTimeout)
			}
			t.Logf("slow scanner became ready in %v with one kickstart", elapsed)
		}
	}
	current, err := os.ReadFile(lane.unitPath)
	if err != nil || string(current) != raw {
		t.Fatalf("native definition changed outside executable value: %v", err)
	}
	if needed, err := reconcileLaunchAgent(bin, lane, false, time.Time{}); err != nil || needed {
		t.Fatalf("healthy launchd lane still needs reconciliation: %t, %v", needed, err)
	}
	if changed, err := reconcileLaunchAgent(bin, lane, true, time.Time{}); err != nil || changed {
		t.Fatalf("second reconciliation was not a no-op: %t, %v", changed, err)
	}
	second, err := readLaunchAgentJob(job)
	if err != nil || second != loaded {
		t.Fatalf("second run modified operating state: %+v, %v", second, err)
	}
	if !disabled && !slow {
		if err := os.WriteFile(bin+".previous", oldImage, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(bin+".previous", bin); err != nil {
			t.Fatal(err)
		}
		if changed, err := reconcileLaunchAgent(bin, lane, true, time.Time{}); err != nil || !changed {
			t.Fatalf("rollback reconciliation: changed=%t err=%v", changed, err)
		}
		restored, err := readLaunchAgentJob(job)
		if err != nil || restored.pid == loaded.pid || restored.pid == 0 {
			t.Fatalf("rollback job: %+v, previous PID %d, err=%v", restored, loaded.pid, err)
		}
		recordImage("restored", restored)
		if ready, err := checkedLaunchAgentReady(job, restored, bin, def.argv); err != nil || !ready {
			t.Fatalf("restored listener ready=%t err=%v", ready, err)
		}
	}
}

func TestDesktopRestartIntentForEveryMacLane(t *testing.T) {
	home := t.TempDir()
	for _, lane := range desktopLaneIdentities(home) {
		t.Run(lane.serviceLabel, func(t *testing.T) {
			path := laneservice.RestartIntent(home, lane.serviceLabel)
			if err := laneservice.WriteRestartIntent(path, "previous definition", "replacement definition"); err != nil {
				t.Fatal(err)
			}
			if pending, err := laneservice.ReadRestartIntent(path, "replacement definition"); err != nil || !pending {
				t.Fatalf("replacement restart intent: pending=%v err=%v", pending, err)
			}
		})
	}
}
