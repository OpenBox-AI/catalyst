package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
)

// Each writer of a tool-call refusal or warning names, for the developer,
// why it stopped or warned and the reference the desktop app shows. These
// tests drive each writer through a contract that opted into notices.

const siteBudget = 400

func siteContract(tool string) OutputContract {
	return WithNotice(noticed{OutputContract: denyContract{}, budget: siteBudget}, Notice{Tool: tool})
}

// oneNotice decodes the single answer line and returns its systemMessage,
// failing unless there is exactly one line and one headline.
func oneNotice(t *testing.T, out string) (string, map[string]any) {
	t.Helper()
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("want one answer line, got %q", out)
	}
	msg, got := systemMessage(t, []byte(strings.TrimSpace(out)))
	lines := strings.Split(msg, "\n")
	if len(lines) > 2 || !isHeadline(lines[0]) || (len(lines) == 2 && isHeadline(lines[1])) {
		t.Fatalf("want one headline and at most one detail line, got %q", msg)
	}
	return msg, got
}

func isHeadline(line string) bool {
	for _, p := range []string{"OpenBox blocked ", "OpenBox warning", "OpenBox stopped the session"} {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	return false
}

func TestSafetyDenyNoticeNamesTheATRRule(t *testing.T) {
	_, _, repo := safetyHome(t, devconfig.ModeCloud)
	useRuntimeATRCases(t)
	settingstest.LockAtBlock(t, threatChecks...)
	in := toolCall(repo, "Bash", bashInput("echo color-code-violet"))
	in.Contract = siteContract("Bash")
	var out bytes.Buffer
	if !SafetyGate(context.Background(), discard(), &out, in).Denied {
		t.Fatal("not denied")
	}
	msg, got := oneNotice(t, out.String())
	if want := "OpenBox blocked Bash: ATR found a security threat. (" + runtimeDenyRule + ")"; msg != want {
		t.Fatalf("systemMessage = %q, want %q", msg, want)
	}
	if got["decision"] != DecisionDeny || got["reason"] != "OpenBox blocked this action. ATR found a security threat. Rule "+runtimeDenyRule+"." {
		t.Fatalf("agent answer changed: %v", got)
	}
}

func TestLocalDenyNoticeByKind(t *testing.T) {
	for kind, want := range map[string]string{
		"self_ack":        "OpenBox blocked Write: protects OpenBox's own settings",
		"configuration":   "OpenBox blocked Write: local configuration error\nRun `openbox doctor` to see what to fix.",
		"state_recovery":  "OpenBox blocked Write: the local check could not finish\nRetry; if this keeps happening, run `openbox doctor`.",
		"drift_held":      "OpenBox blocked Write: held once to remind the agent of your goal\nIf the change serves the goal, the agent can retry it unchanged.",
		"drift_or_judged": "OpenBox blocked Write: may drift from your goal",
	} {
		var out bytes.Buffer
		if !localDeny(&out, log.New(io.Discard, "", 0), siteContract("Write"), "s", "agent text", kind, nil) {
			t.Fatalf("%s: not handled", kind)
		}
		if msg, _ := oneNotice(t, out.String()); msg != want {
			t.Errorf("%s: systemMessage = %q\nwant %q", kind, msg, want)
		}
	}
}

func driftWriteWith(t *testing.T, c OutputContract, scope constraints.Scope, root, rel, toolUseID string) (LocalGateResult, string) {
	t.Helper()
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, filepath.FromSlash(rel)), "content": "x"})
	var out bytes.Buffer
	r := LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), c, scope, root, "Write", in, toolUseID)
	return r, out.String()
}

func TestDriftBlockNoticeCarriesTheQuestion(t *testing.T) {
	root, scope := fileBudgetSession(t, "notice-drift", devconfig.LocalActionBlock)
	var asked string
	for i := range 3 {
		r, out := driftWriteWith(t, siteContract("Write"), scope, root, "package.json", "notice-drift-"+string(rune('a'+i)))
		if !r.Handled {
			continue
		}
		msg, _ := oneNotice(t, out)
		if strings.Contains(msg, "held once") {
			continue // the first signal reminds the agent; the next one asks
		}
		asked = msg
		break
	}
	s, _ := constraints.Load(scope)
	q := s.Drift.PendingQuestion
	if q == nil || q.ID == "" {
		t.Fatalf("no drift question asked; last notice %q", asked)
	}
	if !strings.HasPrefix(asked, "OpenBox blocked Write: may drift from your goal") || !strings.Contains(asked, "Allow once") || strings.Contains(asked, q.ID) || strings.Contains(asked, "OpenBox app") {
		t.Fatalf("systemMessage = %q, want the cause and chat choices without an internal reference", asked)
	}
}

