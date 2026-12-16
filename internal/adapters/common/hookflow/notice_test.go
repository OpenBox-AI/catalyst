package hookflow

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// noticed is a contract that opts into user notices with a byte budget.
type noticed struct {
	OutputContract
	budget int
}

func (c noticed) NoticeBudget() int { return c.budget }

// nativeNoticed is noticed over a contract with a native prompt.
type nativeNoticed struct {
	native
	budget int
}

func (c nativeNoticed) NoticeBudget() int { return c.budget }

// budgetOnly is a ContextFree contract, as Muse's PreToolUse contract is.
type budgetOnly struct{ denyOnly }

func (budgetOnly) ReasonBudget() int { return 100 }

func systemMessage(t *testing.T, line []byte) (string, map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(line, &got); err != nil {
		t.Fatalf("line %q: %v", line, err)
	}
	msg, _ := got["systemMessage"].(string)
	return msg, got
}

func TestNoticeTextPerKind(t *testing.T) {
	for _, tc := range []struct {
		n    Notice
		want string
	}{
		{Notice{Kind: NoticeBlock, Tool: "Bash", Cause: "context exfiltration", Ref: "secret_in_tool_call/url_password"},
			"OpenBox blocked Bash: context exfiltration (secret_in_tool_call/url_password)"},
		{Notice{Kind: NoticeWarn, Tool: "apply_patch", Cause: "may drift from your goal", Ref: "D-09A2CC4BC9B60552"},
			"OpenBox warning on apply_patch: may drift from your goal (D-09A2CC4BC9B60552)"},
		{Notice{Kind: NoticeHalt, Tool: "Bash", Cause: "policy halt"},
			"OpenBox stopped the session at Bash: policy halt"},
		{Notice{Kind: NoticeBlock}, "OpenBox blocked this call"},
		{Notice{Kind: NoticeBlock, Tool: "Edit", Cause: "constraint", Detail: "  Keep edits\n inside src/api.  "},
			"OpenBox blocked Edit: constraint\nKeep edits inside src/api."},
	} {
		if got := tc.n.Text(1000); got != tc.want {
			t.Errorf("Text(%+v)\n got %q\nwant %q", tc.n, got, tc.want)
		}
	}
	if got := (Notice{}).Text(1000); got != "" {
		t.Errorf("empty notice text = %q, want empty", got)
	}
}

func TestNoticeTextRedactsAndCaps(t *testing.T) {
	secret := "AKIA" + strings.Repeat("Q", 16)
	got := Notice{Kind: NoticeBlock, Tool: "Bash", Cause: "secret", Detail: "aws_access_key_id=" + secret}.Text(1000)
	if strings.Contains(got, secret) {
		t.Fatalf("notice leaked a secret: %q", got)
	}
	long := Notice{Kind: NoticeBlock, Tool: "Bash", Cause: strings.Repeat("é", 100)}.Text(41)
	if len(long) > 41 || !utf8.ValidString(long) {
		t.Fatalf("capped text %q: %d bytes, valid=%v", long, len(long), utf8.ValidString(long))
	}
	if got := (Notice{Kind: NoticeBlock}).Text(0); got != "" {
		t.Fatalf("zero budget text = %q", got)
	}
}

func TestNoticeIsNoOpWithoutSupport(t *testing.T) {
	n := Notice{Kind: NoticeBlock, Tool: "Bash", Cause: "x"}
	want, wantApplied := denyOnly{}.Render(DecisionDeny, "reason", nil)
	got, applied := WithNotice(denyOnly{}, n).Render(DecisionDeny, "reason", nil)
	if string(got) != string(want) || applied != wantApplied {
		t.Fatalf("unsupported contract changed: %s / %s", got, applied)
	}
	// A context-free provider must stay context-free through the wrapper.
	if _, free := contextFree(WithNotice(budgetOnly{}, n)); !free {
		t.Fatal("WithNotice hid a ContextFree contract")
	}
}

