package hookflowtest

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// CleanOutput compares a native shell call and its model-facing responses
// across a successful check and an unavailable judge plus a mismatched result.
func CleanOutput(t *testing.T, provider, tool string, personal bool, run func(string, io.Reader, io.Writer, *log.Logger)) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %s: %v", out, err)
	}
	t.Setenv("CLAUDE_PROJECT_DIR", root)
	t.Setenv(devconfig.EnvEnforcementFile, filepath.Join(t.TempDir(), "enforcements.jsonl"))
	t.Setenv(devconfig.EnvLocalConstraints, "1")
	// Its two sessions write one file in one repository in turn; the
	// Multiplayer room would rightly stop the second.
	t.Setenv(devconfig.EnvMultiplayer, "0")
	var unavailable atomic.Bool
	scores := lmstest.GoalScorer(t, func(string) string {
		if unavailable.Load() {
			return ""
		}
		return "compliant"
	})
	type responses struct{ before, after, model string }
	var clean responses
	for _, missing := range []bool{false, true} {
		sid := "covered-session"
		if missing {
			sid = "unmeasured-session"
		}
		dir := t.TempDir()
		t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
		scope, err := hookflow.GoalScopeFor(provider, sid, root)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := constraints.Update(scope, func(s *constraints.State) error {
			constraints.SetGoal(s, "Update the project documentation.")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		unavailable.Store(missing)
		call := func(hook, command string) string {
			input := map[string]string{"command": command}
			if provider == "codex" {
				input = map[string]string{"cmd": command}
			}
			fields := map[string]any{"hook_event_name": hook, "session_id": sid, "cwd": root, "turn_id": "turn", "tool_name": tool, "tool_use_id": "call", "tool_input": input}
			if hook == "PostToolUse" {
				fields["tool_response"] = map[string]any{"success": true}
			}
			if hook == "PreLLMCall" {
				fields["request_id"] = "turn:0:1"
				fields["messages"] = []any{}
			}
			payload, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			var out, logs bytes.Buffer
			run(hook, bytes.NewReader(payload), &out, log.New(&logs, "", 0))
			return out.String()
		}
		const command = "printf checked > docs.txt"
		before := scores.Load()
		got := responses{before: call("PreToolUse", command)}
		if scores.Load() != before+1 {
			t.Fatalf("goal checked %d times; native pre: %q", scores.Load()-before, got.before)
		}
		if err := os.WriteFile(filepath.Join(root, "docs.txt"), []byte("checked"), 0600); err != nil {
			t.Fatal(err)
		}
		postCommand := command
		if missing {
			postCommand = "git status"
		}
		got.after = call("PostToolUse", postCommand)
		if provider == "muse" {
			got.model = call("PreLLMCall", "")
		}
		rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == trace.StageNoticeGap })
		if err != nil {
			t.Fatal(err)
		}
		counts := map[string]int{}
		for _, r := range rows {
			if r.Detail["hook"] == "PreToolUse" || r.Detail["hook"] == "PostToolUse" {
				src, _ := r.Detail["source"].(string)
				code, _ := r.Detail["reason_code"].(string)
				counts[src+"/"+code]++
				if r.Detail["tool_kind"] != "shell" {
					t.Fatalf("wrong tool kind: %+v", r.Detail)
				}
			}
		}
		if !missing {
			if len(counts) != 0 {
				t.Fatalf("clean pass has gaps: %v", counts)
			}
			clean = got
			continue
		}
		if len(counts) != 2 || counts["goal/judge_unavailable"] != 1 || counts["observation/observation_unmeasured"] != 1 {
			t.Fatalf("gap counts %v and responses %+v", counts, got)
		}
		if personal {
			if got != clean {
				t.Fatalf("gap responses %+v differ from clean %+v", got, clean)
			}
		} else if !strings.Contains(got.before+got.model, "unavailable") || !strings.Contains(got.after, "input_mismatch") {
			t.Fatalf("organization native gap context: %+v", got)
		}
	}
}
