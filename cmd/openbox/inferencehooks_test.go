package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/codex"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The fixture provider fires a hook during a real model call and again during
// model discovery. Claude's hook can run a separate copy of the launcher.
func TestOpenBoxProviderHooksLeaveNoSession(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("POSIX provider fixture")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{lms.Claude, lms.Codex} {
		t.Run(provider, func(t *testing.T) {
			root := t.TempDir()
			exe := "codex"
			hook := filepath.Join(root, "hook")
			if provider == lms.Claude {
				exe = "claude"
				if out, err := exec.Command("cp", self, hook).CombinedOutput(); err != nil {
					t.Fatalf("copy hook binary: %s: %v", out, err)
				}
			} else {
				t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
				t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
				engine := devconfig.AdminEnginePath()
				policy := devconfig.ManagedHooksFileHere(provider).Path
				for _, path := range []string{engine, policy} {
					if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Link(self, engine); err != nil {
					t.Fatal(err)
				}
				data, err := codex.MergeManagedRequirements(nil, engine)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(policy, data, 0600); err != nil {
					t.Fatal(err)
				}
				// The managed hook uses the engine in the requirements file.
				if err := os.Symlink(engine, hook); err != nil {
					t.Fatal(err)
				}
			}
			const script = `#!/bin/sh
set -eu
dir=$(dirname "$0")
cat >/dev/null
GORACE=atexit_sleep_ms=0 OPENBOX_HOOK_TEST_PROVIDER=%s "$dir/hook" -test.run '^TestProviderHookProcess$' > "$dir/result" 2>&1
if [ "$1" = debug ]; then
  echo '{"models":[{"slug":"fixture-model"}]}'
elif [ "$1" = -p ] && [ "$2" = --bare ] && [ "$3" = --tools ]; then
  echo '{"response":{"response":{"models":[{"resolvedModel":"fixture-model"}]}}}'
elif [ "$1" = -p ]; then
  echo '{"type":"result","subtype":"success","result":"Check sample.go?"}'
else
  echo '{"type":"turn.started"}'
  echo '{"type":"item.completed","item":{"type":"agent_message","text":"Check sample.go?"}}'
  echo '{"type":"turn.completed"}'
fi
`
			if err := os.WriteFile(filepath.Join(root, exe), fmt.Appendf(nil, script, provider), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", root)
			t.Setenv("OPENBOX_HOME", root)
			t.Setenv("CODEX_HOME", root)
			t.Setenv("CLAUDE_CONFIG_DIR", root)
			t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
			cfg := lms.InferenceConfig{}
			client := lms.Client{Selection: cfg.Checker(provider)}
			session := lms.Session{Provider: provider, AgentID: "agent", CheckoutKey: lms.CheckoutKey(root), SessionID: "original"}
			result, err := client.Do(t.Context(), session, lms.OpDrift, lms.DriftPayload{Goal: "Review sample.go"})
			var reply lms.DriftResult
			if err != nil || result.Decode(&reply) != nil || reply.Question != "Check sample.go?" {
				log, _ := os.ReadFile(filepath.Join(root, "result"))
				t.Fatalf("original model call: %s, %v; hook: %s", result, err, log)
			}
			// The model call above covers a separate copy of the hook binary.
			// Discovery has a short production budget; use the same-inode
			// path here so repeated race-binary hashing does not consume it.
			if provider == lms.Claude {
				if err := os.Remove(hook); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(self, hook); err != nil {
					t.Fatal(err)
				}
			}
			models := lms.Catalog(t.Context(), provider, cfg)
			if !slices.ContainsFunc(models, func(m lms.ModelOption) bool { return m.Model == "fixture-model" }) {
				log, _ := os.ReadFile(filepath.Join(root, "result"))
				t.Fatalf("original model discovery failed: %v; hook: %s", models, log)
			}
		})
	}
}

func TestProviderHookProcess(t *testing.T) {
	provider := os.Getenv("OPENBOX_HOOK_TEST_PROVIDER")
	if provider == "" {
		t.Skip("runs inside the fixture provider")
	}
	store := filepath.Join(t.TempDir(), "store")
	traceDir := filepath.Join(t.TempDir(), "trace")
	t.Setenv("OPENBOX_HOME", store)
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: traceDir}))
	a, stdout, stderr := testApp(nil)
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop", "SessionEnd"} {
		input := strings.NewReader(`{"session_id":"only-the-helper","cwd":"/project","hook_event_name":` + strconv.Quote(event) + `}`)
		a.stdin = input
		if code := a.run([]string{"hook", provider, event}); code != 0 || stdout.Len() != 0 || stderr.Len() != 0 || input.Len() != 0 {
			t.Fatalf("%s %s: exit %d, unread bytes %d, stdout %q, stderr %q", provider, event, code, input.Len(), stdout, stderr)
		}
	}
	for _, path := range []string{store, traceDir} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("internal hooks should leave %s absent, got %v", path, err)
		}
	}
	// A real session in the same working directory still dispatches. A stale
	// or manually set marker must not let it opt out of its hooks.
	t.Setenv("OPENBOX_INFERENCE_CHILD", "1:"+os.TempDir())
	a.stdin = strings.NewReader("")
	a.run([]string{"hook", lms.Codex, "Stop"})
	if _, err := os.Stat(traceDir); err != nil {
		t.Fatalf("ordinary hook did not record its trace: %v", err)
	}
}
