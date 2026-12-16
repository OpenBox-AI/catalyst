package main

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func localCommitEnv(t *testing.T, tool string) (home, traceDir, spoolRoot string) {
	t.Helper()
	home = isolateHomeUnbound(t)
	traceDir, spoolRoot = t.TempDir(), t.TempDir()
	t.Setenv(devconfig.EnvMode, "")
	t.Setenv(devconfig.EnvAgentID, "")
	t.Setenv(devconfig.EnvDID, "")
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(home, "absent-managed.json"))
	t.Setenv(devconfig.EnvSpoolDir, "")
	t.Setenv(devconfig.EnvSpoolRoot, spoolRoot)
	t.Setenv(obgit.EnvSessionDir, filepath.Join(home, "sessions"))
	t.Setenv(devconfig.EnvHaltDir, filepath.Join(home, "halt"))
	t.Setenv(trace.EnvDir, traceDir)
	t.Setenv("OPENBOX_LAUNCH_CONTEXT", "")
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: traceDir}))
	id, err := identity.Ensure(home)
	if err != nil {
		t.Fatal(err)
	}
	path, err := devconfig.DevConfigPathFor(tool)
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteConfig(path, devconfig.Update{Mode: devconfig.ModeStandalone, AgentID: id.AgentID}); err != nil {
		t.Fatal(err)
	}
	return
}

func localCommitRecords(t *testing.T, dir string) []trace.Record {
	t.Helper()
	rows, skipped, err := trace.Read(dir, func(r trace.Record) bool { return r.EventType == string(client.EventCommitCreated) })
	if err != nil || skipped != 0 {
		t.Fatalf("read commit trace: skipped=%d err=%v", skipped, err)
	}
	return rows
}

func assertNoCommitSpool(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("local commit created cloud spool artifacts: %v", entries)
	}
}

func assertLocalCommitRecord(t *testing.T, r trace.Record, tool, sid, sha, tree string) {
	t.Helper()
	if r.Stage != "activity.local" || r.Provider != tool || r.SessionID != sid || r.Lane != "hook" {
		t.Fatalf("wrong local attribution: %+v", r)
	}
	if r.SessionRef == "" || r.HookInvocationID == "" || r.Correlation == nil || r.Correlation.SessionContextRef != r.SessionRef {
		t.Fatalf("missing scoped local provenance: %+v", r)
	}
	if r.EventID != "" || r.ActivityID != "" || r.Correlation.WireActivityID != "" {
		t.Fatalf("local record acquired cloud aliases: %+v", r)
	}
	if r.Activity == nil || r.Activity.Kind != "observation" || r.Activity.Tool != "git" {
		t.Fatalf("wrong activity: %+v", r.Activity)
	}
	commit, ok := r.Detail["commit"].(map[string]any)
	if !ok || len(commit) != 2 || commit["commit_sha"] != sha || commit["tree_sha"] != tree {
		t.Fatalf("commit hashes not preserved: %+v", r.Detail)
	}
}

func TestEmitCommitEvent_Standalone(t *testing.T) {
	for _, tool := range []string{"claude-code", "codex", "muse"} {
		t.Run(tool, func(t *testing.T) {
			_, traceDir, spoolRoot := localCommitEnv(t, tool)
			facts := obgit.CommitFacts{SHA: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40), Repo: "private-repository", Branch: "private-branch", PatchID: "private-patch"}
			sid := "local-commit-session"
			var logs strings.Builder
			emitCommitEvent(tool, facts, obgit.ResolvedSession{ID: sid, Tool: tool, Tier: obgit.TierRegistry}, log.New(&logs, "", 0))
			rows := localCommitRecords(t, traceDir)
			if len(rows) != 1 {
				t.Fatalf("local commits=%d, want 1; diagnostics=%s", len(rows), logs.String())
			}
			assertLocalCommitRecord(t, rows[0], tool, sid, facts.SHA, facts.Tree)
			release, err := devconfig.BindProvider(tool)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			cwd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			scope, err := hookflow.SourceScopeFor(tool, sid, cwd)
			if err != nil {
				t.Fatal(err)
			}
			if rows[0].SessionRef != "sref1_"+scope.Key() {
				t.Fatalf("commit joined wrong checkout or agent: %s", rows[0].SessionRef)
			}
			raw, err := json.Marshal(rows[0])
			if err != nil {
				t.Fatal(err)
			}
			for _, private := range []string{facts.Repo, facts.Branch, facts.PatchID} {
				if bytes.Contains(raw, []byte(private)) {
					t.Fatalf("private metadata leaked: %s", private)
				}
			}
			assertNoCommitSpool(t, spoolRoot)
		})
	}
}