func TestNotifyModeWarningNotice(t *testing.T) {
	root, scope := fileBudgetSession(t, "notice-notify", devconfig.LocalActionNotify)
	r, out := driftWriteWith(t, siteContract("Write"), scope, root, "package.json", "notice-notify-a")
	if r.Handled || out != "" || r.Notification == "" {
		t.Fatalf("notify mode: %+v %q", r, out)
	}
	if r.Notice.Kind != NoticeWarn || !strings.Contains(r.Notice.Cause, "may drift from your goal") {
		t.Fatalf("warning notice = %+v", r.Notice)
	}
	// The adapter puts it on the gate's answer next to the agent's note.
	warning := JoinWarnings(r.Notice)
	warning.Tool = "Write"
	line, _ := WithNotice(WithContext(siteContract("Write"), "PreToolUse", r.Notification), warning).Render("", "", nil)
	msg, got := systemMessage(t, line)
	hso, _ := got["hookSpecificOutput"].(map[string]any)
	if msg != "OpenBox warning on Write: may drift from your goal" || hso["additionalContext"] != r.Notification {
		t.Fatalf("line %s", line)
	}
}

func TestVerdictNotices(t *testing.T) {
	for name, tc := range map[string]struct {
		eval client.Evaluation
		halt bool
		want string
	}{
		"block": {client.Evaluation{Verdict: client.VerdictBlock, PolicyID: "p-1", Reason: "no network from agents"}, false,
			"OpenBox blocked Bash: governance policy (p-1)\nno network from agents"},
		"halt": {client.Evaluation{Verdict: client.VerdictHalt, PolicyID: "p-2"}, true,
			"OpenBox stopped the session at Bash: governance policy (p-2)"},
		"guardrail": {client.Evaluation{Verdict: client.VerdictAllow, Guardrail: &client.GuardrailResult{Passed: false,
			Reasons: []client.GuardrailReason{{Type: "pii"}}}}, false, "OpenBox blocked Bash: guardrails [pii]"},
		"approval": {client.Evaluation{Verdict: client.VerdictRequireApproval, PolicyID: "p-3"}, false,
			"OpenBox blocked Bash: needs approval (p-3)"},
	} {
		var out bytes.Buffer
		res := ApplyDecision(&out, decision.Decision{Evaluation: tc.eval, SessionHalt: tc.halt}, false, nil, siteContract("Bash"))
		if !res.Refused {
			t.Fatalf("%s: not refused", name)
		}
		if msg, _ := oneNotice(t, out.String()); msg != tc.want {
			t.Errorf("%s: systemMessage = %q\nwant %q", name, msg, tc.want)
		}
	}
	// A call that goes on carries no notice from the verdict.
	var out bytes.Buffer
	ApplyDecision(&out, decision.Decision{Evaluation: client.Evaluation{Verdict: client.VerdictAllow}}, false, nil, siteContract("Bash"))
	if out.Len() != 0 {
		t.Fatalf("allow wrote %q", out.String())
	}
}

func TestCallSiteNoticeWinsOverTheDefault(t *testing.T) {
	stop := Notice{Kind: NoticeBlock, Cause: "may drift from your goal", Ref: "D-7"}
	var out bytes.Buffer
	localDeny(&out, log.New(io.Discard, "", 0), WithNotice(siteContract("Edit"), stop), "s", "agent text", "drift_or_judged", nil)
	if msg, _ := oneNotice(t, out.String()); msg != "OpenBox blocked Edit: may drift from your goal (D-7)" {
		t.Fatalf("systemMessage = %q", msg)
	}
}

