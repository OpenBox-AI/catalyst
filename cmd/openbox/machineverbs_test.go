package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestVersionJSONIsVersioned(t *testing.T) {
	a, out, _ := testApp(nil)
	if code := a.run([]string{"version", "--json"}); code != exitOK {
		t.Fatal("version --json failed")
	}
	doc := requireMachineLines(t, out.String())[0]
	if doc["version"] == nil || doc["os"] == nil || doc["arch"] == nil {
		t.Fatalf("version = %v", doc)
	}
}

func TestLMSStatusJSONReportsUnavailableWithExitZero(t *testing.T) {
	providerFixture(t, modelState(lms.Claude, lms.CodeModelNotReady, "run claude auth login"))
	a, out, errb := testApp(nil)
	if code := a.run([]string{"lms", "status", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	doc := requireMachineLines(t, out.String())[0]
	if doc["available"] != false || len(doc["providers"].([]any)) != 1 {
		t.Fatalf("status = %v", doc)
	}
	a, _, _ = testApp(nil)
	if code := a.run([]string{"lms", "status"}); code != exitError {
		t.Fatalf("text mode exit = %d, want %d", code, exitError)
	}
}

func TestSafetyReportJSONRightAfterTheVerb(t *testing.T) {
	home := todayHome(t)
	todayBusyDay(t, home)
	var out, errb bytes.Buffer
	if code := safetyReportMain([]string{"--json", "S-1", "false-alarm", "my", "reason"}, &out, &errb, todayNow); code == exitOK {
		t.Fatal("an unknown display id was accepted")
	}
	if strings.Contains(errb.String(), `"--json"`) {
		t.Fatalf("--json was read as an argument: %s", errb.String())
	}
	if res := terminalEvent(t, requireMachineLines(t, out.String())); res["event"] != "error" {
		t.Fatalf("terminal = %v", res)
	}
}
