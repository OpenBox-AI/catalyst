package main

import (
	"context"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// TestRelayConsentDefaultsToNotAskedAndIsRemembered: nothing is set up for
// the relay until the developer says so, and the answer persists.
func TestRelayConsentDefaultsToNotAskedAndIsRemembered(t *testing.T) {
	h := newLaneHarness(t)
	if got := readRelayConsent(h.home); got != relayNotAsked {
		t.Fatalf("a fresh machine reads %q, want %q", got, relayNotAsked)
	}
	for _, want := range []string{relayGranted, relayDeclined} {
		if err := writeRelayConsent(want); err != nil {
			t.Fatal(err)
		}
		if got := readRelayConsent(h.home); got != want {
			t.Errorf("after writing %q, read %q", want, got)
		}
	}
}

// TestAMachineWithTheRelayFromBeforeTheQuestionCountsAsGranted: an install
// that already points the system proxy at the relay keeps it.
func TestAMachineWithTheRelayFromBeforeTheQuestionCountsAsGranted(t *testing.T) {
	h := newLaneHarness(t)
	caPath := h.seedCA(t)
	seedSystemPACRecord(t, h.home, systemPACURL(transport.DefaultAddr), caPath)
	if got := readRelayConsent(h.home); got != relayGranted {
		t.Errorf("an existing relay install reads %q, want %q", got, relayGranted)
	}
	if err := writeRelayConsent(relayDeclined); err != nil {
		t.Fatal(err)
	}
	if got := readRelayConsent(h.home); got != relayDeclined {
		t.Errorf("the developer's later answer reads %q, want it to win", got)
	}
}

// TestWithoutConsentNoProviderHasARelayArm: init installs hooks and
// telemetry only until the developer agrees.
func TestWithoutConsentNoProviderHasARelayArm(t *testing.T) {
	newLaneHarness(t)
	withSystemPACSupport(t, true)
	orig := relayConsentedFn
	t.Cleanup(func() { relayConsentedFn = orig })
	for _, answer := range []string{relayNotAsked, relayDeclined} {
		relayConsentedFn = func() bool { return answer == relayGranted }
		for _, p := range relayProviders {
			if hasTransportArm(p) {
				t.Errorf("consent %s: %s has a relay arm", answer, p)
			}
		}
	}
}

func TestRelayEnableIsRefusedWithoutASystemProxy(t *testing.T) {
	h := newLaneHarness(t)
	withSystemPACSupport(t, false)
	a, _, errb := testApp(map[string]string{"HOME": h.home})
	if code := a.runRelay([]string{"enable"}); code == exitOK {
		t.Fatal("relay enable succeeded on an OS with no system proxy")
	}
	if !strings.Contains(errb.String(), "macOS only") {
		t.Errorf("the refusal does not say why:\n%s", errb.String())
	}
	if got := readRelayConsent(h.home); got != relayNotAsked {
		t.Errorf("a refused enable recorded consent %q", got)
	}
}

// TestRelayEnableRecordsConsentAndSetsTheRelayUp: the same lane install as
// init, for the installed tools, ending with the system proxy step.
func TestRelayEnableRecordsConsentAndSetsTheRelayUp(t *testing.T) {
	skipUnlessSupervised(t)
	h := newLaneHarness(t)
	h.seedCA(t)
	withSystemPACSupport(t, true)
	origInstalled := providerInstalledFn
	t.Cleanup(func() { providerInstalledFn = origInstalled })
	providerInstalledFn = func(_ string, p provider.Name) bool { return p == provider.ClaudeCode }
	pacCalls := 0
	activateSystemPACFn = func(_ context.Context, _ activation.Runner, plan activation.Plan) (activation.Outcome, error) {
		pacCalls++
		if strings.Join(plan.Providers, ",") != "claude-code" {
			t.Errorf("the system proxy serves %v, want [claude-code]", plan.Providers)
		}
		return activation.Outcome{Class: activation.Activated}, nil
	}
	a, out, errb := testApp(map[string]string{"HOME": h.home})
	if code := a.runRelay([]string{"enable"}); code != exitOK {
		t.Fatalf("relay enable exited %d:\n%s\n%s", code, out.String(), errb.String())
	}
	if got := readRelayConsent(h.home); got != relayGranted {
		t.Errorf("consent = %q, want granted", got)
	}
	if pacCalls != 1 {
		t.Errorf("the system proxy step ran %d time(s), want 1", pacCalls)
	}
	if !transportInstalled(h.home) {
		t.Error("the relay's unit was not installed")
	}
}

// TestRelayDisableRestoresTheSystemProxyBeforeStoppingTheRelay: while the
// restore waits for an administrator the relay keeps running; once it is
// done, a second disable removes the relay.
func TestRelayDisableRestoresTheSystemProxyBeforeStoppingTheRelay(t *testing.T) {
	skipUnlessSupervised(t)
	h := newLaneHarness(t)
	caPath := h.seedCA(t)
	withSystemPACSupport(t, true)
	a, _, _ := testApp(map[string]string{"HOME": h.home})
	if _, err := a.setupTransport(h.home, transport.DefaultAddr, false); err != nil {
		t.Fatalf("setupTransport: %v", err)
	}
	seedSystemPACRecord(t, h.home, systemPACURL(transport.DefaultAddr), caPath)

	deactivateSystemPACFn = func(context.Context, activation.Runner, activation.SystemEntry) (activation.Report, error) {
		return activation.Report{Class: activation.Declined, Reason: "the administrator prompt was declined"}, nil
	}
	a, out, _ := testApp(map[string]string{"HOME": h.home})
	if code := a.runRelay([]string{"disable"}); code != exitOK {
		t.Fatalf("relay disable exited %d:\n%s", code, out.String())
	}
	if got := readRelayConsent(h.home); got != relayDeclined {
		t.Errorf("consent = %q, want declined", got)
	}
	if !transportInstalled(h.home) {
		t.Fatal("the relay was stopped while the system proxy still points at it")
	}
	if !strings.Contains(out.String(), "relay disable` again") {
		t.Errorf("the output does not say how to finish:\n%s", out.String())
	}

	deactivateSystemPACFn = func(context.Context, activation.Runner, activation.SystemEntry) (activation.Report, error) {
		return activation.Report{}, nil
	}
	a, out, _ = testApp(map[string]string{"HOME": h.home})
	if code := a.runRelay([]string{"disable"}); code != exitOK {
		t.Fatalf("second relay disable exited %d:\n%s", code, out.String())
	}
	if transportInstalled(h.home) {
		t.Error("the relay is still installed after the system proxy was restored")
	}
}

// TestStatusReportsTheRelay: the desktop app reads consent and state from
// `openbox status`.
func TestStatusReportsTheRelay(t *testing.T) {
	h := newLaneHarness(t)
	withSystemPACSupport(t, true)
	if err := writeRelayConsent(relayDeclined); err != nil {
		t.Fatal(err)
	}
	st := currentRelayStatus(h.home)
	if st.Consent != relayDeclined || !st.Available || st.Active {
		t.Errorf("relay status = %+v, want declined, available, inactive", st)
	}
}

// TestDoctorSaysTheRelayIsOffByChoiceNotBroken: with no consent and no relay,
// doctor names the relay as off and how to turn it on, and does not report a
// broken transport lane.
func TestDoctorSaysTheRelayIsOffByChoiceNotBroken(t *testing.T) {
	skipUnlessSupervised(t)
	h := newLaneHarness(t)
	isolateHome(t)
	t.Setenv("HOME", h.home)
	nothingIsListening(t)
	if err := writeRelayConsent(relayDeclined); err != nil {
		t.Fatal(err)
	}
	a, out, _ := testApp(map[string]string{"HOME": h.home})
	if code := a.runDoctor(nil); code != exitOK {
		t.Fatalf("doctor exited %d", code)
	}
	s := out.String()
	if !strings.Contains(s, "off: the relay is not turned on (declined)") || !strings.Contains(s, "openbox relay enable") {
		t.Errorf("doctor does not say the relay is off by choice and how to turn it on:\n%s", s)
	}
	if strings.Contains(s, "Transport lane") {
		t.Errorf("doctor reports the relay the developer declined as a broken lane:\n%s", s)
	}
}
