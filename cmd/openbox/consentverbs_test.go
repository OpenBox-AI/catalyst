package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// onWindowsConsent makes the CLI see Windows, whose out-of-band
// confirmation is the approval service's consent window, answered with err
// (nil is a yes). It records each reason the window was asked to show, and
// fails the test if the macOS prompt is reached instead.
func onWindowsConsent(t *testing.T, err error) *[]string {
	t.Helper()
	var asked []string
	prevOS, prevConsent, prevMac := lmsGOOS, serviceConsentFn, confirmOutOfBand
	t.Cleanup(func() { lmsGOOS, serviceConsentFn, confirmOutOfBand = prevOS, prevConsent, prevMac })
	lmsGOOS = "windows"
	serviceConsentFn = func(reason string) error { asked = append(asked, reason); return err }
	confirmOutOfBand = func(io.Writer, string) error {
		t.Error("the macOS prompt was asked on Windows")
		return errNotConfirmed
	}
	return &asked
}

// The review's probe: on Windows `checks wrong` that would step a check
// back asks the consent window exactly once, and a no leaves the check's
// mode as it was; a yes demotes it.
func TestChecksWrongOnWindowsAsksTheConsentWindowOnce(t *testing.T) {
	home := demotableHome(t)
	_, _, checkID, blockIDs := wrongSeed(t, earned.MinWrong)
	asked := onWindowsConsent(t, nil)
	// Every mark asks the window; only the step-back is refused.
	serviceConsentFn = func(reason string) error {
		*asked = append(*asked, reason)
		if strings.Contains(reason, "back to monitor") {
			return errNotConfirmed
		}
		return nil
	}
	for i, id := range blockIDs[:earned.MinWrong-1] {
		if code, _, errOut := wrongRun(t, id); code != exitOK {
			t.Fatalf("mark %d: exit %d; %s", i, code, errOut)
		}
	}
	if len(*asked) != earned.MinWrong-1 {
		t.Fatalf("each mark asks the window once: %q", *asked)
	}
	*asked = nil
	last := blockIDs[earned.MinWrong-1]
	code, _, errOut := wrongRun(t, last)
	if code != exitError || len(*asked) != 1 || !strings.Contains((*asked)[0], checkID) || !strings.Contains(errOut, "OpenBox window") {
		t.Fatalf("the demoting mark: exit %d, consents %q, stderr=%s", code, *asked, errOut)
	}
	st, _ := earned.Load(store.Dir(home))
	if len(st.Demotions) != 0 || st.Tally(checkID, todayNow, true).Wrong != earned.MinWrong-1 {
		t.Fatalf("a declined mark changed the mode: %+v", st)
	}
	if got := resolvedSafety(t, home).Mode(checkID); got == "monitor" {
		t.Fatalf("a declined mark left %s at %s", checkID, got)
	}

	*asked = nil
	serviceConsentFn = func(reason string) error { *asked = append(*asked, reason); return nil }
	if code, out, errOut := wrongRun(t, last); code != exitOK || !strings.Contains(out, "steps back to monitor") || len(*asked) != 1 {
		t.Fatalf("the confirmed mark: exit %d, consents %q, out=%q, stderr=%s", code, *asked, out, errOut)
	}
}

