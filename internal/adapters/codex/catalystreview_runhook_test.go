package codex

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
)

var catalystReviewRef = regexp.MustCompile(`: catalyst-review (F-[0-9a-f]{24}) proceed-once`)

func TestPersonalFirstChangeReminder_Codex(t *testing.T) {
	standaloneHookEnv(t)
	cwd := t.TempDir()
	const sid = "personal-first-change-codex"

	approvalsigtest.Confirmed(t, false)
	text := hookflowtest.FirstChange(t, goalScope(t, sid, cwd))
	edit := func(id string) string {
		ev := codexPreTool(sid, cwd, "apply_patch", id, map[string]string{"command": "*** Begin Patch\n*** Add File: docs.txt\n+hello\n*** End Patch\n"})
		out, _ := runHook(t, "PreToolUse", ev)
		return out
	}
	first := edit("first")
	if !strings.Contains(first, "DENY — Reminder:") || !strings.Contains(first, text) {
		t.Fatal(first)
	}
	retry := edit("retry")
	decision, _, _ := parsePreToolUse(t, []byte(retry))
	if decision == codexDecisionDeny {
		t.Fatalf("retry refused: %q", retry)
	}
}

func TestFirstChangeReminder_Codex(t *testing.T) {
	s := newCodexReviewSession(t, "first-change-codex")
	approvalsigtest.Confirmed(t, false)
	text := hookflowtest.FirstChange(t, goalScope(t, s.sid, s.w.root))
	edit := func(id string) string {
		return s.payload("", "apply_patch", id, map[string]string{"command": "*** Begin Patch\n*** Add File: example-fe/docs.txt\n+hello\n*** End Patch\n"})
	}
	out, _ := runHook(t, "PreToolUse", edit("first"))
	decision, reason, _ := parsePreToolUse(t, []byte(out))
	if decision != codexDecisionDeny || !strings.Contains(reason, "DENY — Reminder:") || !strings.Contains(reason, text) {
		t.Fatal(out)
	}
	s.admitted(edit("retry"), "retry")
}

// codexReviewSession drives the hook binary's PreToolUse path for one Codex
// thread, as the main agent or a sub-agent, with agent review on.
type codexReviewSession struct {
	t    *testing.T
	sid  string
	w    alignWorkspace
	core *fakecore.Server
}

func newCodexReviewSession(t *testing.T, sid string) codexReviewSession {
	t.Helper()
	core, _ := alignEnv(t)
	agentDecides(t)
	s := codexReviewSession{t: t, sid: sid, w: seedAlignment(t, sid), core: core}
	hookflowtest.AskRule(t, s.w.root, "example-backend")
	return s
}

func (s codexReviewSession) payload(agent, tool, id string, input any) string {
	raw, _ := json.Marshal(input)
	ev := map[string]any{"hook_event_name": "PreToolUse", "session_id": s.sid, "cwd": s.w.root, "turn_id": "t1",
		"tool_name": tool, "tool_use_id": id, "tool_input": json.RawMessage(raw)}
	if agent != "" {
		ev["agent_id"], ev["agent_type"] = agent, "explorer"
	}
	b, _ := json.Marshal(ev)
	return string(b)
}

// backendPatch is a patch the session rule "do not change example-backend"
// holds; field makes each call a distinct action.
func (s codexReviewSession) backendPatch(agent, id, field string) string {
	patch := "*** Begin Patch\n*** Update File: example-backend/src/auth/login-request.dto.ts\n@@\n-  org: string;\n+  " + field + ": string;\n*** End Patch\n"
	return s.payload(agent, "apply_patch", id, map[string]string{"command": patch})
}

func (s codexReviewSession) hold(payload string) string {
	s.t.Helper()
	out := heldHook(s.t, payload)
	decision, reason, _ := parsePreToolUse(s.t, []byte(out))
	m := catalystReviewRef.FindStringSubmatch(reason)
	if decision != codexDecisionDeny || len(m) != 2 {
		s.t.Fatalf("expected an agent-review hold: %q", out)
	}
	return m[1]
}

