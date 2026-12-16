package main

import (
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// fakeEngine is a HookEngine whose RunHook runs a test body.
type fakeEngine struct{ run func(event string) }

func (e fakeEngine) RunHook(event string, _ io.Reader, _ io.Writer, _ *log.Logger) { e.run(event) }
func (fakeEngine) Capabilities() []provider.Capability                             { return nil }
func (fakeEngine) HookCeilings() provider.HookCeiling                              { return provider.HookCeiling{} }

// faultEngine additionally tells runHook which exit code its host reads as
// "the hook failed", so a crash is never read as allow.
type faultEngine struct{ fakeEngine }

func (faultEngine) FaultExitCode(event string) int {
	if event == "PreToolUse" {
		return 7
	}
	return 0
}

func withHookEngine(t *testing.T, e provider.HookEngine) {
	t.Helper()
	prev := hookEngineFn
	hookEngineFn = func(string) (provider.HookEngine, error) { return e, nil }
	t.Cleanup(func() { hookEngineFn = prev })
}

// TestHookPanicExitsWithTheEnginesFaultCode a host that fails open on a crash
// must see a crash as a failure, or the gated call runs.
func TestHookPanicExitsWithTheEnginesFaultCode(t *testing.T) {
	isolateHome(t)
	withHookEngine(t, faultEngine{fakeEngine{run: func(string) { panic("boom") }}})
	a, _, errb := testApp(nil)
	if code := a.runHook([]string{"muse", "PreToolUse"}); code != 7 {
		t.Fatalf("gated panic exit = %d, want the engine's fault code 7", code)
	}
	if code := a.runHook([]string{"muse", "PostToolUse"}); code != exitOK {
		t.Fatalf("non-gated panic exit = %d, want %d", code, exitOK)
	}
	if !strings.Contains(errb.String(), "recovered from panic") {
		t.Errorf("the panic was not reported on stderr: %q", errb.String())
	}
}

// crashingStdin panics on the first read: a real crash inside the real engine.
type crashingStdin struct{}

func (crashingStdin) Read([]byte) (int, error) { panic("boom") }

type hookFaultCase struct {
	name  string
	stdin func() io.Reader
	crash bool
}

func hookFaultCases() []hookFaultCase {
	oversized := `{"session_id":"s-fault","pad":"` + strings.Repeat("a", hookflow.MaxHookPayload) + `"}`
	return []hookFaultCase{
		{"panic", func() io.Reader { return crashingStdin{} }, true},
		{"malformed", func() io.Reader { return strings.NewReader("{bad") }, false},
		{"over 32 MiB", func() io.Reader { return strings.NewReader(oversized) }, false},
	}
}

// TestOrganizationHookFaultOnClaudeCodeAndCodexBlocks a gated Claude Code or Codex hook
// that crashes, or cannot read its payload, must not exit 0 with no answer:
// both tools run the call then. It writes the deny and exits 2, which both
// read as a block with stderr as the reason. A fault that gates nothing
// (PostToolUse) still exits 0 with no answer.
func TestOrganizationHookFaultOnClaudeCodeAndCodexBlocks(t *testing.T) {
	isolateHomeOnly(t)
	seedCredentials(t, "claude-code", "codex")
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	// A tool-call refusal also carries the developer notice; a prompt shows none.
	notice := `"systemMessage":"OpenBox blocked this call: the hook could not evaluate it\nRetry it; if this keeps happening, run ` + "`openbox doctor`" + `."`
	toolDeny := `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"` + hookflow.FaultText + `"},` + notice + `}` + "\n"
	promptBlock := `{"decision":"block","reason":"` + hookflow.FaultText + `"}` + "\n"
	deny := map[string]map[string]string{
		"claude-code": {"PreToolUse": toolDeny, "UserPromptSubmit": promptBlock, "ConfigChange": promptBlock},
		"codex": {"PreToolUse": toolDeny, "UserPromptSubmit": promptBlock,
			"PermissionRequest": `{"hookSpecificOutput":{"decision":{"behavior":"deny","message":"` + hookflow.FaultText + `"},"hookEventName":"PermissionRequest"},` + notice + `}` + "\n"},
	}
	for tool, events := range deny {
		for _, f := range hookFaultCases() {
			for event, want := range events {
				a, out, errb := testApp(nil)
				a.stdin = f.stdin()
				if code := a.runHook([]string{tool, event}); code != 2 {
					t.Errorf("%s %s %s: exit = %d, want 2", tool, event, f.name, code)
				}
				if out.String() != want {
					t.Errorf("%s %s %s: stdout = %q\nwant %q", tool, event, f.name, out.String(), want)
				}
				if !strings.Contains(errb.String(), hookflow.FaultText) {
					t.Errorf("%s %s %s: stderr does not carry the reason: %q", tool, event, f.name, errb.String())
				}
				if crashed := strings.Contains(errb.String(), "recovered from panic"); crashed != f.crash {
					t.Errorf("%s %s %s: stderr reports a panic = %v, want %v: %q", tool, event, f.name, crashed, f.crash, errb.String())
				}
			}
			a, out, _ := testApp(nil)
			a.stdin = f.stdin()
			if code := a.runHook([]string{tool, "PostToolUse"}); code != exitOK || out.Len() != 0 {
				t.Errorf("%s PostToolUse %s: exit = %d, stdout = %q; want 0 and nothing", tool, f.name, code, out.String())
			}
		}
	}
}

func TestPersonalHookFaultOnClaudeCodeAndCodexAllowsSilently(t *testing.T) {
	isolateHome(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	for _, tool := range []string{"claude-code", "codex"} {
		for _, f := range hookFaultCases() {
			t.Run(tool+"/"+f.name, func(t *testing.T) {
				dir := t.TempDir()
				t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
				a, out, errb := testApp(nil)
				a.stdin = f.stdin()
				if code := a.runHook([]string{tool, "PreToolUse"}); code != exitOK {
					t.Fatalf("exit = %d, want %d", code, exitOK)
				}
				if out.Len() != 0 {
					t.Fatalf("Personal hook fault reached the agent: %q", out.String())
				}
				gaps, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == trace.StageNoticeGap })
				if err != nil || len(gaps) != 1 {
					t.Fatalf("expected one fault gap, got %v, error %v", gaps, err)
				}
				gap := gaps[0]
				if gap.Provider != tool || gap.EventType != "PreToolUse" || len(gap.Detail) != 5 || gap.Detail["source"] != "hook" || gap.Detail["ref"] != "hook-unavailable" || gap.Detail["reason_code"] != "hook_fault" {
					t.Fatalf("unexpected fault gap %+v", gap)
				}
				if !strings.Contains(errb.String(), "OpenBox hook evaluation could not finish") {
					t.Fatalf("stderr does not report the hook failure: %q", errb.String())
				}
				if crashed := strings.Contains(errb.String(), "boom"); crashed != f.crash {
					t.Fatalf("stderr reports a panic = %v, want %v: %q", crashed, f.crash, errb.String())
				}
			})
		}
	}
}

