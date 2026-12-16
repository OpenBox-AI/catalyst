package codex

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func localCodexModelRows(t *testing.T, dir string) []trace.Record {
	t.Helper()
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var models []trace.Record
	for _, row := range rows {
		if row.Stage == "activity.local" && row.Activity != nil && row.Activity.Kind == "model" {
			models = append(models, row)
		}
	}
	return models
}

func assertLocalCodexPair(t *testing.T, dir string, rows []trace.Record, session, scope string) {
	t.Helper()
	if len(rows) != 2 {
		t.Fatalf("local Codex model rows = %d, want one pair", len(rows))
	}
	invocation, sessionRef := rows[0].HookInvocationID, rows[0].SessionRef
	kinds := map[string]int{}
	for _, row := range rows {
		if row.SessionID != session || sessionRef == "" || row.SessionRef != sessionRef || invocation == "" || row.HookInvocationID != invocation {
			t.Fatalf("model pair lost exact native attribution: %+v", row)
		}
		if row.EventID != "" || row.ActivityID != "" || row.Correlation == nil || row.Correlation.WireActivityID != "" {
			t.Fatalf("local model row acquired cloud aliases: %+v", row)
		}
		if row.Activity.Usage != nil && row.Activity.Usage.Scope != scope {
			t.Fatalf("usage scope = %q, want %q", row.Activity.Usage.Scope, scope)
		}
		kinds[row.EventType]++
	}
	if kinds["TurnStarted"] != 1 || kinds["TurnCompleted"] != 1 {
		t.Fatalf("model pair event types = %v", kinds)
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
		t.Fatalf("model pair invocation %q does not match its hook.in and scoped observation", invocation)
	}
}

func TestTimelineStandaloneCodexTurnIsLocalCursorBoundAndSuppressesRollup(t *testing.T) {
	standaloneHookEnv(t)
	t.Setenv(devconfig.EnvFinops, "1")
	t.Setenv(devconfig.EnvContentCapture, "0")
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	rollout := writeRollout(t, rolloutLineJSON(10, 2, 0, 12, "gpt-5.6-sol"))
	cwd := t.TempDir()
	const session = "local-codex-turn"

	for i := 0; i < 2; i++ {
		payload := strings.Replace(stopPayload(session, rollout, "PRIVATE_CANARY"), `"cwd":"/r"`, `"cwd":`+mustJSONString(cwd), 1)
		RunHook("Stop", strings.NewReader(payload), io.Discard, log.New(io.Discard, "", 0))
	}
	rows := localCodexModelRows(t, dir)
	assertLocalCodexPair(t, dir, rows, session, "turn")
	if usage := rows[1].Activity.Usage; usage == nil || usage.Input == nil || *usage.Input != 10 {
		t.Fatalf("completed turn usage = %+v, want input 10", usage)
	}
	raw, _ := json.Marshal(rows)
	if bytes.Contains(raw, []byte("PRIVATE_CANARY")) {
		t.Fatalf("capture-off turn retained private Stop content: %s", raw)
	}

	end := `{"hook_event_name":"SessionEnd","session_id":"` + session + `","cwd":` + mustJSONString(cwd) + `,"reason":"other","transcript_path":` + mustJSONString(rollout) + `}`
	RunHook("SessionEnd", strings.NewReader(end), io.Discard, log.New(io.Discard, "", 0))
	if after := localCodexModelRows(t, dir); len(after) != len(rows) {
		t.Fatalf("SessionEnd added a rollup after per-turn pair: before=%d after=%d", len(rows), len(after))
	}
	for _, record := range spoolRecords(t, DefaultSpoolDir()) {
		if eventType, _ := record["event_type"].(string); eventType == string(client.EventTurnStarted) || eventType == string(client.EventTurnCompleted) {
			t.Fatalf("standalone model pair entered cloud spool: %v", record)
		}
	}

	mapper := NewMapper(Identity{DeveloperDID: "did:local:timeline-codex-turn"})
	window := turnWindow{HasUsage: true, Input: 1, Total: 1}
	if _, _, ok := mapper.MapTurn(&HookEvent{SessionID: session}, window, 0); ok {
		t.Fatal("public cloud MapTurn accepted did:local")
	}
	mapper.Finops = &FinopsUsage{Tokens: window.tokens()}
	if _, _, ok := mapper.MapUsageRollup(&HookEvent{SessionID: session}); ok {
		t.Fatal("public cloud MapUsageRollup accepted did:local")
	}
}

func TestTimelineStandaloneCodexFreshSessionEndHasSessionUsage(t *testing.T) {
	standaloneHookEnv(t)
	t.Setenv(devconfig.EnvFinops, "1")
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	rollout := writeRollout(t, rolloutLineJSON(40, 3, 0, 43, "gpt-5.6-sol"))
	cwd := t.TempDir()
	const session = "local-codex-rollup"
	end := `{"hook_event_name":"SessionEnd","session_id":"` + session + `","cwd":` + mustJSONString(cwd) + `,"reason":"other","transcript_path":` + mustJSONString(rollout) + `}`
	RunHook("SessionEnd", strings.NewReader(end), io.Discard, log.New(io.Discard, "", 0))
	rows := localCodexModelRows(t, dir)
	assertLocalCodexPair(t, dir, rows, session, "session")
	if usage := rows[1].Activity.Usage; usage == nil || usage.Total == nil || *usage.Total != 43 {
		t.Fatalf("session rollup usage = %+v, want total 43", usage)
	}
}
