package hookflow

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/multiplayer"
)

func withMultiplayerStore(t *testing.T) *multiplayer.Store {
	t.Helper()
	s := &multiplayer.Store{Dir: filepath.Join(t.TempDir(), "sessions")}
	prev := multiplayerStoreFn
	multiplayerStoreFn = func() *multiplayer.Store { return s }
	t.Cleanup(func() { multiplayerStoreFn = prev })
	return s
}

func mpRepo(t *testing.T) string {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func mpScope(provider, sid, checkout string) constraints.Scope {
	return constraints.Scope{Provider: provider, AgentID: "agent", Checkout: checkout, SessionID: sid}
}

func TestMultiplayerTellsAtStartAndAgainOnlyWhenPeersChange(t *testing.T) {
	withMultiplayerStore(t)
	repo := mpRepo(t)
	logger := log.New(io.Discard, "", 0)
	claude := MultiplayerEvent{Scope: mpScope("claude-code", "claude-1", repo), Main: true}
	codex := MultiplayerEvent{Scope: mpScope("codex", "codex-1", repo), Main: true}

	if n := MultiplayerNote(logger, "SessionStart", claude); n != "" {
		t.Fatalf("alone, yet a note: %q", n)
	}
	n := MultiplayerNote(logger, "SessionStart", codex)
	if !strings.Contains(n, "Claude Code session claude-1, branch main") {
		t.Fatalf("codex start: %q", n)
	}
	// Claude Code learns of Codex on its next prompt, once.
	if n := MultiplayerNote(logger, "UserPromptSubmit", claude); !strings.Contains(n, "Codex session codex-1") {
		t.Fatalf("first prompt after a peer arrived: %q", n)
	}
	if n := MultiplayerNote(logger, "UserPromptSubmit", claude); n != "" {
		t.Fatalf("nothing changed, yet told again: %q", n)
	}
	// A subagent is never told; its hooks still keep the record current.
	sub := claude
	sub.Main = false
	if n := MultiplayerNote(logger, "SessionStart", sub); n != "" {
		t.Fatalf("subagent told: %q", n)
	}
	MultiplayerEnd(logger, codex)
	if n := MultiplayerNote(logger, "UserPromptSubmit", claude); n != "" {
		t.Fatalf("the peer ended: %q", n)
	}
}

func TestMultiplayerWarnsWhenAnEditOverlapsAnotherSessions(t *testing.T) {
	withMultiplayerStore(t)
	repo := mpRepo(t)
	logger := log.New(io.Discard, "", 0)
	file := filepath.Join(repo, "api", "billing.go")
	edit, _ := json.Marshal(map[string]string{"file_path": file, "old_string": "a", "new_string": "b"})
	write, _ := json.Marshal(map[string]string{"file_path": file, "content": "x"})
	codex := MultiplayerEvent{Scope: mpScope("codex", "codex-1", repo), Main: true, Tool: "Write", Input: write, Cwd: repo}
	claude := MultiplayerEvent{Scope: mpScope("claude-code", "claude-1", repo), Main: true, Tool: "Edit", Input: edit, Cwd: repo}

	if n := MultiplayerNote(logger, "PostToolUse", codex); n != "" {
		t.Fatalf("first edit of the file: %q", n)
	}
	n := MultiplayerNote(logger, "PostToolUse", claude)
	if !strings.Contains(n, "api/billing.go: edited just now by Codex session codex-1") {
		t.Fatalf("overlap: %q", n)
	}
	failed := claude
	failed.Failed = true
	if n := MultiplayerNote(logger, "PostToolUse", failed); n != "" {
		t.Fatalf("a failed call: %q", n)
	}
	read := claude
	read.Tool, read.Input = "Read", json.RawMessage(`{"file_path":"`+file+`"}`)
	if n := MultiplayerNote(logger, "PostToolUse", read); n != "" {
		t.Fatalf("a read: %q", n)
	}
}

func TestMultiplayerOffWritesNothing(t *testing.T) {
	prev := multiplayerStoreFn
	multiplayerStoreFn = func() *multiplayer.Store { return nil }
	t.Cleanup(func() { multiplayerStoreFn = prev })
	if n := MultiplayerNote(log.New(io.Discard, "", 0), "SessionStart", MultiplayerEvent{Scope: mpScope("codex", "x", mpRepo(t)), Main: true}); n != "" {
		t.Fatalf("off: %q", n)
	}
}

func TestContextNoteJoinsTheHooksAnswerLine(t *testing.T) {
	var out bytes.Buffer
	w, finish := WithContextNote(&out, "UserPromptSubmit", "peer note", 0)
	if err := WriteContext(w, "UserPromptSubmit", "goal block", ""); err != nil {
		t.Fatal(err)
	}
	finish()
	var got struct {
		HookSpecificOutput struct{ AdditionalContext string } `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &got); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if got.HookSpecificOutput.AdditionalContext != "goal block\n\npeer note" {
		t.Fatalf("context: %q", got.HookSpecificOutput.AdditionalContext)
	}
	out.Reset()
	_, finish = WithContextNote(&out, "SessionStart", "alone", 0)
	finish()
	if !strings.Contains(out.String(), `"additionalContext":"alone"`) {
		t.Fatalf("a note with nothing else written: %s", out.String())
	}
}
