//go:build darwin || linux || windows

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

const scratchSession = "0195c7e4-1111-7000-8000-000000000001"

type scratchReplay struct {
	bin, repo, tmp string
	env            []string
	store          *storage.Store
}

func newScratchReplay(t *testing.T, bin string) scratchReplay {
	root := t.TempDir()
	endpoint, requests := timelineIntegrationNoEgressServer(t)
	t.Cleanup(func() {
		if requests.Load() != 0 {
			t.Error("unexpected network request")
		}
	})
	env, _ := timelineIntegrationEnv(t, root, false, endpoint)
	st := storage.Open(filepath.Join(root, "home"))
	st.ScratchBase = filepath.Join(root, "scratch")
	tmp := t.TempDir()
	env = append(env, storage.EnvScratchDir+"="+st.ScratchBase, "TMPDIR="+tmp, "CLAUDE_ENV_FILE="+filepath.Join(root, "exports"))
	if runtime.GOOS == "windows" {
		env = append(env, "TMP="+tmp, "TEMP="+tmp, "USERPROFILE="+filepath.Join(root, "user-home"),
			"APPDATA="+filepath.Join(root, "roaming"), "LOCALAPPDATA="+filepath.Join(root, "local"))
	}
	return scratchReplay{bin, t.TempDir(), tmp, env, st}
}

func (f scratchReplay) run(t *testing.T, provider, event, source string) (time.Duration, *os.ProcessState) {
	t.Helper()
	payload := map[string]any{"hook_event_name": event, "session_id": scratchSession, "cwd": f.repo}
	switch event {
	case "SessionStart":
		payload["source"] = source
	case "SessionEnd":
		payload["reason"] = "other"
	case "PreToolUse", "PostToolUse":
		tool := "Bash"
		if provider == "muse" {
			tool = "bash"
		}
		payload["tool_name"], payload["tool_use_id"], payload["turn_id"] = tool, "call_0001", "turn-1"
		payload["tool_input"] = map[string]string{"command": "touch '" + filepath.Join(f.tmp, "note") + "'"}
		// The shell parser accepts POSIX paths only. Exercise each provider's
		// file creation tool for native Windows paths.
		if runtime.GOOS == "windows" {
			path := filepath.Join(f.tmp, "note")
			switch provider {
			case "claude-code":
				payload["tool_name"] = "Write"
				payload["tool_input"] = map[string]string{"file_path": path, "content": "note"}
			case "muse":
				payload["tool_name"] = "write_file"
				payload["tool_input"] = map[string]string{"path": path, "content": "note"}
			case "codex":
				payload["tool_name"] = "apply_patch"
				payload["tool_input"] = map[string]string{"command": "*** Begin Patch\n*** Add File: " + path + "\n+note\n*** End Patch\n"}
			}
		}
		if event == "PostToolUse" {
			payload["tool_response"] = map[string]string{"output": ""}
		}
	}
	input, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), f.bin, "hook", provider, managedHookArg, event)
	cmd.Dir, cmd.Env, cmd.Stdin = f.repo, f.env, bytes.NewReader(input)
	trackHookChildren(t, cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	start := time.Now()
	_, err = cmd.Output()
	elapsed := time.Since(start)
	if err != nil || panicked(stderr.String()) {
		t.Fatalf("%s %s: %v %s", provider, event, err, stderr.String())
	}
	return elapsed, cmd.ProcessState
}

func TestStorageNativeLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes CLI")
	}
	// A .test suffix would disable the detached collector.
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	bin := buildHookIntegrationCLI(t, "openbox"+suffix)
	resumeBin := buildHookIntegrationCLI(t, "openbox.test"+suffix)
	for _, provider := range []string{"claude-code", "codex", "muse"} {
		t.Run(provider, func(t *testing.T) {
			f := newScratchReplay(t, bin)
			// Keep the detached collector enabled without unrelated usage workers
			// recreating the test home after fixture cleanup.
			usage, err := finops.Open(filepath.Dir(f.store.Root))
			if err != nil {
				t.Fatal(err)
			}
			defer usage.Close()
			release, held, err := usage.TryWorkerLease("dispatcher")
			if err != nil || !held {
				t.Fatalf("isolate usage dispatcher: %v", err)
			}
			defer release()
			read := func() *storage.Session {
				t.Helper()
				s, err := f.store.Session(provider, scratchSession)
				if err != nil || s == nil {
					t.Fatalf("missing session: %v", err)
				}
				return s
			}
			f.run(t, provider, "SessionStart", "startup")
			s := read()
			if s.Generation == 0 || s.EndedAt != nil || filepath.Base(s.ScratchDir) != storage.Key(provider, scratchSession) {
				t.Fatal("wrong initial session")
			}
			marker := filepath.Join(s.ScratchDir, "marker")
			if err := os.WriteFile(marker, []byte("scratch"), 0600); err != nil {
				t.Fatal(err)
			}
			f.run(t, provider, "PreToolUse", "")
			if len(read().Pending) != 1 {
				t.Fatal("missing pending tool")
			}
			note := filepath.Join(f.tmp, "note")
			if err := os.WriteFile(note, []byte("note"), 0600); err != nil {
				t.Fatal(err)
			}
			f.run(t, provider, "PostToolUse", "")
			if after := read(); len(after.Pending) != 0 || len(after.Entries) != 1 {
				t.Fatal("tool did not settle")
			}
			f.run(t, provider, "Stop", "")
			if stop := read(); stop.EndedAt != nil || !stop.Asked {
				t.Fatalf("stop ended=%t asked=%t", stop.EndedAt != nil, stop.Asked)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatal(err)
			}
			f.run(t, provider, "SessionEnd", "")
			deadline := time.Now().Add(10 * time.Second)
			for {
				end := read()
				if end.Collected != nil {
					t.Fatal("collector moved resumable output")
				}
				if end.EndedAt != nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("collector timeout ended=%t", end.EndedAt != nil)
				}
				time.Sleep(20 * time.Millisecond)
			}
			for _, path := range []string{marker, note} {
				if _, err := os.Lstat(path); err != nil {
					t.Fatalf("expected resumable output: %v", err)
				}
			}
			items, err := f.store.Items()
			if err != nil || len(items) != 0 {
				t.Fatalf("trash count=%d err=%v", len(items), err)
			}
			// A detached usage worker can recreate the transfer lock during
			// teardown before it checks the dispatcher lease. Suppress worker
			// launches only on this final resume, after the real SessionEnd.
			f.bin = resumeBin
			f.run(t, provider, "SessionStart", "resume")
			if resumed := read(); resumed.EndedAt != nil || resumed.Collected != nil || resumed.Generation <= s.Generation || resumed.ScratchDir != s.ScratchDir {
				t.Fatal("resume did not reopen session")
			}
			if data, err := os.ReadFile(marker); err != nil || string(data) != "scratch" {
				t.Fatalf("missing or changed marker on resume: %v", err)
			}
		})
	}
}
