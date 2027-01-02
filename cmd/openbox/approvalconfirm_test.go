package main

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// confirmSeams replaces the confirmation starter and the system prompt for
// one test: the starter records the request paths, the prompt answers with
// answer and records each summary it was shown.
func confirmSeams(t *testing.T, answer *error) (started, shown *[]string) {
	t.Helper()
	started, shown = &[]string{}, &[]string{}
	prevStart, prevName, prevPrompt, prevCapable := hookflow.StartConfirmation, hookflow.ConfirmPromptName, replyPrompt, hookflow.OutOfBandConfirmCapable
	hookflow.StartConfirmation = func(path string) error {
		*started = append(*started, path)
		return nil
	}
	hookflow.ConfirmPromptName = "the test prompt"
	hookflow.OutOfBandConfirmCapable = func() bool { return true }
	replyPrompt = func(_ io.Writer, _, summary string) error {
		*shown = append(*shown, summary)
		return *answer
	}
	t.Cleanup(hookflow.SetSessionProbeForTest(map[string]string{"CLAUDE_CODE_SESSION_ATTENDED": "1"}, "sh", "claude", "zsh", "login"))
	t.Cleanup(func() {
		hookflow.StartConfirmation, hookflow.ConfirmPromptName, replyPrompt, hookflow.OutOfBandConfirmCapable = prevStart, prevName, prevPrompt, prevCapable
	})
	return started, shown
}

// runHookStdin pipes payload into the real hook an install's managed hooks
// run, `openbox hook claude-code --managed <event>`, and returns what it
// wrote.
func runHookStdin(t *testing.T, event, payload string) string {
	t.Helper()
	a, out, errb := testApp(nil)
	a.stdin = strings.NewReader(payload)
	if code := a.run([]string{"hook", "claude-code", "--managed", event}); code != exitOK {
		t.Fatalf("hook %s exit %d: %s", event, code, errb.String())
	}
	return out.String()
}

func promptPayload(sid, cwd, prompt string) string {
	raw, _ := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": cwd, "prompt": prompt})
	return string(raw)
}

// runConfirmation runs the confirmation process for the request at path.
func runConfirmation(t *testing.T, path string) (int, string) {
	t.Helper()
	a, out, errb := testApp(nil)
	code := a.run([]string{"approval-confirm", "--request", path})
	return code, out.String() + errb.String()
}