func TestNoticeOnRefusalUsesCallSiteNotice(t *testing.T) {
	c := noticed{OutputContract: denyOnly{}, budget: 1000}
	n := Notice{Kind: NoticeBlock, Tool: "Bash", Cause: "context exfiltration", Ref: "secret_in_tool_call/url_password"}
	line, applied := WithNotice(c, n).Render(DecisionDeny, "agent-facing reason", nil)
	msg, got := systemMessage(t, line)
	if applied != DecisionDeny || got["decision"] != DecisionDeny || got["reason"] != "agent-facing reason" {
		t.Fatalf("decision changed: %s / %s", line, applied)
	}
	if msg != n.Text(1000) {
		t.Fatalf("systemMessage = %q", msg)
	}
}

func TestNoticeFallsBackToReasonOnRefusal(t *testing.T) {
	c := noticed{OutputContract: denyOnly{}, budget: 1000}
	for _, n := range []Notice{{}, {Kind: NoticeWarn, Tool: "Bash", Cause: "may drift", Ref: "D-1"}} {
		line, _ := WithNotice(c, n).Render(DecisionDeny, "\n  OpenBox governance: no network (policy: p1)\nsecond line", nil)
		msg, _ := systemMessage(t, line)
		want := Notice{Kind: NoticeBlock, Tool: n.Tool, Detail: "OpenBox governance: no network (policy: p1)"}.Text(1000)
		if msg != want {
			t.Fatalf("notice %+v: systemMessage = %q, want %q", n, msg, want)
		}
	}
	line, _ := WithNotice(c, Notice{Tool: "Bash"}).Render(DecisionHalt, "session halted", nil)
	if msg, _ := systemMessage(t, line); !strings.HasPrefix(msg, "OpenBox stopped the session at Bash") {
		t.Fatalf("halt systemMessage = %q", msg)
	}
}

func TestNoticeOnProceedOnlyForWarn(t *testing.T) {
	c := noticed{OutputContract: denyOnly{}, budget: 1000}
	warn := Notice{Kind: NoticeWarn, Tool: "Bash", Cause: "may drift", Ref: "D-1"}
	// A notice never makes an answer of its own.
	for _, n := range []Notice{{Kind: NoticeBlock, Tool: "Bash"}, {}, warn} {
		if line, _ := WithNotice(c, n).Render("", "", nil); len(line) != 0 {
			t.Fatalf("%+v on an empty proceed wrote %s", n, line)
		}
	}
	// A block notice never rides a call that goes on.
	ctx := WithContext(c, "PreToolUse", "agent note")
	line, _ := WithNotice(ctx, Notice{Kind: NoticeBlock, Tool: "Bash"}).Render("", "", nil)
	if msg, _ := systemMessage(t, line); msg != "" {
		t.Fatalf("block notice on a proceed: %s", line)
	}
	line, applied := WithNotice(ctx, warn).Render("", "", nil)
	if msg, _ := systemMessage(t, line); applied != "" || msg != warn.Text(1000) {
		t.Fatalf("warn on proceed: %s applied %q", line, applied)
	}
}

func TestNoticeKeepsContextAndRewrittenInputInBothOrders(t *testing.T) {
	raw := `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","updatedInput":{"amount":9007199254740993}}}`
	base := noticed{OutputContract: fixedContextContract{OutputContract: denyContract{}, line: json.RawMessage(raw)}, budget: 1000}
	warn := Notice{Kind: NoticeWarn, Tool: "Bash", Cause: "may drift"}
	for name, c := range map[string]OutputContract{
		"notice outside": WithNotice(WithContext(base, "PreToolUse", "agent note"), warn),
		"notice inside":  WithContext(WithNotice(base, warn), "PreToolUse", "agent note"),
	} {
		t.Run(name, func(t *testing.T) {
			line, _ := c.Render("", "", nil)
			if !strings.Contains(string(line), "9007199254740993") {
				t.Fatalf("lost integer precision: %s", line)
			}
			msg, got := systemMessage(t, line)
			hso, _ := got["hookSpecificOutput"].(map[string]any)
			if msg != warn.Text(1000) || hso["additionalContext"] != "agent note" || hso["updatedInput"] == nil {
				t.Fatalf("line %s", line)
			}
		})
	}
	// With no inner line, the supported order (the warning outside the
	// context it goes with) carries both.
	empty := noticed{OutputContract: denyOnly{}, budget: 1000}
	line, _ := WithNotice(WithContext(empty, "PreToolUse", "agent note"), warn).Render("", "", nil)
	msg, got := systemMessage(t, line)
	hso, _ := got["hookSpecificOutput"].(map[string]any)
	if msg != warn.Text(1000) || hso["additionalContext"] != "agent note" {
		t.Fatalf("line %s", line)
	}
}

