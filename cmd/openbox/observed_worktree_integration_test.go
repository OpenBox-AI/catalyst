package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// TestObservedWorktreeHookBinary exercises the compiled hook and an actual
// command between its native-shaped input and result events. The payloads are
// authored fixtures. Running this test does not launch a provider client.
func TestObservedWorktreeHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	if want := os.Getenv("OPENBOX_TEST_EXPECT_PLATFORM"); want != "" && platform != want {
		t.Fatalf("hook test platform = %s, want %s", platform, want)
	}
	// A disposable guest can execute prebuilt test and hook binaries without a
	// Go toolchain. CI leaves this unset and builds the CLI on each runner.
	bin := os.Getenv("OPENBOX_TEST_HOOK_BINARY")
	if bin == "" {
		// These fixtures wait for the detached judge. The CLI suppresses
		// detached workers when its executable name ends in .test.
		name := "openbox"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		bin = buildHookIntegrationCLI(t, name)
	} else if !filepath.IsAbs(bin) {
		t.Fatal("OPENBOX_TEST_HOOK_BINARY must be absolute")
	}
	t.Logf("native hook binary: %s", platform)
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			if tool == "codex" {
				t.Run("worker-post-after-parent-stop", func(t *testing.T) {
					f := newObservedWorktreeFixture(t, bin, tool, false)
					worker := map[string]any{"agent_id": "worker", "agent_type": "default", "turn_id": "worker-turn"}
					const command = "git status --short"
					personalWarningContext(t, f.hookAs(t, "PreToolUse", "worker-call", command, worker))
					f.hookAs(t, "Stop", "", "", map[string]any{"turn_id": "parent-turn"})
					if records := f.observations(t); len(records) != 0 {
						t.Fatalf("parent Stop closed worker window: %+v", records)
					}
					cmd := exec.CommandContext(t.Context(), "git", "status", "--short")
					cmd.Dir = f.repo
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("worker shell: %v: %s", err, out)
					}
					f.hookAs(t, "PostToolUse", "worker-call", command, worker)
					if got := f.observation(t); got.Outcome != "no_change" || got.Detail["reason"] != "" {
						t.Fatalf("worker completion = %+v", got)
					}
				})
				t.Run("stops-settle-owned-work", func(t *testing.T) {
					for _, tc := range []struct {
						name, agent, terminal string
					}{
						{"parent-turn", "", "Stop"},
						{"worker-turn", "worker", "SubagentStop"},
						{"whole-session", "worker", "SessionEnd"},
					} {
						t.Run(tc.name, func(t *testing.T) {
							f := newObservedWorktreeFixture(t, bin, tool, false)
							owner := map[string]any{"turn_id": "current-turn", "agent_id": tc.agent}
							personalWarningContext(t, f.hookAs(t, "PreToolUse", "unfinished-call", "pwd", owner))
							if tc.terminal != "SessionEnd" {
								f.hookAs(t, tc.terminal, "", "", map[string]any{"agent_id": tc.agent, "turn_id": "different-turn"})
								if len(f.observations(t)) != 0 {
									t.Fatal("another turn retired unfinished work")
								}
							} else {
								owner = map[string]any{"turn_id": "parent-turn"}
							}
							f.hookAs(t, tc.terminal, "", "", owner)
							if got := f.observation(t); got.Detail["reason"] != "missing_completion" {
								t.Fatalf("unfinished work did not settle: %+v", got)
							}
						})
					}
				})
			}
			for _, scenario := range []struct {
				name, path, before, after, resultHook string
				drift, failure, capture               bool
			}{
				{"dirty-guide", "docs/guide.md", "developer draft", "published guide", "PostToolUse", false, false, true},
				{"outside-goal", "src/owner.txt", "original owner", "unexpected owner", "PostToolUse", true, false, true},
				{"write-then-error", "docs/guide.md", "developer draft", "partially updated", "PostToolUseFailure", false, true, true},
				{"capture-off", "docs/guide.md", "developer draft", "private guide material", "PostToolUse", false, false, false},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					var f observedWorktreeFixture
					var command, post, stop string
					var record trace.Record
					// A slow runner can spend a PreToolUse snapshot's whole time
					// budget, which leaves the window without a baseline to
					// compare against. That is the product's degraded mode, not
					// what this test checks, so only then run the scenario again
					// on a fresh fixture.
					for attempt := 1; ; attempt++ {
						f = newObservedWorktreeFixture(t, bin, tool, scenario.capture)
						var launch *exec.Cmd
						if scenario.name == "dirty-guide" {
							command = "echo published guide> docs/guide.md"
							if runtime.GOOS == "windows" {
								launch = exec.CommandContext(t.Context(), filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", command)
							} else {
								launch = exec.CommandContext(t.Context(), "/bin/bash", "-c", command)
							}
							launch.Dir = f.repo
							personalWarningContext(t, f.hook(t, "PreToolUse", command))
						} else {
							command, launch = observedFixtureCommand(t, f.repo, scenario.path, scenario.after, scenario.failure)
							f.beginPriorObservation(t, "actual-command-1", command)
						}
						output, err := launch.CombinedOutput()
						var exit *exec.ExitError
						if scenario.failure {
							if !errors.As(err, &exit) || exit.ExitCode() != 7 {
								t.Fatalf("fixture command should exit 7, got %v\n%s", err, output)
							}
						} else if err != nil {
							t.Fatalf("fixture command: %v\n%s", err, output)
						}

						resultHook := scenario.resultHook
						if scenario.failure && tool == "codex" {
							// Codex has no separate failure hook. Its generic tool
							// result still follows the command's side effects.
							resultHook = "PostToolUse"
						}
						post = f.hook(t, resultHook, command)
						stop = f.hook(t, "Stop", "")
						record = f.observation(t)
						if record.Detail["changed_files"] == float64(1) || attempt == 3 || !f.preToolSnapshotOutOfTime(t) {
							break
						}
						t.Logf("attempt %d: a PreToolUse snapshot ran out of time; running the scenario again", attempt)
					}
					if got := record.Detail["changed_files"]; got != float64(1) {
						t.Fatalf("changed file count = %v, want 1: %+v", got, record)
					}
					drift, _ := json.Marshal(record.Detail["drift"])
					if got := strings.Contains(string(drift), "outside_area"); got != scenario.drift {
						t.Fatalf("outside-area = %v, want %v: %s", got, scenario.drift, drift)
					}
					area := "within_area"
					if scenario.drift {
						area = "outside_area"
					}
					if got := record.Detail["goal_area"]; got != area {
						t.Fatalf("goal area = %v, want %s", got, area)
					}

					evidence, err := json.Marshal(record)
					if err != nil {
						t.Fatal(err)
					}
					surface := strings.ReplaceAll(post+"\n"+stop+"\n"+string(evidence), "\\\\", "/")
					if !strings.Contains(surface, scenario.path) {
						t.Fatalf("hook evidence omitted %s: %s", scenario.path, surface)
					}
					if scenario.drift && !strings.Contains(surface, "C-1") {
						t.Fatalf("hook evidence omitted violated constraint: %s", surface)
					}
					if scenario.drift && !strings.Contains(surface, "no-source-edits") {
						t.Fatalf("hook evidence omitted violated repository rule: %s", surface)
					}
					if strings.Contains(stop, "A change OpenBox could not read") {
						t.Fatalf("Stop retained a preflight gap after capturing the change: %s", stop)
					}
					if scenario.capture {
						for _, line := range []string{"- " + scenario.before, "+ " + scenario.after} {
							if !strings.Contains(surface, line) {
								t.Fatalf("hook evidence omitted diff line %q: %s", line, surface)
							}
						}
						if strings.Contains(surface, "committed guide") {
							t.Fatalf("preexisting developer edit included in observed diff: %s", surface)
						}
					} else if strings.Contains(surface, scenario.after) || strings.Contains(surface, scenario.before) {
						t.Fatalf("hook evidence exposed file content with capture disabled: %s", surface)
					}
					if scenario.name == "dirty-guide" {
						f.assertRawTimelineDiff(t, record.SessionRef, "- developer draft", "+ published guide")
					}
				})
			}
			if tool == "claude-code" {
				t.Run("warm-deletion", func(t *testing.T) {
					f := newObservedWorktreeFixture(t, bin, tool, true)
					path := filepath.Join(f.repo, "docs", "scratch.txt")
					for _, action := range []struct {
						tool, id, content string
						input             map[string]string
					}{
						{"Write", "create", "first draft", map[string]string{"file_path": path, "content": "first draft"}},
						{"Edit", "revise", "final draft", map[string]string{"file_path": path, "old_string": "first draft", "new_string": "final draft"}},
					} {
						fields := map[string]any{"tool_name": action.tool, "tool_use_id": action.id, "tool_input": action.input}
						personalWarningContext(t, f.hookAs(t, "PreToolUse", action.id, "", fields))
						if err := os.WriteFile(path, []byte(action.content), 0600); err != nil {
							t.Fatal(err)
						}
						fields["tool_response"] = map[string]bool{"success": true}
						f.hookAs(t, "PostToolUse", action.id, "", fields)
					}
					time.Sleep(2 * time.Second)
					const read = "cat docs/scratch.txt"
					personalWarningContext(t, f.hookAs(t, "PreToolUse", "read", read))
					if _, err := os.ReadFile(path); err != nil {
						t.Fatal(err)
					}
					f.hookAs(t, "PostToolUse", "read", read)
					const remove = "rm -- docs/scratch.txt"
					personalWarningContext(t, f.hookAs(t, "PreToolUse", "remove", remove))
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					f.hookAs(t, "PostToolUse", "remove", remove)
					for _, effect := range f.observations(t) {
						if effect.Detail["tool_use_id"] == "remove" {
							raw, err := json.Marshal(effect.Detail)
							if err != nil || effect.Outcome != "verified" || !strings.Contains(string(raw), "- final draft") {
								t.Fatalf("warm deletion: %s %s", effect.Outcome, raw)
							}
							return
						}
					}
					t.Fatal("missing native deletion effect")
				})
			}
			t.Run("overlapping-tool-windows", func(t *testing.T) {
				f := newObservedWorktreeFixture(t, bin, tool, false)
				first, launch := observedFixtureCommand(t, f.repo, "docs/guide.md", "shell edit", false)
				second, _ := observedFixtureCommand(t, f.repo, "src/owner.txt", "unused input", false)
				f.beginPriorObservation(t, "first", first)
				f.beginPriorObservation(t, "second", second)
				if output, err := launch.CombinedOutput(); err != nil {
					t.Fatalf("fixture command: %v\n%s", err, output)
				}
				if err := os.WriteFile(filepath.Join(f.repo, "src", "owner.txt"), []byte("overlapping developer edit\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				f.hookAs(t, "PostToolUse", "first", first)
				post := f.hookAs(t, "PostToolUse", "second", second)
				state, err := constraints.Load(f.scope)
				if err != nil {
					t.Fatal(err)
				}
				var found bool
				for _, flag := range state.Run.Flagged {
					if strings.HasSuffix(flag.Path, "src/owner.txt") && flag.ToolUseID == "" && slices.Equal(flag.ToolUseIDs, []string{"first", "second"}) {
						found = true
					}
				}
				if !found {
					t.Fatalf("missing group flag: %+v", state.Run.Flagged)
				}
				stop := f.hook(t, "Stop", "")
				if !strings.Contains(post, "first") || !strings.Contains(post, "second") || !strings.Contains(post, "writer is uncertain") || !strings.Contains(post, "outside area") || !strings.Contains(post, "no-source-edits") || strings.Contains(post, "by second") || stop != "" {
					t.Fatalf("group finding or review routing: post=%s stop=%s", post, stop)
				}
				next := "PreToolUse"
				cmd := "pwd"
				if tool == "muse" {
					next = "PreLLMCall"
					cmd = ""
				}
				review := f.hookAs(t, next, "review-first", cmd)
				if !strings.Contains(review, "previous turn") || !strings.Contains(review, "owner.txt") || !strings.Contains(review, "outside") {
					t.Fatal("missing native queued review: " + review)
				}
				if repeated := f.hookAs(t, next, "review-second", cmd); strings.Contains(repeated, "previous turn") {
					t.Fatal("review repeated: " + repeated)
				}
				records := f.observations(t)
				if len(records) != 1 {
					t.Fatalf("observations = %d, want a single group", len(records))
				}
				record := records[0]
				linked, _, err := trace.Read(f.traceDir, func(r trace.Record) bool {
					return r.Stage == "goal.worktree_member" && r.Detail["window_id"] == record.Detail["window_id"]
				})
				if err != nil || len(linked) != 2 {
					t.Fatalf("members: %+v %v", linked, err)
				}
				for _, r := range linked {
					if r.TS.After(record.TS) {
						t.Fatal("membership was recorded after evaluation")
					}
					if r.Provider != tool || r.SessionRef != record.SessionRef || r.Outcome != record.Outcome || r.Detail["tool_use_id"] != "first" && r.Detail["tool_use_id"] != "second" {
						t.Fatal(r)
					}
				}
				evidence, _ := json.Marshal(append(linked, record))
				for _, marker := range []string{"shell edit", "unused input", "overlapping developer edit"} {
					if strings.Contains(string(evidence)+post+review, marker) {
						t.Fatal("capture-off disclosed fixture marker " + marker)
					}
				}

				members, _ := json.Marshal(record.Detail["members"])
				if record.Detail["goal_area"] != "outside_area" || string(members) != `["first","second"]` || record.Detail["single"] != false || record.Detail["tool_use_id"] != nil || record.Detail["changed_files"] != float64(2) {
					t.Fatalf("group evidence omitted members, paths, or attributed a single writer: %+v", record)
				}
			})
			if tool == "muse" {
				t.Run("native-file-membership", func(t *testing.T) {
					f := newObservedWorktreeFixture(t, bin, tool, false)
					shell := hookflow.WorktreeTool{Scope: f.scope, Thread: f.scope.SessionID, Cwd: f.repo, Tool: "Bash", Input: json.RawMessage(`{"command":"pwd"}`)}
					for i, name := range []string{"read_file", "write_file"} {
						shell.ID = "shell-" + name
						hookflow.BeginWorktreeObservation(t.Context(), shell, hookflow.ApplyResult{WriteState: "empty"})
						data := map[string]any{"tool_name": name, "tool_use_id": name, "tool_input": map[string]string{"path": "docs/guide.md", "content": "fixture"}}
						f.hookAs(t, "PreToolUse", "", "", data)
						f.hookAs(t, "PostToolUse", shell.ID, "pwd")
						f.hookAs(t, "PostToolUse", "", "", data)
						rows := f.observations(t)
						if len(rows) != i+1 || rows[i].Detail["single"] != (name == "read_file") {
							t.Fatalf("wrong membership for %s: %+v", name, rows)
						}
					}
				})
			}
			t.Run("subagent-stop-closes-only-child", func(t *testing.T) {
				f := newObservedWorktreeFixture(t, bin, tool, false)
				call := hookflow.WorktreeTool{Scope: f.scope, Thread: f.scope.SessionID, Cwd: f.repo, ID: "parent", Tool: "Bash", Input: json.RawMessage(`{"command":"pwd"}`)}
				hookflow.BeginWorktreeObservation(t.Context(), call, hookflow.ApplyResult{WriteState: "empty"})
				call.ID, call.Agent = "child", "worker"
				hookflow.BeginWorktreeObservation(t.Context(), call, hookflow.ApplyResult{WriteState: "empty"})
				f.hookAs(t, "SubagentStop", "", "", map[string]any{"agent_id": "worker", "subagent_id": "worker"})
				if got := f.observations(t); len(got) != 0 {
					t.Fatal("child stop closed parent window")
				}
				f.hookAs(t, "PostToolUse", "parent", "pwd")
				record := f.observation(t)
				if record.Detail["single"] != false || record.Detail["reason"] != "missing_completion" {
					t.Fatalf("child stop lost its member: %+v", record)
				}
			})
			t.Run("missing-tool-result", func(t *testing.T) {
				f := newObservedWorktreeFixture(t, bin, tool, true)
				command, launch := observedFixtureCommand(t, f.repo, "docs/guide.md", "updated before missing result", false)
				f.beginPriorObservation(t, "actual-command-1", command)
				if output, err := launch.CombinedOutput(); err != nil {
					t.Fatalf("fixture command: %v\n%s", err, output)
				}
				f.hook(t, "Stop", "")
				record := f.observation(t)
				if record.Outcome != "partial" || record.Detail["reason"] != "missing_completion" || record.Detail["goal_area"] != "unavailable" {
					t.Fatalf("lost completion must leave a partially observed window: %+v", record)
				}
				diff, _ := record.Detail["diff"].(string)
				if !strings.Contains(diff, "- developer draft") || !strings.Contains(diff, "+ updated before missing result") {
					t.Fatalf("missing-result worktree diff = %q", diff)
				}
			})
		})
	}
}