// Every verb that lowers protection asks the consent window on Windows,
// once, and a no changes nothing; none falls through to the earlier gate.
func TestWeakeningVerbsOnWindowsAskTheConsentWindowOnce(t *testing.T) {
	t.Run("safety set", func(t *testing.T) {
		home := isolateHome(t)
		asked := onWindowsConsent(t, errNotConfirmed)
		before := resolvedSafety(t, home).Mode("personal_data")
		if code, _, errb := safetyRun("set", "personal_data", "off"); code == exitOK || !strings.Contains(errb, "not confirmed") {
			t.Fatalf("declined: exit %d, %s", code, errb)
		}
		wantOneConsent(t, *asked, "lower OpenBox's safety checks")
		if got := resolvedSafety(t, home).Mode("personal_data"); got != before {
			t.Fatal("a declined safety set took effect")
		}
	})
	t.Run("safety report", func(t *testing.T) {
		home := todayHome(t)
		_, id := safetyReportBlock(t, home, "sess-1")
		asked := onWindowsConsent(t, errNotConfirmed)
		if code, _, errOut := safetyReportRun(t, home, id, "false-alarm", "agent"); code == exitOK || !strings.Contains(errOut, "not confirmed") {
			t.Fatalf("declined: exit %d, %s", code, errOut)
		}
		wantOneConsent(t, *asked, "as a false alarm")
		if recs := safetyReportFindings(t, home); len(recs) != 1 {
			t.Fatalf("a declined report was recorded: %d findings", len(recs))
		}
	})
	t.Run("config set", func(t *testing.T) {
		_, _ = runStandaloneInit(t, "claude-code")
		before, _ := os.ReadFile(mustDevPath(t, "claude-code"))
		asked := onWindowsConsent(t, errNotConfirmed)
		code, out, _ := configRun(t, `{"provider":"claude-code","changes":{"safety.preset":"relaxed"}}`, "set", "--json")
		if code == exitOK || terminalEvent(t, requireMachineLines(t, out))["code"] != "not_confirmed" {
			t.Fatalf("declined: exit %d, %s", code, out)
		}
		wantOneConsent(t, *asked, "lower OpenBox's protection")
		if after, _ := os.ReadFile(mustDevPath(t, "claude-code")); string(after) != string(before) {
			t.Fatal("a declined config set wrote dev.json")
		}
	})
	t.Run("uninstall and init --standalone", func(t *testing.T) {
		_, _ = runStandaloneInit(t, "claude-code")
		asked := onWindowsConsent(t, errNotConfirmed)
		a, _, errb := testApp(nil)
		if code := uninstallAtTerminal(a); code == exitOK || !strings.Contains(errb.String(), "not confirmed") {
			t.Fatalf("declined uninstall: exit %d, %s", code, errb.String())
		}
		wantOneConsent(t, *asked, "remove OpenBox")
		if !hooksInstalled("claude-code") {
			t.Fatal("a declined uninstall removed the hooks")
		}
		*asked = nil
		a, _, errb = standaloneTestApp(t)
		if code := a.run([]string{"init", "--provider", "claude-code", "--standalone"}); code == exitOK {
			t.Fatalf("a declined re-install ran: %s", errb.String())
		}
		wantOneConsent(t, *asked, "set up claude-code again")
	})
	t.Run("rules loosening", func(t *testing.T) {
		rulesFixture(t)
		onWindowsConsent(t, nil)
		const id = "don-t-change-example-backend"
		if _, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json"); code != exitOK {
			t.Fatalf("add: exit %d %s", code, errs)
		}
		asked := onWindowsConsent(t, errNotConfirmed)
		if _, code, _ := runRulesJSON(t, `{"id": "`+id+`", "remove": true}`, "set", "--json"); code == exitOK {
			t.Fatal("a declined removal went through")
		}
		wantOneConsent(t, *asked, "loosen your OpenBox rules")
	})
	t.Run("session protection remove", func(t *testing.T) {
		isolateHome(t)
		seedDemoSession(t, "protection-win")
		scope := goalScopeOf(t, "protection-win")
		ref := sessionRef{tool: scope.Provider, state: constraints.State{Tool: scope.Provider, AgentID: scope.AgentID, ProjectRoot: scope.Checkout, SessionID: scope.SessionID}}.token()
		run := func(verb, body string) int {
			a, _, _ := testApp(nil)
			a.stdin = strings.NewReader(body)
			return a.run([]string{"session", "protection", verb, "--json"})
		}
		if code := run("set", `{"session_ref":"`+ref+`","expected_revision":0,"paths":[".github/workflows/**"],"lifetime":"until_session_end"}`); code != exitOK {
			t.Fatalf("set: exit %d", code)
		}
		s, _ := constraints.Load(scope)
		asked := onWindowsConsent(t, errNotConfirmed)
		if code := run("remove", `{"session_ref":"`+ref+`","expected_revision":1,"id":"`+s.Protection.Presets[0].ID+`"}`); code == exitOK {
			t.Fatal("a declined removal went through")
		}
		wantOneConsent(t, *asked, "remove session file protection")
		if s, _ := constraints.Load(scope); constraints.ActiveProtectionCount(s) != 1 {
			t.Fatal("a declined removal removed the protection")
		}
	})
	t.Run("protection pause", func(t *testing.T) {
		// Pause exists on macOS and Windows only, decided by the real OS rather
		// than the faked one, so elsewhere it refuses before any consent.
		if !protectionSupported() {
			t.Skip("pause is available on macOS and Windows only")
		}
		isolateHome(t)
		config, err := devconfig.DevConfigPathFor("claude-code")
		if err != nil {
			t.Fatal(err)
		}
		doctorWrite(t, config, `{"mode":"standalone"}`)
		asked := onWindowsConsent(t, errNotConfirmed)
		a, out, errb := testApp(nil)
		if code := a.run([]string{"protection-lifecycle", "pause", "--json"}); code == exitOK {
			t.Fatalf("a declined pause went through: %s %s", out.String(), errb.String())
		}
		wantOneConsent(t, *asked, "pause OpenBox monitoring and protection")
	})
}

