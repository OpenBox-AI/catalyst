package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/selflaunch"
	"github.com/openbox-ai/openbox-shift-left/internal/selflaunch/selflaunchtest"
)

// countSelfLaunches replaces this package's own-program launch with a counter
// that starts nothing.
func countSelfLaunches(t *testing.T) *selflaunchtest.Counter {
	t.Helper()
	counter := &selflaunchtest.Counter{}
	prev := startSelf
	startSelf = counter.Start
	t.Cleanup(func() { startSelf = prev })
	return counter
}

// A test program that is not named *.test (`go test -c -o suite.bin`) starts
// no FinOps worker, setup watchdog or confirmation from its own file.
func TestARenamedTestProgramStartsNoCommandHelper(t *testing.T) {
	if !selflaunchtest.Renamed(t) {
		selflaunchtest.RunRenamed(t)
		return
	}
	checkNoSelfLaunch(t)
}

// The same holds under the name `go test` gives the program, on every system.
func TestATestProgramStartsNoCommandHelper(t *testing.T) { checkNoSelfLaunch(t) }

func checkNoSelfLaunch(t *testing.T) {
	t.Helper()
	counter := countSelfLaunches(t)

	home := isolateHome(t)
	t.Setenv(devconfig.EnvHome, home)
	if err := os.MkdirAll(filepath.Dir(devconfig.StorePath(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(devconfig.StorePath(home), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !finopsWorkerDue(home, time.Now()) {
		t.Fatal("no FinOps work is due, so the launch is never reached")
	}
	startFinopsWorker()
	if counter.Launches != 0 {
		t.Errorf("the FinOps worker launched the test program %d times, want 0", counter.Launches)
	}

	counter.Launches = 0
	if err := startSetupWatchdog("setup-id"); counter.Launches != 0 || !errors.Is(err, selflaunch.ErrTestProgram) {
		t.Errorf("the setup watchdog launched the test program %d times (%v), want 0", counter.Launches, err)
	}

	canConfirmOnThisMac(t)
	counter.Launches = 0
	if err := startReplyConfirmation(filepath.Join(home, "request.json")); counter.Launches != 0 || !errors.Is(err, selflaunch.ErrTestProgram) {
		t.Errorf("the confirmation launched the test program %d times (%v), want 0", counter.Launches, err)
	}
}
