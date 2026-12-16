package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"golang.org/x/sys/windows"
)

func TestWindowsCodexWindowlessHook(t *testing.T) {
	root := t.TempDir()
	engine := filepath.Join(root, "OpenBox & %FIXTURE% $hook!.exe")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", engine, "./testdata/codexconsole").CombinedOutput(); err != nil {
		t.Fatalf("build console probe: %v\n%s", err, out)
	}
	missing := filepath.Join(root, "Missing & %FIXTURE% $hook!.exe")
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("hook\x00\xff JSON – 工具\r\n"), 8192)
	// The installed command must work in Windows PowerShell's FullLanguage and
	// in its ConstrainedLanguage lockdown. The test seam switches the session
	// to ConstrainedLanguage inside the script both shells run.
	modes := []struct {
		name   string
		render func(engine, event string) (string, bool)
	}{
		{"FullLanguage", devconfig.WindowsCodexHookCommand},
		{"ConstrainedLanguage", devconfig.ConstrainedWindowsCodexHookCommandForTest},
	}
	for _, mode := range modes {
		constrained := mode.name == "ConstrainedLanguage"
		for _, present := range []bool{true, false} {
			target, engineCase := engine, "Engine"
			if !present {
				target, engineCase = missing, "MissingEngine"
			}
			command, ok := mode.render(target, "PreToolUse")
			if !ok {
				t.Fatal("no Windows hook command")
			}
			// Exercise Codex's regular PowerShell arguments and its raw cmd /C
			// quoting. Give each shell its own hidden console so the probe can
			// also detect accidentally inheriting that console on a headless CI
			// runner. In ConstrainedLanguage the engine shares that hidden
			// console by design, so only the visible-window check applies.
			for _, shell := range []string{"PowerShell", "cmd"} {
				t.Run(mode.name+"/"+engineCase+"/"+shell, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
					defer cancel()
					attr := &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
					var cmd *exec.Cmd
					if shell == "cmd" {
						cmd = exec.CommandContext(ctx, filepath.Join(system, "cmd.exe"))
						attr.CmdLine = `cmd.exe /D /C "` + command + `"`
					} else {
						cmd = exec.CommandContext(ctx, filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"),
							"-NoProfile", "-Command", command)
					}
					var stdout, stderr bytes.Buffer
					progress := filepath.Join(t.TempDir(), "probe-progress")
					cmd.Dir, cmd.SysProcAttr = root, attr
					cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "USERPROFILE=" + root,
						"TEMP=" + root, "TMP=" + root, "FIXTURE=unexpected", "POWERSHELL_TELEMETRY_OPTOUT=1",
						"OPENBOX_CONSOLE_PROBE_PROGRESS=" + progress}
					if constrained {
						cmd.Env = append(cmd.Env, "OPENBOX_CONSOLE_PROBE_SHARED_OK=1")
					}
					cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(payload), &stdout, &stderr
					err := cmd.Run()
					code := 0
					var exit *exec.ExitError
					if errors.As(err, &exit) {
						code = exit.ExitCode()
					} else if err != nil {
						t.Fatalf("run %s: %v (context %v)", shell, err, ctx.Err())
					}
					// The engine blocks with exit 2. Without an engine,
					// FullLanguage fails closed and ConstrainedLanguage lets the
					// call through silently.
					// The engine's own stderr must arrive byte for byte; only
					// PowerShell's line ending for its message may vary.
					wantCode, wantStdout, wantStderr := 2, payload, "fixture block – giữ nguyên\n"
					gotStderr := stderr.String()
					if !present {
						wantStdout, wantStderr = nil, "OpenBox could not run the Codex hook.\n"
						gotStderr = strings.ReplaceAll(gotStderr, "\r\n", "\n")
						if constrained {
							wantCode, wantStderr = 0, ""
						}
					}
					if code != wantCode || !bytes.Equal(stdout.Bytes(), wantStdout) || gotStderr != wantStderr {
						stage, readErr := os.ReadFile(progress)
						t.Fatalf("exit %d (want %d, context %v), stdout %d bytes (want %d), stderr %q (want %q); probe progress %q (%v)",
							code, wantCode, ctx.Err(), stdout.Len(), len(wantStdout), stderr.String(), wantStderr, stage, readErr)
					}
				})
			}
		}
	}
}
