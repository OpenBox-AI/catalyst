package hookflow

import (
	"bytes"
	"encoding/json"
	"log"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func goalEnv(t *testing.T, on bool) {
	t.Helper()
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvConfigPath, filepath.Join(home, "none.json"))
	devconfigtest.SetLocalConstraints(t, on)
}

// captureSpawn replaces the child start and records each argv.
func captureSpawn(t *testing.T) *[][]string {
	t.Helper()
	var got [][]string
	prevSelf, prevStart := extractSelfOverride, extractStart
	extractSelfOverride = "/opt/openbox/bin/openbox"
	extractStart = func(c *exec.Cmd) error { got = append(got, c.Args); return nil }
	t.Cleanup(func() { extractSelfOverride, extractStart = prevSelf, prevStart })
	return &got
}

func TestQueueExtractionSpawnsChildForTheNewRevision(t *testing.T) {
	goalEnv(t, true)
	spawned := captureSpawn(t)
	logger := log.New(&bytes.Buffer{}, "", 0)

	// Built in code so no secret-shaped literal sits in the source file.
	key := "AKIA" + strings.Repeat("Q", 16)
	scope := constraints.Scope{Provider: "claude-code", AgentID: "agent-test", Checkout: "/work/obx", SessionID: "sess-q"}
	QueueExtraction(logger, scope, "first prompt")
	QueueExtraction(logger, scope, "second prompt with aws_access_key_id="+key)
	QueueExtraction(logger, scope, "   ")

	want := []string{
		"/opt/openbox/bin/openbox lms extract --tool claude-code --agent agent-test --checkout /work/obx --session sess-q --revision 1",
		"/opt/openbox/bin/openbox lms extract --tool claude-code --agent agent-test --checkout /work/obx --session sess-q --revision 2",
	}
	if len(*spawned) != 2 {
		t.Fatalf("spawned %d children, want 2: %q", len(*spawned), *spawned)
	}
	for i, args := range *spawned {
		if got := strings.Join(args, " "); got != want[i] {
			t.Errorf("child %d argv = %q, want %q", i, got, want[i])
		}
	}
	s, _ := constraints.Load(scope)
	if s.PromptRevision != 2 || s.PendingExtraction == nil || len(s.PendingExtraction.Prompts) != 2 {
		t.Fatalf("state = %+v", s)
	}
	if strings.Contains(s.PendingExtraction.Prompts[1], key) {
		t.Fatal("a secret in the prompt was stored unredacted")
	}
}

func TestStartRuleCompilationUsesDetachedWorkerWithoutPromptExtraction(t *testing.T) {
	goalEnv(t, true)
	spawned := captureSpawn(t)
	scope := constraints.Scope{Provider: "claude-code", AgentID: "agent-test", Checkout: "/work/obx", SessionID: "manual-session"}
	StartRuleCompilation(log.New(&bytes.Buffer{}, "", 0), scope, 0)

	want := []string{"/opt/openbox/bin/openbox", "lms", "extract", "--tool", "claude-code", "--agent", "agent-test",
		"--checkout", "/work/obx", "--session", "manual-session", "--revision", "0", "--compile-only"}
	if len(*spawned) != 1 || !slices.Equal((*spawned)[0], want) {
		t.Fatalf("spawned = %q, want one child %q", *spawned, want)
	}
}

func TestGoalHooksOffWriteNothing(t *testing.T) {
	goalEnv(t, false)
	spawned := captureSpawn(t)
	logger := log.New(&bytes.Buffer{}, "", 0)
	scope := constraints.Scope{Provider: "claude-code", AgentID: "agent-test", Checkout: "/work/obx", SessionID: "sess-off"}
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "a goal")
		s.InjectionPending = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if PromptGoalHooks(logger, "UserPromptSubmit", GoalEvent{Scope: scope, Prompt: "hi"}, &out) {
		t.Fatal("PromptGoalHooks wrote with local constraints off")
	}
	LifecycleGoalHooks(logger, "SessionStart", GoalEvent{Scope: scope, Source: "resume"}, time.Now(), &out)
	if out.Len() != 0 || len(*spawned) != 0 {
		t.Fatalf("off: stdout %q, %d children", out.String(), len(*spawned))
	}
}