func TestDenyUnidentifiedNotice(t *testing.T) {
	var out bytes.Buffer
	DenyUnidentified(log.New(io.Discard, "", 0), &out, SafetyInput{Contract: siteContract("Bash")})
	msg, _ := oneNotice(t, out.String())
	if msg != "OpenBox blocked Bash: this install could not be identified\nRun `openbox doctor` to repair it." {
		t.Fatalf("systemMessage = %q", msg)
	}
}

func TestSiteNoticesAreInvisibleWithoutSupport(t *testing.T) {
	var with, without bytes.Buffer
	localDeny(&without, log.New(io.Discard, "", 0), denyContract{}, "s", "agent text", "drift_held", nil)
	localDeny(&with, log.New(io.Discard, "", 0), WithNotice(denyContract{}, Notice{Tool: "Write"}), "s", "agent text", "drift_held", nil)
	if with.String() != without.String() {
		t.Fatalf("a provider that did not opt in changed: %q vs %q", with.String(), without.String())
	}
}

func TestDriftStopNoticeDetailFollowsTheBranch(t *testing.T) {
	for name, tc := range map[string]struct {
		id, text, want string
	}{
		"open question": {"D-1", "agent question text", "OpenBox blocked Edit: may drift from your goal\nReview the action and choose Allow once, This drift warning is wrong, or No in this chat."},
		"desktop allow": {"D-1", desktopRetryHint, "OpenBox blocked Edit: may drift from your goal\nAllowed once in the OpenBox app; the agent will retry it."},
		"no question":   {"", "OpenBox could not record this drift question.", "OpenBox blocked Edit: may drift from your goal"},
		"kept scope":    {"", "The developer kept the original scope.", "OpenBox blocked Edit: may drift from your goal"},
	} {
		n := driftStopNotice("may drift from your goal", tc.id, tc.text)
		n.Tool = "Edit"
		if got := n.Text(siteBudget); got != tc.want {
			t.Errorf("%s: %q\nwant %q", name, got, tc.want)
		}
	}
}

func TestNoticeWrapperKeepsAProviderWithoutAPromptPromptless(t *testing.T) {
	c := WithAlsoBreaks(siteContract("Bash"), Breaks([]string{"rule"}))
	if hasNativeAsk(c) {
		t.Fatal("a notice-wrapped contract with no native prompt reports one")
	}
	if _, free := contextFree(WithNotice(budgetOnly{}, Notice{Tool: "Bash"})); !free {
		t.Fatal("a notice-wrapped context-free contract lost it")
	}
}

// The question an ask puts to the agent is worded exactly as before notices
// existed: the further rules a call breaks go inside the question, before the
// reply instruction. Muse, which has not opted in, must see these bytes.
func TestAskQuestionWordingIsUnchanged(t *testing.T) {
	const want = "Is this in scope\nThis call also breaks:\n- rule-x. Reply `continue Q-1` to go ahead or `stop Q-1`."
	a := Ask{ID: "Q-1", Reason: "Is this in scope"}
	for name, base := range map[string]OutputContract{"not opted in": denyContract{}, "opted in": siteContract("Edit")} {
		c := WithAlsoBreaks(WithContext(base, "PreToolUse", "agent note"), Breaks([]string{"rule-x"}))
		var out bytes.Buffer
		ApplyAsk(&out, a, c)
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("%s: %q: %v", name, out.String(), err)
		}
		if got["reason"] != want {
			t.Errorf("%s: reason = %q\nwant %q", name, got["reason"], want)
		}
	}
}

func TestFailClosedNoticesNameTheOutageNotAPolicy(t *testing.T) {
	for name, tc := range map[string]struct {
		class, want string
	}{
		"unreachable":    {"timeout", "OpenBox blocked Bash: no governance decision (fail-closed)"},
		"agent disabled": {client.ClassAgentInactive, "OpenBox blocked Bash: this tool's OpenBox agent is disabled"},
	} {
		dec := ApplyFailurePolicy(decision.Decision{FailOpen: true, Class: tc.class}, FailClosed)
		var out bytes.Buffer
		ApplyDecision(&out, dec, false, nil, siteContract("Bash"))
		msg, _ := oneNotice(t, out.String())
		if head, _, _ := strings.Cut(msg, "\n"); head != tc.want {
			t.Errorf("%s: headline = %q\nwant %q", name, head, tc.want)
		}
	}
}