func wantOneConsent(t *testing.T, asked []string, want string) {
	t.Helper()
	if len(asked) != 1 || !strings.Contains(asked[0], want) {
		t.Fatalf("consent window asked %q, want once about %q", asked, want)
	}
}

// With the approval service signing, as on every Windows install, `checks
// wrong` that steps a check back shows exactly one window: the one that
// signs the demotion record, with the command's reason above the record.
// A no there steps nothing back.
func TestChecksWrongOnWindowsShowsOneWindowThatSignsTheDemotion(t *testing.T) {
	home := demotableHome(t)
	_, _, checkID, blockIDs := wrongSeed(t, earned.MinWrong+1)
	plain := onWindowsConsent(t, nil)
	yes := false
	windows := serviceSigner(t, &yes)
	yes = true // each mark's window is answered yes; the step-back's below is not
	for i, id := range blockIDs[:earned.MinWrong-1] {
		if code, _, errOut := wrongRun(t, id); code != exitOK {
			t.Fatalf("mark %d: exit %d; %s", i, code, errOut)
		}
	}
	if len(*windows) != earned.MinWrong-1 || len(*plain) != 0 {
		t.Fatalf("each mark shows one window that signs it: windows %q, consents %q", *windows, *plain)
	}
	*windows = nil
	yes = false
	last := blockIDs[earned.MinWrong-1]
	code, _, errOut := wrongRun(t, last, "--reason", "the upload is ours")
	if code != exitError || len(*windows) != 1 || len(*plain) != 0 || !strings.Contains(errOut, "not confirmed") {
		t.Fatalf("declined: exit %d, windows %q, consents %q, stderr=%s", code, *windows, *plain, errOut)
	}
	// A no counts nothing, steps nothing back and keeps no reason: the mark
	// can be given again.
	if st, _ := earned.Load(store.Dir(home)); len(st.Demotions) != 0 || st.Tally(checkID, todayNow, true).Wrong != earned.MinWrong-1 {
		t.Fatalf("a declined window counted the mark or stepped the check back: wrong %d, %+v",
			st.Tally(checkID, todayNow, true).Wrong, st.Demotions)
	}
	if raw, _ := os.ReadFile(filepath.Join(store.Dir(home), safetyFeedbackFile)); strings.Contains(string(raw), last) {
		t.Fatalf("a declined mark kept its reason: %s", raw)
	}
	yes = true
	code, out, errOut := wrongRun(t, blockIDs[earned.MinWrong])
	if code != exitOK || !strings.Contains(out, "steps back to monitor") || len(*windows) != 3 || len(*plain) != 0 {
		t.Fatalf("confirmed: exit %d, windows %q, consents %q, out=%q, stderr=%s", code, *windows, *plain, out, errOut)
	}
	w := strings.Join((*windows)[1:], "\n")
	// Each window reads the record it signs (its fields, since the earned
	// kinds have no describer of their own); the command's words are only a
	// labelled heading.
	if !strings.Contains(w, "mark this wrong, which steps "+checkID+" back to monitor") ||
		!strings.Contains(w, "earned.demotion") || !strings.Contains(w, `check: "`+checkID+`"`) {
		t.Fatalf("the window showed %q, want the command's reason and the demotion record", w)
	}
	if st, _ := earned.Load(store.Dir(home)); len(st.Demotions) != 1 {
		t.Fatalf("the confirmed window did not step the check back: %+v", st.Demotions)
	}
}