func TestWriteContextShapes(t *testing.T) {
	var out bytes.Buffer
	if err := WriteContext(&out, "SessionStart", "ctx", ""); err != nil {
		t.Fatal(err)
	}
	if err := WriteContext(&out, "SessionStart", "", "msg"); err != nil {
		t.Fatal(err)
	}
	if err := WriteContext(&out, "SessionStart", "", ""); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	if lines[0] != `{"hookSpecificOutput":{"additionalContext":"ctx","hookEventName":"SessionStart"}}` ||
		lines[1] != `{"systemMessage":"msg"}` {
		t.Fatalf("lines = %q", lines)
	}
	// The findings writer is the same writer, byte for byte.
	out.Reset()
	if err := writeFindingsOutput(&out, "UserPromptSubmit", "sum"); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if out.String() != `{"hookSpecificOutput":{"additionalContext":"sum","hookEventName":"UserPromptSubmit"},"systemMessage":"sum"}`+"\n" {
		t.Fatalf("findings line = %q", out.String())
	}
}

// While extraction of a session's prompts fails, every prompt shows the
// developer a notice that goals and constraints are not being kept, and the
// agent is told nothing it did not already have.
func TestPromptGoalHooksNoticesAFailingExtraction(t *testing.T) {
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	goalEnv(t, true)
	// Exercise the session's recorded error independently of host CLI discovery.
	prev := modelKnownUnavailable
	modelKnownUnavailable = func(string) string { return "" }
	t.Cleanup(func() { modelKnownUnavailable = prev })
	captureSpawn(t)
	logger := log.New(&bytes.Buffer{}, "", 0)
	scope := constraints.Scope{Provider: "claude-code", AgentID: "agent-test", Checkout: "/work/obx", SessionID: "sess-fail"}
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.PendingExtraction = &constraints.Pending{Prompts: []string{"keep it small"}, ToRevision: 1, LastError: "peer_rejected"}
		s.PromptRevision = 1
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if !PromptGoalHooks(logger, "UserPromptSubmit", GoalEvent{Scope: scope, Prompt: "next"}, &out) {
		t.Fatal("no notice written while extraction fails")
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("stdout is not one JSON line: %q", out.String())
	}
	msg, _ := doc["systemMessage"].(string)
	if !strings.Contains(msg, "not being extracted") || !strings.Contains(msg, "peer_rejected") {
		t.Errorf("systemMessage = %q", msg)
	}
	if _, ok := doc["hookSpecificOutput"]; ok {
		t.Errorf("the notice reached the agent's context: %s", out.String())
	}

	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.PendingExtraction.LastError = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if PromptGoalHooks(logger, "UserPromptSubmit", GoalEvent{Scope: scope, Prompt: "again"}, &out) || out.Len() != 0 {
		t.Fatalf("a pending extraction that has not failed produced output: %q", out.String())
	}
}

// A /clear that carried nothing and a model that is down are both told, in
// the one system message SessionStart may write.
func TestSessionStartJoinsTheCarryAndModelNotices(t *testing.T) {
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	goalEnv(t, true)
	prev := modelKnownUnavailable
	modelKnownUnavailable = func(string) string { return "no_helper" }
	t.Cleanup(func() { modelKnownUnavailable = prev })
	logger := log.New(&bytes.Buffer{}, "", 0)
	scope := constraints.Scope{Provider: "claude-code", AgentID: "agent-test", Checkout: "/work/obx", SessionID: "sess-clear-down"}
	var out bytes.Buffer
	LifecycleGoalHooks(logger, "SessionStart", GoalEvent{Scope: scope, Source: "clear"}, time.Now(), &out)
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("stdout is not one JSON line: %q", out.String())
	}
	msg, _ := doc["systemMessage"].(string)
	if !strings.Contains(msg, "no goal or constraints were carried over") || !strings.Contains(msg, "not being extracted for this session (no_helper)") {
		t.Errorf("systemMessage = %q", msg)
	}
}
