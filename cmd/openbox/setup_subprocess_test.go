//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

// Exercise the shipped command and independent recovery process. Every
// configuration path is isolated under this test's temporary home.
func TestSetupWatchdogRestoresAfterDesktopIsKilled(t *testing.T) {
	testSetupRecoveryProcess(t, false)
}

func TestSetupWatchdogRestoresAfterInstallerIsKilled(t *testing.T) {
	testSetupRecoveryProcess(t, true)
}

func TestSetupOwnerMismatchRefusesRecoveryOverLiveWorker(t *testing.T) {
	home := isolateHomeUnbound(t)
	worker := exec.Command("sleep", "60")
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Process.Kill(); _ = worker.Wait() })
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := setuptransaction.Path(home, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error {
		// The owner PID belongs to a different process than the recorded one.
		s.OwnerIdentity = "previous-process"
		s.WorkerPID = worker.Process.Pid
		s.WorkerIdentity = setupProcessIdentity(worker.Process.Pid)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a, _, errb := testApp(nil)
	a.stdin = strings.NewReader(`{"args":["analytics","enable"]}`)
	if code := a.run([]string{"setup", "run", "--transaction", id, "--json"}); code == exitOK || !strings.Contains(errb.String(), "setup operation must stop before recovery") {
		t.Fatalf("live worker was not protected: code=%d error=%s", code, errb)
	}
	state, err := setuptransaction.Read(dir)
	if err != nil || state.Status != "active" || !setupSameProcess(state.WorkerPID, state.WorkerIdentity) {
		t.Fatalf("setup was recovered over a live worker: state=%+v error=%v", state, err)
	}
}

func testSetupRecoveryProcess(t *testing.T, killWorker bool) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	home := t.TempDir()
	bin := filepath.Join(t.TempDir(), "openbox")
	build := exec.Command("go", "build", testBuildLdflags, "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	owner := exec.Command("sleep", "60")
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Process.Kill(); _ = owner.Wait() }()
	env := append(os.Environ(), "HOME="+home, "OPENBOX_HOME="+filepath.Join(home, ".openbox"), "OPENBOX_CONFIG=", "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "CODEX_HOME="+filepath.Join(home, ".codex"), "CLAUDE_CONFIG_DIR="+filepath.Join(home, ".claude"))
	run := func(args []string, input string) []byte {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return out
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	stable := filepath.Join(home, ".local", "bin", "openbox")
	for _, path := range []string{settings, stable} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	priorSettings := []byte(`{"env":{"HTTPS_PROXY":"corporate"},"hooks":{"PreToolUse":[{"command":"user-hook"}]}}`)
	if err := os.WriteFile(settings, priorSettings, 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stable, []byte("previous-runtime"), 0755); err != nil {
		t.Fatal(err)
	}
	newSettings := `{"env":{"HTTPS_PROXY":"loopback"},"hooks":{"PreToolUse":[{"command":"openbox"}]}}`
	input, _ := json.Marshal(map[string]any{"owner_pid": owner.Process.Pid, "files": []setuptransaction.File{{Path: stable, Source: bin}, {Path: settings, Content: &newSettings}}})
	out := run([]string{"setup", "begin", "--json"}, string(input))
	var result map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out), &result); err != nil {
		t.Fatal(string(out), err)
	}
	id, _ := result["transaction"].(string)
	if id == "" {
		t.Fatal(result)
	}
	dir, _ := setuptransaction.Path(filepath.Join(home, ".openbox"), id)
	// Stop only the recovery subprocess this test created if an assertion fails.
	t.Cleanup(func() {
		if raw, e := os.ReadFile(filepath.Join(dir, "watching")); e == nil {
			var pid int
			_ = json.Unmarshal(raw, &pid)
			if pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
		}
	})
	run([]string{"setup", "run", "--transaction", id, "--json"}, `{"args":["analytics","enable"]}`)
	// These native replacements were recorded by begin before either write.
	if err := os.WriteFile(settings, []byte(newSettings), 0600); err != nil {
		t.Fatal(err)
	}
	newRuntime, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stable, newRuntime, 0755); err != nil {
		t.Fatal(err)
	}
	consent := filepath.Join(home, ".openbox", analyticsConsentFile)
	if _, err := os.Stat(consent); err != nil {
		state, stateErr := setuptransaction.Read(dir)
		recoveryError, _ := os.ReadFile(filepath.Join(dir, "recovery-error"))
		t.Fatalf("consent missing before intentional process death: %v; state=%+v state_error=%v recovery_error=%s", err, state, stateErr, recoveryError)
	}
	if killWorker {
		worker := exec.Command("sleep", "60")
		worker.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := worker.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = worker.Process.Kill(); _ = worker.Wait() }()
		if err := setuptransaction.Update(dir, func(s *setuptransaction.State) error {
			s.WorkerPID = worker.Process.Pid
			s.WorkerIdentity = setupProcessIdentity(worker.Process.Pid)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		_ = worker.Process.Kill()
		_ = worker.Wait()
	} else {
		_ = owner.Process.Kill()
		_ = owner.Wait()
	}
	until := time.Now().Add(10 * time.Second)
	for time.Now().Before(until) {
		s, e := setuptransaction.Read(dir)
		if e == nil && s.Status == "rolled_back" {
			if _, err := os.Stat(consent); !os.IsNotExist(err) {
				t.Fatal("consent survived recovery")
			}
			restored, e := os.ReadFile(settings)
			if e != nil || !bytes.Equal(restored, priorSettings) {
				t.Fatal("agent routing/hooks not restored", e)
			}
			oldRuntime, e := os.ReadFile(stable)
			if e != nil || string(oldRuntime) != "previous-runtime" {
				t.Fatal("native runtime not restored", e)
			}
			info, e := os.Stat(settings)
			if e != nil || info.Mode().Perm() != 0640 {
				t.Fatal("settings mode not restored", e)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	s, _ := setuptransaction.Read(dir)
	t.Fatalf("watchdog did not recover: %+v", s)
}
