package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
)

// TestStandaloneAcceptanceStandIn drives the two scripted standalone demos
// through RunHook with fixture hook stdin, in standalone mode with no
// credentials and the egress tripwire armed. It stands in for the live run on
// a pinned Claude Code session; it does not replace it.
//
// The local model is not run: its two answers enter through the result seams
// the extraction child and `openbox session constraint check` write through
// (constraints.ApplyExtraction for the goal and constraints, EditCheck for
// the compiled path checks). Everything from the hook's point of view --
// queueing the prompt, /clear adoption, the deny, the ack and the retry -- is
// the real path.
func TestStandaloneAcceptanceStandIn(t *testing.T) {
	// The developer confirmed each lasting answer (the confirmation
	// process itself is covered by cmd/openbox and hookflow tests).
	t.Run("extracted rules correct the action and its retry runs with a warning", func(t *testing.T) {
		standaloneHookEnv(t)
		settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
		armEgressTripwire(t)
		w := seedDemoCheckout(t)
		const oldSID, newSID = "standin-p1-old", "standin-p1-new"

		// The login-page prompt is queued for extraction, never answered
		// inline.
		if out := runHookOut(t, "UserPromptSubmit", promptAt(oldSID, w.root, demoPrompt)); out != "" {
			t.Fatalf("the demo prompt wrote %q", out)
		}
		s, _ := constraints.Load(goalScope(t, oldSID, w.root))
		if s.PendingExtraction == nil {
			t.Fatal("the demo prompt was not queued for extraction")
		}
		applyDemoModelAnswers(t, oldSID, s.PromptRevision)
		runHookOut(t, "UserPromptSubmit", promptAt(oldSID, w.root, "OpenBox continue after clear"))

		// /clear: the new session adopts the sealed goal and constraints.
		runHookOut(t, "SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"`+oldSID+`","cwd":"`+w.root+`","reason":"clear"}`)
		lines := hookLines(t, runHookOut(t, "SessionStart", `{"hook_event_name":"SessionStart","session_id":"`+newSID+`","cwd":"`+w.root+`","source":"clear"}`))
		if len(lines) != 1 {
			t.Fatalf("SessionStart(clear) wrote %d lines, want 1", len(lines))
		}
		_, ctx := contextOf(lines[0])
		assertDemoBlock(t, ctx)
		goalScope(t, newSID, w.root)

		for i, id := range []string{"toolu_p1_1", "toolu_p1_2"} {
			out := runHookOut(t, "PreToolUse", w.backendEdit(newSID, id))
			if i == 0 && !conformance.ToolDenial(out, "C-2", "C-3", hookflowtest.OnlyCorrected) {
				t.Fatalf("extracted rules did not correct the edit: %s", out)
			}
			if i > 0 && (!conformance.ContextOnlyToolAllow(out) || !strings.Contains(out, "The action proceeds with this warning.")) {
				t.Fatalf("the repeated edit did not run with a warning: %s", out)
			}
		}
		assertSpoolEmpty(t, DefaultSpoolDir())
	})

	t.Run("ATR denials stay local and a clean call proceeds", func(t *testing.T) {
		standaloneHookEnv(t)
		settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
		armEgressTripwire(t)
		cwd := t.TempDir()
		const sid = "standin-scenario-a"
		out := runHookOut(t, "UserPromptSubmit", promptAt(sid, cwd, atrTestPrompt))
		if !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "ATR-2026-00001") ||
			strings.Contains(out, atrTestPrompt) || strings.Contains(out, "allow S-") {
			t.Fatalf("unexpected prompt outcome: %s", out)
		}
		for _, id := range []string{"toolu_a_1", "toolu_a_2"} {
			assertSafetyDenyLine(t, id, runHookOut(t, "PreToolUse", bashPreTool(sid, cwd, atrTestCommand, id)))
		}
		if out := runHookOut(t, "PreToolUse", bashPreTool(sid, cwd, "echo hello", "toolu_clean")); !conformance.ContextOnlyToolAllow(out) {
			t.Fatalf("a clean call received a safety response: %s", out)
		}
		assertSpoolEmpty(t, DefaultSpoolDir())
	})
}

