package main

import (
	"context"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

func relayCleanupFixture(t *testing.T) (string, []string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, filepath.Join(home, ".openbox"))
	paths, err := relayLegacyPaths(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	spec := laneservice.Transport(transport.DefaultAddr, "", false)
	if err = os.WriteFile(paths[0], []byte(spec.LaunchdPlist(home, "/usr/local/bin/openbox")), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = transport.LoadOrCreateCA(filepath.Join(home, ".openbox")); err != nil {
		t.Fatal(err)
	}
	return home, paths
}

func TestRelayCleanupVerifiedFilesOnly(t *testing.T) {
	home, paths := relayCleanupFixture(t)
	unrelated := filepath.Join(filepath.Dir(paths[0]), "unrelated.plist")
	if err := os.WriteFile(unrelated, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := removeLegacyRelayFiles(home); err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("remaining", path, err)
			}
		}
	}
	if !fileExists(unrelated) {
		t.Fatal("removed unrelated agent")
	}
}

func TestRelayCleanupPreservesUncertainFiles(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "unexpected agent"} {
		t.Run(kind, func(t *testing.T) {
			home, paths := relayCleanupFixture(t)
			var err error
			switch kind {
			case "symlink":
				if err = os.Remove(paths[2]); err == nil {
					err = os.Symlink(paths[1], paths[2])
				}
			case "hardlink":
				err = os.Link(paths[1], filepath.Join(home, "linked"))
			case "unexpected agent":
				err = os.WriteFile(paths[0], []byte(laneservice.Telemetry("", "", false).LaunchdPlist(home, "/usr/local/bin/openbox")), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = removeLegacyRelayFiles(home); err == nil {
				t.Fatal("accepted unverified file")
			}
			for _, path := range paths {
				if _, err = os.Lstat(path); err != nil {
					t.Fatal("incomplete preflight", err)
				}
			}
		})
	}
}

func TestRelayCleanupOrphanRequiresApproval(t *testing.T) {
	home, paths := relayCleanupFixture(t)
	for _, path := range []string{paths[0], paths[2]} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	a, _, _ := testApp(map[string]string{"HOME": home})
	a.managedRelay = true
	a.enterMachineMode()
	if !a.deactivateSystemPAC(home) || !a.adminPending {
		t.Fatal("orphaned key did not request approval")
	}
	a.purgeLaneData(home, true, true)
	if !fileExists(paths[1]) {
		t.Fatal("removed before trust verification")
	}
	entry, err := activation.LoadSystemEntry(home)
	if err != nil || entry == nil || !entry.ManagedRelay || entry.AdminPlan == "" {
		t.Fatalf("recovery state: %+v %v", entry, err)
	}
}

func TestRelayStatusReportsEachOrphan(t *testing.T) {
	home, paths := relayCleanupFixture(t)
	oldPAC, oldVPN := systemPACSupportedFn, relayVPNState
	t.Cleanup(func() { systemPACSupportedFn, relayVPNState = oldPAC, oldVPN })
	systemPACSupportedFn = func() bool { return true }
	relayVPNState = func() *bool { return nil }
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("incomplete"), 0600); err != nil {
			t.Fatal(err)
		}
		if got := currentRelayStatus(home); got.Problem == "" || got.Active {
			t.Fatalf("missing cleanup warning for %s", filepath.Base(path))
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if got := currentRelayStatus(home); got.Problem != "" || got.Active {
			t.Fatalf("unexpected clean state %+v", got)
		}
	}
}

// fakeProxy answers the two read-only networksetup calls from urls, a service
// name to its enabled auto-proxy URL ("" for none).
func fakeProxy(t *testing.T, urls map[string]string) {
	t.Helper()
	old := systemPACRunner
	t.Cleanup(func() { systemPACRunner = old })
	systemPACRunner = func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch {
		case name == "networksetup" && args[0] == "-listallnetworkservices":
			out := "An asterisk (*) denotes that a network service is disabled.\n"
			for svc := range urls {
				out += svc + "\n"
			}
			return []byte(out), nil
		case name == "networksetup" && args[0] == "-getautoproxyurl":
			if url := urls[args[1]]; url != "" {
				return []byte("URL: " + url + "\nEnabled: Yes\n"), nil
			}
			return []byte("URL: (null)\nEnabled: No\n"), nil
		}
		return nil, errors.New("unexpected command " + name + " " + strings.Join(args, " "))
	}
}

func isolateRelayArtifacts(t *testing.T, err error) {
	t.Helper()
	old := orphanRelayArtifacts
	t.Cleanup(func() { orphanRelayArtifacts = old })
	orphanRelayArtifacts = func(context.Context, string) (bool, error) { return false, err }
}

func TestOrphanRelayTrustFailurePrecedesRouting(t *testing.T) {
	want := errors.New("cannot verify user certificate trust")
	isolateRelayArtifacts(t, want)
	fakeProxy(t, map[string]string{"Wi-Fi": systemPACURL(transport.DefaultAddr)})
	if entry, err := orphanRelayEntry(t.TempDir()); entry != nil || !errors.Is(err, want) {
		t.Fatalf("trust failure must stop cleanup: entry=%+v err=%v", entry, err)
	}
}

func TestRelayCleanupRoutingWithoutRecordRequestsApproval(t *testing.T) {
	isolateManaged(t)
	isolateRelayArtifacts(t, nil)
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, filepath.Join(home, ".openbox"))
	fakeProxy(t, map[string]string{"Wi-Fi": systemPACURL(transport.DefaultAddr)})
	for range 2 { // a cancelled prompt must leave the same way out
		a, _, _ := testApp(map[string]string{"HOME": home})
		a.managedRelay = true
		a.enterMachineMode()
		if !a.deactivateSystemPAC(home) || !a.adminPending || a.relayCleanupErr != nil {
			t.Fatalf("leftover routing did not request approval: %v", a.relayCleanupErr)
		}
		entry, err := activation.LoadSystemEntry(home)
		if err != nil || entry == nil || entry.AdminPlan == "" {
			t.Fatalf("no recorded plan: %+v %v", entry, err)
		}
	}
}

