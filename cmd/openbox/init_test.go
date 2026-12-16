package main

import (
	"strings"
	"testing"
)

func TestInitDefaultsToTheDeveloperRole(t *testing.T) {
	isolateHome(t)
	seedCredentials(t)
	a, out, errb := testApp(nil)
	if code := a.runDevInit([]string{"--provider", "claude-code"}); code != exitOK {
		t.Fatalf("openbox init --provider claude-code = %d, want 0; stderr=%q", code, errb.String())
	}
	// The default installs a governed developer runtime, not a queue client.
	if s := out.String(); !strings.Contains(s, "EVERY SESSION") {
		t.Errorf("the default role did not install a developer runtime:\n%s", s)
	}
}

// TestDevVerbIsGone. `openbox dev` was a second namespace with its own
// tombstones for two subcommands that had already been removed from it; the
// verb itself now goes the same way, and what its verify subcommand proved is reported
// by `doctor` instead.
func TestDevVerbIsGone(t *testing.T) {
	for _, args := range [][]string{
		{"dev"},
		{"dev", "verify"},
		{"dev", "init", "--provider", "claude-code"},
		{"dev", "sync"},
	} {
		a, _, errb := testApp(nil)
		if code := a.run(args); code == exitOK {
			t.Errorf("%v still succeeds", args)
		}
		if !strings.Contains(errb.String(), "unknown command") {
			t.Errorf("%v was not refused as an unknown command: %s", args, errb.String())
		}
	}
}

// TestCloudInitInstallsTheScanner the resident safety scanner is installed by
// a cloud init too, not only a standalone one.
func TestCloudInitInstallsTheScanner(t *testing.T) {
	isolateHome(t)
	seedCredentials(t)
	a, out, errb := testApp(nil)
	if code := a.runDevInit([]string{"--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init = %d; stderr=%q", code, errb.String())
	}
	if !strings.Contains(out.String(), "scanner") || !strings.Contains(out.String(), "installed and started") {
		t.Fatalf("the cloud init summary does not report the scanner:\n%s", out)
	}
	if unit := scannerUnitOnDisk(t); !fileExists(unit) {
		t.Fatalf("scanner unit %s was not written", unit)
	}
}
