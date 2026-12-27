package main

import (
	"context"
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

func TestProtectionManagedRelayResumeWithoutRetiredRoot(t *testing.T) {
	userHome := t.TempDir()
	home := filepath.Join(userHome, ".openbox")
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	a, _, _ := testApp(map[string]string{"HOME": userHome})
	a.managedRelay = true
	saved := &activation.SystemEntry{ManagedRelay: true, PACActivated: true, PACURL: systemPACURL(transport.DefaultAddr), Providers: []string{"claude-code"}, Scopes: []activation.ProxyScope{{Service: "Wi-Fi"}}, CATrust: &activation.CATrustState{SHA1: strings.Repeat("CD", 20), CAPath: managedRootPEM()}}
	if !protectionRelayKnown(nil, saved) {
		t.Fatal("managed relay required a user service")
	}
	oldRun, oldActivate, oldLive := systemPACRunner, activateSystemPACFn, liveSystemPACFn
	t.Cleanup(func() { systemPACRunner, activateSystemPACFn, liveSystemPACFn = oldRun, oldActivate, oldLive })
	activateSystemPACFn, liveSystemPACFn = activation.ActivateSystemPAC, activation.LiveSystemPAC
	url := "https://vpn.example.invalid/proxy.pac"
	systemPACRunner = func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name + " " + strings.Join(args, " ") {
		case "networksetup -listallnetworkservices":
			return []byte("An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n"), nil
		case "networksetup -getautoproxyurl Wi-Fi":
			return []byte("URL: " + url + "\nEnabled: No\n"), nil
		default:
			t.Fatalf("unexpected system write or read: %s %v", name, args)
			return nil, nil
		}
	}
	if plan, err := a.resumeProtectionRelay(home, userHome, saved); err == nil || plan.Path != "" {
		t.Fatal("changed VPN accepted")
	}
	url = "(null)"
	plan, err := a.resumeProtectionRelay(home, userHome, saved)
	if err != nil || plan.Path == "" {
		t.Fatalf("plan %q %v", plan, err)
	}
	entry, err := activation.LoadSystemEntry(userHome)
	if err != nil || entry == nil || !entry.ManagedRelay || !entry.Pending || entry.CATrust != nil || !slices.Equal(entry.Scopes, saved.Scopes) {
		t.Fatalf("pending %+v %v", entry, err)
	}
	renewed, err := a.resumeProtectionRelay(home, userHome, saved)
	if err != nil || renewed != plan {
		t.Fatalf("retry %q %v", renewed, err)
	}
	saved.Providers = []string{"codex"}
	if _, err := a.resumeProtectionRelay(home, userHome, saved); err == nil {
		t.Fatal("changed provider accepted")
	}
}

func TestProtectionManagedRelayNeverRestartsLegacyAgent(t *testing.T) {
	home := newLaneHarness(t).home
	a, _, _ := testApp(map[string]string{"HOME": home})
	a.managedRelay = true
	agent := identityOf(laneservice.Transport("", "", false), home)
	lanes := a.desktopRestartLanes()
	if len(lanes) != len(desktopLaneIdentities(home))-1 || slices.ContainsFunc(lanes, func(l laneIdentity) bool { return l.serviceLabel == agent.serviceLabel }) {
		t.Fatalf("managed lanes %+v", lanes)
	}
	original := run
	t.Cleanup(func() { run = original })
	run = func(name string, args ...string) error {
		if name != "launchctl" || len(args) != 2 || args[0] != "print" || !strings.HasSuffix(args[1], "/"+agent.launchdLabel) {
			t.Fatalf("unexpected %s %v", name, args)
		}
		return errors.New("Could not find service")
	}
	path := agent.unitPath + ".paused"
	doctorWrite(t, path, "retained legacy agent")
	digest, err := protectionUnitDigest(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &protectionRecord{Services: []protectionService{{Name: agent.serviceLabel, Loaded: true, Digest: digest}}}
	if err := s.resumeServices(a, home, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(agent.unitPath); !os.IsNotExist(err) {
		t.Fatal("legacy unit restored")
	}
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.resumeServices(a, home, true); err == nil {
		t.Fatal("modified definition accepted")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "changed" {
		t.Fatalf("modified definition lost %q %v", raw, err)
	}
	if err := os.WriteFile(path, []byte("retained legacy agent"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.resumeServices(a, home, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("legacy unit still blocks future pause")
	}
}

func TestProtectionManagedRelayPausePreservesOtherServices(t *testing.T) {
	userHome := t.TempDir()
	home := filepath.Join(userHome, ".openbox")
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	a, _, _ := testApp(map[string]string{"HOME": userHome})
	a.managedRelay = true
	gateway := protectionService{Name: laneservice.Gateway("", "", "", false).Label, Loaded: true}
	s := &protectionRecord{Phase: "pausing", AdminPlan: "completed", Relay: &activation.SystemEntry{ManagedRelay: true, PACURL: systemPACURL(transport.DefaultAddr)}, Services: []protectionService{{Name: laneservice.Transport("", "", false).Label}, gateway}}
	if pending, err := a.pauseProtectionRelay(home, userHome, s); err != nil || pending || !s.RelayDetached || s.AdminPlan != "" || len(s.Services) != 1 || s.Services[0] != gateway {
		t.Fatalf("pause %+v pending %v err %v", s, pending, err)
	}
}
