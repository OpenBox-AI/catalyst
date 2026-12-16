package muse

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func standaloneMuseTimelineEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(home, "absent.json"))
	t.Setenv("OPENBOX_SESSION_DIR", filepath.Join(home, "sessions"))
	t.Setenv(devconfig.EnvSpoolDir, "")
	os.Unsetenv(devconfig.EnvSpoolDir)
	t.Setenv(devconfig.EnvSpoolRoot, filepath.Join(home, "spool-root"))
	for _, name := range []string{devconfig.EnvAPIKeyDirect, devconfig.EnvWorkloadPrivateKey, devconfig.EnvAgentID, devconfig.EnvBaseURL, devconfig.EnvDID} {
		t.Setenv(name, "")
	}
	bindForTest(t)
	id, err := identity.Ensure(home)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := devconfig.DevConfigWritePathFor(provider)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvConfigPath, cfg)
	off := false
	if err := devconfig.WriteConfig(cfg, devconfig.Update{Mode: devconfig.ModeStandalone, AgentID: id.AgentID, Telemetry: &off}); err != nil {
		t.Fatal(err)
	}
	return DefaultSpoolDir()
}

func TestTimelineStandaloneMuseTurnIsLocal(t *testing.T) {
	spool := standaloneMuseTimelineEnv(t)
	t.Setenv(devconfig.EnvContentCapture, "0")
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	const session = "local-muse-turn"
	start, _ := json.Marshal(map[string]any{"session_id": session, "cwd": t.TempDir(), "hook_event_name": "SessionStart"})
	RunHook("SessionStart", strings.NewReader(string(start)), io.Discard, log.New(io.Discard, "", 0))
	stop, _ := json.Marshal(map[string]any{"session_id": session, "cwd": t.TempDir(), "hook_event_name": "Stop", "turn_id": "turn-1", "last_assistant_message": "PRIVATE_CANARY"})
	RunHook("Stop", strings.NewReader(string(stop)), io.Discard, log.New(io.Discard, "", 0))

	all, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var rows []trace.Record
	for _, row := range all {
		if row.Stage == "activity.local" && row.Activity != nil && row.Activity.Kind == "model" {
			rows = append(rows, row)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("local Muse model rows = %d, want one pair", len(rows))
	}
	invocation, sessionRef := rows[0].HookInvocationID, rows[0].SessionRef
	kinds := map[string]int{}
	for _, row := range rows {
		if row.SessionID != session || sessionRef == "" || row.SessionRef != sessionRef || invocation == "" || row.HookInvocationID != invocation {
			t.Fatalf("Muse turn pair lost exact attribution: %+v", row)
		}
		if row.EventID != "" || row.ActivityID != "" || row.Correlation == nil || row.Correlation.WireActivityID != "" {
			t.Fatalf("local Muse turn acquired cloud aliases: %+v", row)
		}
		if row.Activity.Usage != nil && row.Activity.Usage.Scope != "turn" {
			t.Fatalf("Muse turn usage scope = %q", row.Activity.Usage.Scope)
		}
		kinds[row.EventType]++
	}
	if kinds["TurnStarted"] != 1 || kinds["TurnCompleted"] != 1 {
		t.Fatalf("Muse turn pair event types = %v", kinds)
	}
	var foundInput, foundObserved bool
	for _, row := range all {
		if row.Stage == "hook.in" && row.HookInvocationID == invocation {
			foundInput = true
		}
		if row.Stage == "activity.observed" && row.HookInvocationID == invocation && row.SessionRef == sessionRef {
			foundObserved = true
		}
	}
	if !foundInput || !foundObserved {
		t.Fatalf("Muse turn pair invocation %q does not match its hook.in and scoped observation", invocation)
	}
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "PRIVATE_CANARY") {
		t.Fatalf("capture-off Muse turn retained private content: %s", raw)
	}
	if n := (hookflow.Spool{Dir: spool}).PendingCount(session); n != 0 {
		t.Fatalf("standalone Muse turn wrote %d cloud spool events", n)
	}
	mapper := NewMapper(Identity{DeveloperDID: "did:local:timeline-muse-turn"})
	if _, _, ok := mapper.MapTurn(&HookEvent{SessionID: session, LastAssistantMessage: "done"}, "", 0); ok {
		t.Fatal("public cloud MapTurn accepted did:local")
	}
}

func TestTimelineMuseGatedPanicRecordsAbortAndStillRepanics(t *testing.T) {
	setHookEnv(t)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	previous := nowFn
	nowFn = func() time.Time { panic("timeline mapper fault") }
	t.Cleanup(func() { nowFn = previous })

	got := panics(func() {
		RunHook("PreToolUse", strings.NewReader(fixture(t, "pre-tool-use-bash", "panic-session")), io.Discard, log.New(io.Discard, "", 0))
	})
	if got != "timeline mapper fault" {
		t.Fatalf("gated panic = %v, want original panic", got)
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var input, abort *trace.Record
	for i := range rows {
		switch rows[i].Stage {
		case "hook.in":
			input = &rows[i]
		case "activity.abort":
			abort = &rows[i]
		case "activity.local", "activity.mapped":
			t.Fatalf("panicked hook emitted fake success: %+v", rows[i])
		}
	}
	if input == nil || abort == nil || input.HookInvocationID == "" || abort.HookInvocationID != input.HookInvocationID {
		t.Fatalf("panic evidence lost its invocation: input=%+v abort=%+v", input, abort)
	}
	if input.SessionRef != "" || abort.SessionRef != "" || abort.Outcome != "panic" {
		t.Fatalf("pre-scope panic guessed a session or wrong outcome: input=%+v abort=%+v", input, abort)
	}
}