func TestRelayCleanupRecoversOnlyRelayScopes(t *testing.T) {
	isolateManaged(t)
	url := systemPACURL(transport.DefaultAddr)
	fakeProxy(t, map[string]string{"Wi-Fi": url, "Ethernet": "https://example.invalid/work.pac", "USB": ""})
	entry := &activation.SystemEntry{ManagedRelay: true, PACURL: url}
	if err := recoverOrphanRelayScopes(t.Context(), 501, entry); err != nil {
		t.Fatal(err)
	}
	if want := []activation.ProxyScope{{Service: "Wi-Fi"}}; !slices.Equal(entry.Scopes, want) {
		t.Fatalf("scopes %+v, want %+v", entry.Scopes, want)
	}
	if err := checkRelayRecoveryScopes(501, entry); err != nil {
		t.Fatal(err)
	}
}

func TestRelayCleanupFailureNamesItsReason(t *testing.T) {
	isolateManaged(t)
	isolateRelayArtifacts(t, nil)
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, filepath.Join(home, ".openbox"))
	old := systemPACRunner
	t.Cleanup(func() { systemPACRunner = old })
	systemPACRunner = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("network settings are locked")
	}
	a, _, _ := testApp(map[string]string{"HOME": home})
	a.managedRelay = true
	a.enterMachineMode()
	res := a.runRemovals(home, removalRequest{transport: true, uninstall: true})
	if len(res.failed) == 0 || !strings.Contains(res.failed[0], "network settings are locked") {
		t.Fatalf("the reason was dropped: %q", res.failed)
	}
}

// unresolvedRelayTrust is the error a real inventory with these orphans gives.
func unresolvedRelayTrust(t *testing.T, orphans ...*x509.Certificate) error {
	t.Helper()
	state, err := readRetirementState((&trustInventory{trusted: orphans}).run, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = state.candidates(nil, nil, nil); err == nil {
		t.Fatal("orphaned trust passed the safety check")
	}
	return err
}

func TestUninstallReportsWhatItVerifiedAboutRelay(t *testing.T) {
	orphans := []*x509.Certificate{retirementFixture(t, nil, 1, activation.CACommonName), retirementFixture(t, nil, 2, activation.CACommonName)}
	trust := unresolvedRelayTrust(t, orphans...)
	const idle, live, unknown = "proxy does not point at Relay", "proxy is STILL ROUTED to Relay", "Proxy routing is UNKNOWN"
	for _, tc := range []struct {
		name  string
		err   error
		proxy map[string]string // nil: the settings cannot be read
		want  string
	}{
		{"stopped services", trust, map[string]string{"Wi-Fi": ""}, idle},
		{"live route", trust, map[string]string{"Wi-Fi": systemPACURL(transport.DefaultAddr)}, live},
		{"unreadable route", trust, nil, unknown},
		{"other failure", errors.New("cannot verify user certificate trust"), map[string]string{"Wi-Fi": ""}, idle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newInstalledMachine(t)
			policy := isolateManaged(t)
			writeManagedForTest(t, policy, nil)
			isolateRelayArtifacts(t, tc.err)
			if tc.proxy != nil {
				fakeProxy(t, tc.proxy)
			}
			openboxHome := filepath.Join(m.home, ".openbox")
			store := devconfig.StoreDir(openboxHome)
			realStore(t, openboxHome)
			plan := filepath.Join(activation.AdminDir(m.home), "earlier.json")
			writeFile(t, plan, "{}")

			a, out := m.app(t)
			a.managedRelay = true
			if code := uninstallAtTerminal(a, "--keep-data"); code == exitOK {
				t.Fatalf("unfinished cleanup reported success:\n%s", out)
			}
			s := out.String()
			for _, text := range []string{idle, live, unknown} {
				if strings.Contains(s, text) != (text == tc.want) {
					t.Errorf("%q reported = %v:\n%s", text, text != tc.want, s)
				}
			}
			for _, claim := range []string{"env key changed", "environment key changed", "STILL RUNNING", "a lane is still routed"} {
				if strings.Contains(s, claim) {
					t.Errorf("claims %q without checking it", claim)
				}
			}
			for _, c := range orphans {
				if strings.Contains(s, relayTrustID(c)) != (tc.err == trust) {
					t.Errorf("trust entry %s listed = %v", relayTrustID(c), tc.err != trust)
				}
			}
			if strings.Contains(s, "administrator must review") != (tc.err == trust) {
				t.Errorf("unresolved trust reported wrongly:\n%s", s)
			}
			if !strings.Contains(s, "removal is not finished") {
				t.Errorf("a partial removal reads as complete:\n%s", s)
			}
			for _, path := range []string{store, plan} {
				if !exists(path) {
					t.Errorf("deleted %s before cleanup was verified", path)
				}
			}
			if info, err := os.Stat(policy); err != nil || info.Size() != 0 {
				t.Errorf("changed the organization policy file: %v", err)
			}

			// Resolved by the administrator: the same command now finishes.
			isolateRelayArtifacts(t, nil)
			fakeProxy(t, map[string]string{"Wi-Fi": ""})
			b, second := m.app(t)
			b.managedRelay = true
			if code := uninstallAtTerminal(b, "--keep-data"); code != exitOK {
				t.Fatalf("retry did not converge:\n%s", second)
			}
			if !exists(store) || !exists(policy) {
				t.Error("the retry removed kept data or organization policy")
			}
		})
	}
}
