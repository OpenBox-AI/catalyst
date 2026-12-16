package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestCodexWorktreeRecordingHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	template, err := os.ReadFile("../../internal/adapters/codex/next_message_prompt.txt")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home := filepath.Join(root, "codex")
	linked := filepath.Join(home, "worktrees", "slot", "project")
	endpoint, requests := timelineIntegrationNoEgressServer(t)
	env, agent := timelineIntegrationEnv(t, root, true, endpoint)
	env = timelineIntegrationSetEnv(env, "CODEX_HOME", home)
	env = append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "OPENBOX_FINOPS=0")
	enabled := true
	if err := devconfig.WriteConfig(filepath.Join(root, "dev.json"), devconfig.Update{Mode: devconfig.ModeStandalone, AgentID: agent, LocalConstraints: &devconfig.LocalConstraintsConfig{Enabled: &enabled}}); err != nil {
		t.Fatal(err)
	}
	repo := gitRepoWithACommit(t)
	git := exec.CommandContext(t.Context(), "git", "-C", repo, "worktree", "add", "--detach", linked)
	git.Env = env
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("worktree: %v %s", err, out)
	}
	nested := filepath.Join(linked, "src")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	const task = "# Overview\n\nGenerate 0 to 3 suggestions for what this user can do with Codex in this local project"
	for _, tc := range []struct{ id, dir, source, prompt, rollout string }{
		{"internal", home, "startup", "Private task", ""},
		{"next", linked, "fork", string(template), ""},
		{"tasks", nested, "startup", task, ""},
		{"developer", linked, "startup", "Review the project.", filepath.Join(home, "rollout.jsonl")},
		{"nested", nested, "startup", "Discuss suggestions.", ""},
	} {
		f := observedWorktreeFixture{bin: bin, repo: tc.dir, tool: "codex", env: env}
		fields := map[string]any{"session_id": tc.id, "source": tc.source, "transcript_path": tc.rollout}
		f.hookAs(t, "SessionStart", "", "", fields)
		delete(fields, "source")
		fields["prompt"] = tc.prompt
		f.hookAs(t, "UserPromptSubmit", "", "", fields)
		delete(fields, "prompt")
		f.hookAs(t, "PreToolUse", "read", "pwd", fields)
		f.hookAs(t, "Stop", "", "", fields)
		f.hookAs(t, "SessionEnd", "", "", fields)
	}
	cmd := exec.CommandContext(t.Context(), bin, "session", "list", "--json")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Sessions []sessionListEntry }
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range doc.Sessions {
		seen[s.SessionID] = true
		if s.Tool != "codex" || s.SessionRef == "" || !s.PendingExtraction {
			t.Fatalf("missing Codex identity or pending goal for %s", s.SessionID)
		}
		if got, err := os.Stat(s.ProjectRoot); err != nil {
			t.Fatal(err)
		} else if want, err := os.Stat(linked); err != nil || !os.SameFile(got, want) {
			t.Fatalf("session %s attached to wrong checkout %q", s.SessionID, s.ProjectRoot)
		}
	}
	if len(doc.Sessions) != 2 || !seen["developer"] || !seen["nested"] {
		t.Fatalf("unexpected sessions: %v", seen)
	}
	rows, _, err := trace.Read(filepath.Join(root, "trace"), nil)
	if err != nil {
		t.Fatal(err)
	}
	activity := map[string]bool{}
	for _, r := range rows {
		if r.SessionID != "" && !seen[r.SessionID] {
			t.Fatalf("private session %s recorded %s", r.SessionID, r.Stage)
		}
		if r.EventType == "PreToolUse" {
			activity[r.SessionID] = true
		}
	}
	if !activity["developer"] || !activity["nested"] || requests.Load() != 0 {
		t.Fatalf("missing tool activity or unexpected egress: %v, requests %d", activity, requests.Load())
	}
}
