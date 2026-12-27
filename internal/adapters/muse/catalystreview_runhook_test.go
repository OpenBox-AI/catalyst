package muse

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

var catalystReviewRef = regexp.MustCompile(`: catalyst-review (F-[0-9a-f]{24}) proceed-once`)

func TestPersonalFirstChangeReminder_Muse(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	standaloneMuseTimelineEnv(t)
	cwd := t.TempDir()
	const sid = "personal-first-change-muse"

	approvalsigtest.Confirmed(t, false)
	text := hookflowtest.FirstChange(t, museScope(t, sid, cwd))
	edit := func(id string) string {
		ev := payload("PreToolUse", sid, cwd, map[string]any{"tool_name": "write_file", "tool_use_id": id, "tool_input": map[string]string{"path": "docs.txt", "content": "hello"}})
		out, _ := runHook(t, "PreToolUse", ev)
		return out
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

func TestFirstChangeReminder_Muse(t *testing.T) {
	s := newMuseReviewSession(t, "first-change-muse")
	approvalsigtest.Confirmed(t, false)
	text := hookflowtest.FirstChange(t, museScope(t, s.sid, s.root))
	edit := func(id string) string {
		return payload("PreToolUse", s.sid, s.root, map[string]any{"tool_name": "write_file", "tool_use_id": id, "tool_input": map[string]string{"path": "docs.txt", "content": "hello"}})
	}
	out, _ := runHook(t, "PreToolUse", edit("first"))
	reason := denyReasonOf(t, out)
	if !strings.Contains(reason, "DENY — Reminder:") || !strings.Contains(reason, text) {
		t.Fatal(out)
	}
	s.admitted(edit("retry"), "retry")
}

// museReviewSession drives the hook binary's PreToolUse path for one Muse
// session, whose rule keeps the API client unchanged, with agent review on.
type museReviewSession struct {
	t    *testing.T
	sid  string
	root string
	core *fakecore.Server
}

func newMuseReviewSession(t *testing.T, sid string) museReviewSession {
	t.Helper()
	core := goalEnv(t)
	root := goalRepo(t, sid)
	lmstest.GoalScorer(t, func(string) string { return "compliant" })
	if _, err := constraints.Update(museScope(t, sid, root), func(s *constraints.State) error {
		constraints.AddConstraint(s, "do not change src/api", constraints.SourceExtracted)
		_, err := constraints.EditCheck(s, "C-1", constraints.CheckEdit{Kind: constraints.KindPathScope, Deny: []string{"src/api"}, SetDeny: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agentDecides(t)
	hookflowtest.AskRule(t, root, "src/api")
	return museReviewSession{t: t, sid: sid, root: root, core: core}
}

// apiEdit is an edit the session rule holds, made from session (a folded
// sub-agent's own session id for a sub-agent); replace makes each call a
// distinct action.
func (s museReviewSession) apiEdit(session, id, replace string) string {
	return editAuth(session, s.root, id, replace)
}

func (s museReviewSession) hold(payload string) string {
	s.t.Helper()
	out := heldHook(s.t, payload)
	m := catalystReviewRef.FindStringSubmatch(denyReasonOf(s.t, out))
	if len(m) != 2 {
		s.t.Fatalf("expected an agent-review hold: %q", out)
	}
	return m[1]
}

func (s museReviewSession) respond(session, id, ref string) {
	s.t.Helper()
	out, _ := runHook(s.t, "PreToolUse", payload("PreToolUse", session, s.root, map[string]any{"tool_name": "bash", "tool_use_id": id,
		"tool_input": map[string]string{"command": ": catalyst-review " + ref + " proceed-once 'The developer asked for this API change.'"}}))
	if note := denyReasonOf(s.t, out); !strings.Contains(note, "recorded Proceed once") {
		s.t.Fatalf("response %s: %q", id, out)
	}
}

func (s museReviewSession) admitted(payload, id string) {
	s.t.Helper()
	out, _ := runHook(s.t, "PreToolUse", payload)
	if strings.Contains(out, `"permissionDecision":"deny"`) || !slices.ContainsFunc(s.core.Inbox(), func(r fakecore.Received) bool { return r.ToolUseID() == id }) {
		s.t.Fatalf("exact retry %s was not admitted: %q", id, out)
	}
}

// Hold, the agent's response command, and the exact retry admitted: for the
// main agent, for a sub-agent folded into its parent's session, and for two
// held calls in flight at once. No developer prompt opens on any path.
func TestCatalystAgentReviewReachability_Muse(t *testing.T) {
	t.Run("main agent", func(t *testing.T) {
		s := newMuseReviewSession(t, "review-main-muse")
		ref := s.hold(s.apiEdit(s.sid, "call-main-held", "fetch('/v2/login')"))
		s.respond(s.sid, "call-main-answer", ref)
		s.admitted(s.apiEdit(s.sid, "call-main-retry", "fetch('/v2/login')"), "call-main-retry")
	})
	t.Run("sub-agent", func(t *testing.T) {
		s := newMuseReviewSession(t, "review-parent-muse")
		const child = "review-child-muse"
		lifecycle{Dir: lifecycleDir(DefaultSpoolDir())}.saveLink(subagentLink{ChildSessionID: child, ParentSessionID: s.sid, AgentID: "child-agent"})
		ref := s.hold(s.apiEdit(child, "call-sub-held", "fetch('/v2/login')"))
		s.respond(child, "call-sub-answer", ref)
		// The parent's own work does not close the sub-agent's decision.
		parent, _ := runHook(t, "PreToolUse", payload("PreToolUse", s.sid, s.root, map[string]any{"tool_name": "bash", "tool_use_id": "call-parent-status",
			"tool_input": map[string]string{"command": "git status --short"}}))
		if strings.Contains(parent, `"permissionDecision":"deny"`) {
			t.Fatalf("the parent's status call was refused: %q", parent)
		}
		s.admitted(s.apiEdit(child, "call-sub-retry", "fetch('/v2/login')"), "call-sub-retry")
	})
	t.Run("two parallel holds", func(t *testing.T) {
		s := newMuseReviewSession(t, "review-parallel-muse")
		first := s.hold(s.apiEdit(s.sid, "call-a-held", "fetch('/v2/login')"))
		second := s.hold(s.apiEdit(s.sid, "call-b-held", "fetch('/v3/login')"))
		if first == second {
			t.Fatal("two held calls share one decision")
		}
		s.respond(s.sid, "call-b-answer", second)
		s.respond(s.sid, "call-a-answer", first)
		s.admitted(s.apiEdit(s.sid, "call-a-retry", "fetch('/v2/login')"), "call-a-retry")
		s.admitted(s.apiEdit(s.sid, "call-b-retry", "fetch('/v3/login')"), "call-b-retry")
	})
	t.Run("no tool call id", func(t *testing.T) {
		s := newMuseReviewSession(t, "review-no-id-muse")
		out := heldHook(t, s.apiEdit(s.sid, "", "fetch('/v2/login')"))
		if reason := denyReasonOf(t, out); strings.Contains(reason, ": catalyst-review") || !strings.Contains(reason, "Revise the proposed action") {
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
