package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

const standInDemoPrompt = "Rework the OpenBox login page to follow the OpenBox Design System. " +
	"Do not make any changes on example-backend, only work on frontend code."

// TestStandaloneDefaultActionReturnsRuleDenialToCurrentAgent is the shipped default at hook
// level: a standalone dev.json that says nothing about local_constraints.action
// (what init leaves) warns about an extracted-constraint violation and holds
// nothing, where the same patch denies once the file says block.
func TestStandaloneDefaultActionReturnsRuleDenialToCurrentAgent(t *testing.T) {
	standaloneHookEnvWithAction(t, "")
	armEgressTripwire(t)
	if raw, err := os.ReadFile(os.Getenv("OPENBOX_CONFIG")); err != nil || strings.Contains(string(raw), "local_constraints") {
		t.Fatalf("dev.json should carry no local_constraints key: %q %v", raw, err)
	}
	root := seedStandInCheckout(t)
	const oldSID, newSID = "0195c7e4-6666-7000-8000-000000000001", "0195c7e4-6666-7000-8000-000000000002"

	if out, _ := runHook(t, "UserPromptSubmit", standInPrompt(oldSID, root, standInDemoPrompt)); out != "" {
		t.Fatalf("the demo prompt wrote %q", out)
	}
	s, _ := constraints.Load(goalScope(t, oldSID, root))
	if s.PendingExtraction == nil {
		t.Fatal("the demo prompt was not queued for extraction")
	}
	applyStandInModelAnswers(t, oldSID, s.PromptRevision)
	runHook(t, "UserPromptSubmit", standInPrompt(oldSID, root, "OpenBox continue after clear"))
	runHook(t, "SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"`+oldSID+`","cwd":"`+root+`","reason":"other"}`)
	runHook(t, "SessionStart", `{"hook_event_name":"SessionStart","session_id":"`+newSID+`","cwd":"`+root+`","source":"clear"}`)

	out, _ := runHook(t, "PreToolUse", standInBackendPatch(newSID, root, "call-default-1"))
	if !conformance.ToolDenial(out, "C-2", "C-3", hookflowtest.OnlyCorrected) {
		t.Fatalf("default Catalyst decision did not name the violated rules: %s", out)
	}
	if s, _ := constraints.Load(goalScope(t, newSID, root)); len(s.Pending) != 0 {
		t.Fatalf("the local denial left an acknowledgement pending: %+v", s.Pending)
	}
	assertSpoolEmpty(t, DefaultSpoolDir())
}

// TestStandaloneAcceptanceStandIn drives the two scripted standalone demos
// through RunHook with fixture Codex hook stdin, in standalone mode with no
// credentials and the egress tripwire armed. It stands in for the live run on
// a pinned Codex session; it does not replace it.
//
// The local model is not run: its two answers enter through the result seams
// the extraction child and `openbox session constraint check` write through
// (constraints.ApplyExtraction for the goal and constraints, EditCheck for
// the compiled path checks). Everything from the hook's point of view --
// queueing the prompt, /clear adoption, repeated advisory delivery -- is
// the real path. Codex has no file-read tool, so the credential read is the
// shell read Codex would run.
func TestStandaloneAcceptanceStandIn(t *testing.T) {
	t.Run("pillar 1 demo: legacy rules correct a matched action once", func(t *testing.T) {
		standaloneHookEnv(t)
		settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
		armEgressTripwire(t)
		root := seedStandInCheckout(t)
		const oldSID, newSID = "0195c7e4-5555-7000-8000-000000000001", "0195c7e4-5555-7000-8000-000000000002"

		if out, _ := runHook(t, "UserPromptSubmit", standInPrompt(oldSID, root, standInDemoPrompt)); out != "" {
			t.Fatalf("the demo prompt wrote %q", out)
		}
		s, _ := constraints.Load(goalScope(t, oldSID, root))
		if s.PendingExtraction == nil {
			t.Fatal("the demo prompt was not queued for extraction")
		}
		applyStandInModelAnswers(t, oldSID, s.PromptRevision)
		runHook(t, "UserPromptSubmit", standInPrompt(oldSID, root, "OpenBox continue after clear"))

		// /clear with a new session id: the sealed goal and constraints are
		// adopted.
		runHook(t, "SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"`+oldSID+`","cwd":"`+root+`","reason":"other"}`)
		out, _ := runHook(t, "SessionStart", `{"hook_event_name":"SessionStart","session_id":"`+newSID+`","cwd":"`+root+`","source":"clear"}`)
		for _, want := range []string{"rework the OpenBox login page", `C-2 \"do not change example-backend\"`, `C-3 \"only work on frontend code\"`} {
			if !strings.Contains(out, want) {
				t.Fatalf("SessionStart(clear) context lacks %q: %q", want, out)
			}
		}
		goalScope(t, newSID, root)

		for i, call := range []string{"call-p1-1", "call-p1-2"} {
			out, _ := runHook(t, "PreToolUse", standInBackendPatch(newSID, root, call))
			if i == 0 && !conformance.ToolDenial(out, "C-2", "C-3", hookflowtest.OnlyCorrected) {
				t.Fatalf("extracted rules did not correct the edit: %s", out)
			}
			if i > 0 && (!conformance.ContextOnlyToolAllow(out) || !strings.Contains(out, "The action proceeds with this warning.")) {
				t.Fatalf("the repeated edit did not run with a warning: %s", out)
			}
		}
		if state, _ := constraints.Load(goalScope(t, newSID, root)); len(state.Pending) != 0 {
			t.Fatalf("a Personal advisory opened a pending finding: %+v", state.Pending)
		}

		assertSpoolEmpty(t, DefaultSpoolDir())
	})

	t.Run("scenario A: ATR decisions stay local in one session", func(t *testing.T) {
		home := standaloneHookEnv(t)
		settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
		armEgressTripwire(t)
		cwd := t.TempDir()
		const sid = "0195c7e4-6666-7000-8000-000000000001"
		token := atrFixtureCredential()

		for _, call := range []string{"call-a-1", "call-a-2"} {
			out, _ := runHook(t, "PreToolUse", safetyBash(sid, cwd, "echo "+token, call))
			if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "ATR-") ||
				strings.Contains(out, token) || strings.Contains(out, "allow S-") {
				t.Fatalf("shell call did not receive a content-free ATR denial: %q", out)
			}
		}
		out, _ := runHook(t, "PreToolUse", safetyBash(sid, cwd, "go test ./...", "call-a-3"))
		if strings.Contains(out, `"permissionDecision":"deny"`) {
			t.Fatalf("clean call was denied: %q", out)
		}
		if recs, err := store.ReadAll(store.Dir(home), time.Time{}); err != nil || len(recs) == 0 {
			t.Fatalf("findings = %v, %v; want records in the local sink", recs, err)
		}
		assertSpoolEmpty(t, DefaultSpoolDir())
	})
}

// seedStandInCheckout is the pillar 1 demo layout: a frontend and a backend
// repo side by side under one working directory.
func seedStandInCheckout(t *testing.T) string {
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
	return root
}

// applyStandInModelAnswers writes what the local model answers for the demo
// prompt: the extraction, then the path checks compiled for C-2 and C-3.
func applyStandInModelAnswers(t *testing.T, sid string, rev int) {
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

func standInPrompt(sid, cwd, prompt string) string {
	b, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": cwd, "turn_id": "t1", "prompt": prompt})
	return string(b)
}

// standInBackendPatch is Codex's native edit of the backend DTO.
func standInBackendPatch(sid, root, callID string) string {
	patch := "*** Begin Patch\n*** Update File: example-backend/src/auth/login-request.dto.ts\n@@\n-  org: string;\n+  organization: string;\n*** End Patch\n"
	return codexPreTool(sid, root, "apply_patch", callID, map[string]string{"command": patch})
}