func TestNoticeWithAlsoBreaksAndAsk(t *testing.T) {
	c := noticed{OutputContract: denyOnly{}, budget: 1000}
	n := Notice{Kind: NoticeBlock, Tool: "Edit", Cause: "constraint", Ref: "Q-3"}
	line, _ := WithAlsoBreaks(WithNotice(c, n), Breaks([]string{"repo rule"})).Render(DecisionDeny, "r", nil)
	if msg, got := systemMessage(t, line); msg != n.Text(1000) || !strings.Contains(got["reason"].(string), "repo rule") {
		t.Fatalf("line %s", line)
	}
	// A provider without a native prompt answers an ask with a deny: noticed.
	var out strings.Builder
	res := ApplyAsk(&out, Ask{ID: "Q-3", Reason: "May add an endpoint."}, WithNotice(c, Notice{Tool: "Edit"}))
	msg, _ := systemMessage(t, []byte(out.String()))
	if !res.Emitted || !strings.Contains(msg, "OpenBox blocked Edit") || !strings.Contains(msg, "Q-3") {
		t.Fatalf("ask fallback: %q", out.String())
	}
	// A native prompt already shows the reason to the developer: no notice.
	line, applied := RenderAsk(WithNotice(nativeNoticed{budget: 1000}, n), Ask{ID: "Q-3", Reason: "r"})
	if msg, _ := systemMessage(t, line); applied != DecisionAsk || msg != "" {
		t.Fatalf("native ask got a notice: %s", line)
	}
}

func TestNoticeLeavesUndecodableLineAlone(t *testing.T) {
	base := noticed{OutputContract: fixedContextContract{OutputContract: denyContract{}, line: json.RawMessage(`not json`), applied: DecisionDeny}, budget: 1000}
	line, applied := WithNotice(base, Notice{Kind: NoticeBlock}).Render(DecisionDeny, "r", nil)
	if string(line) != "not json" || applied != DecisionDeny {
		t.Fatalf("line %s applied %s", line, applied)
	}
}

// silent renders nothing for anything, as a provider contract does for a
// literal it does not know or on a marshal fault.
type silent struct{ denyOnly }

func (silent) Render(string, string, json.RawMessage) ([]byte, string) { return nil, "" }

func TestNoticeNeverTurnsAnEmptyRefusalIntoAnAnswer(t *testing.T) {
	c := WithNotice(noticed{OutputContract: silent{}, budget: 1000}, Notice{Kind: NoticeBlock, Tool: "Bash", Cause: "x"})
	for _, d := range []string{DecisionDeny, DecisionHalt, DecisionAsk, "block"} {
		if line, applied := c.Render(d, "reason", nil); len(line) != 0 || applied != "" {
			t.Fatalf("%s: wrote %s applied %q", d, line, applied)
		}
	}
	var out strings.Builder
	if res := ApplyAsk(&out, Ask{ID: "Q-1", Reason: "r"}, c); res.Emitted || out.Len() != 0 {
		t.Fatalf("ask fallback wrote %q", out.String())
	}
}

func TestNestedNoticesShowOnlyTheOutermost(t *testing.T) {
	base := noticed{OutputContract: denyOnly{}, budget: 120}
	warn := Notice{Kind: NoticeWarn, Tool: "Bash", Cause: "may drift from your goal", Ref: "D-1"}
	block := Notice{Kind: NoticeBlock, Cause: "governance policy", Ref: "policy-7"}
	c := WithNotice(WithNotice(WithContext(base, "PreToolUse", "agent note"), warn), block)

	line, _ := c.Render(DecisionDeny, "OpenBox governance: no network (policy: policy-7)", nil)
	msg, _ := systemMessage(t, line)
	want := Notice{Kind: NoticeBlock, Tool: "Bash", Cause: "governance policy", Ref: "policy-7"}.Text(120)
	if msg != want || strings.Count(msg, "OpenBox") != 1 || len(msg) > 120 {
		t.Fatalf("deny systemMessage = %q, want %q", msg, want)
	}
	line, _ = c.Render("", "", nil)
	if msg, _ := systemMessage(t, line); msg != warn.Text(120) {
		t.Fatalf("proceed systemMessage = %q, want the warning", msg)
	}
}

