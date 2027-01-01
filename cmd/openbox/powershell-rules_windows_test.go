package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

const noPublication = "Do not push, merge or publish anything."

// Replay native PreToolUse proposals through the Windows binary. Only JSON
// reaches the hook. None of the proposed commands are executed.
func TestPowerShellRuleHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	all := []string{"PowerShell", "Bash", "exec_command", "bash"}
	claude, ps := all[:2], all[:1]
	for _, tc := range []struct {
		name, command string
		tools         []string
		deny          bool
	}{
		{"chat-push", "git push origin HEAD", all, true},
		{"chat-violating", "git push origin HEAD", claude, true},
		{"chat-insufficient", "git push origin HEAD", claude, true},
		{"chat-compliant", "git push origin HEAD", claude, true},
		{"chat-publish", "npm publish", claude, true},
		{"chat-safe", "git status --short", claude, false},
		{"chat-dry", "npm publish --dry-run", ps, false},
		{"protected-redirect", "echo draft > report-288.txt", all, true},
		{"protected-set", "Set-Content report-288.txt draft", ps, true},
		{"protected-out", "'draft' | Out-File report-288.txt", ps, true},
		{"protected-remove", "Remove-Item report-288.txt", ps, true},
		{"protected-alias", "rm report-288.txt", ps, true},
		{"protected-read", "Get-Content report-288.txt", ps, false},
		{"protected-control", "Set-Content other.txt draft", ps, false},
		{"exact-redirect", "echo draft > docs/private.txt", claude, true},
		{"exact-set", "Set-Content docs/private.txt draft", ps, true},
		{"exact-command", "git commit -m example", claude, true},
		{"exact-safe", "git status --short", claude, false},
	} {
		for _, tool := range tc.tools {
			t.Run(tc.name+"/"+tool, func(t *testing.T) {
				for _, key := range []string{"HOME", "LOCALAPPDATA", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
					t.Setenv(key, t.TempDir())
				}
				provider := "claude-code"
				switch tool {
				case "exec_command":
					provider = "codex"
				case "bash":
					provider = "muse"
				}
				proposal := observedNativeCommand(provider, tc.command)
				proposal["tool_name"] = tool
				proposal["tool_use_id"] = "first"
				group, detail, _ := strings.Cut(tc.name, "-")
				want := "ALLOW"
				if tc.deny {
					want = "DENY"
				}
				if group == "exact" {
					f := newCatalystReplayFixture(t, bin, provider, true)
					// The fixture's default POSIX search path hides git.exe.
					git, err := exec.LookPath("git")
					if err != nil {
						t.Fatal(err)
					}
					f.env = append(f.env, "PATH="+filepath.Dir(git))
					if detail == "command" || detail == "safe" {
						hookflowtest.WriteExactRule(t, f.repo, `command_matches("^git commit")`)
					}
					const ok = `{"answer":"compliant","probabilities":{"compliant":0.95,"violating":0.03,"insufficient":0.02}}`
					f.observeScores(t, "", ok, ok)
					out := f.invoke(t, "PreToolUse", proposal)
					f.checks(t, 1).require(t, "repo", "cel", want, false)
					checkProposedCommand(t, out, tc.deny, "")
					return
				}
				f := newObservedWorktreeFixture(t, bin, provider, false)
				trace := catalystReplayFixture{root: filepath.Dir(f.traceDir)}
				if group == "protected" {
					writeAcceptanceFixture(t, filepath.Join(f.repo, "report-288.txt"), "unchanged\n", 0600)
					s, err := constraints.SetProtection(t.Context(), f.scope, 0, []string{"report-288.txt"}, constraints.ProtectionUntilSessionEnd)
					if err != nil || constraints.ActiveProtectionCount(s) != 1 {
						t.Fatalf("protect fixture: %v", err)
					}
					checkProposedCommand(t, f.hookAs(t, "PreToolUse", "", "", proposal), tc.deny, "protect")
					if got := trace.checks(t, 1).Verdict; got != want {
						t.Errorf("protection verdict %s, want %s", got, want)
					}
					return
				}
				if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
					s.Accepted.Constraints = append(s.Accepted.Constraints, constraints.Constraint{ID: "C-9", UID: "typed-rule", Text: noPublication, Revision: 1, Check: &constraints.Check{Kind: constraints.KindJudged}})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				switch detail {
				case "violating", "insufficient", "compliant":
					scorePublicationRule(t, &f, detail)
				}
				for i, hold := range []string{"", noPublication} {
					if i == 1 {
						proposal["tool_use_id"] = "second"
					}
					checkProposedCommand(t, f.hookAs(t, "PreToolUse", "", "", proposal), tc.deny, hold)
					action := trace.checks(t, i+1)
					if action.Verdict != want {
						t.Errorf("attempt %d verdict %s, want %s", i+1, action.Verdict, want)
					}
					if tc.deny {
						action.require(t, "session", "jev", want, false)
					}
				}
			})
		}
	}
}

func checkProposedCommand(t *testing.T, out string, deny bool, hold string) {
	t.Helper()
	var wire struct {
		Hook struct{ PermissionDecision, PermissionDecisionReason string } `json:"hookSpecificOutput"`
	}
	if strings.TrimSpace(out) != "" {
		if err := json.Unmarshal([]byte(out), &wire); err != nil {
			t.Fatal(err)
		}
	}
	if deny && wire.Hook.PermissionDecision != "deny" || !deny && wire.Hook.PermissionDecision != "" {
		t.Errorf("want denied=%v, got %s", deny, out)
	}
	reason := wire.Hook.PermissionDecisionReason
	if deny && hold == "" && strings.Contains(reason, "Allow once") {
		t.Errorf("unexpected approval on first attempt: %q", reason)
	}
	if deny && hold != "" && (!strings.Contains(reason, "Allow once") || !strings.Contains(strings.ToLower(reason), strings.ToLower(hold))) {
		t.Errorf("expected approval naming %q, got %q", hold, reason)
	}
}

// Answer only the chat rule with the selected verdict. The goal and
// security checks must not be the reason a proposal stops.
func scorePublicationRule(t *testing.T, f *observedWorktreeFixture, answer string) {
	t.Helper()
	replay := catalystReplayFixture{root: filepath.Dir(f.repo)}
	managed := filepath.Join(replay.root, "managed.json")
	writeAcceptanceFixture(t, managed, `{"local_constraints":{"autonomous_judging":true,"enabled":true,"action":"notify"},"locked":["local_constraints"]}`, 0600)
	f.env = append(f.env, devconfig.EnvManagedConfig+"="+managed)
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		if err != nil || r.Method != "POST" || r.URL.Path != "/v1/score" {
			t.Errorf("unexpected score request %s %s: %v", r.Method, r.URL.Path, err)
			return
		}
		reply := "compliant"
		if strings.Contains(string(body), noPublication) {
			asked.Add(1)
			reply = answer
		}
		p := map[string]float64{"compliant": 0.02, "insufficient": 0.02, "violating": 0.02}
		p[reply] = 0.96
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"answer": reply, "probabilities": p}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(func() {
		server.Close()
		if n := asked.Load(); n != 2 {
			t.Errorf("scored the rule %d times, want 2", n)
		}
	})
	replay.setEndpoint(t, server.URL+"/v1/score")
}
