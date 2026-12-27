package claudecode

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
)

var catalystReviewRef = regexp.MustCompile(`: catalyst-review (F-[0-9a-f]{24}) proceed-once`)

func TestPersonalFirstChangeReminder_Claude(t *testing.T) {
	standaloneHookEnv(t)
	cwd := t.TempDir()
	const sid = "personal-first-change-claude-code"
	payloadFor := func(tool, id string, input any) string {
		raw, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": sid, "cwd": cwd, "tool_name": tool, "tool_use_id": id, "tool_input": input})
		return string(raw)
	}
	approvalsigtest.Confirmed(t, false)
	text := hookflowtest.FirstChange(t, goalScope(t, sid, cwd))
	edit := func(id string) string {
		ev := payloadFor("Write", id, map[string]string{"file_path": cwd + "/docs.txt", "content": "hello"})
		return runHookOut(t, "PreToolUse", ev)
	}
	first := edit("first")
	if !strings.Contains(first, "DENY — Reminder:") || !strings.Contains(first, text) {
		t.Fatal(first)
	}
	retry := edit("retry")
	if strings.Contains(retry, `"permissionDecision":"deny"`) {
		t.Fatalf("retry refused: %q", retry)
	}
}

func TestFirstChangeReminder_Claude(t *testing.T) {
	s := newClaudeReviewSession(t, "first-change-claude-code")
	approvalsigtest.Confirmed(t, false)
	text := hookflowtest.FirstChange(t, goalScope(t, s.sid, s.w.root))
	edit := func(id string) string {
		return s.payload("", "Write", id, map[string]string{"file_path": s.w.root + "/example-fe/docs.txt", "content": "hello"})
	}
	out := runHookOut(t, "PreToolUse", edit("first"))
	decision, reason := denyOf(t, out)
	if decision != ccDecisionDeny || !strings.Contains(reason, "DENY — Reminder:") || !strings.Contains(reason, text) {
		t.Fatal(out)
	}
	s.admitted(edit("retry"), "retry")
}

// claudeReviewSession drives the hook binary's PreToolUse path for one
// session, as the main agent or a sub-agent, with agent review on.
type claudeReviewSession struct {
	t    *testing.T
	sid  string
	w    alignWorkspace
	core *fakecore.Server
}

func newClaudeReviewSession(t *testing.T, sid string) claudeReviewSession {
	t.Helper()
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	core, _ := alignEnv(t)
	agentDecides(t)
	s := claudeReviewSession{t: t, sid: sid, w: seedAlignment(t, sid), core: core}
	hookflowtest.AskRule(t, s.w.root, "example-backend")
	return s
}

func (s claudeReviewSession) payload(agent, tool, id string, input any) string {
	raw, _ := json.Marshal(input)
	ev := map[string]any{"hook_event_name": "PreToolUse", "session_id": s.sid, "cwd": s.w.root,
		"tool_name": tool, "tool_use_id": id, "tool_input": json.RawMessage(raw)}
	if agent != "" {
		ev["agent_id"], ev["agent_type"] = agent, "general-purpose"
	}
	b, _ := json.Marshal(ev)
	return string(b)
}

// backendEdit is an edit the session rule "do not change example-backend"
// holds; replacement makes each call a distinct action.
func (s claudeReviewSession) backendEdit(agent, id, replacement string) string {
	return s.payload(agent, "Edit", id, map[string]string{
		"file_path": s.w.backendFile, "old_string": "org: string;", "new_string": replacement})
}

func (s claudeReviewSession) hold(payload string) string {
	s.t.Helper()
	out := heldHook(s.t, payload)
	decision, reason := denyOf(s.t, out)
	m := catalystReviewRef.FindStringSubmatch(reason)
	if decision != ccDecisionDeny || len(m) != 2 {
		s.t.Fatalf("expected an agent-review hold: %q", out)
	}
	return m[1]
}

