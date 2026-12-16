package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
)

// developerTerminal is the developer at their own terminal, giving answers
// in order.
func developerTerminal(answers ...string) func() (prompt.Prompter, error) {
	return func() (prompt.Prompter, error) { return &prompt.Scripted{Answers: answers}, nil }
}

// uninstallAtTerminal runs `openbox uninstall --yes` as the developer would.
func uninstallAtTerminal(a *app, args ...string) int {
	a.newPrompt = developerTerminal()
	return a.runUninstall(append([]string{"--yes"}, args...))
}

// Uninstall refuses without a terminal, even with --yes; nothing is removed.
func TestUninstallNeedsATerminal(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	for _, args := range [][]string{{"uninstall"}, {"uninstall", "--yes"}} {
		a, _, errb := testApp(nil)
		if code := a.run(args); code == exitOK {
			t.Fatalf("%v without a terminal succeeded", args)
		}
		if !strings.Contains(errb.String(), "interactive terminal") {
			t.Fatalf("%v: stderr = %s", args, errb)
		}
	}
	if !registeredOrStandalone(t, "claude-code") {
		t.Fatal("a refused uninstall removed the install")
	}
}

// At a terminal, uninstall asks first; a no changes nothing.
func TestUninstallAsksAtATerminal(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	a, out, errb := testApp(nil)
	a.newPrompt = developerTerminal("n")
	if code := a.run([]string{"uninstall"}); code != exitOK || !strings.Contains(out.String(), "Nothing was changed") {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, out, errb)
	}
	if !registeredOrStandalone(t, "claude-code") {
		t.Fatal("a declined uninstall removed the install")
	}
}

// init --standalone needs a terminal; over a registered cloud install it also
// asks, and --yes skips only the question.
func TestInitStandaloneNeedsATerminalAndAsksBeforeLeavingCloud(t *testing.T) {
	home := isolateStandaloneHome(t)
	a, _, errb := standaloneTestApp(t)
	a.newPrompt = noTerminal(t)
	if code := a.run([]string{"init", "--provider", "claude-code", "--standalone", "--yes"}); code == exitOK ||
		!strings.Contains(errb.String(), "interactive terminal") {
		t.Fatalf("no terminal: exit=%d stderr=%s", code, errb)
	}
	if fileExists(filepath.Join(home, "claude-code", "dev.json")) {
		t.Fatal("a refused init wrote dev.json")
	}

	cfg := filepath.Join(home, "claude-code", "dev.json")
	if err := devconfig.WriteConfig(cfg, devconfig.Update{AgentID: "a-1", Mode: devconfig.ModeCloud}); err != nil {
		t.Fatal(err)
	}
	a, out, _ := standaloneTestApp(t)
	a.newPrompt = developerTerminal("n")
	if code := a.run([]string{"init", "--provider", "claude-code", "--standalone"}); code != exitOK ||
		!strings.Contains(out.String(), "Nothing was changed") {
		t.Fatalf("declined: exit=%d stdout=%s", code, out)
	}
	if got := modeOf(t, home, "claude-code"); got != devconfig.ModeCloud {
		t.Fatalf("a declined switch changed the mode to %q", got)
	}
	a, _, errb = standaloneTestApp(t)
	a.newPrompt = developerTerminal() // --yes: no question is asked
	if code := a.run([]string{"init", "--provider", "claude-code", "--standalone", "--yes"}); code != exitOK {
		t.Fatalf("--yes at a terminal: exit=%d stderr=%s", code, errb)
	}
	if got := modeOf(t, home, "claude-code"); got != devconfig.ModeStandalone {
		t.Fatalf("mode = %q, want standalone", got)
	}
}

func registeredOrStandalone(t *testing.T, tool string) bool {
	t.Helper()
	p, err := devconfig.DevConfigPathFor(tool)
	if err != nil {
		t.Fatal(err)
	}
	_, err = devconfig.Load(p)
	return err == nil && fileExists(p)
}

// Without a terminal, standalone setup is refused in one short line about the
// terminal, with none of the cloud login's non-interactive options.
func TestInitStandaloneRefusalWithoutATerminalIsShort(t *testing.T) {
	isolateStandaloneHome(t)
	a, _, errb := standaloneTestApp(t)
	a.newPrompt = func() (prompt.Prompter, error) { return nil, prompt.RequireTerminal(nil) }
	if code := a.run([]string{"init", "--provider", "claude-code", "--standalone"}); code == exitOK {
		t.Fatal("init --standalone ran without a terminal")
	}
	msg := strings.TrimSpace(errb.String())
	if strings.Count(msg, "\n") != 0 || !strings.Contains(msg, "interactive terminal") {
		t.Fatalf("refusal is not one line about the terminal:\n%s", msg)
	}
	for _, cloud := range []string{"openbox auth", "OPENBOX_API_KEY", "OPENBOX_WORKLOAD_PRIVATE_KEY", "browser"} {
		if strings.Contains(msg, cloud) {
			t.Errorf("standalone refusal mentions %q:\n%s", cloud, msg)
		}
	}
}

// An unknown provider is refused with the supported ones named.
func TestInitStandaloneUnknownProviderNamesTheSupportedOnes(t *testing.T) {
	isolateStandaloneHome(t)
	a, _, errb := standaloneTestApp(t)
	if code := a.run([]string{"init", "--provider", "cursor", "--standalone"}); code == exitOK {
		t.Fatal("init accepted an unknown provider")
	}
	for _, want := range []string{`unknown provider: "cursor"`, "claude-code", "codex", "muse"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("refusal lacks %q: %s", want, errb)
		}
	}
}
