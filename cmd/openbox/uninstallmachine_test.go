package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUninstallMachineModeRemovesOnlyOnConfirmTrue(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	for _, body := range []string{``, `{}`, `{"confirm":false}`} {
		a, out, errb := testApp(nil)
		a.newPrompt = a.machinePrompt
		a.stdin = strings.NewReader(body)
		if code := a.run([]string{"uninstall", "--json"}); code != exitOK {
			t.Fatalf("%q: exit = %d; stderr=%s", body, code, errb)
		}
		res := terminalEvent(t, requireMachineLines(t, out.String()))
		if res["ok"] != true || res["changed"] != false {
			t.Fatalf("%q: terminal = %v", body, res)
		}
		if !registeredOrStandalone(t, "claude-code") {
			t.Fatalf("%q: an unconfirmed uninstall removed the install", body)
		}
	}

	a, out, errb := testApp(nil)
	a.newPrompt = a.machinePrompt
	a.stdin = strings.NewReader(`{"confirm":true}`)
	if code := a.run([]string{"uninstall", "--json"}); code != exitOK {
		t.Fatalf("confirmed: exit = %d; stderr=%s", code, errb)
	}
	docs := requireMachineLines(t, out.String())
	res := terminalEvent(t, docs)
	if res["ok"] != true || res["changed"] != true || res["pending_admin"] != false {
		t.Fatalf("terminal = %v", res)
	}
	var report []string
	for _, step := range eventsNamed(docs, "step") {
		if step["name"] == "not reached" || step["name"] == "not removed" {
			detail, _ := step["detail"].(string)
			report = append(report, detail)
		}
	}
	if len(report) != 3 ||
		!strings.Contains(report[0], "commit trailers") || !strings.HasSuffix(report[0], "repository's history.") ||
		!strings.Contains(report[1], "FAILED HOOK") || !strings.Contains(report[1], "`openbox uninstall` from each affected project") ||
		!strings.Contains(report[2], "`openbox hook git install`") || !strings.HasSuffix(report[2], "optional.") {
		t.Fatalf("incomplete uninstall report steps: %q", report)
	}
	if registeredOrStandalone(t, "claude-code") {
		t.Fatal("a confirmed uninstall left the install")
	}
}

func TestUninstallMachineModeRefusesInsideAGovernedAgentSession(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	for _, m := range governedSessionMarkers {
		a, out, _ := testApp(map[string]string{m: "1"})
		a.newPrompt = a.machinePrompt
		a.stdin = strings.NewReader(`{"confirm":true}`)
		if code := a.run([]string{"uninstall", "--json"}); code == exitOK {
			t.Fatalf("%s: uninstall succeeded inside a governed session", m)
		}
		res := terminalEvent(t, requireMachineLines(t, out.String()))
		if res["code"] != "governed_session" || res["marker"] != m {
			t.Fatalf("%s: terminal = %v", m, res)
		}
		if !registeredOrStandalone(t, "claude-code") {
			t.Fatalf("%s: a refused uninstall removed the install", m)
		}
	}
}

func TestUninstallMachineModeRejectsYes(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	a, out, _ := testApp(nil)
	a.newPrompt = a.machinePrompt
	a.stdin = strings.NewReader(`{"confirm":true}`)
	if code := a.run([]string{"uninstall", "--yes", "--json"}); code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if res := terminalEvent(t, requireMachineLines(t, out.String())); res["event"] != "error" {
		t.Fatalf("terminal = %v", res)
	}
	if !registeredOrStandalone(t, "claude-code") {
		t.Fatal("--yes with --json removed the install")
	}
}

func TestUninstallMachineModePurgeHomeRequiresConfirmationThenRemovesIt(t *testing.T) {
	home, _ := runStandaloneInit(t, "claude-code")
	unknown := filepath.Join(home, "desktop-only-unknown-file")
	writeFile(t, unknown, "remove me")

	a, out, errb := testApp(nil)
	a.newPrompt = a.machinePrompt
	a.stdin = strings.NewReader(`{"confirm":false}`)
	if code := a.run([]string{"uninstall", "--purge-home", "--json"}); code != exitOK {
		t.Fatalf("declined purge: exit = %d; stderr=%s", code, errb)
	}
	if res := terminalEvent(t, requireMachineLines(t, out.String())); res["changed"] != false {
		t.Fatalf("declined purge terminal = %v", res)
	}
	if _, err := os.Stat(unknown); err != nil {
		t.Fatalf("declining machine confirmation changed the purge target: %v", err)
	}

	b, second, secondErr := testApp(nil)
	b.newPrompt = b.machinePrompt
	b.stdin = strings.NewReader(`{"confirm":true}`)
	if code := b.run([]string{"uninstall", "--purge-home", "--json"}); code != exitOK {
		t.Fatalf("confirmed purge: exit = %d; stderr=%s", code, secondErr)
	}
	if res := terminalEvent(t, requireMachineLines(t, second.String())); res["changed"] != true {
		t.Fatalf("confirmed purge terminal = %v", res)
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Fatalf("confirmed machine purge left the OpenBox home at %s (stat err %v)", home, err)
	}
}