func (s claudeReviewSession) respond(agent, id, ref string) {
	s.t.Helper()
	out := runHookOut(s.t, "PreToolUse", s.payload(agent, "Bash", id, map[string]string{
		"command": ": catalyst-review " + ref + " proceed-once 'The developer asked for this backend change.'"}))
	if decision, note := denyOf(s.t, out); decision != ccDecisionDeny || !strings.Contains(note, "recorded Proceed once") {
		s.t.Fatalf("response %s: %q", id, out)
	}
}

func (s claudeReviewSession) admitted(payload, id string) {
	s.t.Helper()
	out := runHookOut(s.t, "PreToolUse", payload)
	if strings.Contains(out, `"permissionDecision":"deny"`) || !slices.ContainsFunc(s.core.Inbox(), func(r fakecore.Received) bool { return r.ToolUseID() == id }) {
		s.t.Fatalf("exact retry %s was not admitted: %q", id, out)
	}
}

// Hold, the agent's response command, and the exact retry admitted: for the
// main agent, for a sub-agent sharing the session, and for two held calls in
// flight at once. No developer prompt opens on any path.
func TestCatalystAgentReviewReachability_Claude(t *testing.T) {
	t.Run("main agent", func(t *testing.T) {
		s := newClaudeReviewSession(t, "sess-review-main")
		ref := s.hold(s.backendEdit("", "toolu_main_held", "organization: string;"))
		s.respond("", "toolu_main_answer", ref)
		s.admitted(s.backendEdit("", "toolu_main_retry", "organization: string;"), "toolu_main_retry")
	})
	t.Run("sub-agent", func(t *testing.T) {
		s := newClaudeReviewSession(t, "sess-review-subagent")
		ref := s.hold(s.backendEdit("agent-scout", "toolu_sub_held", "organization: string;"))
		// The parent's own work in the same session does not close the
		// sub-agent's decision.
		s.respond("agent-scout", "toolu_sub_answer", ref)
		parent := runHookOut(t, "PreToolUse", s.payload("", "Read", "toolu_parent_read", map[string]string{"file_path": s.w.loginForm}))
		if strings.Contains(parent, `"permissionDecision":"deny"`) {
			t.Fatalf("the parent's read was refused: %q", parent)
		}
		s.admitted(s.backendEdit("agent-scout", "toolu_sub_retry", "organization: string;"), "toolu_sub_retry")
	})
	t.Run("two parallel holds", func(t *testing.T) {
		s := newClaudeReviewSession(t, "sess-review-parallel")
		first := s.hold(s.backendEdit("", "toolu_a_held", "organization: string;"))
		second := s.hold(s.backendEdit("", "toolu_b_held", "org: string; // renamed"))
		if first == second {
			t.Fatal("two held calls share one decision")
		}
		s.respond("", "toolu_b_answer", second)
		s.respond("", "toolu_a_answer", first)
		s.admitted(s.backendEdit("", "toolu_a_retry", "organization: string;"), "toolu_a_retry")
		s.admitted(s.backendEdit("", "toolu_b_retry", "org: string; // renamed"), "toolu_b_retry")
	})
	t.Run("no tool call id", func(t *testing.T) {
		s := newClaudeReviewSession(t, "sess-review-no-id")
		out := heldHook(t, s.backendEdit("", "", "organization: string;"))
		decision, reason := denyOf(t, out)
		if decision != ccDecisionDeny || strings.Contains(reason, ": catalyst-review") || !strings.Contains(reason, "Revise the proposed action") {
			t.Fatalf("an unidentified call must be revised, not reviewed: %q", out)
		}
	})
}

// heldHook makes a tool call that OpenBox holds. The first hold for a finding
// only gives a correction, so the agent makes the same call again after one,
// and the answer is the one that names who decides.
func heldHook(t *testing.T, payload string) string {
	t.Helper()
	out := runHookOut(t, "PreToolUse", payload)
	if strings.Contains(out, hookflowtest.OnlyCorrected) {
		out = runHookOut(t, "PreToolUse", payload)
	}
	return out
}
