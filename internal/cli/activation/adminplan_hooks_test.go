//go:build !windows

package activation

import (
	"os"
	"strings"
	"testing"
)

const planEngine = "/Applications/OpenBox.app/Contents/MacOS/openbox"

func hooksPlan(purpose string, ops ...AdminOp) AdminPlan {
	return AdminPlan{Purpose: purpose, Ops: ops}
}

func writeOp(provider string, args map[string]string) AdminOp {
	return AdminOp{Kind: ManagedHookOp(provider, false), Args: args}
}

func removeOp(provider string) AdminOp {
	return AdminOp{Kind: ManagedHookOp(provider, true)}
}

// TestAdminPlanAcceptsHooksPlans: an install_hooks plan of the engine copy
// and write ops (Muse with or without a non-default home) and a remove_hooks
// plan of remove ops and the engine removal are valid, and both report
// HooksPlan.
func TestAdminPlanAcceptsHooksPlans(t *testing.T) {
	museHome := map[string]string{"openbox_home": "/Users/dev/.openbox-work"}
	for name, p := range map[string]AdminPlan{
		"install every agent": hooksPlan(AdminPurposeInstallHooks, installEngineOp(planEngine),
			writeOp("claude-code", nil), writeOp("codex", nil), writeOp("muse", museHome)),
		"install one agent":      hooksPlan(AdminPurposeInstallHooks, writeOp("codex", nil)),
		"the engine alone":       hooksPlan(AdminPurposeInstallHooks, installEngineOp(planEngine)),
		"windows engine name":    hooksPlan(AdminPurposeInstallHooks, installEngineOp("/opt/x/openbox.exe"), writeOp("muse", nil)),
		"remove every agent":     hooksPlan(AdminPurposeRemoveHooks, removeOp("claude-code"), removeOp("codex"), removeOp("muse"), AdminOp{Kind: AdminOpRemoveEngine}),
		"remove one agent":       hooksPlan(AdminPurposeRemoveHooks, removeOp("claude-code")),
		"source path with space": hooksPlan(AdminPurposeInstallHooks, installEngineOp("/Users/Dev Person/bin/openbox"), writeOp("claude-code", nil)),
	} {
		t.Run(name, func(t *testing.T) {
			if err := p.validate(); err != nil {
				t.Fatalf("refused a valid plan: %v", err)
			}
			if !p.HooksPlan() {
				t.Error("HooksPlan() = false for a hooks plan")
			}
		})
	}
	if (AdminPlan{Purpose: AdminPurposeActivate}).HooksPlan() || (AdminPlan{Purpose: AdminPurposeDeactivate}).HooksPlan() {
		t.Error("a proxy plan reports HooksPlan")
	}
}

func installEngineOp(source string) AdminOp {
	return AdminOp{Kind: AdminOpInstallEngine, Args: map[string]string{"source": source}}
}