type observedWorktreeFixture struct {
	bin, tool, repo, traceDir string
	env                       []string
	scope                     constraints.Scope
	capture                   bool
}

func newObservedWorktreeFixture(t *testing.T, bin, tool string, capture bool) observedWorktreeFixture {
	t.Helper()
	root := t.TempDir()
	if canonical, err := filepath.EvalSymlinks(root); err == nil {
		root = canonical
	}
	repo := filepath.Join(root, "project")
	for _, dir := range []string{"docs", "src"} {
		if err := os.MkdirAll(filepath.Join(repo, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, filepath.FromSlash(path)), []byte(contents+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write("docs/guide.md", "committed guide")
	write("src/owner.txt", "original owner")
	if err := os.Mkdir(filepath.Join(repo, ".openbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(".openbox/constraints.yaml", `version: 1
rules:
  - label: no-source-edits
    instruction: Keep project source files unchanged
    check:
      kind: path_scope
      deny: ["src/**"]
    on_violation: warn
    on_timeout: allow
    reason_policy: optional
    owner: developer`)
	git("init", "-q")
	git("add", ".")
	git("-c", "user.name=OpenBox Test", "-c", "user.email=openbox-test@example.invalid", "commit", "-qm", "fixture")
	write("docs/guide.md", "developer draft")

	endpoint, requests := timelineIntegrationNoEgressServer(t)
	t.Cleanup(func() {
		if got := requests.Load(); got != 0 {
			t.Errorf("hook unexpectedly attempted %d external requests", got)
		}
	})
	env, agentID := timelineIntegrationEnv(t, root, capture, endpoint)
	config := filepath.Join(root, "dev.json")
	enabled, disabled := true, false
	if err := devconfig.WriteConfig(config, devconfig.Update{
		Mode: devconfig.ModeStandalone, AgentID: agentID, Telemetry: &disabled, Finops: &disabled,
		LocalConstraints: &devconfig.LocalConstraintsConfig{Enabled: &enabled},
	}); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	traceDir := filepath.Join(root, "trace")
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvConfigPath, config)
	t.Setenv(devconfig.EnvAgentID, agentID)
	t.Setenv("OPENBOX_MODE", devconfig.ModeStandalone)
	bindProviderForTest(t, tool)
	defer devconfig.Pin()()
	scope, err := hookflow.GoalScopeFor(tool, "observed-edit-session", repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "Update the desktop user guide")
		s.Extracted.Goal.AreaPaths = []string{filepath.Join(repo, "docs")}
		constraint := constraints.AddConstraint(s, "Keep source files unchanged", constraints.SourceCLI)
		constraint.Check = &constraints.Check{
			Kind: constraints.KindPathScope, Status: constraints.CheckConfirmed,
			Root: repo, Deny: []string{filepath.ToSlash(filepath.Join(repo, "src")) + "/**"},
		}
		s.Accepted.Constraints[0] = constraint
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		waitForObservedJudge(t, scope, traceDir)
		if testing.Verbose() || t.Failed() {
			timings, _, _ := trace.Read(traceDir, func(r trace.Record) bool { return r.Stage == "worktree.snapshot" })
			for _, r := range timings {
				t.Logf("%s worktree snapshot: %s %v", r.EventType, r.Outcome, r.Detail)
			}
		}
		// The executable releases its outer transfer lease after writing
		// proc.exit. Wait for that lease before removing the fixture.
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		release, err := lockDesktopTransfer(ctx, home, true)
		cancel()
		if err != nil {
			t.Errorf("wait for isolated hook transfer lease: %v", err)
		} else {
			release()
		}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			if err = os.RemoveAll(root); err == nil {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Errorf("remove isolated hook fixture: %v", err)
	})
	env = append(env, "OPENBOX_REALTIME=0", "USERPROFILE="+filepath.Join(root, "user-home"),
		"APPDATA="+filepath.Join(root, "appdata"), "LOCALAPPDATA="+filepath.Join(root, "localappdata"),
		"MUSE_HOME="+filepath.Join(root, "muse-home"), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"CLAUDE_BIN="+filepath.Join(root, "unconfigured-claude"), "CODEX_BIN="+filepath.Join(root, "unconfigured-codex"))
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// The structural fixture must never dispatch a model request through an
	// ambient provider install. The real judge will record its unavailability.
	env = append(env, "PATH="+filepath.Dir(gitPath))
	if runtime.GOOS == "windows" {
		env = append(env, "SystemRoot="+os.Getenv("SystemRoot"), "TEMP="+root, "TMP="+root)
	}
	return observedWorktreeFixture{bin: bin, tool: tool, repo: repo, traceDir: traceDir, env: env, scope: scope, capture: capture}
}

// PostToolUse deliberately returns ahead of the detached judgement process.
// Keep the isolated state and trace directories available until it exits.
func waitForObservedJudge(t *testing.T, scope constraints.Scope, traceDir string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		state, err := constraints.Load(scope)
		if err == nil && state.PostJudgeRunner.IsZero() {
			records, _, err := trace.Read(traceDir, func(r trace.Record) bool {
				return r.Proc == "lms" && (r.Stage == trace.StageProcStart || r.Stage == trace.StageProcExit)
			})
			if err == nil {
				active := make(map[int]bool)
				for _, r := range records {
					active[r.PID] = r.Stage == trace.StageProcStart
				}
				idle := true
				for _, running := range active {
					idle = idle && !running
				}
				if idle {
					return
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Error("detached goal judge did not exit")
}

func (f observedWorktreeFixture) hook(t *testing.T, event, command string) string {
	t.Helper()
	return f.hookAs(t, event, "actual-command-1", command)
}

func (f observedWorktreeFixture) hookAs(t *testing.T, event, id, command string, extra ...map[string]any) string {
	t.Helper()
	payload := map[string]any{
		"hook_event_name": event, "session_id": "observed-edit-session", "cwd": f.repo,
		"turn_id": "turn-1", "permission_mode": "default",
	}
	if command != "" {
		payload["tool_name"], payload["tool_use_id"] = "Bash", id
		payload["tool_input"] = map[string]string{"command": command}
		payload["tool_response"] = map[string]string{"output": ""}
	}
	if event == "PostToolUseFailure" {
		payload["error"] = "fixture command exited 7"
	}
	for _, fields := range extra {
		for key, value := range fields {
			payload[key] = value
		}
	}
	input, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), f.bin, "hook", f.tool, managedHookArg, event)
	cmd.Dir, cmd.Env, cmd.Stdin = f.repo, f.env, bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || panicked(stderr.String()) {
		t.Fatalf("%s %s: %v\n%s\n%s", f.tool, event, err, out, stderr.String())
	}
	return string(out)
}

// preToolSnapshotOutOfTime reports whether a PreToolUse worktree snapshot
// spent its whole time budget, in the compiled hook or the in-process
// baseline.
func (f observedWorktreeFixture) preToolSnapshotOutOfTime(t *testing.T) bool {
	t.Helper()
	records, _, err := trace.Read(f.traceDir, func(r trace.Record) bool {
		return r.Stage == "worktree.snapshot" && r.EventType == "PreToolUse" && r.Outcome == "partial" && r.Detail["reason"] == "snapshot_deadline"
	})
	return err == nil && len(records) > 0
}

func (f observedWorktreeFixture) observation(t *testing.T) trace.Record {
	t.Helper()
	records := f.observations(t)
	if len(records) != 1 {
		all, _, _ := trace.Read(f.traceDir, nil)
		for _, record := range all {
			t.Logf("%s %s %s", record.EventType, record.Stage, record.Outcome)
		}
		t.Fatalf("observed worktree records = %+v, want one", records)
	}
	return records[0]
}

func (f observedWorktreeFixture) observations(t *testing.T) []trace.Record {
	t.Helper()
	records, _, err := trace.Read(f.traceDir, func(r trace.Record) bool {
		return r.Provider == f.tool && r.Stage == "goal.worktree_effect"
	})
	if err != nil {
		t.Fatalf("read observed worktree records: %v", err)
	}
	return records
}

func (f observedWorktreeFixture) assertRawTimelineDiff(t *testing.T, ref, before, after string) {
	t.Helper()
	for page := 1; page <= 5; page++ {
		cmd := exec.CommandContext(t.Context(), f.bin, "timeline", "--json", "--raw-fresh", "--bodies",
			"--session-ref", ref, "--page", fmt.Sprint(page))
		cmd.Env = f.env
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("read raw timeline: %v\n%s", err, out)
		}
		var doc struct {
			Rows []struct{ Record trace.Record }
			Page struct {
				HasMore bool `json:"has_more"`
			}
		}
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatalf("decode raw timeline: %v", err)
		}
		for _, row := range doc.Rows {
			if row.Record.Stage == "goal.worktree_effect" {
				diff, _ := row.Record.Detail["diff"].(string)
				if !strings.Contains(diff, before) || !strings.Contains(diff, after) {
					t.Fatalf("raw timeline showed the observation without its diff: %q", diff)
				}
				return
			}
		}
		if !doc.Page.HasMore {
			break
		}
	}
	t.Fatal("raw timeline omitted the worktree observation")
}

// A current preflight cannot authorize the unresolved destination: the
// checkout's source rule cannot rule it out, so the action is held. A tool
// authorized by the previous engine may still finish after an upgrade.
func (f observedWorktreeFixture) beginPriorObservation(t *testing.T, id, command string) {
	t.Helper()
	out := f.hookAs(t, "PreToolUse", "unresolved-"+id, command)
	var response struct {
		Hook struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &response); err != nil || response.Hook.Decision != "deny" ||
		!strings.Contains(response.Hook.Reason, "rule files could not be verified") && !strings.Contains(response.Hook.Reason, "no-source-edits: The CEL check could not evaluate the action") {
		t.Fatalf("expected the unresolved destination to deny the new action: %s", out)
	}
	raw, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	// Record this in-process baseline alongside the compiled hook's closing
	// snapshot so a partial observation can be traced to the correct stage.
	defer trace.SetDefault(&trace.Writer{Dir: f.traceDir, Proc: "prior-hook-fixture"})()
	ctx := hookflow.WithTraceActivity(t.Context(), hookflow.NewTraceActivity(f.tool, "PreToolUse").WithScope(f.scope))
	hookflow.BeginWorktreeObservation(ctx, hookflow.WorktreeTool{Scope: f.scope, Thread: f.scope.SessionID, Turn: "turn-1", Cwd: f.repo, Tool: "Bash", ID: id, Input: raw, Capture: f.capture}, hookflow.ApplyResult{WriteState: "complete"})
}

func observedFixtureCommand(t *testing.T, repo, path, contents string, fail bool) (string, *exec.Cmd) {
	t.Helper()
	var program, input string
	var args []string
	if runtime.GOOS == "windows" {
		program = filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		script := fmt.Sprintf("Set-Content -LiteralPath $env:OPENBOX_TEST_OBSERVED_PATH -Value '%s'", contents)
		if fail {
			script += "; exit 7"
		}
		args = []string{"-NoProfile", "-NonInteractive", "-Command", script}
		input = `powershell.exe -NoProfile -NonInteractive -Command "` + script + `"`
	} else {
		program = "/bin/bash"
		input = fmt.Sprintf("printf '%%s\\n' '%s' > \"$OPENBOX_TEST_OBSERVED_PATH\"", contents)
		if fail {
			input += "; exit 7"
		}
		args = []string{"-c", input}
	}
	cmd := exec.CommandContext(t.Context(), program, args...)
	cmd.Dir = repo
	// The native event describes the command. The child resolves its destination
	// from the fixture environment at execution time, so observation attributes it.
	cmd.Env = append(cmd.Environ(), "OPENBOX_TEST_OBSERVED_PATH="+path)
	return input, cmd
}
