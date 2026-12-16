package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// fakeConfirm stands in for the system's confirmation, the macOS prompt and
// the Windows approval service's consent window alike: it records each reason
// and answers with err (nil is a confirmation). No test reaches the real one.
func fakeConfirm(t *testing.T, err error) *[]string {
	t.Helper()
	var reasons []string
	origMac, origService := confirmOutOfBand, serviceConsentFn
	confirmOutOfBand = func(_ io.Writer, reason string) error {
		reasons = append(reasons, reason)
		return err
	}
	serviceConsentFn = func(reason string) error {
		reasons = append(reasons, reason)
		return err
	}
	t.Cleanup(func() { confirmOutOfBand, serviceConsentFn = origMac, origService })
	return &reasons
}

// safetyRun runs show, preset, set or report on buffers, past the
// dispatcher's agent-session check, which has its own test.
func safetyRun(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	var code int
	if args[0] == "report" {
		code = safetyReportMain(args[1:], &out, &errb, todayNow)
	} else {
		code = safetySettingsMain(args, &out, &errb)
	}
	return code, out.String(), errb.String()
}

func resolvedSafety(t *testing.T, home string) settings.Settings {
	t.Helper()
	s, err := settings.Resolve(store.Dir(home))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// In an agent's shell the CLI refuses every safety change by itself, as it
// refuses uninstall; only show stays open.
func TestSafetyChangesAreRefusedInsideAnAgentSession(t *testing.T) {
	home := isolateHome(t)
	reasons := fakeConfirm(t, nil)
	t.Setenv("CLAUDECODE", "1")
	for _, args := range [][]string{
		{"set", "personal_data", "off"},
		{"preset", "relaxed"},
		{"report", "0123456789abcdef", "false-alarm", "agent"},
	} {
		var errb bytes.Buffer
		if code := safetyDispatch(args, &errb); code == exitOK || !strings.Contains(errb.String(), "governed agent session (CLAUDECODE is set)") {
			t.Errorf("safety %v inside an agent session: exit %d, stderr %q", args, code, errb.String())
		}
	}
	if s := resolvedSafety(t, home); s.Preset != settings.DefaultPreset || s.FileState != settings.FileMissing {
		t.Fatalf("a refused change wrote settings: preset %s, file %s", s.Preset, s.FileState)
	}
	if len(*reasons) != 0 {
		t.Fatalf("a refused change still asked for confirmation: %q", *reasons)
	}
	var out, errb bytes.Buffer
	if code := safetySettingsMain([]string{"show"}, &out, &errb); code != exitOK {
		t.Fatalf("safety show inside an agent session: exit %d, %s", code, errb.String())
	}
}

// A safety change that protects less takes effect only once the developer
// confirms it in the system prompt; one that protects more needs nothing.
func TestSafetyWeakeningNeedsTheOutOfBandConfirmation(t *testing.T) {
	home := isolateHome(t)
	declined := fakeConfirm(t, errNotConfirmed)
	code, _, errb := safetyRun("preset", "relaxed")
	if code == exitOK || !strings.Contains(errb, "was not confirmed in the macOS prompt") {
		t.Fatalf("declined preset: exit %d, stderr %q", code, errb)
	}
	if got := resolvedSafety(t, home).Preset; got != settings.DefaultPreset {
		t.Fatalf("a declined preset change took effect: %s", got)
	}
	if len(*declined) != 1 || !strings.Contains((*declined)[0], "preset: recommended to relaxed") {
		t.Fatalf("prompt reasons = %q", *declined)
	}

	confirmed := fakeConfirm(t, nil)
	for _, step := range []struct {
		args    []string
		prompts int
	}{
		{[]string{"preset", "relaxed"}, 1},                            // lower: asks
		{[]string{"preset", "lockdown"}, 1},                           // higher: does not
		{[]string{"set", "personal_data", "monitor"}, 2},              // lower than lockdown's enforce
		{[]string{"set", "personal_data", "enforce"}, 2},              // back up
		{[]string{"set", "secret_in_tool_call", settings.Enforce}, 2}, // already enforce
	} {
		if code, _, errb := safetyRun(step.args...); code != exitOK {
			t.Fatalf("%v: exit %d, %s", step.args, code, errb)
		}
		if len(*confirmed) != step.prompts {
			t.Fatalf("after %v: %d prompts (%q), want %d", step.args, len(*confirmed), *confirmed, step.prompts)
		}
	}
	if s := resolvedSafety(t, home); s.Preset != "lockdown" || s.Mode("personal_data") != settings.Enforce {
		t.Fatalf("settings = preset %s, personal_data %s", s.Preset, s.Mode("personal_data"))
	}

	// A prompt that cannot be shown refuses the change too.
	fakeConfirm(t, os.ErrPermission)
	if code, _, errb := safetyRun("preset", "relaxed"); code == exitOK || !strings.Contains(errb, "could not be shown") {
		t.Fatalf("no prompt: exit %d, %q", code, errb)
	}
}

// A report changes how a rule is tuned: the developer confirms it.
func TestSafetyReportNeedsTheOutOfBandConfirmation(t *testing.T) {
	home := todayHome(t)
	_, id := safetyReportBlock(t, home, "sess-1")
	reasons := fakeConfirm(t, errNotConfirmed)
	if code, _, errOut := safetyReportRun(t, home, id, "false-alarm", "agent"); code == exitOK || !strings.Contains(errOut, "not confirmed") {
		t.Fatalf("declined report: exit %d, %s", code, errOut)
	}
	if recs := safetyReportFindings(t, home); len(recs) != 1 {
		t.Fatalf("a declined report was recorded: %d findings", len(recs))
	}
	if len(*reasons) != 1 || !strings.Contains((*reasons)[0], "as a false alarm") {
		t.Fatalf("prompt reasons = %q", *reasons)
	}
	fakeConfirm(t, nil)
	if code, _, errOut := safetyReportRun(t, home, id, "false-alarm", "agent"); code != exitOK {
		t.Fatalf("confirmed report: exit %d, %s", code, errOut)
	}
}

// The agent cannot release its own constraints through the CLI, and the
// developer confirms a release out of band.
func TestSessionReleaseIsTheDevelopersAlone(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-guard")
	reasons := fakeConfirm(t, nil)
	marker := map[string]string{"CLAUDECODE": "1"}
	for _, args := range [][]string{
		{"session", "constraint", "remove", "--session", "sess-guard", "C-1"},
		{"session", "goal", "set", "anything"},
		{"session", "goal", "release"},
		{"session", "ack", "C-1", "exception", "because"},
	} {
		a, _, errb := testApp(marker)
		if code := a.run(args); code == exitOK || !strings.Contains(errb.String(), "governed agent session") {
			t.Errorf("%v inside an agent session: exit %d, stderr %q", args, code, errb.String())
		}
	}
	if len(*reasons) != 0 {
		t.Fatalf("a refused command asked for confirmation: %q", *reasons)
	}
	a, out, errb := testApp(marker)
	if code := a.run([]string{"session", "show"}); code != exitOK || !strings.Contains(out.String(), "C-1") {
		t.Fatalf("session show inside an agent session: exit %d, %s", code, errb.String())
	}

	declined := fakeConfirm(t, errNotConfirmed)
	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "constraint", "remove", "C-1"}); code == exitOK {
		t.Fatalf("a declined release succeeded: %s", errb.String())
	}
	a, out, _ = testApp(nil)
	a.run([]string{"session", "show"})
	if !strings.Contains(out.String(), "C-1 \"follow the OpenBox design system\"    check: pending") {
		t.Fatalf("a declined release released C-1:\n%s", out.String())
	}
	if len(*declined) != 1 || !strings.Contains((*declined)[0], "C-1") {
		t.Fatalf("prompt reasons = %q", *declined)
	}

	confirmed := fakeConfirm(t, nil)
	a, out, errb = testApp(nil)
	if code := a.run([]string{"session", "constraint", "remove", "C-1"}); code != exitOK || !strings.Contains(out.String(), "C-1 released") {
		t.Fatalf("confirmed release: exit %d, %s", code, errb.String())
	}
	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "constraint", "add", "keep it accessible"}); code != exitOK {
		t.Fatalf("adding a constraint: %s", errb.String())
	}
	if len(*confirmed) != 1 {
		t.Fatalf("adding a constraint asked for confirmation: %q", *confirmed)
	}
}

