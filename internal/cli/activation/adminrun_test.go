//go:build !windows

package activation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// noSudo fails the test on any sudo call: a program without a terminal must
// never reach the elevation prompt.
func noSudo(t *testing.T, base func(string, []string) ([]byte, error)) func(string, []string) ([]byte, error) {
	return func(name string, args []string) ([]byte, error) {
		if name == "sudo" {
			t.Fatalf("sudo was invoked without a terminal: %s %v", name, args)
		}
		return base(name, args)
	}
}

// machinePlanFixture plans an activation the way init --json does and loads
// the written plan back as root would.
func machinePlanFixture(t *testing.T, services ...string) (home string, plan Plan, f *fixture, ap AdminPlan) {
	t.Helper()
	withSeams(t, 501, false)
	home = adminHome(t)
	plan = testPlan(t, home)
	plan.CAPath = filepath.Join(home, ".openbox", "transport-ca.pem")
	if err := os.MkdirAll(filepath.Dir(plan.CAPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plan.CAPath, plan.CAPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	plan.DeferAdmin = true
	sha1, err := sha1Fingerprint(plan.CAPEM)
	if err != nil {
		t.Fatal(err)
	}
	f = newFixture(t, services, nil, "")
	rec := &recorder{t: t, handle: noSudo(t, f.handler())}

	prev := writeAdminPlanFn
	writeAdminPlanFn = func(h string, p AdminPlan) (AdminPlan, error) {
		entry, err := LoadSystemEntry(h)
		if err != nil || entry == nil || !entry.Pending || entry.AdminPlan != p.ID {
			t.Fatalf("the plan was written before its pending record: %+v (%v)", entry, err)
		}
		return prev(h, p)
	}
	t.Cleanup(func() { writeAdminPlanFn = prev })

	out, err := ActivateSystemPAC(context.Background(), rec.run, plan)
	if err != nil {
		t.Fatalf("ActivateSystemPAC: %v", err)
	}
	if out.Class != NeedsAdmin || out.AdminPlan.Path == "" || out.Entry == nil {
		t.Fatalf("outcome = %+v", out)
	}
	if out.Entry.CATrust == nil || out.Entry.CATrust.SHA1 != sha1 {
		t.Fatalf("entry = %+v", out.Entry)
	}
	ap, err = LoadAdminPlan(out.AdminPlan.Path)
	if err != nil {
		t.Fatalf("LoadAdminPlan: %v", err)
	}
	f.sha1 = ""
	return home, plan, f, ap
}

func rootCA(t *testing.T, plan Plan) AdminCA {
	t.Helper()
	sha1, err := sha1Fingerprint(plan.CAPEM)
	if err != nil {
		t.Fatal(err)
	}
	return AdminCA{PEM: plan.CAPEM, Path: "/private/var/root/tmp/openbox-ca.pem", SHA1: sha1}
}

func TestMachineAdminActivationPlansWithoutSudo(t *testing.T) {
	_, _, _, ap := machinePlanFixture(t, "Wi-Fi", "Ethernet")
	var kinds []string
	for _, op := range ap.Ops {
		kinds = append(kinds, op.Kind)
	}
	if strings.Join(kinds, ",") != "trust_ca,set_scope,set_scope" {
		t.Fatalf("ops = %v", kinds)
	}
	if ap.Purpose != AdminPurposeActivate {
		t.Fatalf("purpose = %q", ap.Purpose)
	}
}

func TestMachineAdminActivationRefusesARelocatedCA(t *testing.T) {
	withSeams(t, 501, false)
	home := adminHome(t)
	plan := testPlan(t, home)
	plan.DeferAdmin = true
	f := newFixture(t, []string{"Wi-Fi"}, nil, "")
	rec := &recorder{t: t, handle: noSudo(t, f.handler())}
	out, err := ActivateSystemPAC(context.Background(), rec.run, plan)
	if err != nil {
		t.Fatal(err)
	}
	if out.Class != Failed || !strings.Contains(out.Reason, ".openbox") {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestMachineAdminRotationPlansTheOldCADeletion(t *testing.T) {
	withSeams(t, 501, false)
	home := adminHome(t)
	old := strings.Repeat("AB", 20)
	if err := persistSystemEntry(home, &SystemEntry{Schema: systemEntrySchema, PACActivated: true,
		PACURL: "http://127.0.0.1:8790/proxy.pac", CATrust: &CATrustState{SHA1: old, Keychain: systemKeychainPath}}); err != nil {
		t.Fatal(err)
	}
	plan := testPlan(t, home)
	plan.CAPath = filepath.Join(home, ".openbox", "transport-ca.pem")
	plan.DeferAdmin = true
	f := newFixture(t, []string{"Wi-Fi"}, nil, "")
	rec := &recorder{t: t, handle: noSudo(t, f.handler())}
	out, err := ActivateSystemPAC(context.Background(), rec.run, plan)
	if err != nil || out.Class != NeedsAdmin {
		t.Fatalf("outcome = %+v, %v", out, err)
	}
	ap, err := LoadAdminPlan(out.AdminPlan.Path)
	if err != nil {
		t.Fatal(err)
	}
	if ap.Ops[0].Kind != AdminOpDeleteCA || ap.Ops[0].Args["sha1"] != old {
		t.Fatalf("first op = %+v, want the superseded CA's deletion", ap.Ops[0])
	}
}

func TestMachineAdminDeactivationPlansWithoutSudo(t *testing.T) {
	withSeams(t, 501, false)
	home := adminHome(t)
	entry := SystemEntry{Schema: systemEntrySchema, PACActivated: true, PACURL: "http://127.0.0.1:8790/proxy.pac",
		Scopes:  []ProxyScope{{Service: "Wi-Fi"}},
		CATrust: &CATrustState{SHA1: strings.Repeat("CD", 20), Keychain: systemKeychainPath}}
	if err := persistSystemEntry(home, &entry); err != nil {
		t.Fatal(err)
	}
	rep, err := PlanSystemPACDeactivation(home, entry)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Class != NeedsAdmin || rep.AdminPlan.Path == "" || len(rep.Manual) == 0 {
		t.Fatalf("report = %+v", rep)
	}
	ap, err := LoadAdminPlan(rep.AdminPlan.Path)
	if err != nil {
		t.Fatal(err)
	}
	if ap.Purpose != AdminPurposeDeactivate || len(ap.Ops) != 2 || ap.Ops[0].Kind != AdminOpRestoreScope || ap.Ops[1].Kind != AdminOpUntrustCA {
		t.Fatalf("plan = %+v", ap)
	}
	saved, err := LoadSystemEntry(home)
	if err != nil || saved == nil || saved.AdminPlan != ap.ID {
		t.Fatalf("record = %+v (%v), want it to name the plan", saved, err)
	}
}

func TestAdminPlanRenewalKeepsRecordedRouting(t *testing.T) {
	home := t.TempDir()
	scopes := []ProxyScope{{Service: "Wi-Fi", PriorURLPresent: true, PriorURL: "http://example.invalid/proxy.pac"}}
	base := SystemEntry{Schema: systemEntrySchema, Pending: true, PACURL: "http://127.0.0.1:8790/proxy.pac",
		Scopes: scopes, CATrust: &CATrustState{SHA1: strings.Repeat("CD", 20), Keychain: systemKeychainPath}}
	old, err := WriteAdminPlan(home, AdminPlan{Purpose: AdminPurposeActivate, Ops: []AdminOp{{Kind: AdminOpTrustCA}}})
	if err != nil {
		t.Fatal(err)
	}
	base.AdminPlan = old.ID
	if err := persistSystemEntry(home, &base); err != nil {
		t.Fatal(err)
	}
	next, err := PendingSystemPACPlan(home, base, AdminPurposeActivate, old.CreatedAt.Add(2*AdminPlanMaxAge))
	if err != nil || next.Path == old.Path {
		t.Fatalf("expired plan was not replaced: %s, %v", next, err)
	}
	active, err := LoadSystemEntry(home)
	if err != nil || active == nil || active.AdminPlan == old.ID || !reflect.DeepEqual(active.Scopes, scopes) {
		t.Fatalf("renewal changed routing or kept the expired plan: %+v, %v", active, err)
	}
}

func TestMachineAdminApplyDeactivationUsesTheSharedExactRestore(t *testing.T) {
	withSeams(t, 501, false)
	home := adminHome(t)
	entry := SystemEntry{
		Schema: systemEntrySchema, PACActivated: true, PACURL: "http://127.0.0.1:8790/proxy.pac",
		Scopes: []ProxyScope{{Service: "Wi-Fi", PriorURLPresent: false, PriorEnabled: true}},
	}
	if err := persistSystemEntry(home, &entry); err != nil {
		t.Fatal(err)
	}
	rep, err := PlanSystemPACDeactivation(home, entry)
	if err != nil {
		t.Fatal(err)
	}
	ap, err := LoadAdminPlan(rep.AdminPlan.Path)
	if err != nil {
		t.Fatal(err)
	}
	owned, err := LoadSystemEntryOwned(home, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, []string{"Wi-Fi"}, nil, "")
	f.urls["Wi-Fi"], f.enabled["Wi-Fi"] = entry.PACURL, true
	f.proxyOther["Wi-Fi"] = map[string]string{"HTTPEnable": "1", "HTTPProxy": "corp.example"}
	wantOther := map[string]string{"HTTPEnable": "1", "HTTPProxy": "corp.example"}
	rec := &recorder{t: t, handle: f.handler()}
	var results []AdminOpResult

	if err := ApplyAdminPlan(context.Background(), rec.run, ap, owned, AdminCA{}, time.Now(), func(r AdminOpResult) {
		results = append(results, r)
	}); err != nil {
		t.Fatalf("ApplyAdminPlan: %v", err)
	}
	if len(results) != 1 || results[0].Status != "applied" || results[0].Op.Kind != AdminOpRestoreScope {
		t.Fatalf("results = %+v", results)
	}
	if _, present := f.urls["Wi-Fi"]; present {
		t.Fatalf("Wi-Fi URL key remained present: %q", f.urls["Wi-Fi"])
	}
	if !f.enabled["Wi-Fi"] {
		t.Fatal("the recorded enabled state was not restored")
	}
	if !reflect.DeepEqual(f.proxyOther["Wi-Fi"], wantOther) {
		t.Fatalf("unrelated proxy keys changed: got %v want %v", f.proxyOther["Wi-Fi"], wantOther)
	}
	if !reflect.DeepEqual(f.prefsRoots, []bool{true}) {
		t.Fatalf("admin restore root modes = %v, want direct-root mode", f.prefsRoots)
	}
	for _, call := range rec.calls {
		if call.name == "sudo" {
			t.Fatalf("root admin apply invoked sudo: %v", call)
		}
	}
}

func TestMachineAdminApplyActivatesAsRoot(t *testing.T) {
	home, plan, f, ap := machinePlanFixture(t, "Wi-Fi", "Ethernet")
	entry, err := LoadSystemEntryOwned(home, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	ca := rootCA(t, plan)
	base := f.handler()
	rec := &recorder{t: t, handle: func(name string, args []string) ([]byte, error) {
		if isCall(recordedCall{name: name, args: args}, "security", "add-trusted-cert") {
			f.sha1 = ca.SHA1
		}
		return base(name, args)
	}}
	var results []AdminOpResult
	err = ApplyAdminPlan(context.Background(), rec.run, ap, entry, ca, time.Now(), func(r AdminOpResult) { results = append(results, r) })
	if err != nil {
		t.Fatalf("ApplyAdminPlan: %v", err)
	}
	for _, c := range rec.calls {
		if c.name == "sudo" {
			t.Fatalf("root ran sudo: %v", c)
		}
		if isCall(c, "security", "add-trusted-cert") && c.args[len(c.args)-1] != ca.Path {
			t.Fatalf("trusted %q, want root's own copy %q", c.args[len(c.args)-1], ca.Path)
		}
	}
	if f.urls["Wi-Fi"] != plan.PACURL || !f.enabled["Ethernet"] {
		t.Fatalf("scopes not applied: %v %v", f.urls, f.enabled)
	}
	if len(results) != 3 {
		t.Fatalf("results = %+v", results)
	}
}

func TestMachineAdminApplyRollsBackOnASecondScopeFailure(t *testing.T) {
	home, plan, f, ap := machinePlanFixture(t, "A", "B")
	f.urls["A"], f.enabled["A"] = "", false
	entry, err := LoadSystemEntryOwned(home, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	ca := rootCA(t, plan)
	base := withFailure(f.handler(), "networksetup", []string{"-setautoproxyurl", "B"}, errors.New("boom at B"))
	rec := &recorder{t: t, handle: func(name string, args []string) ([]byte, error) {
		if isCall(recordedCall{name: name, args: args}, "security", "add-trusted-cert") {
			f.sha1 = ca.SHA1
		}
		return base(name, args)
	}}
	err = ApplyAdminPlan(context.Background(), rec.run, ap, entry, ca, time.Now(), func(AdminOpResult) {})
	if err == nil {
		t.Fatal("a failed scope write reported success")
	}
	if f.enabled["A"] {
		t.Fatalf("A was not rolled back: url=%q enabled=%v", f.urls["A"], f.enabled["A"])
	}
	untrusted := false
	for _, c := range rec.calls {
		if isCall(c, "security", "remove-trusted-cert", "-d", ca.Path) {
			untrusted = true
		}
	}
	if !untrusted {
		t.Fatal("the CA stayed trusted after the rollback")
	}
}

func TestMachineAdminApplyRefusesStaleOrOrphanedPlans(t *testing.T) {
	home, plan, f, ap := machinePlanFixture(t, "Wi-Fi")
	entry, err := LoadSystemEntryOwned(home, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	ca := rootCA(t, plan)
	rec := &recorder{t: t, handle: f.handler()}
	if err := ApplyAdminPlan(context.Background(), rec.run, ap, entry, ca, time.Now().Add(20*time.Minute), func(AdminOpResult) {}); err == nil {
		t.Error("a stale plan was applied")
	}
	orphan := *entry
	orphan.AdminPlan = "another-plan"
	if err := ApplyAdminPlan(context.Background(), rec.run, ap, &orphan, ca, time.Now(), func(AdminOpResult) {}); err == nil {
		t.Error("a plan its record does not name was applied")
	}
	if err := ApplyAdminPlan(context.Background(), rec.run, ap, nil, ca, time.Now(), func(AdminOpResult) {}); err == nil {
		t.Error("a plan with no record was applied")
	}
	changed := ca
	changed.SHA1 = strings.Repeat("EF", 20)
	if err := ApplyAdminPlan(context.Background(), rec.run, ap, entry, changed, time.Now(), func(AdminOpResult) {}); err == nil {
		t.Error("a CA that changed since the plan was trusted")
	}
	if len(rec.calls) != 0 {
		t.Fatalf("a refused plan ran commands: %v", rec.calls)
	}
}

func TestMachineAdminApplyRefusesInvalidRecordedPACURLBeforeRootCommands(t *testing.T) {
	now := time.Now()
	for name, pacURL := range map[string]string{
		"missing": "",
		"remote":  "http://corp.example/proxy.pac",
	} {
		t.Run(name, func(t *testing.T) {
			ap := AdminPlan{
				ID: "plan", Purpose: AdminPurposeDeactivate, CreatedAt: now,
				Ops: []AdminOp{{Kind: AdminOpRestoreScope, Args: map[string]string{"service": "Wi-Fi"}}},
			}
			entry := &SystemEntry{
				AdminPlan: "plan", PACURL: pacURL,
				Scopes: []ProxyScope{{Service: "Wi-Fi"}},
			}
			rec := &recorder{t: t}
			if err := ApplyAdminPlan(context.Background(), rec.run, ap, entry, AdminCA{}, now, func(AdminOpResult) {}); err == nil {
				t.Fatal("accepted an untrusted activation record with an invalid PAC URL")
			}
			if len(rec.calls) != 0 {
				t.Fatalf("invalid record ran root commands: %v", rec.calls)
			}
		})
	}
}

func TestAdminFinalizeRejectsPresentButUntrustedCA(t *testing.T) {
	home, plan, f, ap := machinePlanFixture(t, "Wi-Fi")
	f.sha1, _ = sha1Fingerprint(plan.CAPEM)
	f.urls["Wi-Fi"], f.enabled["Wi-Fi"] = plan.PACURL, true
	base := f.handler()
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "security" && args[0] == "trust-settings-export" && args[1] == "-d" {
			return nil, os.WriteFile(args[2], []byte(`<plist><dict><key>trustVersion</key><integer>1</integer><key>trustList</key><dict><key>`+f.sha1+`</key><dict/></dict></dict></plist>`), 0o600)
		}
		return base(name, args)
	}
	results, ok, err := FinalizeAdminPlan(context.Background(), run, ap, home)
	if err != nil || ok || results[0].Status != "missing" {
		t.Fatalf("untrusted certificate confirmed: ok=%v err=%v results=%+v", ok, err, results)
	}
	if _, err := LoadAdminPlan(ap.Path); err != nil {
		t.Fatalf("untrusted plan lost: %v", err)
	}
}

func TestAdminFinalizeRejectsUserTrustWithoutAdminTrust(t *testing.T) {
	home, plan, f, ap := machinePlanFixture(t, "Wi-Fi")
	f.sha1, _ = sha1Fingerprint(plan.CAPEM)
	f.urls["Wi-Fi"], f.enabled["Wi-Fi"] = plan.PACURL, true
	base := f.handler()
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "security" && args[0] == "trust-settings-export" && args[1] == "-d" {
			return nil, os.WriteFile(args[2], []byte(`<plist><dict><key>trustVersion</key><integer>1</integer><key>trustList</key><dict/></dict></plist>`), 0o600)
		}

		return base(name, args)
	}
	_, ok, err := FinalizeAdminPlan(context.Background(), run, ap, home)
	if err != nil || ok {
		t.Fatalf("user-only trust confirmed as admin trust: ok=%v err=%v", ok, err)
	}
}

func TestAdminFinalizeClearsPendingOnlyWhenLiveStateConfirms(t *testing.T) {
	home, plan, f, ap := machinePlanFixture(t, "Wi-Fi")
	withSeams(t, 501, false)
	rec := &recorder{t: t, handle: noSudo(t, f.handler())}

	// Checking before approval must preserve the same plan for Continue or Check again.
	results, ok, err := FinalizeAdminPlan(context.Background(), rec.run, ap, home)
	if err != nil || ok {
		t.Fatalf("unapplied finalize: ok=%v err=%v results=%+v", ok, err, results)
	}
	entry, _ := LoadSystemEntry(home)
	if !entry.Pending || entry.Failed || entry.AdminPlan != ap.ID {
		t.Fatalf("record after an unconfirmed finalize = %+v", entry)
	}
	if _, err := LoadAdminPlan(ap.Path); err != nil {
		t.Fatalf("the pending plan cannot be retried: %v", err)
	}

	// Repeat the check, then apply and confirm the very same plan.
	if _, ok, err := FinalizeAdminPlan(context.Background(), rec.run, ap, home); err != nil || ok {
		t.Fatalf("repeat check: confirmed=%v err=%v", ok, err)
	}
	ca := rootCA(t, plan)
	base := f.handler()
	rec.handle = noSudo(t, func(name string, args []string) ([]byte, error) {
		if isCall(recordedCall{name: name, args: args}, "security", "add-trusted-cert") {
			f.sha1 = ca.SHA1
		}
		return base(name, args)
	})
	if err := ApplyAdminPlan(context.Background(), rec.run, ap, entry, ca, time.Now(), func(AdminOpResult) {}); err != nil {
		t.Fatalf("approval after check: %v", err)
	}
	rec = &recorder{t: t, handle: noSudo(t, f.handler())}
	results, ok, err = FinalizeAdminPlan(context.Background(), rec.run, ap, home)
	if err != nil || !ok {
		t.Fatalf("applied finalize: ok=%v err=%v results=%+v", ok, err, results)
	}
	for _, r := range results {
		if r.Status != "applied" {
			t.Fatalf("result = %+v", r)
		}
	}
	entry, _ = LoadSystemEntry(home)
	if entry.Pending || !entry.PACActivated || entry.AdminPlan != "" || entry.ActivationID == "" {
		t.Fatalf("record after a confirmed finalize = %+v", entry)
	}
	if _, err := os.Stat(ap.Path); !os.IsNotExist(err) {
		t.Fatal("the confirmed plan was not removed")
	}
}

func TestAdminFinalizeOfADeactivationClearsTheRecord(t *testing.T) {
	withSeams(t, 501, false)
	home := adminHome(t)
	entry := SystemEntry{Schema: systemEntrySchema, PACActivated: true, PACURL: "http://127.0.0.1:8790/proxy.pac",
		Scopes:  []ProxyScope{{Service: "Wi-Fi"}},
		CATrust: &CATrustState{SHA1: strings.Repeat("CD", 20), Keychain: systemKeychainPath}}
	if err := persistSystemEntry(home, &entry); err != nil {
		t.Fatal(err)
	}
	rep, err := PlanSystemPACDeactivation(home, entry)
	if err != nil {
		t.Fatal(err)
	}
	ap, err := LoadAdminPlan(rep.AdminPlan.Path)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, []string{"Wi-Fi"}, nil, "")
	rec := &recorder{t: t, handle: noSudo(t, f.handler())}
	if _, ok, err := FinalizeAdminPlan(context.Background(), rec.run, ap, home); err != nil || !ok {
		t.Fatalf("finalize: ok=%v err=%v", ok, err)
	}
	if got, _ := LoadSystemEntry(home); got != nil {
		t.Fatalf("record = %+v, want it cleared", got)
	}
}

func TestAdminFinalizeDeactivationRequiresTheExactPriorStateAndServicePresence(t *testing.T) {
	for name, tc := range map[string]struct {
		services []string
		setup    func(*fixture)
	}{
		"wrong URL presence": {
			services: []string{"Wi-Fi"},
			setup:    func(f *fixture) { f.enabled["Wi-Fi"] = true },
		},
		"wrong URL value": {
			services: []string{"Wi-Fi"},
			setup: func(f *fixture) {
				f.urls["Wi-Fi"], f.enabled["Wi-Fi"] = "http://other.example/proxy.pac", true
			},
		},
		"wrong enabled state": {
			services: []string{"Wi-Fi"},
			setup: func(f *fixture) {
				f.urls["Wi-Fi"], f.enabled["Wi-Fi"] = "http://corp.example/proxy.pac", false
			},
		},
		"missing service": {services: nil, setup: func(*fixture) {}},
	} {
		t.Run(name, func(t *testing.T) {
			withSeams(t, 501, false)
			home := adminHome(t)
			entry := SystemEntry{
				Schema: systemEntrySchema, PACActivated: true, PACURL: "http://127.0.0.1:8790/proxy.pac",
				Scopes: []ProxyScope{{Service: "Wi-Fi", PriorURLPresent: true, PriorURL: "http://corp.example/proxy.pac", PriorEnabled: true}},
			}
			if err := persistSystemEntry(home, &entry); err != nil {
				t.Fatal(err)
			}
			rep, err := PlanSystemPACDeactivation(home, entry)
			if err != nil {
				t.Fatal(err)
			}
			ap, err := LoadAdminPlan(rep.AdminPlan.Path)
			if err != nil {
				t.Fatal(err)
			}
			f := newFixture(t, tc.services, nil, "")
			tc.setup(f)
			rec := &recorder{t: t, handle: noSudo(t, f.handler())}

			results, confirmed, err := FinalizeAdminPlan(context.Background(), rec.run, ap, home)
			if err != nil {
				t.Fatalf("FinalizeAdminPlan: %v", err)
			}
			if confirmed {
				t.Fatalf("confirmed wrong live state; results = %+v", results)
			}
			if len(results) != 1 || results[0].Status != "missing" {
				t.Fatalf("results = %+v, want one missing restore", results)
			}
			if saved, err := LoadSystemEntry(home); err != nil || saved == nil {
				t.Fatalf("unconfirmed deactivation cleared its record: entry=%+v err=%v", saved, err)
			} else if saved.AdminPlan != ap.ID {
				t.Fatalf("unconfirmed deactivation lost its retry plan: %+v", saved)
			}
			if _, err := LoadAdminPlan(ap.Path); err != nil {
				t.Fatalf("unconfirmed deactivation removed its plan: %v", err)
			}
		})
	}
}

func TestAdminFinalizeDeactivationRejectsMalformedProxyReadBack(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":             "",
		"missing Enabled":   "URL: (null)\n",
		"invalid Enabled":   "URL: (null)\nEnabled: Maybe\n",
		"duplicate URL":     "URL: (null)\nURL: (null)\nEnabled: No\n",
		"unexpected prefix": "Proxy URL: (null)\nEnabled: No\n",
		"trailing garbage":  "URL: (null)\nEnabled: No\ndiagnostic output\n",
	} {
		t.Run(name, func(t *testing.T) {
			withSeams(t, 501, false)
			home := adminHome(t)
			entry := SystemEntry{
				Schema: systemEntrySchema, PACActivated: true, PACURL: "http://127.0.0.1:8790/proxy.pac",
				Scopes: []ProxyScope{{Service: "Wi-Fi", PriorURLPresent: false, PriorEnabled: false}},
			}
			if err := persistSystemEntry(home, &entry); err != nil {
				t.Fatal(err)
			}
			rep, err := PlanSystemPACDeactivation(home, entry)
			if err != nil {
				t.Fatal(err)
			}
			ap, err := LoadAdminPlan(rep.AdminPlan.Path)
			if err != nil {
				t.Fatal(err)
			}
			f := newFixture(t, []string{"Wi-Fi"}, nil, "")
			base := f.handler()
			rec := &recorder{t: t, handle: noSudo(t, func(command string, args []string) ([]byte, error) {
				if isCall(recordedCall{name: command, args: args}, "networksetup", "-getautoproxyurl", "Wi-Fi") {
					return []byte(raw), nil
				}
				return base(command, args)
			})}

			if _, _, err := FinalizeAdminPlan(context.Background(), rec.run, ap, home); err == nil {
				t.Fatal("FinalizeAdminPlan accepted malformed proxy read-back")
			}
			if saved, err := LoadSystemEntry(home); err != nil || saved == nil {
				t.Fatalf("malformed read-back cleared the recovery record: entry=%+v err=%v", saved, err)
			}
		})
	}
}

func TestUninstallRetryWithVPNAndMissingCAFiles(t *testing.T) {
	for _, desktop := range []bool{false, true} {
		t.Run(map[bool]string{false: "terminal", true: "desktop"}[desktop], func(t *testing.T) {
			withSeams(t, 501, !desktop)
			home := adminHome(t)
			const service = "LG Monitor Controls"
			const vpn = "ProtonVPN"
			const vpnURL = "https://vpn.example.invalid/proxy.pac"
			sha := strings.Repeat("CD", 20)
			entry := SystemEntry{Schema: systemEntrySchema, PACActivated: true, PACURL: "http://127.0.0.1:8790/proxy.pac",
				Scopes:  []ProxyScope{{Service: service}, {Service: "Wi-Fi", PriorURLPresent: true, PriorURL: "https://example.invalid/old.pac", PriorEnabled: true}},
				CATrust: &CATrustState{SHA1: sha, CAPath: filepath.Join(home, ".openbox", "transport-ca.pem"), Keychain: systemKeychainPath}}
			if err := persistSystemEntry(home, &entry); err != nil {
				t.Fatal(err)
			}
			f := newFixture(t, []string{service, vpn, "Wi-Fi"}, nil, sha)
			delete(f.idServices, f.serviceIDs[vpn])
			f.idServices["ch.protonvpn.mac"], f.serviceIDs[vpn] = vpn, "ch.protonvpn.mac"
			f.urls[service], f.enabled[service] = entry.PACURL, true
			f.urls[vpn], f.enabled[vpn] = vpnURL, true
			f.urls["Wi-Fi"], f.enabled["Wi-Fi"] = entry.Scopes[1].PriorURL, true
			base := f.handler()
			rec := &recorder{t: t, handle: func(name string, args []string) ([]byte, error) {
				out, err := base(name, args)
				if isCall(recordedCall{name: name, args: args}, "security", "delete-certificate", "-Z", sha, systemKeychainPath) && err == nil {
					f.sha1 = ""
				}
				return out, err
			}}
			ctx := context.Background()
			if desktop {
				rep, err := PlanSystemPACDeactivation(home, entry)
				if err != nil {
					t.Fatal(err)
				}
				ap, err := LoadAdminPlan(rep.AdminPlan.Path)
				if err != nil {
					t.Fatal(err)
				}
				owned, err := LoadSystemEntryOwned(home, os.Getuid())
				if err != nil {
					t.Fatal(err)
				}
				if err := ApplyAdminPlan(ctx, rec.run, ap, owned, AdminCA{}, time.Now(), func(AdminOpResult) {}); err != nil {
					t.Fatal(err)
				}
				if results, ok, err := FinalizeAdminPlan(ctx, rec.run, ap, home); err != nil || !ok {
					t.Fatalf("finalize: %v %v", results, err)
				}
				if saved, err := LoadSystemEntry(home); err != nil || saved != nil {
					t.Fatalf("record remained: %v %v", saved, err)
				}
			} else if report, err := DeactivateSystemPAC(ctx, rec.run, entry); err != nil || !reflect.DeepEqual(report.Restored, []string{service}) {
				t.Fatalf("retry: %+v %v", report, err)
			}
			if _, exists := f.urls[service]; exists || f.enabled[service] || f.urls[vpn] != vpnURL || !f.enabled[vpn] || f.urls["Wi-Fi"] != entry.Scopes[1].PriorURL || !f.enabled["Wi-Fi"] || f.sha1 != "" {
				t.Fatalf("unexpected state: %v %v trust=%q", f.urls, f.enabled, f.sha1)
			}
		})
	}
}
