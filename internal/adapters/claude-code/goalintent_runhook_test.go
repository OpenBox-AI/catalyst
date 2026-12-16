package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestGoalIntentEntryPoints(t *testing.T) {
	standaloneHookEnv(t)
	armEgressTripwire(t)
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECT_DIR", root)
	const task = "Improve the login form in example-fe. Do not change example-backend."
	const invocation = "/ak-cook implement plans/login.md"
	writeTree(t, root, "plans/login.md", task)
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("Outside checkout content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "plans", "escape.md")); err != nil {
		t.Fatal(err)
	}

	load := func(sid string) constraints.State {
		t.Helper()
		s, err := constraints.Load(goalScope(t, sid, root))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	expand := func(sid, prompt string) {
		t.Helper()
		payload, err := json.Marshal(map[string]string{
			"hook_event_name": "UserPromptExpansion", "session_id": sid, "cwd": root, "prompt": prompt,
			"expansion_type": "slash_command", "command_name": "ak-cook",
			"command_source": "user", "command_args": "NEVER_USE_EXPANSION_ARGUMENTS",
		})
		if err != nil {
			t.Fatal(err)
		}
		if out := runHookOut(t, "UserPromptExpansion", string(payload)); out != "" {
			t.Errorf("expansion wrote to stdout: %q", out)
		}
	}
	queued := func(sid, want string) {
		t.Helper()
		s := load(sid)
		if s.PromptRevision != 1 || s.PendingExtraction == nil || len(s.PendingExtraction.Prompts) != 1 {
			t.Fatalf("pending intent for %s at revision %d: %+v", sid, s.PromptRevision, s.PendingExtraction)
		}
		if got := s.PendingExtraction.Prompts[0]; !strings.Contains(got, want) || strings.Contains(got, "NEVER_USE_EXPANSION_ARGUMENTS") {
			t.Errorf("intent for %s: %q, want %q and no expansion arguments", sid, got, want)
		}
	}

	t.Run("direct prompt and explicit plan", func(t *testing.T) {
		runHookOut(t, "UserPromptSubmit", promptAt("intent-direct", root, task))
		queued("intent-direct", task)

		const sid = "intent-plan"
		expand(sid, invocation)
		if s := load(sid); s.PromptRevision != 0 {
			t.Fatal("expansion without a gated developer prompt queued intent")
		}
		runHookOut(t, "UserPromptSubmit", promptAt(sid, root, invocation))
		expand(sid, invocation)
		expand(sid, "/ak-cook implement plans/escape.md")
		queued(sid, task)
	})
	// A prompt is a plan request only when it names a plan file in the
	// checkout (a link out of it is not one): without one it is ordinary
	// intent, queued as it is, and nothing outside the checkout is read.
	t.Run("a prompt without a readable plan file is ordinary intent", func(t *testing.T) {
		const sid = "intent-missing"
		runHookOut(t, "UserPromptSubmit", promptAt(sid, root, task))
		for i, prompt := range []string{
			"/ak-cook implement this plan",
			"/ak-cook implement plans/escape.md",
		} {
			if out := runHookOut(t, "UserPromptSubmit", promptAt(sid, root, prompt)); strings.Contains(out, "plan path") {
				t.Errorf("a plan was asked for on %q: %q", prompt, out)
			}
			s := load(sid)
			if s.PromptRevision != i+2 || s.PendingExtraction == nil {
				t.Fatalf("pending intent at revision %d: %+v", s.PromptRevision, s.PendingExtraction)
			}
			if got := s.PendingExtraction.Prompts[len(s.PendingExtraction.Prompts)-1]; got != prompt {
				t.Errorf("queued %q, want the prompt %q", got, prompt)
			}
			for _, p := range s.PendingExtraction.Prompts {
				if strings.Contains(p, "Outside checkout content") {
					t.Fatal("a file outside the checkout was read as the plan")
				}
			}
		}
	})
	// In plan mode, "this plan" asks for a plan; with no file to read, the
	// prompt's words are queued and the developer is told.
	t.Run("plan mode without a plan file tells the developer", func(t *testing.T) {
		const sid = "intent-plan-mode"
		payload, _ := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": root,
			"permission_mode": "plan", "prompt": "Implement this plan"})
		if out := runHookOut(t, "UserPromptSubmit", string(payload)); !strings.Contains(out, "plan path") {
			t.Errorf("the developer was not told: %q", out)
		}
		queued(sid, "Implement this plan")
		if s := load(sid); s.IntentCapture == nil || s.IntentCapture.Status != constraints.IntentMissingPlan {
			t.Errorf("intent capture = %+v", s.IntentCapture)
		}
	})
	t.Run("agent turns carry no intent", func(t *testing.T) {
		const sid = "intent-injected"
		payload, _ := json.Marshal(map[string]string{
			"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": root,
			"source": "schedule_wakeup", "prompt": invocation,
		})
		runHookOut(t, "UserPromptSubmit", string(payload))
		expand(sid, invocation)
		if s := load(sid); s.PromptRevision != 0 {
			t.Fatalf("injected prompt queued intent: %+v", s.PendingExtraction)
		}
	})
	assertSpoolEmpty(t, DefaultSpoolDir())
}