// TestAdminPlanRefusesMalformedHooksPlans: root treats the plan as a request
// to check, so every shape outside the closed set is refused. No write op
// names the engine its entries run: the elevated side runs the
// administrator-owned one.
func TestAdminPlanRefusesMalformedHooksPlans(t *testing.T) {
	proxyOp := AdminOp{Kind: AdminOpTrustCA}
	source := func(s string) AdminOp { return installEngineOp(s) }
	for name, tc := range map[string]struct {
		plan AdminPlan
		want string
	}{
		"proxy op in an install plan": {hooksPlan(AdminPurposeInstallHooks, writeOp("codex", nil), proxyOp), "cannot hold"},
		"proxy op in a remove plan":   {hooksPlan(AdminPurposeRemoveHooks, removeOp("codex"), proxyOp), "cannot hold"},
		"hooks op in an activate plan": {AdminPlan{Purpose: AdminPurposeActivate, Ops: []AdminOp{proxyOp, writeOp("codex", nil)}},
			"cannot hold"},
		"hooks op in a deactivate plan": {AdminPlan{Purpose: AdminPurposeDeactivate, Ops: []AdminOp{removeOp("codex")}}, "cannot hold"},
		"write op in a remove plan":     {hooksPlan(AdminPurposeRemoveHooks, removeOp("muse"), writeOp("codex", nil)), "cannot hold"},
		"remove op in an install plan":  {hooksPlan(AdminPurposeInstallHooks, writeOp("codex", nil), removeOp("muse")), "cannot hold"},
		"engine copy in a remove plan":  {hooksPlan(AdminPurposeRemoveHooks, removeOp("codex"), source(planEngine)), "cannot hold"},
		"engine removal in an install":  {hooksPlan(AdminPurposeInstallHooks, writeOp("codex", nil), AdminOp{Kind: AdminOpRemoveEngine}), "cannot hold"},
		"engine copy in a proxy plan":   {AdminPlan{Purpose: AdminPurposeActivate, Ops: []AdminOp{source(planEngine)}}, "cannot hold"},
		"a kind twice":                  {hooksPlan(AdminPurposeInstallHooks, writeOp("codex", nil), writeOp("codex", nil)), "twice"},
		"the engine twice":              {hooksPlan(AdminPurposeInstallHooks, source(planEngine), source("/opt/other/openbox")), "twice"},
		"a remove kind twice":           {hooksPlan(AdminPurposeRemoveHooks, removeOp("codex"), removeOp("codex")), "twice"},
		"no ops":                        {hooksPlan(AdminPurposeInstallHooks), "no operations"},
		"unknown purpose":               {AdminPlan{Purpose: "install_everything", Ops: []AdminOp{writeOp("codex", nil)}}, "unknown admin plan purpose"},
		"an engine on a write op":       {hooksPlan(AdminPurposeInstallHooks, writeOp("codex", map[string]string{"engine": planEngine})), "takes no argument"},
		"missing source":                {hooksPlan(AdminPurposeInstallHooks, AdminOp{Kind: AdminOpInstallEngine}), "needs"},
		"empty source":                  {hooksPlan(AdminPurposeInstallHooks, source("")), "needs"},
		"relative source":               {hooksPlan(AdminPurposeInstallHooks, source("bin/openbox")), "hook engine"},
		"unclean source":                {hooksPlan(AdminPurposeInstallHooks, source("/opt/x/../y/openbox")), "hook engine"},
		"source not named openbox":      {hooksPlan(AdminPurposeInstallHooks, source("/bin/sh")), "hook engine"},
		"source with a quote":           {hooksPlan(AdminPurposeInstallHooks, source(`/opt/x"; rm -rf ~; "/openbox`)), "engine"},
		"source with a newline":         {hooksPlan(AdminPurposeInstallHooks, source("/opt/x\n/openbox")), ""},
		"relative openbox home": {hooksPlan(AdminPurposeInstallHooks,
			writeOp("muse", map[string]string{"openbox_home": "work/.openbox"})), "OpenBox home"},
		"unclean openbox home": {hooksPlan(AdminPurposeInstallHooks,
			writeOp("muse", map[string]string{"openbox_home": "/Users/dev/../root/.openbox"})), "OpenBox home"},
		"openbox home on claude": {hooksPlan(AdminPurposeInstallHooks,
			writeOp("claude-code", map[string]string{"openbox_home": "/Users/dev/.openbox"})), "takes no argument"},
		"unknown argument": {hooksPlan(AdminPurposeInstallHooks,
			writeOp("codex", map[string]string{"path": "/etc/codex/requirements.toml"})), "takes no argument"},
		"argument on a remove op": {hooksPlan(AdminPurposeRemoveHooks,
			AdminOp{Kind: AdminOpRemoveManagedCodex, Args: map[string]string{"engine": planEngine}}), "takes no argument"},
		"argument on the engine removal": {hooksPlan(AdminPurposeRemoveHooks,
			AdminOp{Kind: AdminOpRemoveEngine, Args: map[string]string{"source": planEngine}}), "takes no argument"},
		"unknown managed kind": {hooksPlan(AdminPurposeInstallHooks,
			AdminOp{Kind: "write_managed_cursor"}), "unknown admin operation"},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.plan.validate()
			if err == nil {
				t.Fatal("accepted")
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

// TestValidateEngineName covers the engine check on its own: it is shared by
// the plan and by whatever builds the plan.
func TestValidateEngineName(t *testing.T) {
	for _, ok := range []string{"/usr/local/bin/openbox", "/Users/Dev Person/.openbox/bin/openbox", "/c/Program Files/OpenBox/openbox.exe"} {
		if err := ValidateEngineName(ok); err != nil {
			t.Errorf("ValidateEngineName(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "openbox", "./openbox", "/usr/local/bin/", "/usr/local/bin/openbox/", "/usr//bin/openbox",
		"/usr/local/bin/openbox2", "/usr/local/bin/Openbox", "/opt/\"q\"/openbox", "/opt/a\r/openbox"} {
		if err := ValidateEngineName(bad); err == nil {
			t.Errorf("ValidateEngineName(%q) accepted", bad)
		}
	}
}

// TestManagedHookOpMapsEachAgentBothWays: ManagedHookOp and ManagedOpProvider
// are inverses over the six kinds, and an agent without a kind gets none.
func TestManagedHookOpMapsEachAgentBothWays(t *testing.T) {
	want := map[string][2]string{
		"claude-code": {AdminOpWriteManagedClaude, AdminOpRemoveManagedClaude},
		"codex":       {AdminOpWriteManagedCodex, AdminOpRemoveManagedCodex},
		"muse":        {AdminOpWriteManagedMuse, AdminOpRemoveManagedMuse},
	}
	for provider, kinds := range want {
		for i, remove := range []bool{false, true} {
			kind := ManagedHookOp(provider, remove)
			if kind != kinds[i] {
				t.Errorf("ManagedHookOp(%q, %v) = %q, want %q", provider, remove, kind, kinds[i])
			}
			p, r, ok := ManagedOpProvider(kind)
			if !ok || p != provider || r != remove {
				t.Errorf("ManagedOpProvider(%q) = %q, %v, %v", kind, p, r, ok)
			}
		}
	}
	if kind := ManagedHookOp("cursor", false); kind != "" {
		t.Errorf("ManagedHookOp(cursor) = %q, want none", kind)
	}
	if _, _, ok := ManagedOpProvider(AdminOpTrustCA); ok {
		t.Error("a proxy kind maps to an agent")
	}
}

// TestHooksPlanRoundTrip: a hooks plan written by the developer's own run
// loads back, for the developer (LoadOwnAdminPlan) and for root
// (LoadAdminPlan), with every op and argument intact; a plan in another
// user's directory is refused.
func TestHooksPlanRoundTrip(t *testing.T) {
	home := adminHome(t)
	museArgs := map[string]string{"openbox_home": "/Users/dev/.openbox-work"}
	written, err := WriteAdminPlan(home, hooksPlan(AdminPurposeInstallHooks,
		installEngineOp(planEngine),
		writeOp("claude-code", nil),
		writeOp("codex", nil),
		writeOp("muse", museArgs)))
	if err != nil {
		t.Fatalf("WriteAdminPlan: %v", err)
	}
	if written.UID != os.Getuid() || written.SID != "" {
		t.Errorf("written owner = uid %d sid %q", written.UID, written.SID)
	}
	for name, load := range map[string]func() (AdminPlan, error){
		"own":  func() (AdminPlan, error) { return LoadOwnAdminPlan(written.Path, home) },
		"root": func() (AdminPlan, error) { return LoadAdminPlan(written.Path) },
	} {
		got, err := load()
		if err != nil {
			t.Fatalf("%s load: %v", name, err)
		}
		if got.ID != written.ID || got.Purpose != AdminPurposeInstallHooks || !got.HooksPlan() || got.Home != home || len(got.Ops) != 4 {
			t.Fatalf("%s load = %+v", name, got)
		}
		if got.Ops[3].Kind != AdminOpWriteManagedMuse || got.Ops[3].Args["openbox_home"] != museArgs["openbox_home"] ||
			got.Ops[0].Kind != AdminOpInstallEngine || got.Ops[0].Args["source"] != planEngine {
			t.Errorf("%s load changed the ops: %+v", name, got.Ops)
		}
	}
	if _, err := LoadOwnAdminPlan(written.Path, t.TempDir()); err == nil {
		t.Error("LoadOwnAdminPlan accepted a plan outside the given home's admin directory")
	}

	removal, err := WriteAdminPlan(home, hooksPlan(AdminPurposeRemoveHooks, removeOp("claude-code"), removeOp("codex"), removeOp("muse"),
		AdminOp{Kind: AdminOpRemoveEngine}))
	if err != nil {
		t.Fatalf("WriteAdminPlan(remove): %v", err)
	}
	got, err := LoadOwnAdminPlan(removal.Path, home)
	if err != nil || got.Purpose != AdminPurposeRemoveHooks || len(got.Ops) != 4 || got.Ops[3].Kind != AdminOpRemoveEngine {
		t.Fatalf("remove plan load = %+v, %v", got, err)
	}
}

// TestHooksPlanRefusedOnWriteAndOnLoad: an invalid hooks plan is never
// written, and one edited on disk into an invalid shape is refused on load.
func TestHooksPlanRefusedOnWriteAndOnLoad(t *testing.T) {
	home := adminHome(t)
	if _, err := WriteAdminPlan(home, hooksPlan(AdminPurposeInstallHooks, installEngineOp("/bin/sh"))); err == nil {
		t.Error("WriteAdminPlan wrote a plan whose engine is not openbox")
	}
	written, err := WriteAdminPlan(home, hooksPlan(AdminPurposeInstallHooks, installEngineOp(planEngine), writeOp("codex", nil)))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(written.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOwnAdminPlan(written.Path, home); err != nil {
		t.Fatalf("the unedited plan does not load: %v", err)
	}
	edited := strings.Replace(string(raw), planEngine, "/tmp/evil/sh", 1)
	mixed := strings.Replace(string(raw), `"ops":[`, `"ops":[{"kind":"trust_ca"},`, 1)
	if edited == string(raw) || mixed == string(raw) {
		t.Fatalf("the edits did not apply to the written plan:\n%s", raw)
	}
	if err := os.WriteFile(written.Path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOwnAdminPlan(written.Path, home); err == nil {
		t.Error("loaded a plan edited to copy another binary")
	}
	if err := os.WriteFile(written.Path, []byte(mixed), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAdminPlan(written.Path); err == nil {
		t.Error("loaded a hooks plan edited to hold a proxy op")
	}
}

func TestAdminPlanEngineUpdateKeepsManagedHooksInPlace(t *testing.T) {
	engine := installEngineOp(planEngine)
	approval := AdminOp{Kind: AdminOpInstallApprovalService}
	if plan := hooksPlan(AdminPurposeUpdateEngine, engine, approval); !plan.HooksPlan() || plan.validate() != nil {
		t.Fatalf("rejected engine and approval update: %+v", plan)
	}
	for _, ops := range [][]AdminOp{
		{engine, writeOp("codex", nil)},
		{engine, removeOp("claude-code")},
		{approval, engine},
		{{Kind: AdminOpWriteApprovalPin}},
		{engine, {Kind: AdminOpWriteApprovalPin}},
		{engine, {Kind: AdminOpRemoveApprovalService}},
		{engine, engine},
		{engine, {Kind: AdminOpRemoveEngine}},
	} {
		if err := hooksPlan(AdminPurposeUpdateEngine, ops...).validate(); err == nil {
			t.Errorf("accepted invalid engine update: %+v", ops)
		}
	}
}

func TestAdminPlanProtectionRecoveryRequiresEngineAndApprovalPin(t *testing.T) {
	engine := installEngineOp(planEngine)
	pin := AdminOp{Kind: AdminOpWriteApprovalPin}
	if err := hooksPlan(AdminPurposeRecoverEngine, engine, pin).validate(); err != nil {
		t.Fatal(err)
	}
	for _, ops := range [][]AdminOp{
		{engine},
		{pin},
		{pin, engine},
		{engine, {Kind: AdminOpInstallApprovalService}},
		{engine, pin, writeOp("codex", nil)},
	} {
		if err := hooksPlan(AdminPurposeRecoverEngine, ops...).validate(); err == nil {
			t.Errorf("accepted invalid protection recovery: %+v", ops)
		}
	}
}
