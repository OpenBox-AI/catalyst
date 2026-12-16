//go:build windows

package main

import (
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// platformLocalPinPath is unused on Windows: the service publishes its key.
func platformLocalPinPath() string { return "" }

func TestApprovalServiceStateMatchesOnlyTheWantedInstall(t *testing.T) {
	const engine = `C:\Program Files\OpenBox\openbox.exe`
	good := approvalServiceState{
		exists: true,
		cfg: mgr.Config{
			BinaryPathName:   approvalServiceCommand(engine),
			ServiceStartName: "LocalSystem",
			StartType:        mgr.StartAutomatic,
		},
		status: svc.Status{State: svc.Running},
	}
	if !good.runningFor(engine) {
		t.Fatal("the wanted install, running, does not match")
	}
	cases := map[string]func(*approvalServiceState){
		"absent":        func(s *approvalServiceState) { s.exists = false },
		"other binary":  func(s *approvalServiceState) { s.cfg.BinaryPathName = `"C:\Users\dev\openbox.exe" approval-service` },
		"user account":  func(s *approvalServiceState) { s.cfg.ServiceStartName = `.\dev` },
		"manual start":  func(s *approvalServiceState) { s.cfg.StartType = mgr.StartManual },
		"stopped":       func(s *approvalServiceState) { s.status.State = svc.Stopped },
		"unquoted path": func(s *approvalServiceState) { s.cfg.BinaryPathName = engine + " approval-service" },
	}
	for name, edit := range cases {
		s := good
		edit(&s)
		if s.runningFor(engine) {
			t.Errorf("%s: matches, want no match", name)
		}
	}
}

func TestDesktopUninstallRepairAcceptsOnlyTheOpenBoxService(t *testing.T) {
	const engine = `C:\Program Files\OpenBox\openbox.exe`
	stopped := approvalServiceState{exists: true, status: svc.Status{State: svc.Stopped}, cfg: mgr.Config{
		BinaryPathName: approvalServiceCommand(engine), ServiceStartName: approvalServiceAccount,
		ServiceType: windows.SERVICE_WIN32_OWN_PROCESS, StartType: mgr.StartDisabled,
	}}
	if err := (approvalServiceState{}).checkUninstallRepair(engine); err != nil {
		t.Fatalf("before onboarding: %v", err)
	}
	if err := stopped.checkUninstallRepair(engine); err != nil {
		t.Fatalf("disabled OpenBox service: %v", err)
	}
	for name, change := range map[string]func(*mgr.Config){
		"executable": func(c *mgr.Config) { c.BinaryPathName = "another.exe" },
		"account":    func(c *mgr.Config) { c.ServiceStartName = "LocalService" },
		"arguments":  func(c *mgr.Config) { c.BinaryPathName += " extra" },
		"type":       func(c *mgr.Config) { c.ServiceType = windows.SERVICE_WIN32_SHARE_PROCESS },
	} {
		other := stopped
		change(&other.cfg)
		if err := other.checkUninstallRepair(engine); err == nil {
			t.Errorf("would repair service with a different %s", name)
		}
	}
}

// A test that keeps the approval key in its own store must not plan anything
// for the real Windows service, on install or removal, and must keep the seal
// generations out of it; a release build, whose store is the service, always
// uses the service.
func TestWindowsApprovalKeyHeldLocallyStaysOffTheService(t *testing.T) {
	prev := keyStoreFn
	t.Cleanup(func() { keyStoreFn = prev })
	keyStoreFn = platformKeyStore
	if approvalKeyStoreForTest == "" && keyHeldLocally() {
		t.Fatal("a release build keeps the key in the service, not locally")
	}

	isolateHomeUnbound(t)
	withKeyStore(t)
	if !keyHeldLocally() {
		t.Fatal("a test's own key store must count as holding the key locally")
	}
	if ops, err := platformApprovalInstallOps(""); err != nil || len(ops) != 0 {
		t.Fatalf("install ops = %v, %v; want none and the key set up locally", ops, err)
	}
	if ops, err := platformApprovalRemoval(); err != nil || len(ops) != 0 {
		t.Fatalf("removal ops = %v, %v; want none", ops, err)
	}
	if platformSealGenerations() != nil {
		t.Fatal("seal generations must stay in the test home when the key is held locally")
	}
}
