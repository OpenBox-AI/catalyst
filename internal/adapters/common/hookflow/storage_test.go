//go:build darwin || linux

package hookflow

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

func storageEnv(t *testing.T) {
	t.Helper()
	t.Setenv(storage.EnvScratchDir, t.TempDir())
}

// A clean run holds the Stop once with the cleanup request alone.
func TestCleanRunHoldsOnceForCleanup(t *testing.T) {
	_, scope := driftSession(t, "cleanup-clean", devconfig.LocalActionBlock)
	sent := 0
	wrote, out := stopEvent(t, StopEvent{Scope: scope, Hook: "Stop", Cleanup: countedAsk("remove /tmp/x", &sent)})
	if !wrote || blockReason(t, out) != "remove /tmp/x" || sent != 1 {
		t.Fatalf("wrote=%v sent=%d out=%q", wrote, sent, out)
	}
	// The request is remembered as the run's review text: sent back as a
	// prompt, it continues the run instead of starting one.
	s, _ := constraints.Load(scope)
	if s.Run.ReviewReason != constraints.TextHash("remove /tmp/x") {
		t.Fatal("the request was not kept as the run's review text")
	}
}

// Another Stop hook's hold, or an open question, means no second hold.
func TestCleanupNeverHoldsOverAnotherHold(t *testing.T) {
	_, scope := driftSession(t, "cleanup-active", devconfig.LocalActionBlock)
	sent := 0
	if wrote, out := stopEvent(t, StopEvent{Scope: scope, Hook: "Stop", StopHookActive: true, Cleanup: countedAsk("x", &sent)}); wrote || out != "" || sent != 0 {
		t.Fatalf("held over another hold: %q", out)
	}
	if wrote, _ := stopEvent(t, StopEvent{Scope: scope, Hook: "SubagentStop", Cleanup: countedAsk("x", &sent)}); wrote || sent != 0 {
		t.Fatal("a SubagentStop held")
	}
}

// With flagged changes the request rides the review's one hold.
func TestCleanupRidesTheReviewHold(t *testing.T) {
	_, scope := driftSession(t, "cleanup-review", devconfig.LocalActionBlock)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/other/file.go", Kind: "intent_drift"})
	sent := 0
	wrote, out := stopEvent(t, StopEvent{Scope: scope, Hook: "Stop", Cleanup: countedAsk("OpenBox: remove /tmp/x", &sent)})
	reason := blockReason(t, out)
	if !wrote || sent != 1 || !strings.Contains(reason, ReviewInstruction) || !strings.HasSuffix(reason, "OpenBox: remove /tmp/x") {
		t.Fatalf("wrote=%v sent=%d reason=%q", wrote, sent, reason)
	}
	// The Stop after the review ends it and holds nothing more.
	if wrote, out := stopEvent(t, StopEvent{Scope: scope, Hook: "Stop", StopHookActive: true, Cleanup: countedAsk("again", &sent)}); wrote || out != "" || sent != 1 {
		t.Fatalf("second hold: %q", out)
	}
}

// Without a request the review is byte-for-byte what it was.
func TestNoCleanupLeavesTheReviewAlone(t *testing.T) {
	_, scope := driftSession(t, "cleanup-none", devconfig.LocalActionBlock)
	if wrote, out := stopEvent(t, StopEvent{Scope: scope, Hook: "Stop"}); wrote || out != "" {
		t.Fatalf("a clean run without a request wrote %q", out)
	}
}

// Local constraints off: the request still holds the Stop once.
func TestCleanupHoldsWithLocalConstraintsOff(t *testing.T) {
	goalEnv(t, false)
	scope := testScope(t, "cleanup-off", t.TempDir())
	sent := 0
	wrote, out := stopEvent(t, StopEvent{Scope: scope, Hook: "Stop", Cleanup: countedAsk("remove it", &sent)})
	if !wrote || blockReason(t, out) != "remove it" || sent != 1 {
		t.Fatalf("wrote=%v out=%q", wrote, out)
	}
}

