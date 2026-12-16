package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// The late-link race: OPENBOX_HOME names a temporary folder that was not a
// link when a text guard looked, and is one by the time the verb runs. The
// binary resolves it then, so the confirmation is asked about the real home
// and says so; a home that cannot be resolved stops the verb.
func TestGuardedVerbsResolveTheHomeAtRunTimeAndTreatALateLinkAsReal(t *testing.T) {
	accounts := devconfig.AccountHomes()
	if len(accounts) == 0 {
		t.Skip("no account home on this system")
	}
	real := filepath.Join(accounts[0], ".openbox")
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		t.Skip("the account has no OpenBox home here to link to; nothing is created outside the test's folders")
	}
	var reasons []string
	previous := confirmOutOfBand
	confirmOutOfBand = func(_ io.Writer, reason string) error { reasons = append(reasons, reason); return nil }
	t.Cleanup(func() { confirmOutOfBand = previous })
	ask := func() *machineInputError {
		return confirmLasting(io.Discard, "openbox safety preset", "lower OpenBox's safety checks")
	}

	// Before the link: a throwaway home, named as one.
	dir := t.TempDir()
	h := filepath.Join(dir, "h")
	t.Setenv(devconfig.EnvHome, h)
	if e := ask(); e != nil {
		t.Fatal(e)
	}
	id, _, err := guardedHome()
	if err != nil || id.IsReal {
		t.Fatalf("the throwaway home read as real: %+v %v", id, err)
	}
	if !strings.Contains(reasons[0], "not your own") {
		t.Fatalf("the prompt for a throwaway home says %q", reasons[0])
	}
	// After the link a background process planted: the same environment now
	// leads to the real home.
	if err := os.Symlink(real, h); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	reasons = nil
	if e := ask(); e != nil {
		t.Fatal(e)
	}
	if id, _, _ := guardedHome(); !id.IsReal {
		t.Fatalf("a link planted after the check still reads as throwaway: %+v", id)
	}
	if len(reasons) != 1 || !strings.Contains(reasons[0], "leads to your real OpenBox home") {
		t.Fatalf("the prompt after the late link says %v", reasons)
	}

	// A home that cannot be resolved stops the verb before any prompt.
	reasons = nil
	t.Setenv(devconfig.EnvHome, "relative/home")
	if e := ask(); e == nil || e.code != "confirm_unavailable" || len(reasons) != 0 {
		t.Fatalf("an unresolvable home: %v, prompts %v", e, reasons)
	}
	prev := resolveHomeIdentity
	resolveHomeIdentity = func() (devconfig.HomeIdentity, error) { return devconfig.HomeIdentity{}, errors.New("boom") }
	t.Cleanup(func() { resolveHomeIdentity = prev })
	if e, _ := confirmLastingRecords(io.Discard, "openbox checks wrong", "mark this wrong"); e == nil {
		t.Fatal("a records verb ran with a home it could not resolve")
	}
}