func TestWrappersNeverInventANativePrompt(t *testing.T) {
	n := Notice{Kind: NoticeBlock, Tool: "Edit"}
	for name, c := range map[string]OutputContract{
		"notice":  WithNotice(denyOnly{}, n),
		"context": WithContext(denyOnly{}, "PreToolUse", "note"),
		"breaks":  WithAlsoBreaks(denyOnly{}, Breaks([]string{"rule"})),
		"nested":  WithNotice(WithAlsoBreaks(WithContext(denyOnly{}, "PreToolUse", "note"), Breaks([]string{"rule"})), n),
	} {
		if hasNativeAsk(c) {
			t.Errorf("%s: a wrapper over a contract with no prompt reports a native prompt", name)
		}
		line, applied := RenderAsk(c, Ask{ID: "Q-9", Reason: "May add an endpoint."})
		var got map[string]any
		if err := json.Unmarshal(line, &got); err != nil || applied != DecisionDeny || !strings.Contains(got["reason"].(string), "continue Q-9") {
			t.Errorf("%s: ask rendered %s applied %q", name, line, applied)
		}
	}
	if !hasNativeAsk(WithNotice(WithContext(native{}, "PreToolUse", "note"), n)) {
		t.Fatal("wrappers hid a native prompt")
	}
}

func TestNoticeKeepsRealReferencesVerbatim(t *testing.T) {
	const budget = 400
	tool := "mcp__" + strings.Repeat("very_long_server_name_", 4) + "tool"
	for _, ref := range []string{
		"secret_in_tool_call/url_password", "D-09A2CC4BC9B60552", "Q-12", "S-3",
		"policy-3f2a9c1e-7b4d-4e8a-9c0f-1d2e3f4a5b6c", "ATR-2026-00020",
	} {
		got := Notice{Kind: NoticeBlock, Tool: tool, Cause: "context exfiltration", Ref: ref, Detail: "Reply in the agent chat."}.Text(budget)
		if !strings.Contains(got, "("+ref+")") {
			t.Errorf("ref %q not kept verbatim in %q", ref, got)
		}
	}
}

func TestNoticeRefSurvivesLongToolAndCauseAtTightBudget(t *testing.T) {
	n := Notice{Kind: NoticeBlock, Tool: "mcp__" + strings.Repeat("x", 300), Cause: strings.Repeat("cause ", 80), Ref: "D-09A2CC4BC9B60552"}
	if got := n.Text(220); !strings.Contains(got, "(D-09A2CC4BC9B60552)") || len(got) > 220 {
		t.Fatalf("ref lost at budget 220: %q (%d bytes)", got, len(got))
	}
}

func TestNoticeTextInvariantsAtEveryBudget(t *testing.T) {
	longTool := "mcp__" + strings.Repeat("server_", 30) + "tool"
	longCause := strings.Repeat("cause ", 60)
	runes := strings.Repeat("é漢", 80)
	var notices []Notice
	for _, k := range []NoticeKind{NoticeWarn, NoticeBlock, NoticeHalt} {
		for _, tool := range []string{"", "Bash", longTool} {
			for _, cause := range []string{"", "context exfiltration", longCause, runes} {
				for _, ref := range []string{"", "D-09A2CC4BC9B60552"} {
					for _, detail := range []string{"", "Reply in the agent chat: allow S-1 once."} {
						notices = append(notices, Notice{Kind: k, Tool: tool, Cause: cause, Ref: ref, Detail: detail})
					}
				}
			}
		}
	}
	for _, n := range notices {
		bare, _ := noticeHeads(n.Kind)
		suffix := ""
		if n.Ref != "" {
			suffix = " (" + n.Ref + ")"
		}
		minimum := len(bare + suffix)
		whole := n.Text(1 << 20)
		full := strings.SplitN(whole, "\n", 2)[0]
		// Every budget around the shortest headline and around the whole
		// text, and a stride between: past the whole text nothing changes.
		var budgets []int
		for b := 0; b <= len(whole)+2; b++ {
			near := func(x int) bool { return b >= x-2 && b <= x+2 }
			if b <= minimum+4 || near(len(whole)) || near(len(full)) || b%23 == 0 {
				budgets = append(budgets, b)
			}
		}
		for _, b := range budgets {
			got := n.Text(b)
			if len(got) > b || !utf8.ValidString(got) || strings.Count(got, "\n") > 1 {
				t.Fatalf("%+v at %d: size/shape %q", n, b, got)
			}
			head, detail, hasDetail := strings.Cut(got, "\n")
			if b >= minimum && n.Ref != "" && !strings.HasSuffix(head, "("+n.Ref+")") {
				t.Fatalf("%+v at %d: ref lost in %q", n, b, got)
			}
			if b >= minimum && (strings.Contains(got, "  ") || strings.Contains(got, ": (") ||
				strings.HasSuffix(head, ":") || strings.HasSuffix(head, " ") || strings.Contains(got, " \n")) {
				t.Fatalf("%+v at %d: unclean join %q", n, b, got)
			}
			if hasDetail && (head != full || detail == "") {
				t.Fatalf("%+v at %d: detail displaced the headline: %q vs %q", n, b, head, full)
			}
		}
	}
	if MinNoticeBudget < len("OpenBox stopped the session ()")+maxNoticeRef {
		t.Fatalf("MinNoticeBudget %d cannot hold a capped reference", MinNoticeBudget)
	}
}