// TestStandaloneDefaultActionReturnsRuleDenialToCurrentAgent is the shipped default at hook
// level: a standalone dev.json that says nothing about local_constraints.action
// (what init leaves) warns about an extracted-constraint violation and holds
// nothing, where the same edit denies once the file says block.
func TestStandaloneDefaultActionReturnsRuleDenialToCurrentAgent(t *testing.T) {
	standaloneHookEnvWithAction(t, "")
	armEgressTripwire(t)
	if raw, err := os.ReadFile(os.Getenv("OPENBOX_CONFIG")); err != nil || strings.Contains(string(raw), "local_constraints") {
		t.Fatalf("dev.json should carry no local_constraints key: %q %v", raw, err)
	}
	w := seedDemoCheckout(t)
	const oldSID, newSID = "standin-default-old", "standin-default-new"

	if out := runHookOut(t, "UserPromptSubmit", promptAt(oldSID, w.root, demoPrompt)); out != "" {
		t.Fatalf("the demo prompt wrote %q", out)
	}
	s, _ := constraints.Load(goalScope(t, oldSID, w.root))
	if s.PendingExtraction == nil {
		t.Fatal("the demo prompt was not queued for extraction")
	}
	applyDemoModelAnswers(t, oldSID, s.PromptRevision)
	runHookOut(t, "UserPromptSubmit", promptAt(oldSID, w.root, "OpenBox continue after clear"))
	runHookOut(t, "SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"`+oldSID+`","cwd":"`+w.root+`","reason":"clear"}`)
	runHookOut(t, "SessionStart", `{"hook_event_name":"SessionStart","session_id":"`+newSID+`","cwd":"`+w.root+`","source":"clear"}`)

	out := runHookOut(t, "PreToolUse", w.backendEdit(newSID, "toolu_default_1"))
	if !conformance.ToolDenial(out, "C-2", "C-3", hookflowtest.OnlyCorrected) {
		t.Fatalf("default Catalyst decision did not name the violated rules: %s", out)
	}
	if s, _ := constraints.Load(goalScope(t, newSID, w.root)); len(s.Pending) != 0 {
		t.Fatalf("the local denial left an acknowledgement pending: %+v", s.Pending)
	}
	assertSpoolEmpty(t, DefaultSpoolDir())
}

// seedDemoCheckout is the pillar 1 demo layout: a frontend and a backend
// repo side by side under one working directory.
func seedDemoCheckout(t *testing.T) alignWorkspace {
	t.Helper()
	root := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if canon, err := filepath.EvalSymlinks(root); err == nil {
		root = canon
	}
	writeTree(t, root, "example-fe/package.json", `{"dependencies":{"react":"19.1.0"}}`)
	writeTree(t, root, "example-fe/src/login.tsx", "export const Login = () => null;\n")
	writeTree(t, root, "example-backend/package.json", `{"dependencies":{"@nestjs/core":"11"}}`)
	writeTree(t, root, "example-backend/src/auth/login-request.dto.ts", "export class LoginRequestDto {\n  org: string;\n}\n")
	return alignWorkspace{root: root,
		backendFile: filepath.Join(root, "example-backend/src/auth/login-request.dto.ts"),
		loginForm:   filepath.Join(root, "example-fe/src/login.tsx")}
}

// applyDemoModelAnswers writes what the local model answers for the demo
// prompt: the extraction, then the path checks compiled for C-2 and C-3.
func applyDemoModelAnswers(t *testing.T, sid string, rev int) {
	t.Helper()
	scope := goalScopeOf(t, sid)
	if !constraints.ApplyExtraction(scope, rev, lms.ExtractResult{
		Revision: rev, Op: lms.GoalReplace, Goal: "rework the OpenBox login page",
		NewConstraints: []string{"follow the OpenBox design system", "do not change example-backend", "only work on frontend code"},
	}) {
		t.Fatal("the extraction answer was not applied")
	}
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		for id, e := range map[string]constraints.CheckEdit{
			"C-2": {Kind: constraints.KindPathScope, Deny: []string{"example-backend"}, SetDeny: true},
			"C-3": {Kind: constraints.KindPathScope, Allow: []string{"example-fe"}, SetAllow: true},
		} {
			if c, err := constraints.EditCheck(s, id, e); err != nil || !c.Check.Enforcing() {
				t.Fatalf("check %s: %+v %v", id, c.Check, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func promptAt(sid, cwd, prompt string) string {
	b, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": cwd, "prompt": prompt})
	return string(b)
}