// An acknowledgement of a block (exception, or wrong, which suppresses it),
// letting the agent continue past a question, and replacing a goal the
// developer set each release what the agent is held to, so each is confirmed
// out of band; the answers that keep it held ask nothing.
func TestSessionAnswersThatReleaseNeedTheOutOfBandConfirmation(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-answers")
	asked := fakeConfirm(t, nil)
	run := func(args ...string) (int, string) {
		a, out, errb := testApp(nil)
		code := a.run(append([]string{"session"}, args...))
		return code, out.String() + errb.String()
	}
	// Restating the goal the prompts gave adds the developer's own words.
	if code, out := run("goal", "set", "rework the login page"); code != exitOK || len(*asked) != 0 {
		t.Fatalf("first goal: exit %d %s, prompts %q", code, out, *asked)
	}
	run("answer", "Q-1", "stop")
	if len(*asked) != 0 {
		t.Fatalf("answers that keep the agent held asked: %q", *asked)
	}

	declined := fakeConfirm(t, errNotConfirmed)
	for _, args := range [][]string{
		{"goal", "set", "anything at all"},
		{"ack", "C-1", "C-2", "exception", "because"},
		{"ack", "C-1", "wrong", "an exception to the usual rule"},
		{"ack", "--session", "sess-answers", "O-3", "exception", "because"},
		{"answer", "Q-1", "continue"},
		{"answer", "--session=sess-answers", "Q-2", "continue"},
	} {
		if code, out := run(args...); code == exitOK || !strings.Contains(out, "not confirmed") {
			t.Errorf("%v with the prompt declined: exit %d %s", args, code, out)
		}
	}
	if len(*declined) != 6 {
		t.Fatalf("prompts = %q", *declined)
	}
	a, out, _ := testApp(nil)
	a.run([]string{"session", "show"})
	if !strings.Contains(out.String(), "rework the login page") {
		t.Fatalf("a declined goal change replaced the goal:\n%s", out.String())
	}
	confirmed := fakeConfirm(t, nil)
	if code, out := run("goal", "set", "rework the signup page"); code != exitOK || len(*confirmed) != 1 ||
		!strings.Contains((*confirmed)[0], "replace the goal") {
		t.Fatalf("confirmed goal change: exit %d %s, prompts %q", code, out, *confirmed)
	}
}

