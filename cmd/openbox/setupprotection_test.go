package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"github.com/pelletier/go-toml/v2"
)

func TestSetupProtectionReceiptFromHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	home := t.TempDir()
	openboxHome := filepath.Join(home, ".openbox")
	t.Setenv(devconfig.EnvHome, openboxHome)
	bin := buildTimelineIntegrationCLI(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := writeConsent(analyticsConsentFile, analyticsGranted); err != nil {
		t.Fatal(err)
	}

	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			config, err := devconfig.DevConfigPathFor(tool)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
				t.Fatal(err)
			}
			// FinOps capture off: its detached worker would outlive the
			// hook and write into this test's home while it is removed.
			if err := os.WriteFile(config, []byte(`{"mode":"standalone","finops":false}`), 0600); err != nil {
				t.Fatal(err)
			}
			attempt, err := hookflow.StartProtectionAttempt(tool, "bundled", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = hookflow.CancelProtectionAttempt(attempt.ID) })
			project := t.TempDir()
			children := awaitHookChildren(t)
			const session = "protection-session-fixture"
			// Run the managed lane so a host installation cannot make the fixture stand down.
			start := func(cwd, sid, probe string) {
				t.Helper()
				payload, err := json.Marshal(map[string]string{
					"hook_event_name": "SessionStart", "session_id": sid, "cwd": cwd, "source": "startup",
				})
				if err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(ctx, bin, "hook", tool, "--home", openboxHome, managedHookArg, "SessionStart")
				cmd.Dir = cwd
				cmd.Env = []string{
					"HOME=" + home, "USERPROFILE=" + home,
					"APPDATA=" + filepath.Join(home, "AppData", "Roaming"),
					"LOCALAPPDATA=" + filepath.Join(home, "AppData", "Local"),
					"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
					"OPENBOX_REALTIME=0", "OPENBOX_PROTECTION_ATTEMPT=" + probe,
				}
				cmd.Stdin = bytes.NewReader(payload)
				children.track(cmd)
				out, err := cmd.CombinedOutput()
				if err != nil || panicked(string(out)) {
					t.Fatalf("hook binary: %v\n%s", err, out)
				}
			}
			before := len(usageCounters(t, openboxHome))
			start(attempt.Workspace, session, attempt.ID)
			if _, got, err := hookflow.ProtectionAttemptResult(attempt.ID, time.Now()); err != nil || got != session {
				t.Fatalf("hook binary yielded receipt for %q (%v)", got, err)
			}
			if len(usageCounters(t, openboxHome)) != before {
				t.Fatal("setup probe counted as a coding session")
			}
			start(project, "real-session-fixture", "")
			start(project, "real-session-fixture", "")
			counters := usageCounters(t, openboxHome)
			if len(counters) != before+1 {
				t.Fatalf("expected one new session, got %+v", counters)
			}
			counter := counters[before]
			if counter.Name != "governed_session_started" || len(counter.Props) != 1 || counter.Props["provider"] != tool {
				t.Fatalf("unexpected counter: %+v", counter)
			}
		})
	}
}