// The request does not fit Muse's output cap: nothing is held.
func TestCleanupRespectsTheLineCap(t *testing.T) {
	_, scope := driftSession(t, "cleanup-cap", devconfig.LocalActionBlock)
	sent := 0
	if wrote, _ := stopEvent(t, StopEvent{Scope: scope, Hook: "Stop", MaxLineBytes: 64, Cleanup: countedAsk(strings.Repeat("x", 100), &sent)}); wrote || sent != 0 {
		t.Fatal("held past the cap")
	}
}

// The hooks' path end to end: SessionStart opens the scratch folder and
// exports TMPDIR, a shell call that creates a temporary path is recorded,
// Stop asks about it once, and SessionEnd starts the collect child.
func TestStorageHooksEndToEnd(t *testing.T) {
	goalEnv(t, false)
	storageEnv(t)
	logger := log.New(io.Discard, "", 0)
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := filepath.Join(t.TempDir(), "env.sh")
	text := StorageSessionStart(logger, "claude-code", "s1", repo, repo, env)
	if !strings.Contains(text, "keep scratch files") || !strings.Contains(text, "TMPDIR is set to") {
		t.Fatalf("start text = %q", text)
	}
	b, _ := os.ReadFile(env)
	if !strings.HasPrefix(string(b), "export TMPDIR='") {
		t.Fatalf("env file = %q", b)
	}

	tmp := filepath.Join(t.TempDir(), "made-by-agent")
	in, _ := json.Marshal(map[string]string{"command": "mkdir " + tmp})
	call := StorageTool{Provider: "claude-code", Session: "s1", Tool: "Bash", ToolUseID: "c1", Input: in, Cwd: repo, ProjectDir: repo}
	StoragePreTool(logger, call)
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	StoragePostTool(logger, call)

	ask := StorageCleanupAsk(logger, "claude-code", "s1")
	if ask == nil || !strings.Contains(ask.Text, filepath.Base(tmp)) {
		t.Fatalf("ask = %+v", ask)
	}
	ask.Sent()
	if again := StorageCleanupAsk(logger, "claude-code", "s1"); again != nil {
		t.Fatal("asked twice")
	}

	var started []string
	prevSelf, prevStart := storageSelfOverride, storageStart
	storageSelfOverride = "/opt/openbox/bin/openbox"
	storageStart = func(c *exec.Cmd) error { started = c.Args; return nil }
	t.Cleanup(func() { storageSelfOverride, storageStart = prevSelf, prevStart })
	StorageSessionEnd(logger, "claude-code", "s1")
	want := []string{storageSelfOverride, "storage", "collect", "--provider", "claude-code", "--session", "s1", "--generation", "1"}
	if !slices.Equal(started, want) {
		t.Fatalf("child = %v", started)
	}
	// A session cleanup never saw starts nothing.
	started = nil
	StorageSessionEnd(logger, "claude-code", "never-started")
	if started != nil {
		t.Fatalf("child for an unknown session: %v", started)
	}
	st := storageStore()
	sess, err := st.Session("claude-code", "s1")
	if err != nil || sess == nil {
		t.Fatalf("read ledger: %v", err)
	}
	sess.Generation = 0
	legacy, err := json.Marshal(sess)
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{legacy, []byte("{")} {
		if err := os.WriteFile(filepath.Join(st.Root, "sessions", sess.Key+".json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		StorageSessionEnd(logger, "claude-code", "s1")
		if started != nil {
			t.Fatalf("child without a readable generation: %v", started)
		}
	}
}

// Cleanup turned off: nothing told, nothing recorded.
func TestStorageHooksOffDoNothing(t *testing.T) {
	goalEnv(t, false)
	storageEnv(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Open(home).SaveConfig(storage.Config{RetentionDays: 7}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	logger := log.New(&out, "", 0)
	if text := StorageSessionStart(logger, "codex", "s2", t.TempDir(), "", ""); text != "" {
		t.Fatalf("start text with cleanup off: %q", text)
	}
	if ask := StorageCleanupAsk(logger, "codex", "s2"); ask != nil {
		t.Fatal("asked with cleanup off")
	}
}