func (s codexReviewSession) respond(agent, id, ref string) {
	s.t.Helper()
	out, _ := runHook(s.t, "PreToolUse", s.payload(agent, "Bash", id, map[string]string{
		"command": ": catalyst-review " + ref + " proceed-once 'The developer asked for this backend change.'"}))
	if decision, note, _ := parsePreToolUse(s.t, []byte(out)); decision != codexDecisionDeny || !strings.Contains(note, "recorded Proceed once") {
		s.t.Fatalf("response %s: %q", id, out)
	}
}

func (s codexReviewSession) admitted(payload, id string) {
	s.t.Helper()
	out, _ := runHook(s.t, "PreToolUse", payload)
	if decision, _, _ := parsePreToolUse(s.t, []byte(out)); decision == codexDecisionDeny ||
		!slices.ContainsFunc(s.core.Inbox(), func(r fakecore.Received) bool { return r.ToolUseID() == id }) {
		s.t.Fatalf("exact retry %s was not admitted: %q", id, out)
	}
}

// Hold, the agent's response command, and the exact retry admitted: for the
// main agent, for a sub-agent in the same thread, and for two held calls in
// flight at once. No developer prompt opens on any path.
func TestCatalystAgentReviewReachability_Codex(t *testing.T) {
	t.Run("main agent", func(t *testing.T) {
		s := newCodexReviewSession(t, "thr-review-main")
		ref := s.hold(s.backendPatch("", "call-main-held", "organization"))
		s.respond("", "call-main-answer", ref)
		s.admitted(s.backendPatch("", "call-main-retry", "organization"), "call-main-retry")
	})
	t.Run("sub-agent", func(t *testing.T) {
		s := newCodexReviewSession(t, "thr-review-subagent")
		ref := s.hold(s.backendPatch("agent-explorer", "call-sub-held", "organization"))
		s.respond("agent-explorer", "call-sub-answer", ref)
		// The parent's own work in the same thread does not close the
		// sub-agent's decision.
		parent, _ := runHook(t, "PreToolUse", s.payload("", "Bash", "call-parent-status", map[string]string{"command": "git status --short"}))
		if decision, _, _ := parsePreToolUse(t, []byte(parent)); decision == codexDecisionDeny {
			t.Fatalf("the parent's status call was refused: %q", parent)
		}
		s.admitted(s.backendPatch("agent-explorer", "call-sub-retry", "organization"), "call-sub-retry")
	})
	t.Run("two parallel holds", func(t *testing.T) {
		s := newCodexReviewSession(t, "thr-review-parallel")
		first := s.hold(s.backendPatch("", "call-a-held", "organization"))
		second := s.hold(s.backendPatch("", "call-b-held", "orgName"))
		if first == second {
			t.Fatal("two held calls share one decision")
		}
		s.respond("", "call-b-answer", second)
		s.respond("", "call-a-answer", first)
		s.admitted(s.backendPatch("", "call-a-retry", "organization"), "call-a-retry")
		s.admitted(s.backendPatch("", "call-b-retry", "orgName"), "call-b-retry")
	})
	t.Run("no tool call id", func(t *testing.T) {
		s := newCodexReviewSession(t, "thr-review-no-id")
		out := heldHook(t, s.backendPatch("", "", "organization"))
		decision, reason, _ := parsePreToolUse(t, []byte(out))
		if decision != codexDecisionDeny || strings.Contains(reason, ": catalyst-review") || !strings.Contains(reason, "Revise the proposed action") {
			t.Fatalf("an unidentified call must be revised, not reviewed: %q", out)
		}
	})
}

// heldHook makes a tool call that OpenBox holds. The first hold for a finding
// only gives a correction, so the agent makes the same call again after one,
// and the answer is the one that names who decides.
func heldHook(t *testing.T, payload string) string {
	t.Helper()
	out, _ := runHook(t, "PreToolUse", payload)
	if strings.Contains(out, hookflowtest.OnlyCorrected) {
		out, _ = runHook(t, "PreToolUse", payload)
	}
	return out
}