// A terminal, even a real one, does not let a command through inside an
// agent session: `script` gives an agent's shell a terminal too.
func TestInstallCommandsAreRefusedInsideAnAgentSessionAtATerminal(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	reasons := fakeConfirm(t, nil)
	for _, args := range [][]string{
		{"uninstall", "--yes"},
		{"init", "--provider", "claude-code", "--standalone", "--yes"},
		{"init", "--provider", "codex"},
	} {
		a, _, errb := testApp(map[string]string{"CLAUDE_CODE_ENTRYPOINT": "cli"})
		a.newPrompt = developerTerminal("y")
		if code := a.run(args); code == exitOK || !strings.Contains(errb.String(), "governed agent session (CLAUDE_CODE_ENTRYPOINT is set)") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errb.String())
		}
	}
	if !registeredOrStandalone(t, "claude-code") || len(*reasons) != 0 {
		t.Fatalf("a refused command changed the install or asked to confirm (%q)", *reasons)
	}

	// The prompt the CLI builds for a terminal refuses first as well.
	a := defaultApp()
	a.getenv = func(k string) string {
		if k == "CODEX_THREAD_ID" {
			return "th-1"
		}
		return ""
	}
	if _, err := a.newPrompt(); err == nil || !strings.Contains(err.Error(), "CODEX_THREAD_ID") {
		t.Fatalf("newPrompt inside an agent session = %v", err)
	}
}

// Uninstall, and a standalone install over an existing one, take effect only
// once confirmed in the system prompt.
func TestUninstallAndReinstallNeedTheOutOfBandConfirmation(t *testing.T) {
	home, _ := runStandaloneInit(t, "claude-code")
	declined := fakeConfirm(t, errNotConfirmed)
	a, _, errb := testApp(nil)
	if code := uninstallAtTerminal(a); code == exitOK || !strings.Contains(errb.String(), "not confirmed") {
		t.Fatalf("declined uninstall: exit %d, %s", code, errb.String())
	}
	if !registeredOrStandalone(t, "claude-code") || !hooksInstalled("claude-code") {
		t.Fatal("a declined uninstall removed the install")
	}
	a, _, errb = standaloneTestApp(t)
	if code := a.run([]string{"init", "--provider", "claude-code", "--standalone"}); code == exitOK {
		t.Fatalf("a declined re-install ran: %s", errb.String())
	}
	if len(*declined) != 2 || !strings.Contains((*declined)[1], "set up claude-code again") {
		t.Fatalf("prompt reasons = %q", *declined)
	}

	confirmed := fakeConfirm(t, nil)
	if out := initStandalone(t, "claude-code"); !strings.Contains(out, "Standalone install for claude-code") {
		t.Fatalf("confirmed re-install: %s", out)
	}
	a, _, errb = testApp(nil)
	if code := uninstallAtTerminal(a); code != exitOK {
		t.Fatalf("confirmed uninstall: exit %d, %s", code, errb.String())
	}
	if len(*confirmed) != 2 || fileExists(filepath.Join(home, "claude-code", "dev.json")) {
		t.Fatalf("prompts %q; dev.json left: %v", *confirmed, fileExists(filepath.Join(home, "claude-code", "dev.json")))
	}
}