func TestAskFallbackNotice(t *testing.T) {
	c := noticed{OutputContract: denyOnly{}, budget: 1000}
	// No question ID: no reference and no reply hint.
	line, _ := RenderAsk(WithNotice(c, Notice{Tool: "Edit"}), Ask{Reason: "May add an endpoint."})
	if msg, _ := systemMessage(t, line); msg != "OpenBox blocked Edit: needs your answer" {
		t.Fatalf("no-ID systemMessage = %q", msg)
	}
	// Without opt-in the fallback deny is byte-identical to before.
	plain := []byte(nil)
	plain, _ = denyOnly{}.Render(DecisionDeny, AskQuestion(Ask{ID: "Q-1", Reason: "r"}), nil)
	if got, _ := RenderAsk(WithNotice(denyOnly{}, Notice{Tool: "Edit"}), Ask{ID: "Q-1", Reason: "r"}); string(got) != string(plain) {
		t.Fatalf("unsupported fallback changed: %s vs %s", got, plain)
	}
	// A richer call-site notice wins, on both fallback paths.
	stop := Notice{Kind: NoticeBlock, Cause: "needs your answer: may add an endpoint", Ref: "Q-4"}
	for name, base := range map[string]OutputContract{"no native prompt": c, "native prompt off": nativeNoticed{budget: 1000}} {
		line, _ := RenderAsk(WithNotice(WithNotice(base, Notice{Tool: "Edit"}), stop), Ask{ID: "Q-4", Reason: "r", NoNativePrompt: true})
		msg, _ := systemMessage(t, line)
		if msg != "OpenBox blocked Edit: needs your answer: may add an endpoint (Q-4)" {
			t.Errorf("%s: systemMessage = %q", name, msg)
		}
	}
	// A native prompt that renders nothing falls back to the noticed deny.
	line, applied := RenderAsk(WithNotice(emptyNative{budget: 1000}, Notice{Tool: "Edit"}), Ask{ID: "Q-5", Reason: "r"})
	if msg, _ := systemMessage(t, line); applied != DecisionDeny || msg != "OpenBox blocked Edit: needs your answer (Q-5)\nReply `continue Q-5` or `stop Q-5` in the agent chat." {
		t.Fatalf("native-empty fallback: %s (%q)", line, applied)
	}
	// Only the notice differs from the inner chain's own fallback.
	inner, _ := RenderAsk(emptyNative{budget: 1000}, Ask{ID: "Q-5", Reason: "r"})
	var a, b map[string]any
	_ = json.Unmarshal(inner, &a)
	_ = json.Unmarshal(line, &b)
	delete(a, "systemMessage")
	delete(b, "systemMessage")
	if a["decision"] != b["decision"] || a["reason"] != b["reason"] || len(a) != len(b) {
		t.Fatalf("re-render changed the answer: %s vs %s", line, inner)
	}
}

// emptyNative has a native prompt that renders nothing.
type emptyNative struct {
	denyOnly
	budget int
}

func (emptyNative) RenderAsk(Ask) ([]byte, string) { return nil, "" }
func (c emptyNative) NoticeBudget() int            { return c.budget }
