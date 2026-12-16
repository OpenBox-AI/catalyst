package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

func TestFinopsRolloutCumulativeBaselineCacheAndReasoning(t *testing.T) {
	prefix := `{"type":"turn_context","payload":{"model":"gpt-5","turn_id":"turn_1"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":20,"reasoning_output_tokens":10,"total_tokens":120}}}}
`
	units, cursor := parseFinopsRollout([]byte(prefix), hookflow.FinopsSourceCursor{Anchor: true})
	if len(units) != 0 || *cursor.Baseline.Input != 100 {
		t.Fatal("anchor must not import history")
	}
	cursor.Anchor = false
	suffix := `{"type":"response_item","payload":{"type":"reasoning","encrypted_content":"PRIVATE_CANARY","summary":[{"text":"PRIVATE_CANARY"}]}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":160,"cached_input_tokens":60,"output_tokens":35,"reasoning_output_tokens":15,"total_tokens":195}}}}
`
	units, next := parseFinopsRollout([]byte(prefix+suffix), cursor)
	if len(units) != 1 {
		t.Fatalf("units=%d", len(units))
	}
	u := units[0]
	if *u.Raw.Input != 60 || *u.Raw.CacheRead != 20 || *u.Raw.Output != 15 || *u.Raw.Reasoning != 5 || *u.Raw.Total != 75 || u.Raw.CacheWrite != nil {
		t.Fatalf("bad delta %+v", u.Raw)
	}
	if u.Model != "gpt-5" || u.TurnID != "turn_1" || u.CacheSemantics != "subset" {
		t.Fatal("native provenance lost")
	}
	if next.Offset != int64(len(prefix+suffix)) {
		t.Fatal("offset")
	}
	encoded, _ := json.Marshal(units)
	if strings.Contains(string(encoded), "PRIVATE_CANARY") {
		t.Fatal("reasoning retained")
	}
	again, _ := parseFinopsRollout([]byte(prefix+suffix), next)
	if len(again) != 0 {
		t.Fatal("replay inflated usage")
	}
}

func TestFinopsRolloutResetAndMixedModelRemainUnpriced(t *testing.T) {
	base := hookflow.FinopsSourceCursor{Model: "gpt-5", Baseline: finops.Tokens{Input: finops.Ptr(100), Output: finops.Ptr(20), Total: finops.Ptr(120)}}
	raw := []byte(`{"type":"turn_context","payload":{"model":"gpt-5-mini"}}
{"type":"event_msg","payload":{"info":{"total_token_usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}}}
{"type":"event_msg","payload":{"info":{"total_token_usage":{"input_tokens":15,"output_tokens":5,"total_tokens":20}}}}
`)
	units, _ := parseFinopsRollout(raw, base)
	if len(units) != 2 || units[0].Overlap != "cumulative_reset" || units[0].Raw.Total != nil || units[0].Model != "mixed" {
		t.Fatalf("reset guessed usage: %+v", units)
	}
	if *units[1].Raw.Total != 8 || units[1].Model != "gpt-5-mini" {
		t.Fatal("new baseline not used")
	}
}

func TestFinopsRolloutRepeatedSnapshotAndPartialTail(t *testing.T) {
	same := `{"type":"event_msg","payload":{"info":{"total_token_usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}}}` + "\n"
	raw := []byte(same + same + `{"type":"event_msg"`)
	units, next := parseFinopsRollout(raw, hookflow.FinopsSourceCursor{})
	if len(units) != 1 || next.Offset != int64(2*len(same)) {
		t.Fatalf("duplicate/partial: %d %d", len(units), next.Offset)
	}
}

func TestFinopsRolloutNewSessionFirstCounterAndReplacement(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvFinops, "1")
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	on := true
	if _, err = store.Configure(finops.SettingsRequest{OperationID: "enable", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	raw := `{"type":"session_meta","payload":{"id":"session-native"}}` + "\n"
	write := func() {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	ev := &HookEvent{SessionID: "session-native", Cwd: t.TempDir(), Source: "startup", TranscriptPath: path}
	collectFinopsHook(HookSessionStart, ev)
	drainFinopsTestCollections(t, store)
	ev.TurnID = "turn-native"
	collectFinopsHook(HookUserPromptSubmit, ev)
	drainFinopsTestCollections(t, store)
	counter := func(input, output int) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":20,"output_tokens":%d,"reasoning_output_tokens":2,"total_tokens":%d}}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), input, output, input+output)
	}
	raw += `{"type":"turn_context","payload":{"turn_id":"turn-native","model":"gpt-5"}}` + "\n" + counter(100, 10)
	write()
	collectFinopsHook(HookStop, ev)
	drainFinopsTestCollections(t, store)
	check := func(want int64) {
		t.Helper()
		got, err := store.Summary(finops.Query{})
		if err != nil || got.Coding.Tokens.Total == nil || *got.Coding.Tokens.Total != want {
			t.Fatalf("expected %d: %+v %v", want, got, err)
		}
	}
	check(110)
	collectFinopsHook(HookStop, ev)
	drainFinopsTestCollections(t, store)
	check(110)
	// Same bytes and size, different file identity: establish a new baseline.
	replacement := path + ".replacement"
	if err := os.WriteFile(replacement, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	collectFinopsHook(HookStop, ev)
	drainFinopsTestCollections(t, store)
	check(110)
	raw += counter(140, 15)
	write()
	collectFinopsHook(HookStop, ev)
	drainFinopsTestCollections(t, store)
	check(155)
	receipt, err := store.Receipt(finops.Query{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, unit := range receipt.Units {
		if unit.Accounting == "additive" && unit.TurnID != "turn-native" {
			t.Fatal("native turn identity lost")
		}
	}
}

func drainFinopsTestCollections(t *testing.T, store *finops.Store) {
	t.Helper()
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	requests, err := store.PendingCollections(status.Epoch, 128)
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range requests {
		if err = ProcessFinopsCollection(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if err = store.CompleteCollection(status.Epoch, req.ID); err != nil {
			t.Fatal(err)
		}
	}
}
