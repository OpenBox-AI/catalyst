//go:build !windows

package activation

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestManagedRelayPendingAndRenewal(t *testing.T) {
	withSeams(t, 501, true)
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	home := adminHome(t)
	plan := testPlan(t, home)
	plan.CAPath, plan.CAPEM, plan.ManagedRelay = managedRelayCAPath(), nil, true
	f := newFixture(t, []string{"Wi-Fi"}, nil, "")
	rec := &recorder{t: t, handle: noSudo(t, f.handler())}
	for _, url := range []string{"http://example.org/proxy.pac", "http://localhost:8790/proxy.pac"} {
		bad := plan
		bad.PACURL = url
		if _, err := ActivateSystemPAC(t.Context(), rec.run, bad); err == nil {
			t.Fatal("accepted", url)
		}
	}
	out, err := ActivateSystemPAC(t.Context(), rec.run, plan)
	if err != nil || out.Class != NeedsAdmin || out.Entry.CATrust != nil || !out.Entry.ManagedRelay {
		t.Fatalf("%+v %v", out, err)
	}
	next, err := PendingSystemPACPlan(home, *out.Entry, AdminPurposeActivate, time.Now().Add(2*AdminPlanMaxAge))
	if err != nil || next == out.AdminPlan {
		t.Fatalf("renewal %q %v", next, err)
	}
	entry, err := LoadSystemEntry(home)
	if err != nil || !entry.ManagedRelay || entry.CATrust != nil || entry.AdminPlan == out.Entry.AdminPlan {
		t.Fatalf("renewed %+v %v", entry, err)
	}
}

func TestManagedRelayTrustAndTLSBeforePAC(t *testing.T) {
	withSeams(t, 501, false)
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	home := adminHome(t)
	prior := &CATrustState{SHA1: strings.Repeat("AB", 20), CAPath: filepath.Join(home, "transport-ca.pem"), Keychain: systemKeychainPath}
	if err := persistSystemEntry(home, &SystemEntry{Schema: systemEntrySchema, CATrust: prior}); err != nil {
		t.Fatal(err)
	}
	plan := testPlan(t, home)
	plan.CAPath, plan.ManagedRelay, plan.DeferAdmin = managedRelayCAPath(), true, true
	ca := rootCA(t, plan)
	ca.Path = plan.CAPath
	plan.CAPEM = nil
	f := newFixture(t, []string{"Wi-Fi", "Ethernet"}, nil, ca.SHA1)
	rec := &recorder{t: t, handle: noSudo(t, f.handler())}
	out, err := ActivateSystemPAC(t.Context(), rec.run, plan)
	if err != nil || out.Class != NeedsAdmin || !reflect.DeepEqual(out.Entry.CATrust, prior) {
		t.Fatalf("%+v %v", out, err)
	}
	ap, err := LoadAdminPlan(out.AdminPlan.Path)
	if err != nil || len(ap.Ops) != 3 || ap.Ops[0].Kind != AdminOpTrustCA {
		t.Fatalf("plan %+v %v", ap, err)
	}
	apply := func(p AdminPlan) error {
		return ApplyAdminPlan(t.Context(), rec.run, p, out.Entry, ca, time.Now(), func(AdminOpResult) {})
	}
	if err := apply(ap); err == nil {
		t.Fatal("missing TLS verifier allowed")
	}
	failed := errors.New("listener unavailable")
	verifyErr := failed
	calls := 0
	ca.VerifyTLS = func() error {
		calls++
		if len(f.urls) > 0 || len(rec.calls) == 0 || !isCall(rec.calls[len(rec.calls)-1], "security", "trust-settings-export") {
			t.Fatalf("wrong TLS order: %v %v", rec.calls, f.urls)
		}
		return verifyErr
	}
	for _, ops := range [][]AdminOp{ap.Ops[1:], ap.Ops[:2], {ap.Ops[1], ap.Ops[0], ap.Ops[2]}, {{Kind: AdminOpDeleteCA}, ap.Ops[1], ap.Ops[2]}} {
		bad := ap
		bad.Ops = ops
		before := len(rec.calls)
		if err := apply(bad); err == nil || len(rec.calls) != before {
			t.Fatalf("malformed plan reached runner: %v %v", bad, err)
		}
	}
	if err := apply(ap); !errors.Is(err, failed) || !reflect.DeepEqual(f.writeEvents, []string{"security:remove"}) {
		t.Fatalf("TLS failure %v writes %v", err, f.writeEvents)
	}
	verifyErr = nil
	if err := apply(ap); err != nil || calls != 2 || f.urls["Wi-Fi"] != plan.PACURL {
		t.Fatalf("apply %v calls %d urls %v", err, calls, f.urls)
	}
	if _, ok, err := FinalizeAdminPlan(t.Context(), rec.run, ap, home); err == nil || ok {
		t.Fatal("finalized without protected certificate")
	}
	saved, err := LoadSystemEntry(home)
	if err != nil || !saved.Pending || !reflect.DeepEqual(saved.CATrust, prior) {
		t.Fatalf("prior lost %+v %v", saved, err)
	}
	if err := os.MkdirAll(filepath.Dir(ca.Path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ca.Path, ca.PEM, 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := FinalizeAdminPlan(t.Context(), rec.run, ap, home); err != nil || !ok {
		t.Fatalf("finalize %v %v", ok, err)
	}
	saved, err = LoadSystemEntry(home)
	if err != nil || saved.Pending || !saved.PACActivated || saved.CATrust.SHA1 != ca.SHA1 || saved.CATrust.CAPath != ca.Path {
		t.Fatalf("binding %+v %v", saved, err)
	}
}