// seedOrganizationConfirmationFixture gives these tests a registered cloud
// identity while keeping every external seam isolated.
func seedOrganizationConfirmationFixture(t *testing.T) {
	t.Helper()
	seedStandaloneWithCredentials(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
}

// wantPendingConfirmation asserts the hook answered with a pending
// confirmation and started one process for a request in the private folder.
func wantPendingConfirmation(t *testing.T, out string, started []string) string {
	t.Helper()
	if !strings.Contains(out, "needs your confirmation outside the chat") || !strings.Contains(out, "Nothing was recorded yet") {
		t.Fatalf("hook answered %q, want a pending confirmation", out)
	}
	if len(started) != 1 {
		t.Fatalf("confirmation processes started = %v, want one", started)
	}
	if _, err := os.Stat(started[0]); err != nil {
		t.Fatalf("no request file: %v", err)
	}
	return started[0]
}

// seedPolicyQuestion starts at the registered question a Session Rule leaves
// for an exact action. The reply still enters through the real provider hook.
func seedPolicyQuestion(t *testing.T, sid string) (string, constraints.Scope, constraints.AskRecord) {
	t.Helper()
	bindProviderForTest(t, "claude-code")
	root := seedDemoSession(t, sid)
	scope := goalScope(t, sid, root)
	var q constraints.AskRecord
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		q = constraints.OpenAsk(s, constraints.AskRecord{
			RuleUID: "approval-fixture", RuleRevisionUID: "approval-fixture-v1", Label: "review-policy",
			Method: constraints.MethodJudged, Path: "src/policy.md", Fingerprint: "exact-action",
			InputDigest: "exact-input", Reason: "Review edits to the policy document",
		}, time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return root, scope, q
}

func policyQuestionGrant(t *testing.T, scope constraints.Scope, q constraints.AskRecord) string {
	t.Helper()
	id, _ := constraints.FindAskGrant(mustLoad(t, scope), q.RuleUID, q.RuleRevisionUID, q.InputDigest, q.Path, q.Fingerprint)
	return id
}

func TestHookStdinPolicyContinueOnlyConfirmsOutOfBand(t *testing.T) {
	seedOrganizationConfirmationFixture(t)
	var answer error
	started, shown := confirmSeams(t, &answer)
	const sid = "probe-allow"
	root, scope, q := seedPolicyQuestion(t, sid)
	reply := promptPayload(sid, root, "continue "+q.ID)
	path := wantPendingConfirmation(t, runHookStdin(t, "UserPromptSubmit", reply), *started)
	if policyQuestionGrant(t, scope, q) != "" {
		t.Fatal("the typed reply granted the action")
	}
	if code, msg := runConfirmation(t, path); code != exitOK {
		t.Fatalf("confirmation exit %d: %s", code, msg)
	}
	if len(*shown) != 1 || !strings.Contains((*shown)[0], q.ID) {
		t.Fatalf("the prompt showed %q, want the policy question", *shown)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the handled request was left behind")
	}
	if policyQuestionGrant(t, scope, q) == "" {
		t.Fatal("the confirmed reply did not grant the exact action")
	}
	q.Fingerprint = "a-different-action"
	if policyQuestionGrant(t, scope, q) != "" {
		t.Fatal("the confirmed reply granted a different action")
	}
}

func TestDeclinedConfirmationRecordsNothingAndIsNotAskedAgain(t *testing.T) {
	seedOrganizationConfirmationFixture(t)
	answer := error(errNotConfirmed)
	started, shown := confirmSeams(t, &answer)
	const sid = "probe-decline"
	root, scope, q := seedPolicyQuestion(t, sid)
	reply := promptPayload(sid, root, "continue "+q.ID)
	path := wantPendingConfirmation(t, runHookStdin(t, "UserPromptSubmit", reply), *started)
	if code, _ := runConfirmation(t, path); code == exitOK {
		t.Fatal("a declined confirmation succeeded")
	}
	if policyQuestionGrant(t, scope, q) != "" {
		t.Fatal("a declined confirmation granted the action")
	}
	again := runHookStdin(t, "UserPromptSubmit", reply)
	if !strings.Contains(again, "you declined this answer") || len(*started) != 1 || len(*shown) != 1 {
		t.Fatalf("the declined reply again = %q; started %v, shown %v", again, *started, *shown)
	}
}

// `ack C-n exception` and `continue Q-n` piped into the real hook record
// nothing until confirmed out of band.
func TestHookStdinAckAndContinueOnlyConfirmOutOfBand(t *testing.T) {
	seedOrganizationConfirmationFixture(t)
	// The session is seeded under the identity the hook binds.
	bindProviderForTest(t, "claude-code")
	var answer error
	started, _ := confirmSeams(t, &answer)
	const sid = "probe-ack"
	root := seedDemoSession(t, sid)
	scope := goalScope(t, sid, root)
	var ask constraints.AskRecord
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		for _, c := range s.AllConstraints() {
			if c.ID == "C-2" {
				s.Pending = map[string]constraints.PendingFinding{"C-2": {ConstraintUID: c.UID, Revision: c.Revision,
					Result: constraints.ResultViolation, Matches: []constraints.PendingMatch{{Path: root + "/example-backend/x.ts", Fingerprint: "fp"}}}}
			}
		}
		ask = constraints.OpenAsk(s, constraints.AskRecord{RuleUID: "r", RuleRevisionUID: "v", Label: "validate-inputs",
			Path: "src/api/a.ts", Fingerprint: "fp", InputDigest: "in", Reason: "why"}, time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := mustLoad(t, scope).Pending["C-2"]; !ok {
		t.Fatal("no pending C-2 to answer")
	}
	held := func() (latched, granted bool) {
		s := mustLoad(t, scope)
		id, _ := constraints.FindAskGrant(s, "r", "v", "in", "src/api/a.ts", "fp")
		return len(s.Latches) > 0, id != ""
	}

	ackPath := wantPendingConfirmation(t, runHookStdin(t, "UserPromptSubmit", promptPayload(sid, root, "ack C-2 exception the backend DTO is part of it")), *started)
	askOut := runHookStdin(t, "UserPromptSubmit", promptPayload(sid, root, "continue "+ask.ID))
	if latched, granted := held(); latched || granted {
		t.Fatalf("typed replies recorded a grant: latched %v, continue %v", latched, granted)
	}
	*started = (*started)[1:]
	askPath := wantPendingConfirmation(t, askOut, *started)

	for _, p := range []string{ackPath, askPath} {
		if code, msg := runConfirmation(t, p); code != exitOK {
			t.Fatalf("confirmation of %s: exit %d %s", filepath.Base(p), code, msg)
		}
	}
	if latched, granted := held(); !latched || !granted {
		t.Fatalf("confirmed replies: latched %v, continue %v", latched, granted)
	}
}

func mustLoad(t *testing.T, scope constraints.Scope) constraints.State {
	t.Helper()
	s, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A confirmed CLI verb seals its lasting record through the choke point; a
// declined one records nothing.
func TestConfirmedCommandSealsLastingRecords(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-cli-seal")
	scope := goalScopeOf(t, "sess-cli-seal")
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.OpenAsk(s, constraints.AskRecord{RuleUID: "r", RuleRevisionUID: "v", Label: "x",
			Path: "a.ts", Fingerprint: "fp", InputDigest: "in", Reason: "why"}, time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	declined := fakeConfirm(t, errNotConfirmed)
	a, _, errb := testApp(nil)
	if code := a.run([]string{"session", "answer", "Q-1", "continue"}); code == exitOK {
		t.Fatalf("a declined continue succeeded: %s", errb.String())
	}
	if id, _ := constraints.FindAskGrant(mustLoad(t, scope), "r", "v", "in", "a.ts", "fp"); id != "" || len(*declined) != 1 {
		t.Fatalf("declined: grant %q, prompts %v", id, *declined)
	}
	fakeConfirm(t, nil)
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "answer", "Q-1", "continue"}); code != exitOK {
		t.Fatalf("confirmed continue: exit %d %s %s", code, out.String(), errb.String())
	}
	if id, _ := constraints.FindAskGrant(mustLoad(t, scope), "r", "v", "in", "a.ts", "fp"); id == "" {
		t.Fatal("the confirmed continue wrote no grant")
	}
}

// On Windows a session verb that grants beyond one call asks the approval
// service's consent window: a no or an unreachable service refuses it, a
// yes lets it seal.
func TestWindowsSessionVerbsAskTheConsentWindow(t *testing.T) {
	prevOS, prevConsent := lmsGOOS, serviceConsentFn
	t.Cleanup(func() { lmsGOOS, serviceConsentFn = prevOS, prevConsent })
	lmsGOOS = "windows"
	for _, c := range []struct {
		answer error
		want   string
	}{
		{nil, ""},
		{errNotConfirmed, "not_confirmed"},
		{errors.New("the approval service is not running"), "confirm_unavailable"},
	} {
		var asked string
		serviceConsentFn = func(reason string) error { asked = reason; return c.answer }
		e := confirmLasting(io.Discard, "openbox session ack", "let your agent past C-1 as an exception")
		got := ""
		if e != nil {
			got = e.code
		}
		if got != c.want || !strings.Contains(asked, "C-1") {
			t.Errorf("answer %v: code %q asked %q, want %q", c.answer, got, asked, c.want)
		}
	}
}

// serviceSigner installs, for one test, the Windows approval client talking
// to the service's own request handling over an in-memory pipe, with the
// tests' key, whose consent window answers yes or no and records what it
// showed. It is what a Windows CLI signs with.
func serviceSigner(t *testing.T, yes *bool) (windows *[]string) {
	t.Helper()
	windows = &[]string{}
	sk := approvalsigtest.PrivateKey
	c := approvalClient{exchange: func(req approvalRequest) (approvalReply, error) {
		client, server := net.Pipe()
		defer client.Close()
		go func() {
			defer server.Close()
			_ = serveApprovalConn(server, "", func(req approvalRequest) approvalReply {
				return answerApprovalRequest(sk, req, func(summary string) (bool, error) {
					*windows = append(*windows, summary)
					return *yes, nil
				})
			})
		}()
		return exchangeApproval(client, req)
	}, pub: func() (ed25519.PublicKey, error) { return approvalsigtest.PublicKey, nil }, declined: noteConsentDeclined}
	t.Cleanup(approvalsig.SetSigner(c))
	return windows
}

// On Windows the policy grant is signed in the service's consent window.
// An accepted reply grants its bound action and a declined reply stays declined.
func TestWindowsReplyConfirmationSignsOnlyInTheConsentWindow(t *testing.T) {
	seedOrganizationConfirmationFixture(t)
	var answer error
	started, shown := confirmSeams(t, &answer)
	yes := true
	windows := serviceSigner(t, &yes)
	const sid = "probe-win-allow"
	root, scope, q := seedPolicyQuestion(t, sid)
	reply := promptPayload(sid, root, "continue "+q.ID)
	path := wantPendingConfirmation(t, runHookStdin(t, "UserPromptSubmit", reply), *started)
	if code, msg := runConfirmation(t, path); code != exitOK {
		t.Fatalf("confirmation exit %d: %s", code, msg)
	}
	if len(*shown) != 0 || len(*windows) != 1 || !strings.Contains((*windows)[0], q.ID) {
		t.Fatalf("prompts %q, consent windows %q; want one window with the policy question", *shown, *windows)
	}
	if policyQuestionGrant(t, scope, q) == "" {
		t.Fatal("the grant signed in the consent window did not authorize the action")
	}

	yes = false
	*started = nil
	const sid2 = "probe-win-decline"
	root, scope, q = seedPolicyQuestion(t, sid2)
	reply = promptPayload(sid2, root, "continue "+q.ID)
	path = wantPendingConfirmation(t, runHookStdin(t, "UserPromptSubmit", reply), *started)
	if code, _ := runConfirmation(t, path); code == exitOK {
		t.Fatal("a declined window succeeded")
	}
	if policyQuestionGrant(t, scope, q) != "" {
		t.Fatal("the declined consent window granted the action")
	}
	if again := runHookStdin(t, "UserPromptSubmit", reply); !strings.Contains(again, "you declined this answer") || len(*windows) != 2 || len(*shown) != 0 {
		t.Fatalf("the declined reply again = %q; windows %q, prompts %q", again, *windows, *shown)
	}
}

// approvalsig's fixed list of lasting kinds is exactly the set the record
// packages this program links declare at init: declaring an unlisted kind
// panics at start-up, and a listed kind nobody declares fails here.
func TestLastingKindsListEqualsTheDeclaredSet(t *testing.T) {
	if undeclared := approvalsig.UndeclaredLasting(); len(undeclared) != 0 {
		t.Fatalf("listed as lasting but declared by no package: %v", undeclared)
	}
}

// A Catalyst hard block's "Action N: Allow once", piped into the real hook,
// only starts the out-of-band confirmation. The confirmation process records
// it only on the developer's yes in the system prompt, and on a machine with
// no such prompt it refuses the release instead of recording it as typed.
func TestHookStdinCatalystHardBlockOnlyConfirmsOutOfBand(t *testing.T) {
	seedStandaloneWithCredentials(t)
	answer := errNoOutOfBandConfirm
	started, shown := confirmSeams(t, &answer)
	defer hookflow.SetSessionProbeForTest(map[string]string{"CLAUDE_CODE_SESSION_ATTENDED": "1"})()
	const sid = "probe-catalyst-hard-block"
	bindProviderForTest(t, "claude-code")
	root := seedDemoSession(t, sid)
	scope := goalScope(t, sid, root)
	var q constraints.CatalystQuestion
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		q, _ = constraints.AskCatalyst(s, constraints.CatalystQuestion{Action: "exact-action", Basis: "basis", Findings: "findings",
			Bypass: "OpenBox's self-protection", Summary: "Catalyst held a Write action.", Subject: `Write ".openbox/rules.yaml" in …/demo`}, time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	released := func() bool {
		return constraints.HasCatalystRelease(mustLoad(t, scope), "exact-action", "basis", "findings", "OpenBox's self-protection", time.Now())
	}
	reply := func(id string) string {
		raw, _ := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": root,
			"prompt_id": id, "prompt": q.Label() + ": Allow once"})
		return string(raw)
	}
	path := wantPendingConfirmation(t, runHookStdin(t, "UserPromptSubmit", reply("typed")), *started)
	if released() {
		t.Fatal("the typed reply released the hard block")
	}
	if code, msg := runConfirmation(t, path); code == exitOK || released() {
		t.Fatalf("a machine without the system prompt recorded the release: exit %d, %s", code, msg)
	}
	answer = nil
	path = wantPendingConfirmation(t, runHookStdin(t, "UserPromptSubmit", reply("typed-again")), (*started)[1:])
	if code, msg := runConfirmation(t, path); code != exitOK || !released() {
		t.Fatalf("the confirmed release: exit %d, %s", code, msg)
	}
	if len(*shown) != 2 || !strings.Contains((*shown)[1], q.Label()+`: Write ".openbox/rules.yaml" in …/demo. Bypasses OpenBox's self-protection.`) {
		t.Fatalf("the prompt showed %q", *shown)
	}
}

// The macOS prompt's reason for a hard block's release holds the longest
// summary the record package makes, so the action it leads with is never cut
// by the prompt's own bound.
func TestCatalystPromptReasonFitsTheLongestSummary(t *testing.T) {
	summary := strings.Repeat("x", constraints.MaxCatalystConfirmSummary)
	reason := replyPromptReason(hookflow.ConfirmCatalyst, summary)
	if reason != catalystPromptLead+summary || len([]rune(reason)) > maxPromptReason {
		t.Fatalf("the reason was cut: %d runes, %q", len([]rune(reason)), reason)
	}
}
