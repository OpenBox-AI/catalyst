package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

func TestNativeFirstChangeReminderDelivery(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the native hook CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			f := newObservedWorktreeFixture(t, bin, tool, false)
			// The in-process rules compiler also uses the platform cache directory.
			for _, key := range []string{"HOME", "LOCALAPPDATA", "XDG_CACHE_HOME"} {
				t.Setenv(key, t.TempDir())
			}
			const promptText = "Plan each change with a definition of done"
			rulesLocalWrite(t, filepath.Join(f.repo, localcore.RepoRuleFile), "version: 2\nrules:\n  - id: plan\n    text: "+promptText+"\n")
			originalCompiler := rulesCompiler
			t.Cleanup(func() { rulesCompiler = originalCompiler })
			rulesCompiler = classifyingModel(new(int))
			a, _, errs := testApp(nil)
			if code := a.run([]string{"rules", "compile", "--all", "--repo", f.repo}); code != 0 {
				t.Fatal(errs)
			}

			// The test-built hook reads its approval key from the disposable home.
			originalStore := keyStoreFn
			keyStoreFn = testFileStore
			t.Cleanup(func() { keyStoreFn = originalStore })
			if err := provisionLocal(testFileStore(), testLocalPin()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(approvalsig.SetSigner(storeSigner(testLocalPin().Read)))
			approvalsigtest.Confirmed(t, false)
			firstText := hookflowtest.FirstChange(t, f.scope)
			checkContext := func(event string, extra map[string]any) {
				t.Helper()
				out := f.hookAs(t, event, "", "", extra)
				var result struct {
					HookSpecificOutput struct{ HookEventName, AdditionalContext string }
				}
				if err := json.Unmarshal([]byte(out), &result); err != nil {
					t.Fatalf("%s context: %q (%v)", event, out, err)
				}
				context := result.HookSpecificOutput
				wantEarly := event == "UserPromptSubmit"
				if context.HookEventName != event || !strings.Contains(context.AdditionalContext, promptText) || strings.Contains(context.AdditionalContext, firstText) != wantEarly {
					t.Errorf("%s delivered the wrong reminders: %s", event, out)
				}
			}
			checkContext("SessionStart", map[string]any{"source": "startup"})
			if tool == "muse" {
				// Muse resumes at the first prompt and links workers through its parent journal.
				f.hookAs(t, "SessionEnd", "", "", map[string]any{"reason": "other"})
				checkContext("UserPromptSubmit", map[string]any{"prompt": "continue"})
				root := filepath.Join(filepath.Dir(f.repo), "user-home", ".local", "share", "muse", "sessions")
				journal := filepath.Join(root, time.Now().Format("2006/01/02"), f.scope.SessionID, "session.jsonl")
				const child = "reminder-child"
				link := `{"payload":{"kind":"run","event":{"kind":"memory_reminder_child_session_linked","parent_session_id":"` + f.scope.SessionID + `","child_session_id":"` + child + `","reminder_agent_id":"worker"}}}`
				rulesLocalWrite(t, journal, link+"\n")
				checkContext("SubagentStart", map[string]any{"session_id": child, "child_session_id": child, "subagent_id": "worker", "turn_id": child})
			} else {
				checkContext("SessionStart", map[string]any{"source": "resume"})
				checkContext("SubagentStart", map[string]any{"agent_id": "reminder-child", "agent_type": "worker"})
			}
			// The fixture starts isolated turns. The compiled CLI handles the
			// native provider payloads for each read, edit and retry.
			for _, turn := range []string{"turn-1", "turn-2"} {
				// The synthetic edit has no prompt of its own. In particular, it
				// cannot inherit a receipt from the preceding Muse resume.
				if turn == "turn-2" || tool == "muse" {
					if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
						constraints.StartRun(s, "Update the desktop user guide again")
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				call := func(id string, payload map[string]any) string {
					out := f.hookAs(t, "PreToolUse", "", "", payload, map[string]any{"turn_id": turn, "tool_use_id": turn + "-" + id})
					t.Logf("%s %s %s: %q", turn, id, payload["tool_name"], out)
					return out
				}
				assertAllowed := func(id string, payload map[string]any) {
					t.Helper()
					out := call(id, payload)
					if (tool == "muse" && out != "") || (tool != "muse" && out != "" && !strings.Contains(out, "ALLOW")) || strings.Contains(out, `"permissionDecision":"deny"`) || strings.Contains(out, firstText) {
						t.Fatalf("%s %s: expected an allowance without the scout reminder, got %s", turn, id, out)
					}
				}
				if tool == "codex" {
					assertAllowed("status", map[string]any{"tool_name": "mcp__codex_app__update_running_summary", "tool_input": map[string]any{"labels": []string{"Checking reminder timing"}}})
				}
				assertAllowed("rules-query", observedNativeCommand(tool, `"/Library/Application Support/OpenBox/bin/openbox" rules show --local --json | jq '.rules'`))
				assertAllowed("read", observedNativeCommand(tool, "cat docs/guide.md"))
				const shellEdit = "echo changed > docs/guide.md"
				edit := observedNativeCommand(tool, shellEdit)
				// The synthetic edit has no prompt of its own. In particular, it
				// cannot inherit a receipt from the preceding Muse resume.
				if turn == "turn-2" || tool == "muse" {
					switch tool {
					case "claude-code":
						edit = map[string]any{"tool_name": "Write", "tool_input": map[string]string{"file_path": filepath.Join(f.repo, "docs", "guide.md"), "content": "changed"}}
					case "codex":
						edit = map[string]any{"tool_name": "apply_patch", "tool_input": map[string]string{"command": "*** Begin Patch\n*** Add File: docs/change.md\n+changed\n*** End Patch\n"}}
					case "muse":
						edit = map[string]any{"tool_name": "write_file", "tool_input": map[string]string{"path": "docs/guide.md", "content": "changed"}}
					}
				}
				checkWorker := func() {
					t.Helper()
					change := observedNativeCommand(tool, "printf one > worker-note.txt")
					for _, attempt := range []string{"first", "retry"} {
						out := f.hookAs(t, "PreToolUse", "", "", change, map[string]any{"turn_id": turn + "-worker", "tool_use_id": turn + "-worker-" + attempt})
						if attempt == "first" && !strings.Contains(out, "DENY — Reminder:") || attempt == "retry" && out != "" && !strings.Contains(out, "ALLOW") {
							t.Fatalf("%s worker %s: %s", turn, attempt, out)
						}
					}
				}
				if tool == "codex" && turn == "turn-1" {
					checkWorker()
				}
				if out := call("first", edit); !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "DENY — Reminder:") || !strings.Contains(out, firstText) {
					t.Fatalf("%s: first edit did not deliver the reminder: %s", turn, out)
				}
				assertAllowed("retry", edit)
				if tool == "codex" && turn == "turn-2" {
					checkWorker()
				}
				if turn == "turn-1" {
					runObservedCheckoutCommand(t, f, shellEdit)
					data, err := os.ReadFile(filepath.Join(f.repo, "docs", "guide.md"))
					if err != nil || strings.TrimSpace(string(data)) != "changed" {
						t.Fatalf("admitted shell retry: %q, %v", data, err)
					}
				}
				assertAllowed("second", observedNativeCommand(tool, "echo another >> docs/guide.md"))
			}
		})
	}
}