// Feed the real hook its provider JSON on stdin through the command read back
// from requirements.toml. Unix permits a literal Windows path as a single
// filename, so .NET can launch the exact registered command there too.
func TestWindowsCodexPowerShellHookReceipt(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the hook through PowerShell")
	}
	shell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if runtime.GOOS != "windows" {
		var err error
		if shell, err = exec.LookPath("pwsh"); err != nil {
			t.Skip("PowerShell is unavailable on this host")
		}
	}
	home := t.TempDir()
	openboxHome := filepath.Join(home, ".openbox")
	t.Setenv(devconfig.EnvHome, openboxHome)
	t.Setenv(devconfig.EnvConfigPath, "")
	config, err := devconfig.DevConfigPathFor("codex")
	if err != nil {
		t.Fatal(err)
	}
	writeManagedForTest(t, config, []byte(`{"mode":"standalone","finops":false}`))
	name := "OpenBox $fixture.exe"
	if runtime.GOOS != "windows" {
		name = `C:\Program Files\` + name
	}
	bin := buildHookIntegrationCLI(t, name)
	engine := bin
	if runtime.GOOS != "windows" {
		engine = name
	}
	raw, err := providers.MergeManagedHooks("codex", nil, engine, "")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct{ Hooks []struct{ Command string } }
	}
	if err := toml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	attempt, err := hookflow.StartProtectionAttempt("codex", "bundled", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hookflow.CancelProtectionAttempt(attempt.ID) })
	const session = "powershell-hook-fixture"
	payload, err := json.Marshal(map[string]string{"hook_event_name": "SessionStart", "source": "startup", "session_id": session, "cwd": attempt.Workspace})
	if err != nil {
		t.Fatal(err)
	}
	traceDir := t.TempDir()
	// SessionStart can start a short-lived worker that holds the profile's
	// transfer lease. On Windows its open handle prevents TempDir cleanup.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		release, err := lockDesktopTransfer(ctx, openboxHome, true)
		if err != nil {
			t.Errorf("wait for isolated hook workers: %v", err)
			return
		}
		release()
	})
	// A worker that has not reached its lease yet is waited for first.
	children := awaitHookChildren(t)
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "OPENBOX_HOME=" + openboxHome,
		"APPDATA=" + filepath.Join(home, "AppData", "Roaming"), "LOCALAPPDATA=" + filepath.Join(home, "AppData", "Local"),
		"XDG_CONFIG_HOME=" + home, "XDG_CACHE_HOME=" + home, "XDG_DATA_HOME=" + home, "POWERSHELL_TELEMETRY_OPTOUT=1",
		"SystemRoot=" + os.Getenv("SystemRoot"), "TEMP=" + home, "TMP=" + home, "OPENBOX_REALTIME=0",
		"PATH=" + filepath.Dir(bin), "OPENBOX_PROTECTION_ATTEMPT=" + attempt.ID, trace.EnvDir + "=" + traceDir}
	run := func(event string, input []byte) (stdout, stderr string, err error) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		command := doc.Hooks[event][0].Hooks[0].Command
		cmd := exec.CommandContext(ctx, shell, "-NoProfile", "-NonInteractive", "-Command", command)
		cmd.Dir, cmd.Env, cmd.Stdin = attempt.Workspace, env, bytes.NewReader(input)
		children.track(cmd)
		var out, diagnostic bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diagnostic
		err = cmd.Run()
		return out.String(), diagnostic.String(), errors.Join(err, ctx.Err())
	}
	t.Run("recording", func(t *testing.T) {
		out, diagnostic, err := run("SessionStart", payload)
		if err != nil {
			t.Fatalf("registered SessionStart: %v\n%s\n%s", err, out, diagnostic)
		}
		rows, _, err := trace.Read(traceDir, func(r trace.Record) bool {
			return r.Provider == "codex" && r.SessionID == session && r.Stage == trace.StageHookIn
		})
		if err != nil || len(rows) != 1 || rows[0].EventType != "SessionStart" || rows[0].TS.IsZero() {
			t.Errorf("expected one timestamped SessionStart in the raw trace, got %+v, %v; stdout %q stderr %q", rows, err, out, diagnostic)
		}
		if _, got, err := hookflow.ProtectionAttemptResult(attempt.ID, time.Now()); err != nil || got != session {
			t.Fatalf("PowerShell hook receipt = %q, %v, want %q", got, err, session)
		}
	})
	t.Run("blocking", func(t *testing.T) {
		writeManagedForTest(t, config, []byte(`{"mode":"cloud","finops":false}`))
		out, diagnostic, err := run("PreToolUse", []byte("{"))
		var exit *exec.ExitError
		var denied struct {
			HookSpecificOutput struct{ PermissionDecision string }
		}
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(diagnostic, hookflow.FaultText) ||
			json.Unmarshal([]byte(out), &denied) != nil || denied.HookSpecificOutput.PermissionDecision != "deny" {
			t.Fatalf("registered PreToolUse fault: %v\nstdout %q\nstderr %q", err, out, diagnostic)
		}
	})
}
