package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
)

func withEngineSourceCheck(t *testing.T, err error) {
	t.Helper()
	prev := engineSourceCheckFn
	engineSourceCheckFn = func(string) error { return err }
	t.Cleanup(func() { engineSourceCheckFn = prev })
}

// lastMachineEvent is the final JSON event a machine-mode run printed.
func lastMachineEvent(t *testing.T, out string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var doc map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &doc); err != nil {
		t.Fatalf("last line is not a JSON event: %v\n%s", err, out)
	}
	return doc
}

// Setup's first step installs every chosen agent's hooks with one
// administrator prompt, and the init that setup runs afterwards finds them
// current and asks for none.
func TestAdminHooksPlanInstallsEveryChosenAgentInOnePrompt(t *testing.T) {
	isolateStandaloneHome(t)
	isolateManaged(t)
	withEngineSourceCheck(t, nil)
	prompts := countElevations(t)
	a, out, errb := standaloneTestApp(t)
	if code := a.run([]string{adminHooksPlanCommand, "--providers", "claude-code,codex", "--json"}); code != exitOK {
		t.Fatalf("exit %d:\n%s\n%s", code, out, errb)
	}
	if *prompts != 1 {
		t.Fatalf("administrator prompts = %d, want 1", *prompts)
	}
	for _, tool := range []string{"claude-code", "codex"} {
		if raw := managedDoc(t, tool); !providers.ManagedHooksInstalled(tool, raw, "") {
			t.Errorf("%s's managed file does not hold OpenBox's hooks:\n%s", tool, raw)
		}
	}
	for _, tool := range []string{"claude-code", "codex"} {
		initStandalone(t, tool)
	}
	if *prompts != 1 {
		t.Errorf("init prompted again after the first step: %d prompts", *prompts)
	}
	// Nothing left to change: a second run asks for nothing.
	a2, out2, _ := standaloneTestApp(t)
	if code := a2.run([]string{adminHooksPlanCommand, "--providers", "claude-code,codex", "--json"}); code != exitOK {
		t.Fatalf("second run exit %d:\n%s", code, out2)
	}
	if *prompts != 1 {
		t.Errorf("an up-to-date install prompted again: %d prompts", *prompts)
	}
	if got := lastMachineEvent(t, out2.String())["needs_admin"]; got != false {
		t.Errorf("needs_admin = %v, want false", got)
	}
}

// The desktop app raises the plan itself: without a terminal the step is
// left pending with the plan, as init leaves its own.
func TestAdminHooksPlanLeavesThePlanForTheApp(t *testing.T) {
	isolateStandaloneHome(t)
	isolateManaged(t)
	withEngineSourceCheck(t, nil)
	withElevation(t, elevationNeedsApp)
	a, out, errb := standaloneTestApp(t)
	if code := a.run([]string{adminHooksPlanCommand, "--providers", "claude-code", "--json"}); code != exitOK {
		t.Fatalf("exit %d:\n%s\n%s", code, out, errb)
	}
	var plan string
	for _, line := range strings.Split(out.String(), "\n") {
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if ev["event"] == "step" && ev["name"] == "managed_hooks" && ev["status"] == "needs_admin" {
			plan, _ = ev["plan"].(string)
		}
	}
	if plan == "" {
		t.Fatalf("no managed_hooks needs_admin step:\n%s", out)
	}
	ap, err := activation.LoadOwnAdminPlan(plan, a.homeDir())
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, op := range ap.Ops {
		kinds = append(kinds, op.Kind)
	}
	if ap.Purpose != activation.AdminPurposeInstallHooks || !strings.Contains(strings.Join(kinds, ","), activation.ManagedHookOp("claude-code", false)) {
		t.Errorf("plan = %s %v", ap.Purpose, kinds)
	}
	if got := lastMachineEvent(t, out.String())["needs_admin"]; got != true {
		t.Errorf("needs_admin = %v, want true", got)
	}
}

