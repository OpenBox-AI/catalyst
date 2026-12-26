package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
)

// terminalEvent is the one result or error that ends a machine-mode run.
func terminalEvent(t *testing.T, docs []map[string]any) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, d := range docs {
		if d["event"] == "result" || d["event"] == "error" {
			found = append(found, d)
		}
	}
	if len(found) != 1 || docs[len(docs)-1]["event"] != found[0]["event"] {
		t.Fatalf("want exactly one terminal result/error, last; got %v", docs)
	}
	return found[0]
}

func eventsNamed(docs []map[string]any, name string) []map[string]any {
	var out []map[string]any
	for _, d := range docs {
		if d["event"] == name {
			out = append(out, d)
		}
	}
	return out
}

func TestAuthMachineSavesTheLoginWithoutATerminal(t *testing.T) {
	isolateHome(t)
	a, out, errb := testApp(nil)
	a.newPrompt = a.machinePrompt
	a.stdin = strings.NewReader(`{"backend_url":"","core_url":"","organization":"` + testOrgAlias + `"}`)
	if code := a.run([]string{"auth", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	docs := requireMachineLines(t, out.String())
	saved := eventsNamed(docs, "saved_login")
	if len(saved) != 1 || saved[0]["organization"] != testOrgAlias ||
		saved[0]["backend_url"] != devconfig.DefaultBackendURL || saved[0]["core_url"] != devconfig.DefaultBaseURL {
		t.Fatalf("saved_login = %v", saved)
	}
	if res := terminalEvent(t, docs); res["event"] != "result" || res["ok"] != true {
		t.Fatalf("terminal = %v", res)
	}
	all := out.String() + errb.String()
	if strings.Contains(all, testRefresh1) || strings.Contains(all, testBearer) {
		t.Fatal("a token reached the output")
	}
	if !strings.Contains(errb.String(), "logged in as") {
		t.Errorf("the human report did not go to stderr: %s", errb)
	}
}

// The app shows the device code and the browser URL itself: in machine mode
// the login reports them as events on stdout and writes its text to stderr.
func TestAuthMachineLoginConfigSendsEvents(t *testing.T) {
	a, out, _ := testApp(nil)
	a.enterMachineMode()
	c := a.loginConfig(&devicelogin.Discovery{}, http.DefaultClient, "acme")
	if c.Events == nil || c.Out != a.stderr {
		t.Fatalf("machine config: events=%v out=%v", c.Events != nil, c.Out)
	}
	c.Events("device_code", map[string]any{"user_code": "WXYZ-ABCD"})
	docs := requireMachineLines(t, out.String())
	if docs[0]["event"] != "device_code" || docs[0]["user_code"] != "WXYZ-ABCD" {
		t.Fatalf("event = %v", docs[0])
	}

	b, _, _ := testApp(nil)
	c = b.loginConfig(&devicelogin.Discovery{}, http.DefaultClient, "acme")
	if c.Events != nil || c.Out != os.Stdout || c.Stdin != os.Stdin {
		t.Fatal("terminal config changed")
	}
}

func TestAuthMachineLoginLinksEachAgent(t *testing.T) {
	a, out, errb := testApp(nil)
	a.enterMachineMode()
	code := a.claimAgents(context.Background(), loginDeps{
		agents: func() []registeredAgent { return []registeredAgent{{tool: "claude-code", agentID: "a-1"}} },
		login:  func(context.Context) (string, error) { return "user-jwt", nil },
		nonce:  func(context.Context, string) (string, error) { return "n", nil },
		claim:  func(context.Context, string, string, string) error { return nil },
	})
	if code = a.finishMachine(code); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	docs := requireMachineLines(t, out.String())
	linked := eventsNamed(docs, "linked_agent")
	if len(linked) != 1 || linked[0]["provider"] != "claude-code" || linked[0]["agent_id"] != "a-1" {
		t.Fatalf("linked_agent = %v", linked)
	}
	if res := terminalEvent(t, docs); res["ok"] != true {
		t.Fatalf("terminal = %v", res)
	}
	if strings.Contains(out.String(), "user-jwt") {
		t.Fatal("the sign-in token reached stdout")
	}
}

func TestAuthMachineModeRefusesInsideAGovernedAgentSession(t *testing.T) {
	isolateHome(t)
	a, out, errb := testApp(map[string]string{"CODEX_THREAD_ID": "th-1"})
	a.newPrompt = a.machinePrompt
	a.newLogin = func(context.Context, string, string) (*devicelogin.Result, error) {
		t.Fatal("a refused auth reached the login")
		return nil, nil
	}
	a.stdin = strings.NewReader(`{"backend_url":"","core_url":"","organization":"acme"}`)
	if code := a.run([]string{"auth", "--json"}); code == exitOK {
		t.Fatalf("auth inside a governed session succeeded; stderr=%s", errb)
	}
	res := terminalEvent(t, requireMachineLines(t, out.String()))
	if res["code"] != "governed_session" || res["marker"] != "CODEX_THREAD_ID" {
		t.Fatalf("terminal = %v", res)
	}
	loginFile, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(loginFile); !os.IsNotExist(err) {
		t.Fatal("a refused auth wrote the login file")
	}
}

func TestAuthTerminalModeOutputUnchanged(t *testing.T) {
	isolateHome(t)
	a, out, errb := testApp(nil)
	scriptedAuth(t, a, "", "", testOrgAlias)
	if code := a.run([]string{"auth"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	if !strings.Contains(out.String(), "logged in as") || bytes.HasPrefix(out.Bytes(), []byte("{")) {
		t.Fatalf("terminal output changed: %s", out)
	}
}

// The app is told the save has started before anything is written, so it can stop offering
// Cancel there; the saved_login event still follows.
func TestAuthMachineSaysWhenSavingStarts(t *testing.T) {
	isolateHome(t)
	a, out, errb := testApp(nil)
	a.newPrompt = a.machinePrompt
	a.stdin = strings.NewReader(`{"backend_url":"","core_url":"","organization":"` + testOrgAlias + `"}`)
	if code := a.run([]string{"auth", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	var order []string
	for _, d := range requireMachineLines(t, out.String()) {
		if e, _ := d["event"].(string); e == "saving_login" || e == "saved_login" {
			order = append(order, e)
		}
	}
	if strings.Join(order, ",") != "saving_login,saved_login" {
		t.Fatalf("events = %v", order)
	}
}