// TestHookHomeFlagRelocatesTheStoreBeforeBind a host that clears the hook's
// environment can still reach a non-default OpenBox home through argv.
func TestHookHomeFlagRelocatesTheStoreBeforeBind(t *testing.T) {
	isolateHome(t)
	home := filepath.Join(t.TempDir(), "obhome")
	var seen string
	withHookEngine(t, fakeEngine{run: func(string) { seen, _ = devconfig.Home() }})
	a, _, _ := testApp(nil)
	if code := a.runHook([]string{"muse", "--home", home, "SessionStart"}); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	if seen != home {
		t.Fatalf("Home() inside the hook = %q, want %q", seen, home)
	}
}

// TestHookHomeFlagRefusesARelativePath a relative home would resolve against
// whatever cwd the host ran the hook in; on a gated event that is a fault.
func TestHookHomeFlagRefusesARelativePath(t *testing.T) {
	isolateHome(t)
	ran := false
	withHookEngine(t, faultEngine{fakeEngine{run: func(string) { ran = true }}})
	a, _, _ := testApp(nil)
	if code := a.runHook([]string{"muse", "--home", "rel/home", "PreToolUse"}); code != 7 {
		t.Fatalf("exit = %d, want the fault code", code)
	}
	if ran {
		t.Fatal("the engine ran with an unusable home")
	}
}