// An engine the elevated step would refuse is reported before any plan is
// written, so the developer is never asked for a password that cannot work.
func TestAdminHooksPlanRefusesAnUnsignedEngineBeforeThePrompt(t *testing.T) {
	isolateStandaloneHome(t)
	isolateManaged(t)
	if runtime.GOOS != "darwin" {
		t.Skip("the engine's signature is checked on macOS")
	}
	withEngineSourceCheck(t, errors.New("/x/openbox is not signed with the hardened runtime (codesign -o runtime)"))
	prompts := countElevations(t)
	a, out, errb := standaloneTestApp(t)
	code := a.run([]string{adminHooksPlanCommand, "--providers", "claude-code", "--json"})
	{
		if code == exitOK {
			t.Fatalf("an unsigned engine passed:\n%s", out)
		}
		ev := lastMachineEvent(t, out.String())
		if ev["event"] != "error" || ev["code"] != errCodeEngineSignature {
			t.Errorf("event = %v, want error %s", ev, errCodeEngineSignature)
		}
		if !strings.Contains(errb.String(), "Nothing was changed") {
			t.Errorf("message lacks Nothing was changed:\n%s", errb)
		}
		if *prompts != 0 {
			t.Errorf("prompted %d times", *prompts)
		}
		if plans, _ := filepath.Glob(filepath.Join(activation.AdminDir(a.homeDir()), "plan-*.json")); len(plans) != 0 {
			t.Errorf("plans written: %v", plans)
		}
		if _, err := os.Stat(devconfig.ManagedHooksFileHere("claude-code").Path); !os.IsNotExist(err) {
			t.Errorf("managed file written: %v", err)
		}
	}
}

// A prompt this command raised itself (Windows) and the developer declined is
// reported as cancelled, and an account that cannot elevate as not_admin, so
// the app words neither as a failure. The message and exit stay those of the
// terminal's error line, and nothing is left behind.
func TestAdminHooksPlanCodesARefusedPrompt(t *testing.T) {
	for _, tc := range []struct {
		outcome elevation
		code    string
		text    string
	}{
		{elevationDeclined, errCodeCancelled, "the administrator step was declined, so OpenBox's hooks were not installed for claude-code. Nothing was changed"},
		{elevationNotAdmin, errCodeNotAdmin, "installing OpenBox's hooks for claude-code needs an administrator"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			isolateStandaloneHome(t)
			isolateManaged(t)
			withEngineSourceCheck(t, nil)
			withElevation(t, tc.outcome)
			a, out, errb := standaloneTestApp(t)
			if code := a.run([]string{adminHooksPlanCommand, "--providers", "claude-code", "--json"}); code != exitError {
				t.Fatalf("exit %d, want %d:\n%s", code, exitError, out)
			}
			ev := lastMachineEvent(t, out.String())
			msg, _ := ev["message"].(string)
			if ev["event"] != "error" || ev["code"] != tc.code || !strings.HasPrefix(msg, tc.text) {
				t.Errorf("event = %v, want error %s %q", ev, tc.code, tc.text)
			}
			if want := "error: " + msg + "\n"; errb.String() != want {
				t.Errorf("stderr = %q, want %q", errb.String(), want)
			}
			if plans, _ := filepath.Glob(filepath.Join(activation.AdminDir(a.homeDir()), "plan-*.json")); len(plans) != 0 {
				t.Errorf("plans left: %v", plans)
			}
		})
	}
}

// At a terminal the refusal is the same error line as before, with no event.
func TestDeclinedInitPrintsOnlyTheErrorLine(t *testing.T) {
	isolateStandaloneHome(t)
	isolateManaged(t)
	withElevation(t, elevationDeclined)
	a, out, errb := standaloneTestApp(t)
	if code := a.run([]string{"init", "--provider", "codex", "--standalone"}); code != exitError {
		t.Fatalf("exit %d, want %d", code, exitError)
	}
	want := "error: the administrator step was declined, so OpenBox's hooks were not installed for codex. " +
		"Nothing was changed; anything installed before keeps working. Run the same command again to retry\n"
	if !strings.Contains(errb.String(), want) || strings.Contains(out.String(), `"event"`) {
		t.Errorf("stdout = %q\nstderr = %q", out, errb)
	}
}

func TestAdminHooksPlanRejectsUnknownAgents(t *testing.T) {
	for _, list := range []string{"", ",", "claude-code,notepad"} {
		isolateStandaloneHome(t)
		isolateManaged(t)
		a, out, _ := standaloneTestApp(t)
		if code := a.run([]string{adminHooksPlanCommand, "--providers", list, "--json"}); code == exitOK {
			t.Errorf("%q accepted", list)
			continue
		}
		if ev := lastMachineEvent(t, out.String()); ev["code"] != errCodeBadProviders {
			t.Errorf("%q: event = %v", list, ev)
		}
	}
}
