package hookflowtest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

// SessionHistory plays a repository rule that asks for the tests before a
// commit through one provider's hooks. Each hook call is a run of its own.
type SessionHistory struct {
	Scope constraints.Scope
	Root  string
	// Start and End are the payloads of the start and end of the session.
	Start, End string
	// Failed is the hook that reports a failed command.
	Failed string
	// Event is the payload of a hook for a shell command.
	Event func(hook, id, command string) string
	Hook  func(hook, payload string) string
	// Denied reports a refusal of the call.
	Denied func(out string) bool
	// Core makes the server's next answers this verdict; nil without a server.
	Core func(verdict string)
}

// TestsBeforeCommit breaks a commit that no test command came before.
const TestsBeforeCommit = `command_matches("^git commit") && !session.history.exists(h, h.kind == "command" && h.target.startsWith("go test"))`

// WriteExactRule makes expr the check of the only rule of the repository.
func WriteExactRule(t *testing.T, root, expr string) {
	t.Helper()
	writeExactRule(t, root, expr, "command")
}

// WriteExactRule gives the project one exact rule.
func (h SessionHistory) WriteExactRule(t *testing.T, expr, kind string) {
	t.Helper()
	writeExactRule(t, h.Root, expr, kind)
}

func writeExactRule(t *testing.T, root, expr, kind string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // The lock of the check file is in the user cache folder.
	text := "version: 2\nrules:\n  - id: tests-before-commit\n    text: Run the tests before committing\n    on_violation: block\n"
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	rules, err := rulefile.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	if err := lock.Put(rules[0], rulelock.Entry{Method: rulelock.MethodExact, Check: map[string]any{
		"engine": "cel", "input_version": 1, "expr": expr, "applies_to": map[string]any{"kinds": []any{kind}},
	}}, "m", "p"); err != nil {
		t.Fatal(err)
	}
	if err := rulelock.Write(rulelock.PathFor(file), lock); err != nil {
		t.Fatal(err)
	}
}

func (h SessionHistory) Run(t *testing.T) {
	t.Helper()
	WriteExactRule(t, h.Root, TestsBeforeCommit)
	propose := func(id, command string, denied bool) string {
		t.Helper()
		out := h.Hook("PreToolUse", h.Event("PreToolUse", id, command))
		if h.Denied(out) != denied {
			t.Fatalf("%s: denied %t, want %t: %s", id, !denied, denied, out)
		}
		return out
	}
	const test, commit = "go test ./...", "git commit -m done"

	core := func(verdict string) {
		if h.Core != nil {
			h.Core(verdict)
		}
		t.Setenv(devconfig.EnvContentCapture, "1") // Core can reset it.
	}
	core(`{"verdict":"allow"}`)
	h.Hook("SessionStart", h.Start)
	propose("commit-first", commit, true)

	// A refused test command does not satisfy the rule, even when a result
	// for it arrives.
	if h.Core != nil {
		core(`{"verdict":"block","reason":"The organization refused this call"}`)
		propose("test-refused", test, true)
		h.Hook("PostToolUse", h.Event("PostToolUse", "test-refused", test))
		core(`{"verdict":"allow"}`)
		propose("commit-after-refusal", commit, true)
	}

	// Neither does one that is allowed and has not finished.
	propose("test-run", test, false)
	if out := propose("commit-during-test", commit, true); !strings.Contains(out, "has not reported a result") {
		t.Fatalf("held for another reason: %s", out)
	}

	h.Hook("PostToolUse", h.Event("PostToolUse", "test-run", test))
	propose("commit-after-test", commit, false)
	h.Hook("PostToolUse", h.Event("PostToolUse", "commit-after-test", commit))

	// The end of the session removes the calls. Resumed, it knows that it had
	// some, so the rule cannot be decided until the tests run again. A failed
	// run is a run: Codex cannot tell the two apart.
	h.Hook("SessionEnd", h.End)
	if s, err := constraints.Load(h.Scope); err != nil || len(s.Calls.Finished())+len(s.Calls.Unfinished("")) != 0 {
		t.Fatalf("the calls outlived the session: %+v %v", s.Calls, err)
	}
	if out := propose("commit-resumed", commit, true); !strings.Contains(out, "did not keep") {
		t.Fatalf("held for another reason: %s", out)
	}

	// With content capture off the text of a call is not kept.
	t.Setenv(devconfig.EnvContentCapture, "0")
	propose("test-private", test, false)
	h.Hook("PostToolUse", h.Event("PostToolUse", "test-private", test))
	s, err := constraints.Load(h.Scope)
	if raw, _ := json.Marshal(s.Calls); err != nil || len(s.Calls.Finished()) != 1 || strings.Contains(string(raw), "go test") {
		t.Fatalf("calls with content capture off: %s %v", raw, err)
	}
	propose("commit-private", commit, true)
	t.Setenv(devconfig.EnvContentCapture, "1")
	propose("test-failed", test, false)
	h.Hook(h.Failed, h.Event(h.Failed, "test-failed", test))
	propose("commit-after-failure", commit, false)
}
