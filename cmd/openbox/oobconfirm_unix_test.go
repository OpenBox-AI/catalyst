//go:build !windows

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
)

// A helper the developer's account could replace is never run: one beside
// a copy of the CLI or in an app bundle's Resources, one in a folder others
// can write, one others can write, one not owned by root.
func TestSystemConfirmRefusesAHelperTheUserCouldSwap(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	contents := filepath.Join(t.TempDir(), "OpenBox.app", "Contents")
	bin := filepath.Join(contents, "MacOS")
	for _, dir := range []string{bin, filepath.Join(contents, "Resources")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeHelper(t, filepath.Join(dir, confirm.Binary), "touch "+ran+"; exit 0")
	}
	onMac(t, "27.0", bin)
	isolateManaged(t)
	confirm.HelperCDHash = strings.Repeat("ab", 20)
	verifyHelper = func(context.Context, string) error { return nil }
	// With no administrator-owned engine folder the command keeps its own
	// gate, and still never runs a helper from anywhere else.
	if err := systemConfirm(io.Discard, "x"); !errors.Is(err, errNoOutOfBandConfirm) {
		t.Fatalf("a helper beside the CLI or in its bundle, no engine folder = %v", err)
	}

	helper := adminHelper(t, "touch "+ran+"; exit 0")
	dir := filepath.Dir(helper)
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := systemConfirm(io.Discard, "x"); err == nil || !strings.Contains(err.Error(), "writable by users other than root") {
		t.Fatalf("a helper in a folder others can write = %v", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(helper, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := systemConfirm(io.Discard, "x"); err == nil || !strings.Contains(err.Error(), "writable by users other than root") {
		t.Fatalf("a helper others can write = %v", err)
	}
	if err := os.Chmod(helper, 0o755); err != nil {
		t.Fatal(err)
	}
	restore := devconfig.SetAdminOwnerForTest(func(owner string) bool { return owner == "0" })
	err := systemConfirm(io.Discard, "x")
	restore()
	if os.Geteuid() != 0 && (err == nil || !strings.Contains(err.Error(), "not root")) {
		t.Fatalf("a helper the developer owns = %v", err)
	}
	if fileExists(ran) {
		t.Fatal("a helper the user could swap was run")
	}
	if !outOfBandConfirmCapable() {
		t.Fatal("the admin-owned helper, put right, is not advertised")
	}
}

// A Mac with no administrator-owned engine folder (an install from before
// that folder existed, or a first install) has nothing an administrator
// installed to weaken: setting up again or uninstalling keeps the command's
// own gate instead of refusing until an install it cannot make. A folder
// that is there without its helper still refuses.
func TestConfirmLastingWithoutAnAdminInstallKeepsTheCommandsGate(t *testing.T) {
	onMac(t, "27.0", t.TempDir())
	isolateManaged(t)
	verifyHelper = func(context.Context, string) error { return nil }
	prev := confirmOutOfBand
	t.Cleanup(func() { confirmOutOfBand = prev })
	confirmOutOfBand = systemConfirm

	if e := confirmLasting(io.Discard, "reinstall", "set up claude-code again in standalone mode"); e != nil {
		t.Fatalf("no engine folder: confirmLasting = %v, want the command's own gate", e)
	}
	if outOfBandConfirmCapable() {
		t.Fatal("no engine folder must not advertise the system prompt")
	}

	dir := filepath.Dir(devconfig.AdminEnginePathFor("darwin"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	e := confirmLasting(io.Discard, "remove", "remove OpenBox")
	if e == nil || e.code != "confirm_unavailable" {
		t.Fatalf("an engine folder without its helper = %v, want a refusal", e)
	}
}
