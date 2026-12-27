package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// promptIntent submits prompt as the developer's and returns the session
// state and what the hook wrote.
func promptIntent(t *testing.T, scope constraints.Scope, prompt string, planMode bool) (constraints.State, string) {
	t.Helper()
	var out bytes.Buffer
	PromptGoalHooks(log.New(io.Discard, "", 0), "UserPromptSubmit", GoalEvent{Scope: scope, Prompt: prompt, PlanMode: planMode}, &out)
	s, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	return s, out.String()
}

func writeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A prompt is a plan request only when it names a plan file that exists in
// the checkout. Naming a Markdown file that does not exist yet, or a
// README-type file, with an action verb is ordinary intent: the prompt is
// queued as it is, and nothing about a plan is said.
func TestOnlyAnExistingPlanFileMakesAPlanRequest(t *testing.T) {
	for _, tc := range []struct {
		name, prompt string
		plan         bool
	}{
		{name: "missing markdown", prompt: "Implement the parser and document it in docs/parser.md"},
		{name: "readme", prompt: "Fix the typo in README.md and continue"},
		{name: "plan file", prompt: "Implement plans/login/plan.md", plan: true},
		{name: "task command", prompt: "/ak-cook docs/rollout.md", plan: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			goalEnv(t, true)
			captureSpawn(t)
			root := constraints.Canonical(t.TempDir())
			writeFile(t, root, "README.md", "# Project\nUse the plan in your head.\n")
			writeFile(t, root, "plans/login/plan.md", "Rework the login page.\n")
			writeFile(t, root, "docs/rollout.md", "Roll out the login page.\n")
			scope := testScope(t, "plan-"+strings.ReplaceAll(tc.name, " ", "-"), root)
			s, out := promptIntent(t, scope, tc.prompt, false)
			if s.PendingExtraction == nil || len(s.PendingExtraction.Prompts) != 1 {
				t.Fatalf("the prompt was not queued: %+v", s.PendingExtraction)
			}
			queued := s.PendingExtraction.Prompts[0]
			if !strings.HasPrefix(queued, tc.prompt) {
				t.Fatalf("queued %q, want the prompt", queued)
			}
			if strings.Contains(out, "plan") {
				t.Fatalf("a notice about a plan: %s", out)
			}
			source := s.IntentCapture.Source
			if tc.plan != (source == constraints.IntentSourcePlan) || tc.plan != strings.Contains(queued, "Selected plan data") {
				t.Fatalf("plan=%v but source %q, queued %q", tc.plan, source, queued)
			}
			if strings.Contains(queued, "Use the plan in your head") {
				t.Fatal("a README was read as the selected plan")
			}
		})
	}
}

// A plan request whose plan cannot be read (here: plan mode and "this
// plan", with no file) still queues the developer's words, tells the
// developer, and holds nothing.
func TestUnreadablePlanQueuesThePromptAndTellsTheDeveloper(t *testing.T) {
	goalEnv(t, true)
	captureSpawn(t)
	root := constraints.Canonical(t.TempDir())
	scope := testScope(t, "plan-mode-missing", root)
	s, out := promptIntent(t, scope, "Implement this plan", true)
	if s.PendingExtraction == nil || s.PendingExtraction.Prompts[0] != "Implement this plan" {
		t.Fatalf("the prompt was not queued: %+v", s.PendingExtraction)
	}
	if s.IntentCapture == nil || s.IntentCapture.Status != constraints.IntentMissingPlan || !strings.Contains(out, "plan path") {
		t.Fatalf("intent %+v, out %s", s.IntentCapture, out)
	}
}

