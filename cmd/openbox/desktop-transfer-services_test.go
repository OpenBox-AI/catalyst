package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestDesktopTransferRecoversSuspendedService(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd service fixture")
	}
	account := t.TempDir()
	home := filepath.Join(account, "backup-data")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", account)
	t.Setenv(devconfig.EnvHome, home)
	spec := laneservice.Telemetry("127.0.0.1:18789", "", false)
	traceDir := filepath.Join(home, "traces")
	t.Setenv(trace.EnvDir, traceDir)
	spec.Env = map[string]string{devconfig.EnvHome: home, trace.EnvDir: traceDir}
	id := identityOf(spec, account)
	binary := filepath.Join(account, "openbox")
	if err := os.MkdirAll(filepath.Dir(id.unitPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(id.unitPath, []byte(spec.LaunchdPlist(account, binary)), 0o600); err != nil {
		t.Fatal(err)
	}

	priorRun, priorRead, priorUID := run, readSupervisor, currentUID
	t.Cleanup(func() { run, readSupervisor, currentUID = priorRun, priorRead, priorUID })
	currentUID = func() string { return "42" }
	job := "gui/42/" + id.launchdLabel
	running, differentJob, changedJournal := true, true, false
	var operations []string
	readSupervisor = func(name string, args ...string) (string, error) {
		if name != "launchctl" || !slices.Equal(args, []string{"print", job}) {
			t.Fatalf("unexpected supervisor read: %s %v", name, args)
		}
		if !running {
			return "", errors.New("could not find service")
		}
		path := id.unitPath
		if differentJob {
			path += ".other"
		}
		loadedTrace := traceDir
		if changedJournal {
			loadedTrace += ".old"
		}
		return fmt.Sprintf("\tpath = %s\n\tprogram = %s\n\targuments = {\n\t\t%s\n\t\ttelemetry\n\t}\n"+
			"\tenvironment = {\n\t\tOPENBOX_HOME => %s\n\t\tOPENBOX_TRACE_DIR => %s\n\t}\n", path, binary, binary, home, loadedTrace), nil
	}
	run = func(name string, args ...string) error {
		if name != "launchctl" {
			t.Fatalf("unexpected supervisor command: %s %v", name, args)
		}
		switch {
		case slices.Equal(args, []string{"bootout", job}):
			running = false
		case slices.Equal(args, []string{"bootstrap", "gui/42", id.unitPath}):
			running = true
		default:
			t.Fatalf("unexpected launchctl arguments: %v", args)
		}
		operations = append(operations, args[0])
		return nil
	}

	if err := suspendTransferServices(account, home); err == nil || len(operations) != 0 {
		t.Fatalf("unexpected service stopped: %v %v", err, operations)
	}
	differentJob, changedJournal = false, true
	if err := suspendTransferServices(account, home); err == nil || len(operations) != 0 {
		t.Fatalf("service using old journals stopped: %v %v", err, operations)
	}
	changedJournal = false
	if err := suspendTransferServices(account, filepath.Join(account, "other")); err == nil || len(operations) != 0 {
		t.Fatalf("service for another home stopped: %v %v", err, operations)
	}
	if err := suspendTransferServices(account, home); err != nil || running {
		t.Fatalf("service did not stop: %v", err)
	}
	if journal, err := readTransferServices(home); err != nil || len(journal) != 1 {
		t.Fatalf("missing service recovery journal: %v", err)
	}
	// A fresh CLI invocation recovers even if no data swap had started.
	code, status := transferTestCLI(t, nil, "recover")
	if code != exitOK || !running || !slices.Equal(operations, []string{"bootout", "bootstrap"}) {
		t.Fatalf("recover did not resume service: %d %s %v", code, status, operations)
	}
	if journal, err := readTransferServices(home); err != nil || len(journal) != 0 {
		t.Fatalf("service recovery journal survived recovery: %v", err)
	}
}
