//go:build darwin || linux

package manager

import (
	"errors"
	"os"
	"testing"
)

// machineExecutor is the executor that acts on this machine. Tests run with
// one that refuses, so a test that forgets fakeEffects cannot pause, stop or
// restore anything real; the one test of real effects takes this back on a
// process tree it started itself.
var machineExecutor = Executor

func TestMain(m *testing.M) {
	Executor = func(e Effect) error {
		return errors.New("tests do not act on this machine: " + e.Op + " " + e.Res.ID)
	}
	os.Exit(m.Run())
}
