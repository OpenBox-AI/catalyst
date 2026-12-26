package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

func TestEnrollmentAuthorityDoesNotInstallHooks(t *testing.T) {
	isolateStandaloneHome(t)
	t.Cleanup(approvalsig.SetSigner(platformApprovalSigner()))
	prompts := countElevations(t)
	a, _, stderr := standaloneTestApp(t)
	if err := a.ensureEnrollmentAuthority(); err != nil {
		t.Fatalf("first enrollment: %v %s", err, stderr)
	}
	store := keyStoreFn().(*memKeyStore)
	pub := store.only(t)
	if err := a.ensureEnrollmentAuthority(); err != nil {
		t.Fatal(err)
	}
	again := store.only(t)
	if !pub.Equal(again) || *prompts > 1 {
		t.Fatal("repeated enrollment changed authority or prompted again")
	}
	for _, tool := range []string{"claude-code", "codex", "muse"} {
		if _, err := os.Lstat(devconfig.ManagedHooksFileHere(tool).Path); !os.IsNotExist(err) {
			t.Errorf("%s hooks changed: %v", tool, err)
		}
	}
}

func TestEnrollmentRefusesPendingAndDeclinedApproval(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("isolated key store uses local provisioning without an administrator on this platform")
	}
	for _, outcome := range []elevation{elevationNeedsApp, elevationDeclined, elevationFailed} {
		isolateStandaloneHome(t)
		withElevation(t, outcome)
		a, _, _ := standaloneTestApp(t)
		if err := a.ensureEnrollmentAuthority(); err == nil {
			t.Fatalf("accepted elevation %v", outcome)
		}
	}
}

func TestDesktopEnrollmentSeparateFromHooks(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS Desktop finalizes a pending administrator plan")
	}
	home := isolateStandaloneHome(t)
	withEngineSourceCheck(t, nil)
	withElevation(t, elevationNeedsApp)
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := setuptransaction.Path(home, id)
	if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error { s.Selected = []string{"codex"}; return nil }); err != nil {
		t.Fatal(err)
	}
	run := func(args []string, wantOK bool) {
		t.Helper()
		a, out, errb := testApp(nil)
		payload, _ := json.Marshal(map[string]any{"args": args})
		a.stdin = strings.NewReader(string(payload))
		if code := a.run([]string{"setup", "run", "--transaction", id, "--json"}); (code == exitOK) != wantOK {
			t.Fatalf("%v: %d %s %s", args, code, out, errb)
		}
	}
	run([]string{adminHooksPlanCommand, "--enrollment", "--providers", "codex"}, false)
	run([]string{adminHooksPlanCommand, "--enrollment"}, true)
	plans, _ := filepath.Glob(filepath.Join(activation.AdminDir(os.Getenv("HOME")), "plan-*.json"))
	if len(plans) != 1 {
		t.Fatalf("plans: %d", len(plans))
	}
	plan, err := activation.LoadOwnAdminPlan(plans[0], os.Getenv("HOME"))
	if err != nil || plan.SetupID != id || len(plan.Ops) != 2 || plan.Ops[0].Kind != activation.AdminOpInstallEngine || plan.Ops[1].Kind != activation.AdminOpWriteApprovalPin {
		t.Fatalf("unexpected enrollment plan: %+v %v", plan.Ops, err)
	}
	if err := applyHooksPlan(plan, func(activation.AdminOpResult) {}); err != nil {
		t.Fatal(err)
	}
	run([]string{"admin-finalize", "--plan", plan.Path}, true)
	state, err := setuptransaction.Read(dir)
	if err != nil || state.HooksConfirmed {
		t.Fatalf("enrollment cannot confirm hooks: %v", err)
	}
	run([]string{adminHooksPlanCommand}, false)
	if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error { s.Providers = s.Selected; return nil }); err != nil {
		t.Fatal(err)
	}
	run([]string{adminHooksPlanCommand, "--enrollment"}, false)
}