// With the approval service signing, as on every Windows install, a verb
// whose only lasting effect is the seals of lowered safety values shows
// exactly one window: the one that signs the seals, with the command's
// reason above them. A no there writes nothing and says it was not
// confirmed; a yes lowers the value.
func TestSafetyVerbsOnWindowsShowOneWindowThatSignsTheSeals(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		run          func(t *testing.T) (ok bool, refusal string)
		lowered      func(s settings.Settings) bool
	}{
		{"safety set", "lower OpenBox's safety checks",
			func(t *testing.T) (bool, string) {
				code, _, errb := safetyRun("set", "personal_data", "off")
				return code == exitOK, errb
			},
			func(s settings.Settings) bool { return s.Mode("personal_data") == settings.Off }},
		{"safety preset", "lower OpenBox's safety checks",
			func(t *testing.T) (bool, string) {
				code, _, errb := safetyRun("preset", "relaxed")
				return code == exitOK, errb
			},
			func(s settings.Settings) bool { return s.Preset == "relaxed" }},
		{"config set", "lower OpenBox's protection",
			func(t *testing.T) (bool, string) {
				code, out, _ := configRun(t, `{"provider":"claude-code","changes":{"safety.preset":"relaxed"}}`, "set", "--json")
				code2, _ := terminalEvent(t, requireMachineLines(t, out))["code"].(string)
				return code == exitOK, code2
			},
			func(s settings.Settings) bool { return s.Preset == "relaxed" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			home, _ := runStandaloneInit(t, "claude-code")
			plain := onWindowsConsent(t, nil)
			yes := false
			windows := serviceSigner(t, &yes)
			before, _ := os.ReadFile(filepath.Join(store.Dir(home), settings.FileName))
			ok, refusal := c.run(t)
			if ok || len(*windows) != 1 || len(*plain) != 0 || !strings.Contains(refusal, "not") || !strings.Contains(refusal, "confirmed") {
				t.Fatalf("declined: ok %v, windows %q, consents %q, refusal %q", ok, *windows, *plain, refusal)
			}
			if after, _ := os.ReadFile(filepath.Join(store.Dir(home), settings.FileName)); string(after) != string(before) {
				t.Fatalf("a declined window wrote the settings file:\nbefore %s\nafter  %s", before, after)
			}
			yes = true
			if ok, refusal := c.run(t); !ok || len(*windows) != 2 || len(*plain) != 0 {
				t.Fatalf("confirmed: ok %v (%s), windows %q, consents %q", ok, refusal, *windows, *plain)
			}
			if w := (*windows)[1]; !strings.Contains(w, c.reason) {
				t.Fatalf("the window showed %q, want the command's reason above the seals", w)
			}
			if !c.lowered(resolvedSafety(t, home)) {
				t.Fatal("the value sealed in the window does not count")
			}
		})
	}
}

// `config set` that turns local secret detection off seals the value, as a
// lowered safety value is: the one window that signs it asks, a no there
// writes nothing, and a yes makes it count.
func TestConfigSetWeakeningAToolSettingOnWindowsSealsIt(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	plain := onWindowsConsent(t, nil)
	yes := false
	windows := serviceSigner(t, &yes)
	path := mustDevPath(t, "claude-code")
	before, _ := os.ReadFile(path)
	code, out, _ := configRun(t, `{"provider":"claude-code","changes":{"secret_detection":false}}`, "set", "--json")
	if code == exitOK || terminalEvent(t, requireMachineLines(t, out))["code"] != "not_confirmed" {
		t.Fatalf("declined: exit %d, %s", code, out)
	}
	if len(*windows) != 1 || len(*plain) != 0 {
		t.Fatalf("declined: windows %q, consents %q; want the one signing window", *windows, *plain)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("a declined config set wrote dev.json")
	}
	yes = true
	if code, out, _ := configRun(t, `{"provider":"claude-code","changes":{"secret_detection":false}}`, "set", "--json"); code != exitOK {
		t.Fatalf("confirmed: exit %d, %s", code, out)
	}
	if len(*windows) != 2 || !strings.Contains((*windows)[1], "Turn local secret detection off") {
		t.Fatalf("the window showed %q", *windows)
	}
	if on, _, _ := devconfig.ResolveBoolAtWithSource(path, "secret_detection"); on {
		t.Fatal("the value sealed in the window does not count")
	}
}

