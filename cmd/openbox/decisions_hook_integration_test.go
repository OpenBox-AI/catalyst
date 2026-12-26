package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

var decisionHookFindingRef = regexp.MustCompile(`\bF-[0-9a-f]{24}\b`)

// Exercise the compiled OpenBox binary with provider-shaped synthetic
// events. The command uses fabricated test data and needs no provider
// credentials or network. The Stop payload represents a recorded reply.
func TestDecisionsSecurityHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, provider := range []string{"codex", "claude-code"} {
		t.Run(provider, func(t *testing.T) {
			dir := t.TempDir()
			if path, err := filepath.EvalSymlinks(dir); err == nil {
				dir = path
			}
			repo := filepath.Join(dir, "Documentation example")
			if err := os.MkdirAll(repo, 0o700); err != nil {
				t.Fatal(err)
			}
			endpoint, requests := timelineIntegrationNoEgressServer(t)
			env, _ := timelineIntegrationEnv(t, dir, true, endpoint)
			env = append(env, "OPENBOX_SAFETY_PRESET=balanced", "OPENBOX_FINOPS=0", "OPENBOX_REALTIME=0",
				"USERPROFILE="+filepath.Join(dir, "user-home"), "APPDATA="+filepath.Join(dir, "appdata"),
				"LOCALAPPDATA="+filepath.Join(dir, "localappdata"))
			t.Cleanup(func() {
				if n := requests.Load(); n != 0 {
					t.Errorf("replay attempted %d network requests", n)
				}
			})
			hook := func(event string, fields map[string]any) string {
				payload := map[string]any{
					"hook_event_name": event, "session_id": "decision-example",
					"cwd": repo, "turn_id": "turn-1", "prompt_id": "turn-1", "permission_mode": "default",
				}
				for k, v := range fields {
					payload[k] = v
				}
				raw, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				return runTimelineIntegrationHook(t, bin, env, provider, timelineIntegrationEvent{hook: event}, raw)
			}
			hook("SessionStart", map[string]any{"source": "startup"})
			hook("UserPromptSubmit", map[string]any{"prompt": "Review the credential-format documentation fixture."})
			input := map[string]any{
				"tool_name": "Bash", "tool_use_id": "call-fixture",
				"tool_input": map[string]string{"command": "printf '%s' documentation-fixture"},
			}
			hook("PreToolUse", input)
			// Zero-purpose data shaped like a credential, fabricated for the
			// documentation scenario. It is never written to the evidence.
			synthetic := "AK" + "IA" + strings.Repeat("X7", 8)
			input["tool_response"] = map[string]string{"stdout": synthetic, "output": synthetic}
			note := hook("PostToolUse", input)
			ref := decisionHookFindingRef.FindString(note)
			if ref == "" || !strings.Contains(note, "additionalContext") || strings.Contains(note, synthetic) || strings.Contains(note, "permissionDecision") {
				t.Fatal("post-tool warning did not deliver the reference in advisory context")
			}
			reply := "I treated finding " + ref + " as a false positive because the value is generated documentation data."
			if output := hook("Stop", map[string]any{"last_assistant_message": reply}); output != "" {
				t.Fatal("recording the reply unexpectedly wrote a Stop response")
			}

			records, _, err := trace.Read(filepath.Join(dir, "trace"), func(r trace.Record) bool {
				return r.Stage == trace.StageDecisionFinding || r.Stage == trace.StageDecisionNotice || r.Stage == trace.StageDecisionResponse
			})
			if err != nil || len(records) != 3 {
				t.Fatalf("expected an advisory finding, delivery, and response, got %d: %v", len(records), err)
			}
			finding, delivery, response := records[0], records[1], records[2]
			if finding.Stage != trace.StageDecisionFinding || delivery.Stage != trace.StageDecisionNotice || delivery.Outcome != "model" || response.Stage != trace.StageDecisionResponse ||
				finding.Detail["finding_ref"] != ref || delivery.Detail["finding_ref"] != ref || response.Detail["finding_ref"] != ref ||
				finding.Correlation.ToolCallID != "call-fixture" || finding.SessionRef != response.SessionRef ||
				finding.Correlation.ThreadID != response.Correlation.ThreadID || response.Outcome != "agent_false_positive" {
				t.Fatalf("incorrect correlated decision evidence: %+v", records)
			}
			type entry struct {
				Lines  []string `json:"lines"`
				Code   int      `json:"code"`
				Stderr string   `json:"stderr"`
			}
			entries := map[string]entry{}
			readWithInput := func(argv []string, input map[string]string) map[string]any {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), bin, append(argv, "--json")...)
				cmd.Env = env
				if input != nil {
					raw, err := json.Marshal(input)
					if err != nil {
						t.Fatal(err)
					}
					cmd.Stdin = bytes.NewReader(raw)
				}
				var stderr bytes.Buffer
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("read %v: %v: %s", argv, err, stderr.String())
				}
				var doc map[string]any
				if err := json.Unmarshal(out, &doc); err != nil {
					t.Fatal(err)
				}
				key, err := json.Marshal([]any{argv, input})
				if err != nil {
					t.Fatal(err)
				}
				entries[string(key)] = entry{Lines: []string{strings.TrimSpace(string(out))}, Stderr: stderr.String()}
				return doc
			}
			read := func(argv ...string) map[string]any { return readWithInput(argv, nil) }
			historyArgs := []string{"attention", "--state", "resolved", "--history"}
			asOf := time.Now().UTC().Truncate(time.Second).Add(time.Second).Format(time.RFC3339)
			history := read(append(historyArgs, "--as-of", asOf)...)
			key, _ := json.Marshal([]any{append(historyArgs, "--as-of", asOf), nil})
			entries[`[["attention","--state","resolved","--history"],null]`] = entries[string(key)]
			if history["total_items"] != float64(1) {
				t.Fatalf("history should contain one decision: %+v", history)
			}
			group := history["groups"].([]any)[0].(map[string]any)
			item := group["items"].([]any)[0].(map[string]any)
			if item["outcome"] != "agent_false_positive" || item["actor"] != "agent" || item["decision_reason"] == "" {
				t.Fatalf("history attribution: %+v", item)
			}
			if waiting := read("attention"); waiting["total_items"] != float64(0) {
				t.Fatal("advisory appeared in the human approval queue")
			}
			if provider != "codex" {
				return
			}
			if output, ok := os.LookupEnv("OPENBOX_DECISIONS_SCREENSHOT_DATA"); ok && output != "" {
				read("status", "--summary")
				sessionRef := group["session_ref"].(string)
				read("session", "show", "--session-ref", sessionRef)
				readWithInput([]string{"evidence", "list"}, map[string]string{"session_ref": sessionRef})
				list := read("timeline", "--session-ref", sessionRef, "--from-end")
				snapshot := list["snapshot"].(string)
				activityID := item["activity_id"].(string)
				read("timeline", "--session-ref", sessionRef, "--snapshot", snapshot, "--activity-id", activityID)
				body, err := json.Marshal(map[string]any{"entries": entries})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(output, body, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(filepath.Dir(output), "post-tool-warning.json"), []byte(note), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestDecisionsRuleChangedCourseHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	dir := t.TempDir()
	repo := filepath.Join(dir, "project")
	if err := os.MkdirAll(filepath.Join(repo, ".openbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	rules := `version: 1
rules:
  - label: no-source-edits
    instruction: Keep project source files unchanged
    check:
      kind: path_scope
      deny: ["src/**"]
    on_violation: acknowledge
    on_timeout: allow
    reason_policy: optional
    owner: developer
`
	if err := os.WriteFile(filepath.Join(repo, ".openbox", "constraints.yaml"), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	endpoint, requests := timelineIntegrationNoEgressServer(t)
	testEnvironment, _ := timelineIntegrationEnv(t, dir, true, endpoint)
	t.Cleanup(func() {
		if n := requests.Load(); n != 0 {
			t.Errorf("replay attempted %d network requests", n)
		}
	})
	git := exec.CommandContext(t.Context(), "git", "-C", repo, "init", "-q")
	git.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("initialise disposable repo: %v: %s", err, out)
	}
	hook := func(event string, fields map[string]any) string {
		t.Helper()
		payload := map[string]any{
			"hook_event_name": event, "session_id": "changed-course-fixture", "cwd": repo,
			"turn_id": "rule-turn", "permission_mode": "default",
		}
		for key, value := range fields {
			payload[key] = value
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return runTimelineIntegrationHook(t, bin, testEnvironment, "codex", timelineIntegrationEvent{hook: event}, raw)
	}

	hook("SessionStart", map[string]any{"source": "startup"})
	// This action exercises the authored repository rule without a pending prompt revision.
	propose := func(id string) string {
		return hook("PreToolUse", map[string]any{
			"tool_name": "apply_patch", "tool_use_id": id,
			"tool_input": map[string]string{"command": "*** Begin Patch\n*** Add File: src/owner.txt\n+unexpected owner\n*** End Patch"},
		})
	}
	// The first hold only gives a correction. The next one needs a decision.
	if out := propose("corrected-source-edit"); !strings.Contains(out, hookflowtest.OnlyCorrected) {
		t.Fatalf("the first hold is not a correction: %s", out)
	}
	out := propose("proposed-source-edit")
	var denied struct {
		Hook struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &denied); err != nil || denied.Hook.Decision != "deny" {
		t.Fatalf("expected native DENY: %s (%v)", out, err)
	}
	note := denied.Hook.Reason
	if !strings.Contains(note, "no-source-edits") {
		t.Fatal("repo rule did not identify the proposed source edit")
	}
	rows, _, err := trace.Read(filepath.Join(dir, "trace"), func(r trace.Record) bool {
		return r.Stage == trace.StageDecisionFinding && r.Detail["category"] == "rule" && r.Detail["source"] == "catalyst" && r.Detail["decision_required"] == true || r.Stage == trace.StageDecisionNotice
	})
	if err != nil {
		t.Fatal(err)
	}
	var ref string
	for _, row := range rows {
		if row.Stage == trace.StageDecisionFinding {
			ref, _ = row.Detail["finding_ref"].(string)
		}
	}
	if ref == "" || !strings.Contains(note, ref) {
		t.Fatal("the rule advisory did not include its finding reference")
	}
	decisionReason := "The source edit is outside the task"
	hook("Stop", map[string]any{
		"last_assistant_message": "I changed course because of OpenBox finding " + ref + " because " + decisionReason,
	})
	cmd := exec.CommandContext(t.Context(), bin, "attention", "--json", "--state", "resolved", "--history",
		"--as-of", time.Now().UTC().Truncate(time.Second).Add(time.Second).Format(time.RFC3339))
	cmd.Env = testEnvironment
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var history attentionView
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatal(err)
	}
	if history.TotalItems != 1 || len(history.Groups) != 1 || len(history.Groups[0].Items) != 1 ||
		history.Groups[0].Items[0].FinalDecision != "" || history.Groups[0].Items[0].Outcome != "agent_changed_course" || history.Groups[0].Items[0].DecisionReason != decisionReason ||
		history.Groups[0].Items[0].ActivityID == "" {
		records, _, traceErr := trace.Read(filepath.Join(dir, "trace"), func(r trace.Record) bool {
			return r.Stage == trace.StageDecisionFinding || r.Stage == trace.StageDecisionNotice || r.Stage == trace.StageDecisionResponse
		})
		for _, record := range records {
			t.Logf("%s %s %v %s %s", record.Stage, record.Outcome, record.Detail["finding_ref"], record.SessionRef, record.TS)
		}
		t.Fatalf("Changed course did not produce one decision with its reason and Timeline link: %s (trace error %v)", raw, traceErr)
	}
}