// With no goal yet, an extraction pending or failed (the helper down), or a
// plan that could not be read, edits go through: nothing holds them, and
// the session's constraint checks still apply.
func TestNoGoalYetLetsEditsThroughAndConstraintsStillApply(t *testing.T) {
	// Only a pending extraction that can still land is waited for, within
	// the usual bound; a failed one is not.
	for _, tc := range []struct {
		name    string
		maxWait time.Duration
		setup   func(t *testing.T, scope constraints.Scope)
	}{
		{name: "extraction failed", maxWait: time.Second, setup: func(t *testing.T, scope constraints.Scope) {
			rev, err := constraints.QueuePrompt(scope, "rework the login page")
			if err != nil {
				t.Fatal(err)
			}
			constraints.RecordExtractionNotStarted(scope, rev)
		}},
		{name: "extraction pending", maxWait: constraints.WaitAppliedBound + time.Second, setup: func(t *testing.T, scope constraints.Scope) {
			if _, err := constraints.QueuePrompt(scope, "rework the login page"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "plan unreadable", maxWait: constraints.WaitAppliedBound + time.Second, setup: func(t *testing.T, scope constraints.Scope) {
			if _, err := constraints.QueueIntent(scope, "turn", "/ak-cook implement this plan", "/ak-cook implement this plan", constraints.IntentSourcePlan, true); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			goalEnv(t, true)
			if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{
				LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock},
			}); err != nil {
				t.Fatal(err)
			}
			root, _ := seedLocalChecks(t, "no-goal-yet")
			scope := testScope(t, "no-goal-yet", root)
			tc.setup(t, scope)
			call := func(rel, id string) (LocalGateResult, string, time.Duration) {
				in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, rel), "content": "fixture"})
				var out bytes.Buffer
				start := time.Now()
				r := LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), denyContract{}, scope, root, "Write", in, id)
				return r, out.String(), time.Since(start)
			}
			if r, out, took := call("example-fe/src/new.ts", "edit"); r.Handled || out != "" || took > tc.maxWait {
				t.Fatalf("the edit was held (%v): %+v %s", took, r, out)
			}
			if r, _, _ := call("example-backend/src/new.ts", "protected"); !r.Handled {
				t.Fatal("a constraint check did not apply while the goal is not captured")
			}
		})
	}
}

// An extraction child that cannot be started is recorded as failed at once:
// the next tool call does not wait for it, and the developer is told goals
// are not being extracted.
func TestExtractionChildThatCannotStartIsAFailure(t *testing.T) {
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	goalEnv(t, true)
	prevSelf, prevStart := extractSelfOverride, extractStart
	extractSelfOverride = "/opt/openbox/bin/openbox"
	extractStart = func(*exec.Cmd) error { return errors.New("fork failed") }
	t.Cleanup(func() { extractSelfOverride, extractStart = prevSelf, prevStart })
	root := constraints.Canonical(t.TempDir())
	scope := testScope(t, "child-not-started", root)
	s, _ := promptIntent(t, scope, "rework the login page", false)
	if s.PendingExtraction == nil || s.PendingExtraction.LastError != constraints.CodeExtractionNotStarted {
		t.Fatalf("pending = %+v", s.PendingExtraction)
	}
	if _, out := promptIntent(t, scope, "and the signup page", false); !strings.Contains(out, "not being extracted") {
		t.Fatalf("the developer was not told: %s", out)
	}
}

// The note an app puts in front of a prompt is no part of the developer's
// request: goal extraction reads what was typed, and the command expansion
// still matches the prompt that was queued.
func TestTheAppsNoteDoesNotReachGoalExtraction(t *testing.T) {
	for name, expansion := range map[string]string{"expansion with the note": linkedSessionsNote, "expansion without it": ""} {
		t.Run(name, func(t *testing.T) {
			f := newPerCall(t)
			const typed = "/ak-fix repair the parser"
			ObserveGoalExpansion(discard(), f.scope, "p-note", expansion+typed, "ak-fix")
			submitTyped(t, f.scope, linkedSessionsNote+typed, "p-note")
			s, err := constraints.Load(f.scope)
			if err != nil || s.PendingExtraction == nil || s.IntentCapture == nil {
				t.Fatalf("no prompt was queued: %v", err)
			}
			if queued, _ := json.Marshal(s.PendingExtraction); strings.Contains(string(queued), "Linked sessions") || !strings.Contains(string(queued), "repair the parser") {
				t.Errorf("queued = %s", queued)
			}
			if !s.IntentCapture.ExpansionMatched {
				t.Error("the expansion did not match the queued prompt")
			}
		})
	}
}
