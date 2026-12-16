//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestSetupEnsureResources(t *testing.T) {
	isolateStandaloneHome(t)
	h := newLaneHarness(t)
	a := defaultApp()
	var out, diag bytes.Buffer
	a.stdout, a.stderr = &out, &diag
	origRead := readSupervisor
	t.Cleanup(func() { readSupervisor = origRead })
	readSupervisor = func(name string, args ...string) (string, error) {
		switch {
		case name == "launchctl" && args[0] == "print-disabled":
			return "", nil
		case name == "launchctl" && args[0] == "print":
			return "", errors.New("Could not find service")
		case name == "systemctl" && slices.Contains(args, "show"):
			return "LoadState=not-found\nActiveState=inactive", nil
		default:
			t.Fatalf("unexpected supervisor read %s %v", name, args)
			return "", nil
		}
	}
	origResource := resourceSupervisor
	t.Cleanup(func() { resourceSupervisor = origResource })
	resourceSupervisor = func(ctx context.Context, name string, args ...string) (string, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded supervisor call")
		}
		if slices.Contains([]string{"print-disabled", "print", "show"}, args[0]) || slices.Contains(args, "show") {
			return readSupervisor(name, args...)
		}
		return "", run(name, args...)
	}
	check := func(want string) {
		t.Helper()
		out.Reset()
		diag.Reset()
		home, err := devconfig.Home()
		if err != nil {
			t.Fatal(err)
		}
		code := a.runWithProtectionLock(home, []string{"setup", "ensure-resources", "--json"})
		if want == "error" {
			if code == exitOK {
				t.Fatal("reported success on readiness failure")
			}
			return
		}
		var doc struct {
			Schema int    `json:"schema_version"`
			Event  string `json:"event"`
			OK     bool   `json:"ok"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil || code != exitOK || !doc.OK || doc.Status != want || doc.Event != "result" || doc.Schema != 1 {
			t.Fatalf("exit %d result %s stderr %s want %s", code, &out, &diag, want)
		}
	}
	check("not_configured")
	home, _ := devconfig.Home()
	if err := (&protectionRecord{Version: 1, Phase: "preparing"}).save(home); err != nil {
		t.Fatal(err)
	}
	check("protection_suspended")
	if err := os.Remove(protectionStatePath(home)); err != nil {
		t.Fatal(err)
	}
	if len(h.commands) != 0 {
		t.Fatal("changed services on unconfigured or suspended installation")
	}

	initStandalone(t, "claude-code")
	unit := resourcesUnitOnDisk(t)
	h.commands = nil
	check("preserved")
	h.resourcesDown = true
	check("preserved")
	if len(h.commands) != 0 {
		t.Fatal("existing unit was disturbed")
	}
	if err := os.Remove(unit); err != nil {
		t.Fatal(err)
	}
	delete(h.units, unit)
	h.startFails = true
	check("error")
	if h.units[unit] || !strings.Contains(diag.String(), "could not start") {
		t.Fatal("failed bootstrap retained the new unit or lost its error")
	}
	h.startFails = false
	// If a user or supervisor replaced the definition during a failed
	// start, the repair must not unlink the replacement.
	supervise := resourceSupervisor
	resourceSupervisor = func(ctx context.Context, name string, args ...string) (string, error) {
		if slices.Contains(args, "bootstrap") || slices.Contains(args, "enable") {
			tmp := unit + ".replacement"
			if err := os.WriteFile(tmp, []byte("existing user definition"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tmp, unit); err != nil {
				t.Fatal(err)
			}
			return "", errors.New("start refused")
		}
		return supervise(ctx, name, args...)
	}
	check("error")
	if got, err := os.ReadFile(unit); err != nil || string(got) != "existing user definition" {
		t.Fatal("failed start removed a replacement definition")
	}
	resourceSupervisor = supervise
	if err := os.Remove(unit); err != nil {
		t.Fatal(err)
	}
	delete(h.units, unit)
	check("error")
	if h.units[unit] || !strings.Contains(diag.String(), "did not answer") {
		t.Fatal("readiness failure did not report and remove the new unit")
	}
	h.commands = nil
	h.resourcesDown = false
	check("installed")
	if !h.units[unit] || !slices.Contains(h.commands, resourcesStartCommand(t, unit)) {
		t.Fatal("missing unit was not installed and started")
	}
	for _, cmd := range h.commands {
		if !strings.Contains(cmd, "resources") && !(runtime.GOOS == "linux" && cmd == "systemctl --user daemon-reload") {
			t.Fatalf("repair affected another service: %s", cmd)
		}
	}
	h.commands = nil
	check("preserved")
	if len(h.commands) != 0 {
		t.Fatal("repeat repair changed service")
	}
}

func TestResourceRegistrationMissing(t *testing.T) {
	newLaneHarness(t)
	orig := readSupervisor
	t.Cleanup(func() { readSupervisor = orig })
	id := laneIdentity{launchdLabel: "ai.openbox.resources", systemdUnit: "openbox-resources.service"}
	for _, tc := range []struct {
		os, output    string
		err           error
		missing, fail bool
	}{
		{"darwin", `"ai.openbox.resources" => disabled`, nil, false, false},
		{"darwin", "\tprogram = /bin/test\n\tpath = /test", nil, false, false},
		{"darwin", "", errors.New("permission denied"), false, true},
		{"linux", "LoadState=not-found\nActiveState=inactive", nil, true, false},
		{"linux", "LoadState=masked\nActiveState=inactive", nil, false, false},
		{"linux", "LoadState=not-found\nActiveState=active", nil, false, false},
		{"linux", "", errors.New("supervisor unavailable"), false, true},
	} {
		readSupervisor = func(_ string, args ...string) (string, error) {
			if tc.os == "darwin" && args[0] == "print-disabled" && !strings.Contains(tc.output, "disabled") {
				return "", nil
			}
			return tc.output, tc.err
		}
		missing, err := resourceRegistrationMissing(tc.os, id, readSupervisor)
		if missing != tc.missing || (err != nil) != tc.fail {
			t.Errorf("%s %q got missing=%t, err=%v", tc.os, tc.output, missing, err)
		}
	}
}

func TestExistingResourceSocket(t *testing.T) {
	deadline := time.Now().Add(3 * time.Second)
	dir := serveVerbLane(t, &verbLane{})
	if exists, err := existingResourceSocket(lane.SocketPath(dir), deadline); !exists || err != nil {
		t.Fatalf("foreground lane: exists=%t err=%v", exists, err)
	}
	path := filepath.Join(dir, "stale.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if exists, err := existingResourceSocket(path, deadline); exists || err == nil || !strings.Contains(err.Error(), "left unchanged") {
		t.Fatalf("stale socket: exists=%t err=%v", exists, err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatal("stale socket was changed")
	}
}

func TestResourceSupervisorDeadlineStopsTheChild(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := runSupervisorContext(ctx, "sleep", nil, "30"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unexpected timeout result %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("supervisor command outlived its deadline")
	}
}
