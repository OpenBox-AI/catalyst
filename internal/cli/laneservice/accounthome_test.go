package laneservice

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain treats every test home as the account's own, so the suite's
// rendered units carry the plain labels it asserts. The tests below that are
// about a second home on the same account set IsAccountHome themselves.
func TestMain(m *testing.M) {
	IsAccountHome = func(string) bool { return true }
	os.Exit(m.Run())
}

func withAccountHome(t *testing.T, account string) {
	t.Helper()
	orig := IsAccountHome
	t.Cleanup(func() { IsAccountHome = orig })
	IsAccountHome = func(home string) bool { return sameDir(home, account) }
}

func TestTheAccountHomeKeepsThePlainLabel(t *testing.T) {
	account := t.TempDir()
	withAccountHome(t, account)
	spec := Scanner("/s.sock", "/safety", false)
	if got := spec.LaunchdLabel(account); got != ScannerLabel {
		t.Fatalf("label for the account home = %q, want %q", got, ScannerLabel)
	}
	if got, want := spec.LaunchdPath(account), filepath.Join(account, "Library", "LaunchAgents", ScannerLabel+".plist"); got != want {
		t.Fatalf("plist path = %q, want %q", got, want)
	}
}

// A second home on the same login account must never share a label with the
// account's own jobs: launchd labels are per account, so a shared label would
// let a test home replace or boot out the developer's running scanner.
func TestAnotherHomeOnTheAccountGetsItsOwnLabel(t *testing.T) {
	account, scratch, other := t.TempDir(), t.TempDir(), t.TempDir()
	withAccountHome(t, account)
	for _, spec := range []Spec{Scanner("", "", false), LegacyLMS(), Gateway("127.0.0.1:1", "https://x", "", false)} {
		got := spec.LaunchdLabel(scratch)
		if got == spec.Label || !strings.HasPrefix(got, spec.Label+".") {
			t.Fatalf("label for a scratch home = %q, want %s.<hash>", got, spec.Label)
		}
		if again := spec.LaunchdLabel(scratch); again != got {
			t.Errorf("label is not stable for one home: %q then %q", got, again)
		}
		if spec.LaunchdLabel(other) == got {
			t.Errorf("two scratch homes share label %q", got)
		}
		if path := spec.LaunchdPath(scratch); path != filepath.Join(scratch, "Library", "LaunchAgents", got+".plist") {
			t.Errorf("plist path %q is not under the scratch home with its own label", path)
		}
		if body := spec.LaunchdPlist(scratch, "/bin/openbox"); !strings.Contains(body, "<string>"+got+"</string>") {
			t.Errorf("the plist does not carry the label launchctl is given:\n%s", body)
		}
	}
}

// On macOS the unit goes to the home the install resolved and comes out of
// it again, whatever the account's home is.
func TestDarwinInstallWritesUnderTheGivenHome(t *testing.T) {
	account, scratch := t.TempDir(), t.TempDir()
	withAccountHome(t, account)
	spec := Scanner("/s.sock", "/safety", false)
	if err := spec.Reinstall("darwin", scratch, "/bin/openbox"); err != nil {
		t.Fatal(err)
	}
	path := spec.LaunchdPath(scratch)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("unit not written under the given home: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(account, "Library", "LaunchAgents")); len(entries) != 0 {
		t.Fatalf("the install wrote into the account home: %v", entries)
	}
	if err := spec.Uninstall("darwin", scratch); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unit still present after uninstall: %v", err)
	}
	if err := spec.Uninstall("darwin", scratch); err != nil {
		t.Fatalf("removing an absent unit: %v", err)
	}
}
