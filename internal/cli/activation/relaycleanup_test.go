//go:build !windows

package activation

import (
	"errors"
	"os"
	"testing"
)

func TestRelayCleanupRetainsFailedPlan(t *testing.T) {
	withSeams(t, 501, true)
	home := adminHome(t)
	report, err := PlanSystemPACDeactivation(home, SystemEntry{ManagedRelay: true, PACURL: "http://127.0.0.1:8790/proxy.pac"})
	if err != nil || report.Class != NeedsAdmin {
		t.Fatalf("orphan plan: %+v %v", report, err)
	}
	ap, err := LoadOwnAdminPlan(report.AdminPlan.Path, home)
	if err != nil || len(ap.Ops) != 1 || ap.Ops[0].Kind != AdminOpRetireRelay {
		t.Fatalf("plan: %+v %v", ap, err)
	}
	f := newFixture(t, []string{"Wi-Fi"}, nil, "")
	rec := &recorder{t: t, handle: noSudo(t, f.handler())}
	if _, ok, err := FinalizeAdminPlan(t.Context(), rec.run, ap, home); err != nil || ok {
		t.Fatalf("confirmed without cleanup: %t %v", ok, err)
	}
	denied := errors.New("cleanup denied")
	if _, ok, err := FinalizeAdminPlanWithCleanup(t.Context(), rec.run, ap, home, func() error { return denied }); ok || !errors.Is(err, denied) {
		t.Fatalf("ignored cleanup failure: %t %v", ok, err)
	}
	if _, err = os.Stat(ap.Path); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := FinalizeAdminPlanWithCleanup(t.Context(), rec.run, ap, home, func() error { return nil }); !ok || err != nil {
		t.Fatalf("retry: %t %v", ok, err)
	}
	if _, err = os.Stat(ap.Path); !os.IsNotExist(err) {
		t.Fatal("plan left after confirmation")
	}
}