func TestEmitCommitEvent_StandaloneUnavailableIdentity(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		name := "missing"
		if corrupt {
			name = "corrupt"
		}
		t.Run(name, func(t *testing.T) {
			home, traceDir, spoolRoot := localCommitEnv(t, "codex")
			path := identity.Path(home)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			original := []byte("{invalid identity")
			if corrupt {
				if err := os.WriteFile(path, original, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var logs strings.Builder
			emitCommitEvent("codex", obgit.CommitFacts{SHA: strings.Repeat("a", 40)}, obgit.ResolvedSession{ID: "local-session", Tool: "codex"}, log.New(&logs, "", 0))
			if !strings.Contains(logs.String(), "identity unavailable") {
				t.Fatalf("missing identity diagnostic: %s", logs.String())
			}
			if rows := localCommitRecords(t, traceDir); len(rows) != 0 {
				t.Fatalf("unidentified commit attributed: %+v", rows)
			}
			raw, err := os.ReadFile(path)
			if corrupt {
				if err != nil || !bytes.Equal(raw, original) {
					t.Fatalf("corrupt identity was replaced: %q, %v", raw, err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("missing identity was created: %v", err)
			}
			assertNoCommitSpool(t, spoolRoot)
		})
	}
}

func TestEmitCommitEvent_StandaloneBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, marker, tool, sid, reason string
	}{
		{name: "hand commit", tool: "codex", sid: "local-session", reason: "hand commit"},
		{name: "marker mismatch", marker: "claude-code", tool: "codex", sid: "local-session", reason: "disagrees"},
		{name: "unattributed session", marker: "codex", sid: "local-session", reason: "no recorded tool"},
		{name: "invalid session", marker: "codex", tool: "codex", sid: "invalid\nsession"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, traceDir, spoolRoot := localCommitEnv(t, "codex")
			var logs strings.Builder
			emitCommitEvent(tc.marker, obgit.CommitFacts{SHA: strings.Repeat("a", 40)}, obgit.ResolvedSession{ID: tc.sid, Tool: tc.tool}, log.New(&logs, "", 0))
			if tc.reason != "" && !strings.Contains(logs.String(), tc.reason) {
				t.Fatalf("skip reason=%q, want %q", logs.String(), tc.reason)
			}
			if rows := localCommitRecords(t, traceDir); len(rows) != 0 {
				t.Fatalf("unattributable commit emitted: %+v", rows)
			}
			assertNoCommitSpool(t, spoolRoot)
		})
	}
}

func TestPersonalCommitRecordsEvidenceForHistoricallyHaltedRun(t *testing.T) {
	home, traceDir, spoolRoot := localCommitEnv(t, "codex")
	const sessionID = "local-session"
	run, err := (obgit.RunStore{Dir: obgit.RunDir(filepath.Join(home, "sessions"))}).Bump(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	logger := discardMainLogger()
	hookflow.WriteSessionHalt(logger, run.RunID, client.Evaluation{Verdict: client.VerdictHalt, Reason: "historical halt"})
	facts := obgit.CommitFacts{SHA: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40)}
	emitCommitEvent("codex", facts, obgit.ResolvedSession{ID: sessionID, Tool: "codex"}, logger)
	rows := localCommitRecords(t, traceDir)
	if len(rows) != 1 {
		t.Fatalf("recorded %d commits, want 1", len(rows))
	}
	assertLocalCommitRecord(t, rows[0], "codex", sessionID, facts.SHA, facts.Tree)
	assertNoCommitSpool(t, spoolRoot)
}

func TestStandaloneGitHooks_StampAndLocalCommit(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI and runs installed Git hooks")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	bin := filepath.Join(t.TempDir(), "openbox")
	if out, err := exec.Command("go", "build", testBuildLdflags, "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, out)
	}
	_, traceDir, spoolRoot := localCommitEnv(t, "codex")
	repo := t.TempDir()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv(obgit.EnvCodexThreadID, "local-git-session")
	t.Setenv(obgit.EnvSession, "")
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("git", "init", "-q")
	run("git", "config", "user.email", "test@example.com")
	run("git", "config", "user.name", "Test")
	run(bin, "hook", "git", "install")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("content\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("git", "add", "tracked.txt")
	diagnostics := run("git", "commit", "-m", "private commit subject")
	if strings.Contains(diagnostics, "commit event skipped") {
		t.Fatalf("standalone attribution skipped: %s", diagnostics)
	}
	body := run("git", "log", "-1", "--format=%B")
	if !strings.Contains(body, "OpenBox-Session: local-git-session") {
		t.Fatalf("prepare hook did not stamp commit: %s", body)
	}
	sha, tree := run("git", "rev-parse", "HEAD"), run("git", "rev-parse", "HEAD^{tree}")
	rows := localCommitRecords(t, traceDir)
	if len(rows) != 1 {
		t.Fatalf("post hook produced %d local commits, want 1; git=%s", len(rows), diagnostics)
	}
	assertLocalCommitRecord(t, rows[0], "codex", "local-git-session", sha, tree)
	raw, err := json.Marshal(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("private commit subject")) {
		t.Fatal("commit message leaked into local trace")
	}
	assertNoCommitSpool(t, spoolRoot)
}

func TestEmitCommitEvent_CloudRejectsLocalIdentity(t *testing.T) {
	_, traceDir, spoolRoot := localCommitEnv(t, "codex")
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	var logs strings.Builder
	emitCommitEvent("codex", obgit.CommitFacts{SHA: strings.Repeat("a", 40)}, obgit.ResolvedSession{ID: "local-session", Tool: "codex"}, log.New(&logs, "", 0))
	if !strings.Contains(logs.String(), "identity unavailable") || !strings.Contains(logs.String(), "is not a UUID") {
		t.Fatalf("cloud accepted or misdiagnosed local identity: %s", logs.String())
	}
	if rows := localCommitRecords(t, traceDir); len(rows) != 0 {
		t.Fatalf("cloud rejection fell back to local attribution: %+v", rows)
	}
	assertNoCommitSpool(t, spoolRoot)
}
