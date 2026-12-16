package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
)

// onMac makes systemConfirm see a Mac of the given version, with the CLI
// at bin/openbox, and restores everything after the test.
func onMac(t *testing.T, version, bin string) {
	t.Helper()
	origGOOS, origExe, origVerify := lmsGOOS, executableFn, verifyHelper
	origTeam, origHash := confirm.TeamID, confirm.HelperCDHash
	t.Cleanup(func() {
		lmsGOOS, executableFn, verifyHelper = origGOOS, origExe, origVerify
		confirm.TeamID, confirm.HelperCDHash = origTeam, origHash
	})
	lmsGOOS = "darwin"
	executableFn = func() (string, error) { return filepath.Join(bin, "openbox"), nil }
}

// engineFolderWithoutHelper creates the administrator-owned engine folder
// with no helper in it: an administrator install whose prompt cannot run.
func engineFolderWithoutHelper(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(devconfig.AdminEnginePathFor("darwin")), 0o755); err != nil {
		t.Fatal(err)
	}
}

func writeHelper(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// Off macOS there is no system prompt and the command keeps its own gate.
func TestSystemConfirmOffMacOSKeepsTheCommandsGate(t *testing.T) {
	orig := lmsGOOS
	t.Cleanup(func() { lmsGOOS = orig })
	lmsGOOS = "linux"
	if err := systemConfirm(io.Discard, "x"); !errors.Is(err, errNoOutOfBandConfirm) {
		t.Fatalf("systemConfirm off macOS = %v", err)
	}
}

// adminHelper writes a helper with body into the administrator-owned
// engine folder of a fresh managed root, as install_engine puts it there,
// and returns its path.
func adminHelper(t *testing.T, body string) string {
	t.Helper()
	isolateManaged(t)
	helper := filepath.Join(adminHelperDir(t), confirm.Binary)
	writeHelper(t, helper, body)
	return helper
}

// adminHelperDir makes the current managed root's engine folder, where
// install_engine puts the helper, and returns it.
func adminHelperDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Dir(devconfig.AdminEnginePathFor("darwin"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The helper is checked and run in place, in the administrator-owned
// engine folder: nobody but root can replace it between the two.
func TestSystemConfirmRunsTheHelperInPlaceFromTheAdminEngineFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test helper is a shell script")
	}
	onMac(t, "27.0", t.TempDir())
	out := filepath.Join(t.TempDir(), "ran")
	helper := adminHelper(t, `printf 'ran %s' "$0" > `+out+`; exit 0`)
	confirm.HelperCDHash = strings.Repeat("ab", 20)
	if !outOfBandConfirmCapable() {
		t.Fatal("the installed helper is not advertised")
	}
	var checked string
	verifyHelper = func(_ context.Context, path string) error { checked = path; return nil }
	if err := systemConfirm(io.Discard, "x"); err != nil {
		t.Fatalf("systemConfirm = %v", err)
	}
	if got, _ := os.ReadFile(out); string(got) != "ran "+helper || checked != helper {
		t.Fatalf("ran %q, checked %q, installed %q", got, checked, helper)
	}
	verifyHelper = func(context.Context, string) error { return errors.New("pinned identity mismatch") }
	_ = os.Remove(out)
	if err := systemConfirm(io.Discard, "x"); err == nil || !strings.Contains(err.Error(), "pinned identity mismatch") || fileExists(out) {
		t.Fatalf("a helper that failed the check: %v, ran %v", err, fileExists(out))
	}
	writeHelper(t, helper, "exit 1")
	verifyHelper = func(context.Context, string) error { return nil }
	if err := systemConfirm(io.Discard, "x"); !errors.Is(err, errNotConfirmed) {
		t.Fatalf("a declined prompt = %v", err)
	}
}

// On a Mac with an administrator install whose helper does not run, or whose
// version cannot be read, a change that lowers protection is refused rather
// than let through.
func TestSystemConfirmFailsClosedOnAMacWithoutThePrompt(t *testing.T) {
	for _, version := range []string{"", "26.3", "not-a-version"} {
		onMac(t, version, t.TempDir())
		isolateManaged(t)
		engineFolderWithoutHelper(t)
		err := systemConfirm(io.Discard, "x")
		if err == nil || errors.Is(err, errNoOutOfBandConfirm) || errors.Is(err, errNotConfirmed) {
			t.Fatalf("macOS %q: systemConfirm = %v, want a refusal", version, err)
		}
		orig := confirmOutOfBand
		confirmOutOfBand = systemConfirm
		e := confirmLasting(io.Discard, "openbox safety preset relaxed", "x")
		confirmOutOfBand = orig
		if e == nil || e.code != "confirm_unavailable" {
			t.Fatalf("macOS %q: confirmLasting = %v, want confirm_unavailable", version, e)
		}
	}
}

// A helper that is missing, or is a stand-in, is refused. The developer
// override for locally built helpers is set throughout and changes nothing:
// it is an environment variable the agent can set too.
func TestSystemConfirmIgnoresTheUnsignedOverride(t *testing.T) {
	t.Setenv("OPENBOX_LMS_ALLOW_UNSIGNED", "1")
	onMac(t, "27.0", t.TempDir())
	isolateManaged(t)
	engineFolderWithoutHelper(t)
	if err := systemConfirm(io.Discard, "x"); err == nil || !strings.Contains(err.Error(), "administrator-owned engine folder") {
		t.Fatalf("no helper = %v", err)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	adminHelper(t, "touch "+ran+"; exit 0")
	confirm.TeamID, confirm.HelperCDHash = "", ""
	err := systemConfirm(io.Discard, "x")
	if err == nil || !strings.Contains(err.Error(), "does not carry the identity") {
		t.Fatalf("no identity linked, override set = %v, want a refusal", err)
	}
	confirm.HelperCDHash = strings.Repeat("0", 40)
	verifyHelper = func(context.Context, string) error { return errors.New("cdhash mismatch") }
	if err := systemConfirm(io.Discard, "x"); err == nil || !strings.Contains(err.Error(), "not the one this openbox was built with") {
		t.Fatalf("a stand-in under the override = %v, want a refusal", err)
	}
	if fileExists(ran) {
		t.Fatal("a helper that failed the check was run")
	}
}

// A stand-in: an Apple-signed binary put where the helper goes. codesign
// accepts its signature, but not as the pinned helper, so it never runs.
func TestSystemConfirmRefusesAStandInBesideACopiedCLI(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("codesign runs on macOS only")
	}
	if _, err := exec.LookPath("codesign"); err != nil {
		t.Skip("codesign is not installed")
	}
	t.Setenv("OPENBOX_LMS_ALLOW_UNSIGNED", "1")
	onMac(t, "27.0", t.TempDir())
	confirm.TeamID, confirm.HelperCDHash = "", strings.Repeat("ab", 20)
	raw, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Skip("no /usr/bin/true to copy")
	}
	if err := os.WriteFile(adminHelper(t, ""), raw, 0o755); err != nil {
		t.Fatal(err)
	}
	err = systemConfirm(io.Discard, "x")
	if err == nil || !strings.Contains(err.Error(), "not the one this openbox was built with") {
		t.Fatalf("an Apple-signed stand-in = %v, want a refusal", err)
	}
}
