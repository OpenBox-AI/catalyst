package main

import (
	"os"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devinit"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// pipeStdin is the app's stdin: a pipe carrying body, then closed.
func pipeStdin(t *testing.T, body string) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(body); err != nil {
		t.Fatal(err)
	}
	w.Close()
	t.Cleanup(func() { r.Close() })
	return r
}

func followUpKinds(res map[string]any) []string {
	var kinds []string
	list, _ := res["follow_up"].([]any)
	for _, f := range list {
		if m, ok := f.(map[string]any); ok {
			kinds = append(kinds, m["kind"].(string))
		}
	}
	return kinds
}

func machineStandaloneInit(t *testing.T, tool string) map[string]any {
	t.Helper()
	a, out, errb := standaloneTestApp(t)
	a.newPrompt = a.machinePrompt
	a.stdin = pipeStdin(t, "")
	if code := a.run([]string{"init", "--provider", tool, "--standalone", "--json"}); code != exitOK {
		t.Fatalf("%s: exit = %d; stderr=%s", tool, code, errb)
	}
	docs := requireMachineLines(t, out.String())
	steps := eventsNamed(docs, "step")
	if len(steps) == 0 {
		t.Fatalf("%s: no step events", tool)
	}
	for _, s := range steps {
		switch s["status"] {
		case "done", "skipped", "failed", "needs_admin", "needs_user":
		default:
			t.Errorf("%s: step %v has an unknown status", tool, s)
		}
	}
	res := terminalEvent(t, docs)
	if res["ok"] != true {
		t.Fatalf("%s: terminal = %v", tool, res)
	}
	if _, ok := res["follow_up"].([]any); !ok {
		t.Fatalf("%s: result has no follow_up array: %v", tool, res)
	}
	return res
}

func TestInitMachineStandaloneReportsStepsAndResult(t *testing.T) {
	isolateStandaloneHome(t)
	res := machineStandaloneInit(t, "claude-code")
	if kinds := followUpKinds(res); len(kinds) != 0 {
		t.Fatalf("claude-code follow-ups = %v, want none", kinds)
	}
}

func TestInitMachineCloudEnrolsWithTheStoredLogin(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	seedStoredLogin(t)
	clearAgentEnv(t)
	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	a, out, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = a.machinePrompt
	a.stdin = pipeStdin(t, "{}")
	if code := a.run([]string{"init", "--provider", "claude-code", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	if reg.creates != 1 {
		t.Fatalf("creates = %d, want 1", reg.creates)
	}
	docs := requireMachineLines(t, out.String())
	if res := terminalEvent(t, docs); res["ok"] != true {
		t.Fatalf("terminal = %v", res)
	}
	if len(eventsNamed(docs, "step")) == 0 {
		t.Fatal("no step events")
	}
}

func TestInitStandaloneMachineModeRefusesInsideAGovernedAgentSession(t *testing.T) {
	home := isolateStandaloneHome(t)
	cfg := home + "/claude-code/dev.json"
	if err := devconfig.WriteConfig(cfg, devconfig.Update{AgentID: "a-1", Mode: devconfig.ModeCloud}); err != nil {
		t.Fatal(err)
	}
	a, out, _ := standaloneTestApp(t)
	a.getenv = func(k string) string {
		if k == "CLAUDECODE" {
			return "1"
		}
		return ""
	}
	a.newPrompt = a.machinePrompt
	a.stdin = pipeStdin(t, `{"confirm":true}`)
	if code := a.run([]string{"init", "--provider", "claude-code", "--standalone", "--json"}); code == exitOK {
		t.Fatal("leaving the organization succeeded inside a governed session")
	}
	if res := terminalEvent(t, requireMachineLines(t, out.String())); res["code"] != "governed_session" {
		t.Fatalf("terminal = %v", res)
	}
	if got := modeOf(t, home, "claude-code"); got != devconfig.ModeCloud {
		t.Fatalf("mode = %q, want it left cloud", got)
	}

	a, out, errb := standaloneTestApp(t)
	a.newPrompt = a.machinePrompt
	a.stdin = pipeStdin(t, `{"confirm":true}`)
	if code := a.run([]string{"init", "--provider", "claude-code", "--standalone", "--json"}); code != exitOK {
		t.Fatalf("confirmed from the app: exit = %d; stderr=%s", code, errb)
	}
	terminalEvent(t, requireMachineLines(t, out.String()))
	if got := modeOf(t, home, "claude-code"); got != devconfig.ModeStandalone {
		t.Fatalf("mode = %q, want standalone", got)
	}
}

// No verb the app runs waits on a terminal: stdin is a closed pipe and every
// run still finishes with exactly one result.
func TestMachineModeNeverNeedsTerminal(t *testing.T) {
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			isolateStandaloneHome(t)
			if tool == string(provider.Muse) {
				withMuseRunner(t, museVersion("1.4.0"))
			}
			a, out, errb := standaloneTestApp(t)
			a.newPrompt = a.machinePrompt
			a.stdin = pipeStdin(t, "")
			if code := a.run([]string{"init", "--provider", tool, "--standalone", "--json"}); code != exitOK {
				t.Fatalf("exit = %d; stderr=%s", code, errb)
			}
			res := terminalEvent(t, requireMachineLines(t, out.String()))
			if res["ok"] != true {
				t.Fatalf("terminal = %v", res)
			}
			if strings.Contains(errb.String(), "interactive terminal") {
				t.Fatalf("a machine run asked for a terminal: %s", errb)
			}
		})
	}
}