// The hook can deliver guidance before the first edit without completing the duty.
func TestNativeEarlyWorkflowGuidance(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the native hook CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			f := newObservedWorktreeFixture(t, bin, tool, false)
			if tool == "claude-code" {
				f.env = append(f.env, "CLAUDE_CODE_SESSION_ATTENDED=1")
			}
			// Exercise the compiled defaults without any development overrides.
			for _, key := range []string{"HOME", "LOCALAPPDATA", "XDG_CACHE_HOME"} {
				t.Setenv(key, t.TempDir())
			}
			prev := keyStoreFn
			keyStoreFn = testFileStore
			t.Cleanup(func() { keyStoreFn = prev })
			if err := provisionLocal(testFileStore(), testLocalPin()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(approvalsig.SetSigner(storeSigner(testLocalPin().Read)))
			approvalsigtest.Confirmed(t, false)
			text := hookflowtest.FirstChange(t, f.scope)
			type output struct{ HookEventName, AdditionalContext, PermissionDecision, PermissionDecisionReason string }
			turn := "019c6e27-e55b-73d1-87d8-4e01f1f75043"
			call := func(event, id string, payload map[string]any) output {
				payload["turn_id"] = turn
				if tool == "claude-code" {
					payload["prompt_id"] = turn
					payload["turn_id"] = ""
				}
				if id != "" {
					payload["tool_use_id"] = id
				}
				raw := f.hookAs(t, event, "", "", payload)
				var reply struct{ HookSpecificOutput output }
				if raw != "" {
					if err := json.Unmarshal([]byte(raw), &reply); err != nil || reply.HookSpecificOutput.HookEventName != event {
						t.Fatalf("%s: %q", event, raw)
					}
				}

				return reply.HookSpecificOutput
			}
			prompt := call("UserPromptSubmit", "", map[string]any{"prompt": "Update the desktop user guide in docs/guide.md"})
			st, err := constraints.Load(f.scope)
			if err != nil || st.PendingExtraction == nil {
				t.Fatalf("missing prompt revision: %v", err)
			}
			rev := st.PendingExtraction.ToRevision
			if !constraints.ApplyExtraction(f.scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalPreserve}) {
				t.Fatal("prompt extraction failed")
			}
			if !strings.Contains(prompt.AdditionalContext, text) {
				t.Fatal("missing first-change guidance in prompt")
			}
			first := call("PreToolUse", "first", observedNativeCommand(tool, "echo changed > docs/guide.md"))
			if first.PermissionDecision == "deny" || strings.Contains(first.PermissionDecisionReason, text) || !(first == (output{}) || tool != "muse" && strings.Contains(first.AdditionalContext, "ALLOW")) {
				t.Fatalf("unexpected retry %+v", first)
			}
			s, err := constraints.Load(f.scope)
			if err != nil {
				t.Fatal(err)
			}
			delivered := 0
			for _, o := range s.FollowThrough.Items {
				if o.Source == constraints.SourcePersonal && o.Mode == "reminder" && o.Delivered && !o.Acknowledged && o.Outcome == constraints.ObligationUnverified {
					delivered++
				}
			}
			if delivered != 1 {
				t.Errorf("unverified receipts=%d", delivered)
			}
			denied := call("PreToolUse", "protected", observedNativeCommand(tool, "echo changed > src/owner.txt"))
			if denied.PermissionDecision != "deny" || !strings.Contains(denied.PermissionDecisionReason, "Keep source files unchanged") {
				t.Error("protected edit missed")
			}
		})
	}
}
