package codex

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

func TestGoalIntentEntryPoints(t *testing.T) {
	standaloneHookEnv(t)
	armEgressTripwire(t)
	root := t.TempDir()
	const task = "Improve the login form in example-fe. Do not change example-backend."
	const invocation = "/ak-cook implement plans/login.md"
	writeTree(t, root, "plans/login.md", task)
	writeTree(t, root, "example-fe/src/login.tsx", "export const Login = () => null;\n")

	load := func(sid string) constraints.State {
		t.Helper()
		s, err := constraints.Load(goalScope(t, sid, root))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	submit := func(sid, turn, prompt, agent string) string {
		t.Helper()
		payload, err := json.Marshal(map[string]string{
			"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": root, "turn_id": turn,
			"prompt": prompt, "agent_id": agent,
		})
		if err != nil {
			t.Fatal(err)
		}
		out, _ := runHook(t, "UserPromptSubmit", string(payload))
		return out
	}
	queued := func(sid, want string) {
		t.Helper()
		s := load(sid)
		if s.PromptRevision != 1 || s.PendingExtraction == nil || len(s.PendingExtraction.Prompts) != 1 {
			t.Fatalf("pending intent for %s at revision %d: %+v", sid, s.PromptRevision, s.PendingExtraction)
		}
		if got := s.PendingExtraction.Prompts[0]; !strings.Contains(got, want) {
			t.Errorf("intent for %s: %q, want %q", sid, got, want)
		}
	}

	t.Run("direct prompt and explicit plan", func(t *testing.T) {
		const direct = "0195c7e4-aaaa-7000-8000-000000000001"
		submit(direct, "direct", task, "")
		queued(direct, task)

		const sid = "0195c7e4-aaaa-7000-8000-000000000002"
		submit(sid, "plan", invocation, "")
		submit(sid, "plan", invocation, "")
		queued(sid, task)

		command := "cat " + filepath.Join(root, "example-fe/src/login.tsx")
		out, _ := runHook(t, "PreToolUse", codexPreTool(sid, root, "Bash", "discover", map[string]string{"command": command}))
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "latest prompt") {
			t.Errorf("missing pending-intent refusal on discovery: %q", out)
		}
	})
	// latest checks the newest queued intent, after earlier prompts.
	latest := func(sid, want string, revision int) {
		t.Helper()
		s := load(sid)
		if s.PromptRevision != revision || s.PendingExtraction == nil || len(s.PendingExtraction.Prompts) == 0 {
			t.Fatalf("pending intent for %s at revision %d: %+v", sid, s.PromptRevision, s.PendingExtraction)
		}
		if got := s.PendingExtraction.Prompts[len(s.PendingExtraction.Prompts)-1]; !strings.Contains(got, want) {
			t.Errorf("intent for %s: %q, want %q", sid, got, want)
		}
	}
	// A prompt is a plan request only when it names a plan file in the
	// checkout: without one it is ordinary intent, queued as it is.
	t.Run("a prompt without a plan file is ordinary intent", func(t *testing.T) {
		const sid = "0195c7e4-aaaa-7000-8000-000000000003"
		submit(sid, "prior", task, "")
		if out := submit(sid, "missing", "/ak-cook implement this plan", ""); strings.Contains(out, "plan path") {
			t.Errorf("a plan was asked for: %q", out)
		}
		latest(sid, "/ak-cook implement this plan", 2)
		if s := load(sid); s.IntentCapture == nil || s.IntentCapture.Source != constraints.IntentSourcePrompt {
			t.Errorf("intent capture = %+v", s.IntentCapture)
		}
	})
	// Pending extraction holds edits until the new intent is available.
	t.Run("a new prompt holds edits until its intent is available", func(t *testing.T) {
		const sid = "0195c7e4-aaaa-7000-8000-000000000005"
		scope := goalScope(t, sid, root)
		if _, err := constraints.Update(scope, func(s *constraints.State) error {
			s.Extracted.Goal = constraints.Goal{Source: constraints.SourceCLI, Text: "Update the old login task", Status: constraints.GoalActive,
				Revision: 1, AreaPaths: []string{"old-login/**"}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		scores := lmstest.GoalScorer(t, func(string) string { return "compliant" })
		submit(sid, "missing", "/ak-cook implement this plan", "")
		edit := "*** Begin Patch\n*** Add File: example-fe/new.ts\n+fixture\n*** End Patch"
		out, _ := runHook(t, "PreToolUse", codexPreTool(sid, root, "apply_patch", "edit", map[string]string{"command": edit}))
		if scores.Load() != 0 || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "latest prompt") || strings.Contains(out, "old login task") {
			t.Fatalf("incorrect pending-intent refusal: %s (goal scores %d)", out, scores.Load())
		}
		if s := load(sid); len(constraints.PendingDriftQuestions(s)) != 0 || s.EffectiveGoal().Revision != 1 {
			t.Fatalf("the new prompt changed the old goal or opened a question: %+v", s)
		}
		submit(sid, "corrected", invocation, "")
		latest(sid, task, 2)
		if !constraints.ApplyExtraction(scope, 2, lms.ExtractResult{Revision: 2, Op: lms.GoalReplace, Goal: task, AreaPaths: []string{"example-fe/**"}}) {
			t.Fatal("failed to apply corrected intent")
		}
		if s := load(sid); s.PendingExtraction != nil || s.EffectiveGoal().Text != task {
			t.Fatalf("missing corrected goal after extraction: %+v", s.EffectiveGoal())
		}
		out, _ = runHook(t, "PreToolUse", codexPreTool(sid, root, "apply_patch", "retry", map[string]string{"command": edit}))
		decision, _, _ := parsePreToolUse(t, []byte(out))
		if decision != "" || !strings.Contains(out, "ALLOW") || scores.Load() != 1 {
			t.Fatalf("corrected goal did not permit the edit: %q (goal scores %d)", out, scores.Load())
		}
	})
	t.Run("agent turns carry no intent", func(t *testing.T) {
		const sid = "0195c7e4-aaaa-7000-8000-000000000004"
		submit(sid, "agent-turn", invocation, "agent-id")
		if s := load(sid); s.PromptRevision != 0 {
			t.Fatalf("agent prompt queued intent: %+v", s.PendingExtraction)
		}
	})
	t.Run("the app's suggestion request carries no intent", func(t *testing.T) {
		const sid = "0195c7e4-aaaa-7000-8000-000000000006"
		var request string
		if err := json.Unmarshal([]byte(suggestionRequestJSON), &request); err != nil {
			t.Fatal(err)
		}
		submit(sid, "suggestions", request, "")
		if s := load(sid); s.PromptRevision != 0 || s.PendingExtraction != nil || len(s.AllConstraints()) != 0 {
			t.Fatalf("a tool-generated suggestion request queued intent: %+v", s.PendingExtraction)
		}
	})
	assertSpoolEmpty(t, DefaultSpoolDir())
}
