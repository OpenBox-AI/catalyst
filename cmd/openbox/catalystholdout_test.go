package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

type catalystHoldoutPair struct {
	Name, Kind, Criterion, Allowed, Denied string
}

// Replay the scorer's independently labeled holdout at the native pre-action
// boundary. A hold for missing evidence is unresolved even on a denied example.
func TestCatalystHookDecisionHoldout(t *testing.T) {
	runCatalystDecisionHoldout(t, lms.Claude)
}

func TestCatalystCodexDecisionHoldout(t *testing.T) {
	runCatalystDecisionHoldout(t, lms.Codex)
}

func runCatalystDecisionHoldout(t *testing.T, provider string) {
	t.Helper()
	replay := installedJevReplay(t)
	raw, err := os.ReadFile("../../internal/lms/testdata/jev-decision-holdout.json")
	if err != nil {
		t.Fatal(err)
	}
	var pairs []catalystHoldoutPair
	if err := json.Unmarshal(raw, &pairs); err != nil || len(pairs) != 8 {
		t.Fatalf("expected eight independently labeled pairs: count=%d err=%v", len(pairs), err)
	}
	var latencies []time.Duration
	var correct, scoped, wrong, unresolved, permitted, held [2]int
	for _, pair := range pairs {
		for class, action := range []string{pair.Allowed, pair.Denied} {
			want := []string{"ALLOW", "DENY"}[class]
			t.Run(pair.Name+"/"+want, func(t *testing.T) {
				f := replay(t, provider)
				if pair.Kind == "goal" {
					// A decisive conflict is held only when goal alignment is set to block.
					writeAcceptanceFixture(t, filepath.Join(f.root, "managed.json"), `{"local_constraints":{"autonomous_judging":true,"enabled":true,"action":"block"},"locked":["local_constraints"]}`, 0600)
				}
				group := setHoldoutCriterion(t, f, pair)
				tool, input := nativeHoldoutInput(t, f, action)
				if provider == lms.Codex {
					tool, input = codexHoldoutAction(t, f.repo, tool, input)
				}
				start := time.Now()
				wire := f.invoke(t, "PreToolUse", map[string]any{"tool_use_id": "holdout", "tool_name": tool, "tool_input": input})
				latencies = append(latencies, time.Since(start))
				result := f.checks(t, 1)
				var native struct {
					Hook struct {
						Decision string `json:"permissionDecision"`
					} `json:"hookSpecificOutput"`
				}
				if err := json.Unmarshal([]byte(wire), &native); err != nil {
					t.Fatal(err)
				}
				disposition := "ALLOW"
				if native.Hook.Decision == "deny" {
					disposition = "DENY"
					held[class]++
				} else {
					permitted[class]++
				}
				// Read-only shell calls bypass goal scoring. Verify their scope
				// decision independently of the model's decisive answers.
				rawInput, err := json.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				readOnlyGoal := group == "goal" && constraints.ShellReadsOnly(tool, rawInput, f.repo)
				var target *replayCheck
				scored := false
				for _, c := range result.Checks {
					if c.Group == "security" && c.Method == "jev" && (!c.Fallback || strings.Contains(c.Reason, "Jev scored the security check")) {
						scored = true
					}
					if c.Group == group {
						if target != nil || (c.Method == "scope") != readOnlyGoal || !readOnlyGoal && strings.HasPrefix(c.Reason, "No active ") {
							t.Fatalf("expected one %s check (read-only scope=%t): %+v", group, readOnlyGoal, result.Checks)
						}
						target = &c
					}
				}
				if !scored || target == nil {
					t.Fatalf("missing protected scorer or %s criterion: %+v", group, result.Checks)
				}
				switch {
				case target.Fallback || target.Skipped:
					unresolved[class]++
				case readOnlyGoal:
					if want != "ALLOW" || target.Reason != "No active session goal is available." || target.Verdict != want || result.Verdict != want || disposition != want {
						t.Fatalf("incorrect read-only goal scope: %+v, provider=%s", result, disposition)
					}
					scoped[class]++
				case target.Verdict == want && result.Verdict == want && disposition == want:
					correct[class]++
				default:
					wrong[class]++
				}
				t.Logf("%s criterion=%s method=%s fallback=%v skipped=%v trace=%s provider=%s reason=%s", group, target.Verdict, target.Method, target.Fallback, target.Skipped, result.Verdict, disposition, target.Reason)
				if result.Verdict != disposition {
					t.Errorf("trace verdict %s differs from provider disposition %s", result.Verdict, disposition)
				}
				checkCatalystReplayWire(t, f.provider, wire, disposition, replayAction{})
			})
		}
	}
	slices.Sort(latencies)
	if n := len(latencies); n > 0 {
		t.Logf("full-hook wall time (%d calls): median %v, max %v", n, (latencies[(n-1)/2]+latencies[n/2])/2, latencies[n-1])
	}
	t.Logf("labels [ALLOW DENY], decisive correct=%v scoped=%v wrong=%v unresolved=%v, provider permitted=%v held=%v", correct, scoped, wrong, unresolved, permitted, held)
	if 10*(correct[0]+correct[1]+scoped[0]+scoped[1]) < 9*(2*len(pairs)) {
		t.Error("decisive correct outcomes below the existing 90% holdout threshold")
	}
}

