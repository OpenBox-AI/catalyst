package claudecode

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func localClaudeTurnRows(t *testing.T, dir string) []trace.Record {
	t.Helper()
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var turns []trace.Record
	for _, row := range rows {
		if row.Stage == "activity.local" && row.Activity != nil && row.Activity.Kind == "model" {
			turns = append(turns, row)
		}
	}
	return turns
}

func TestTimelineStandaloneClaudeTurnIsLocalAndCursorBound(t *testing.T) {
	standaloneHookEnv(t)
	t.Setenv(devconfig.EnvFinops, "1")
	t.Setenv(devconfig.EnvContentCapture, "0")
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(transcript, []byte(usageLine("claude-opus", 10, 2, false)), 0o600); err != nil {
		t.Fatal(err)
	}
	const session = "local-claude-turn"

	for i := 0; i < 2; i++ {
		RunHook("Stop", strings.NewReader(stopPayload(session, transcript, "")), io.Discard, log.New(io.Discard, "", 0))
	}
	rows := localClaudeTurnRows(t, dir)
	if len(rows) != 2 {
		t.Fatalf("replayed Stop produced %d local model rows, want one pair", len(rows))
	}
	invocation, sessionRef := rows[0].HookInvocationID, rows[0].SessionRef
	kinds := map[string]int{}
	for _, row := range rows {
		if row.SessionID != session || sessionRef == "" || row.SessionRef != sessionRef || invocation == "" || row.HookInvocationID != invocation {
			t.Fatalf("turn pair lost exact native attribution: %+v", row)
		}
		if row.EventID != "" || row.ActivityID != "" || row.Correlation == nil || row.Correlation.WireActivityID != "" {
			t.Fatalf("local turn acquired cloud aliases: %+v", row)
		}
		if row.Activity.Usage != nil && row.Activity.Usage.Scope != "turn" {
			t.Fatalf("turn usage scope = %q", row.Activity.Usage.Scope)
		}
		kinds[row.EventType]++
	}
	if kinds["TurnStarted"] != 1 || kinds["TurnCompleted"] != 1 {
		t.Fatalf("turn pair event types = %v", kinds)
	}
	if usage := rows[1].Activity.Usage; usage == nil || usage.Input == nil || *usage.Input != 10 {
		t.Fatalf("completed turn usage = %+v, want input 10", usage)
	}
	all, _, _ := trace.Read(dir, nil)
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
		t.Fatalf("turn pair invocation %q does not match its hook.in and scoped observation", invocation)
	}
	raw, _ := json.Marshal(rows)
	if bytes.Contains(raw, []byte("SENTINEL_LASTMSG")) || bytes.Contains(raw, []byte("SENTINEL_STOPREASON")) {
		t.Fatalf("capture-off turn retained private Stop content: %s", raw)
	}
	if turns := turnEventsOnly(spooledEvents(t, DefaultSpoolDir())); len(turns) != 0 {
		t.Fatalf("standalone turn entered cloud spool: %+v", turns)
	}

	mapper := NewMapper(Identity{DeveloperDID: "did:local:timeline-claude-turn"})
	if _, _, ok := mapper.MapTurn(&HookEvent{SessionID: session}, turnWindow{HasUsage: true, Input: 1}, 0); ok {
		t.Fatal("public cloud MapTurn accepted did:local")
	}
}