// config set asks once for every change in the request that protects less,
// and writes nothing when it is declined.
func TestConfigSetWeakeningNeedsTheOutOfBandConfirmation(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	before, err := os.ReadFile(mustDevPath(t, "claude-code"))
	if err != nil {
		t.Fatal(err)
	}
	reasons := fakeConfirm(t, errNotConfirmed)
	req := `{"provider":"claude-code","changes":{"safety.preset":"relaxed","local_constraints.enabled":false,"content_capture":false}}`
	code, out, _ := configRun(t, req, "set", "--json")
	if code == exitOK {
		t.Fatal("a declined weakening config change succeeded")
	}
	if res := terminalEvent(t, requireMachineLines(t, out)); res["code"] != "not_confirmed" {
		t.Fatalf("terminal = %v", res)
	}
	if len(*reasons) != 1 || !strings.Contains((*reasons)[0], "preset: recommended to relaxed") {
		t.Fatalf("prompt reasons = %q", *reasons)
	}
	if after, _ := os.ReadFile(mustDevPath(t, "claude-code")); !bytes.Equal(before, after) {
		t.Fatalf("a declined request wrote dev.json:\n%s", after)
	}

	// Tightening needs no prompt.
	reasons = fakeConfirm(t, errNotConfirmed)
	if code, _, errb := configRun(t, `{"changes":{"safety.preset":"lockdown"}}`, "set", "--json"); code != exitOK {
		t.Fatalf("tightening: exit %d, %s", code, errb)
	}
	if len(*reasons) != 0 {
		t.Fatalf("tightening asked for confirmation: %q", *reasons)
	}

	a, out2, _ := testApp(map[string]string{"CLAUDECODE": "1"})
	a.stdin = strings.NewReader(`{"changes":{"safety.preset":"lockdown"}}`)
	if code := a.run([]string{"config", "set", "--json"}); code == exitOK {
		t.Fatal("config set ran inside an agent session")
	}
	if res := terminalEvent(t, requireMachineLines(t, out2.String())); res["code"] != "governed_session" {
		t.Fatalf("terminal = %v", res)
	}
}

// The reason fits the system prompt: one line, the first changes named.
func TestWeakeningReasonFitsThePrompt(t *testing.T) {
	r := weakeningReason("lower OpenBox's safety checks", []string{"a: x to y", "b: x to y", "c", "d"})
	if r != "lower OpenBox's safety checks (a: x to y, b: x to y, and 2 more)" {
		t.Fatalf("reason = %q", r)
	}
	long := weakeningReason(strings.Repeat("x", 400), nil)
	if n := len([]rune(long)); n > 280 || strings.Contains(long, "\n") {
		t.Fatalf("reason of %d runes", n)
	}
}

// A goal with no recorded source (an older single-goal session file) reads
// "set by you" everywhere: in the CLI's own text, in the app, and to the
// guard that confirms replacing a goal the developer set.
func TestGoalWithoutASourceIsTheDevelopers(t *testing.T) {
	g := constraints.Goal{Text: "rework the login page", Status: constraints.GoalActive, Revision: 2}
	if constraints.GoalOrigin(g) != "set by you" || !developerGoal(g) {
		t.Fatalf("origin %q, developer's %t", constraints.GoalOrigin(g), developerGoal(g))
	}
	g.Source = constraints.SourceExtracted
	if constraints.GoalOrigin(g) != "from your prompts" || developerGoal(g) {
		t.Fatalf("an extracted goal: origin %q, developer's %t", constraints.GoalOrigin(g), developerGoal(g))
	}
}