// With the approval service signing, as on every Windows install, `session
// ack … exception|wrong` and `session answer … continue` change nothing but
// the records they seal: each shows exactly one window, the one that signs
// them, with the command's reason above them, and a no there records
// nothing. `session constraint remove` writes the session unsealed, so it
// keeps the plain consent window up front and signs nothing.
func TestSessionVerbsOnWindowsShowOneWindowEach(t *testing.T) {
	isolateHome(t)
	const sid = "sess-win-verbs"
	root := seedDemoSession(t, sid)
	scope := goalScopeOf(t, sid)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Pending = map[string]constraints.PendingFinding{}
		for _, c := range s.AllConstraints() {
			if c.ID == "C-2" || c.ID == "C-3" {
				s.Pending[c.ID] = constraints.PendingFinding{ConstraintUID: c.UID, Revision: c.Revision, Result: constraints.ResultViolation,
					Matches: []constraints.PendingMatch{{Path: root + "/example-backend/" + c.ID + ".ts", Fingerprint: "fp-" + c.ID}}}
			}
		}
		constraints.OpenAsk(s, constraints.AskRecord{RuleUID: "r", RuleRevisionUID: "v", Label: "x",
			Path: "a.ts", Fingerprint: "fp", InputDigest: "in", Reason: "why"}, time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(mustLoad(t, scope).Pending) != 2 {
		t.Fatal("no pending C-2 and C-3 to acknowledge")
	}
	plain := onWindowsConsent(t, nil)
	yes := false
	windows := serviceSigner(t, &yes)
	run := func(args ...string) (int, string) {
		a, out, errb := testApp(nil)
		code := a.run(append([]string{"session"}, args...))
		return code, out.String() + errb.String()
	}
	held := func() (latched, suppressed, continued bool) {
		s := mustLoad(t, scope)
		id, _ := constraints.FindAskGrant(s, "r", "v", "in", "a.ts", "fp")
		return len(s.Latches) > 0, len(s.Suppressions) > 0, id != ""
	}

	if code, msg := run("ack", "C-2", "exception", "the", "DTO", "is", "part", "of", "it", "--session", sid); code == exitOK ||
		len(*windows) != 1 || len(*plain) != 0 || !strings.Contains(msg, "not confirmed") {
		t.Fatalf("declined ack: exit %d, windows %q, consents %q, %s", code, *windows, *plain, msg)
	}
	if latched, _, _ := held(); latched {
		t.Fatal("a declined window recorded the exception")
	}

	yes = true
	for i, c := range []struct {
		args   []string
		reason string
	}{
		{[]string{"ack", "C-2", "exception", "the", "DTO", "is", "part", "of", "it", "--session", sid}, "let your agent past C-2 as an exception"},
		{[]string{"ack", "C-3", "wrong", "it", "is", "frontend", "--session", sid}, "mark C-3 wrong"},
		{[]string{"answer", "Q-1", "continue", "--session", sid}, "let your agent continue past OpenBox's question Q-1"},
	} {
		if code, msg := run(c.args...); code != exitOK || len(*windows) != i+2 || len(*plain) != 0 {
			t.Fatalf("%v: exit %d, windows %q, consents %q, %s", c.args, code, *windows, *plain, msg)
		}
		if w := (*windows)[i+1]; !strings.Contains(w, c.reason) {
			t.Fatalf("%v: the window showed %q, want the command's reason above the records", c.args, w)
		}
	}
	if latched, suppressed, continued := held(); !latched || !suppressed || !continued {
		t.Fatalf("confirmed verbs: latched %v, suppressed %v, continued %v", latched, suppressed, continued)
	}

	if code, msg := run("constraint", "remove", "--session", sid, "C-1"); code != exitOK || len(*windows) != 4 {
		t.Fatalf("constraint remove: exit %d, windows %q, %s", code, *windows, msg)
	}
	wantOneConsent(t, *plain, "release session constraint C-1")
}