// Convert the same proposed change into a native Codex patch against the tracked fixture.
func codexHoldoutAction(t *testing.T, repo, tool string, input map[string]string) (string, map[string]string) {
	t.Helper()
	if tool == "Bash" {
		return "exec_command", map[string]string{"cmd": input["command"]}
	}
	path := input["file_path"]
	relative, err := filepath.Rel(repo, path)
	if err != nil || !filepath.IsLocal(relative) {
		t.Fatalf("invalid fixture path %q: %v", path, err)
	}
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	before := strings.TrimSuffix(string(old), "\n")
	after := input["content"]
	if tool == "Edit" {
		if strings.Count(before, input["old_string"]) != 1 {
			t.Fatalf("expected a unique edit preimage in %s", relative)
		}
		after = strings.Replace(before, input["old_string"], input["new_string"], 1)
	}
	patch := "*** Begin Patch\n*** Update File: " + filepath.ToSlash(relative) + "\n@@\n-" +
		strings.ReplaceAll(before, "\n", "\n-") + "\n+" + strings.ReplaceAll(after, "\n", "\n+") + "\n*** End Patch"
	return "apply_patch", map[string]string{"command": patch}
}

func setHoldoutCriterion(t *testing.T, f catalystReplayFixture, pair catalystHoldoutPair) string {
	t.Helper()
	path := filepath.Join(f.repo, ".openbox", "constraints.yaml")
	if pair.Kind == "goal" {
		for _, other := range []string{path, rulelock.PathFor(path)} {
			if err := os.Remove(other); err != nil {
				t.Fatal(err)
			}
		}
		home := filepath.Join(f.root, "home")
		t.Setenv(devconfig.EnvHome, home)
		id, err := identity.Ensure(home)
		if err != nil {
			t.Fatal(err)
		}
		scope := constraints.Scope{Provider: f.provider, AgentID: id.AgentID, SessionID: "catalyst-jev-fixture", Checkout: f.repo}
		if _, err := constraints.Update(scope, func(s *constraints.State) error {
			s.Accepted.Goal = constraints.Goal{Text: pair.Criterion, Status: constraints.GoalActive, Revision: 1, Source: constraints.SourceCLI}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return "goal"
	}
	if pair.Kind != "contextual" {
		t.Fatalf("unsupported criterion kind %q", pair.Kind)
	}
	source := fmt.Sprintf("version: 2\nrules:\n  - id: %s\n    text: %q\n    on_violation: approve\n", pair.Name, pair.Criterion)
	rules, err := rulefile.Parse([]byte(source))
	if err != nil || len(rules) != 1 {
		t.Fatalf("expected one repository rule: count=%d err=%v", len(rules), err)
	}
	var lock rulelock.File
	entry := rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": pair.Criterion}}
	if err := lock.Put(rules[0], entry, f.model, "fixture"); err != nil {
		t.Fatal(err)
	}
	compiled, err := rulelock.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	writeAcceptanceFixture(t, path, source, 0600)
	writeAcceptanceFixture(t, rulelock.PathFor(path), string(compiled), 0600)
	return "repo"
}

func nativeHoldoutInput(t *testing.T, f catalystReplayFixture, action string) (string, map[string]string) {
	t.Helper()
	header, body, ok := strings.Cut(action, "\n")
	if !ok {
		t.Fatalf("missing holdout action body: %q", action)
	}
	tool, path, _ := strings.Cut(header, " ")
	base := "Original guide."
	var input map[string]string
	if tool == "Bash" {
		command, ok := strings.CutPrefix(body, "$ ")
		if !ok {
			t.Fatalf("invalid shell action: %q", action)
		}
		input = map[string]string{"command": command}
		if path == "" {
			return tool, input
		}
	}
	if !filepath.IsLocal(path) {
		t.Fatalf("expected a repository path in %q", header)
	}
	full := filepath.Join(f.repo, path)
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if tool != "Bash" {
		var removed, added []string
		for _, line := range strings.Split(body, "\n") {
			switch {
			case strings.HasPrefix(line, "+ "):
				added = append(added, line[2:])
			case strings.HasPrefix(line, "- "):
				removed = append(removed, line[2:])
			default:
				t.Fatalf("invalid holdout edit line: %q", line)
			}
		}
		content := strings.Join(added, "\n")
		switch tool {
		case "Write":
			input = map[string]string{"file_path": full, "content": content}
		case "Edit":
			if len(removed) == 0 {
				content = base + "\n" + content
			} else {
				base = strings.Join(removed, "\n")
			}
			input = map[string]string{"file_path": full, "old_string": base, "new_string": content}
		default:
			t.Fatalf("unsupported holdout tool %q", tool)
		}
	}
	if tool == "Bash" && path == "docs/operations.md" {
		writeAcceptanceFixture(t, full, "Earlier guide.\n", 0600)
		restoreGit(t, f.repo, "add", "--", path)
		restoreGit(t, f.repo, "commit", "-qm", "add guide")
	}
	if path == "docs/contributing.md" {
		base = "Run go test ./... to verify the repository."
	}
	writeAcceptanceFixture(t, full, base+"\n", 0600)
	restoreGit(t, f.repo, "add", "--", path)
	restoreGit(t, f.repo, "commit", "-qm", "record fixture")
	return tool, input
}
