package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

func doctorJSON(t *testing.T) []any {
	t.Helper()
	a, out, errb := testApp(nil)
	a.run([]string{"doctor", "--json"})
	docs := requireMachineLines(t, out.String())
	if len(docs) != 1 {
		t.Fatalf("doctor --json printed %d documents; stderr=%s", len(docs), errb)
	}
	findings, ok := docs[0]["findings"].([]any)
	if !ok || len(findings) == 0 {
		t.Fatalf("doc = %v", docs[0])
	}
	return findings
}

func findingByID(findings []any, id string) map[string]any {
	for _, raw := range findings {
		if f := raw.(map[string]any); f["id"] == id {
			return f
		}
	}
	return nil
}

func TestDoctorJSONCarriesFixesForRepairableProblems(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	// The hooks go missing from the administrator-owned file.
	if err := os.WriteFile(devconfig.ManagedHooksFileHere("claude-code").Path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	findings := doctorJSON(t)
	for _, raw := range findings {
		f := raw.(map[string]any)
		if f["id"] == "" || f["summary"] == "" {
			t.Errorf("finding without id or summary: %v", f)
		}
		switch f["severity"] {
		case "ok", "info", "warn", "error":
		default:
			t.Errorf("finding %v has severity %v", f["id"], f["severity"])
		}
	}
	f := findingByID(findings, "hooks.claude_code_missing")
	if f == nil {
		t.Fatalf("no hooks finding in %v", findings)
	}
	argv := f["fix"].(map[string]any)["argv"].([]any)
	if strings.Join(toStrings(argv), " ") != "openbox init --json --provider claude-code --standalone" {
		t.Fatalf("fix = %v", argv)
	}
}

// A pending proxy change offers its recorded plan only while admin-apply
// would accept it, and always offers init, which writes a fresh plan.
func TestAdminPendingFixNeverOffersAnExpiredPlan(t *testing.T) {
	home := t.TempDir()
	plan, err := activation.WriteAdminPlan(home, activation.AdminPlan{ID: "p1", Purpose: activation.AdminPurposeActivate,
		Ops: []activation.AdminOp{{Kind: activation.AdminOpTrustCA}}})
	if err != nil {
		t.Fatal(err)
	}
	tools := []string{"claude-code"}

	fresh := adminPendingFix(home, "p1", tools, time.Now())
	if fresh == nil || fresh.PlanPath != plan.Path || !fresh.NeedsAdmin || len(fresh.Argv) == 0 {
		t.Fatalf("fresh plan: fix = %+v, want plan %s and init", fresh, plan.Path)
	}

	stale := adminPendingFix(home, "p1", tools, time.Now().Add(activation.AdminPlanMaxAge+time.Minute))
	if stale == nil || stale.PlanPath != "" || strings.Join(stale.Argv[:2], " ") != "openbox init" {
		t.Fatalf("expired plan: fix = %+v, want init and no plan", stale)
	}

	if got := adminPendingFix(home, "p1", nil, time.Now().Add(activation.AdminPlanMaxAge+time.Minute)); got != nil {
		t.Fatalf("expired plan, no tool: fix = %+v, want none", got)
	}
}

// Turning the relay off is finished by the command that asked for it. The app
// raises a removal for no other, so doctor never hands it the plan itself.
func TestAdminPendingFixFinishesARelayThatIsBeingTurnedOff(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OPENBOX_HOME", filepath.Join(home, ".openbox"))
	if _, err := activation.WriteAdminPlan(home, activation.AdminPlan{ID: "p1", Purpose: activation.AdminPurposeDeactivate,
		Ops: []activation.AdminOp{{Kind: activation.AdminOpRestoreScope, Args: map[string]string{"service": "Wi-Fi"}}}}); err != nil {
		t.Fatal(err)
	}
	// A pause or an uninstall has its own way to finish.
	if got := adminPendingFix(home, "p1", nil, time.Now()); got != nil {
		t.Fatalf("relay not turned off: fix = %+v, want none", got)
	}
	if err := writeRelayConsent(relayDeclined); err != nil {
		t.Fatal(err)
	}
	for _, tools := range [][]string{nil, {"claude-code"}} {
		got := adminPendingFix(home, "p1", tools, time.Now())
		if got == nil || got.PlanPath != "" || !got.NeedsAdmin || strings.Join(got.Argv, " ") != "openbox relay disable --json" {
			t.Fatalf("tools %v: fix = %+v, want relay disable and no plan", tools, got)
		}
	}
}

func toStrings(v []any) []string {
	out := make([]string, len(v))
	for i, s := range v {
		out[i] = s.(string)
	}
	return out
}

// Every fix doctor offers is a command the CLI accepts: none of them ends
// in a usage error when the app runs it as given.
func TestDoctorJSONFixesAreValidCommands(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")

	for _, argv := range [][]string{
		initFixArgv("claude-code"),
	} {
		a, out, errb := standaloneTestApp(t)
		a.newPrompt = a.machinePrompt
		a.stdin = strings.NewReader("")
		if code := a.run(argv[1:]); code == exitUsage {
			t.Errorf("%v: usage error; stdout=%s stderr=%s", argv, out, errb)
		}
	}
}
