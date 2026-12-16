package claudecode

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

func TestFinopsTranscriptNativeIdentityNullsAndSidechain(t *testing.T) {
	raw := []byte(`{"timestamp":"2026-11-16T00:00:00Z","isSidechain":false,"message":{"id":"msg_1","model":"claude-sonnet-4-5","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":20},"content":[{"type":"thinking","thinking":"PRIVATE_CANARY"}]}}
{"timestamp":"2026-11-16T00:00:01Z","isSidechain":true,"message":{"id":"msg_child","model":"claude-opus-4-1","usage":{"input_tokens":3,"output_tokens":2}}}
`)
	units, cursor := parseFinopsTranscript(false)(raw, hookflow.FinopsSourceCursor{TurnID: "prompt_native"})
	if len(units) != 1 || units[0].NativeID != "msg_1" || units[0].TurnID != "prompt_native" || *units[0].Raw.Input != 10 || units[0].Raw.CacheWrite != nil {
		t.Fatalf("wrong projection: %+v", units)
	}
	if units[0].CacheSemantics != "separate" || cursor.Offset != int64(len(raw)) {
		t.Fatal("lost source semantics")
	}
	encoded, _ := json.Marshal(units)
	if strings.Contains(string(encoded), "PRIVATE_CANARY") {
		t.Fatal("reasoning retained")
	}
	repeated, _ := parseFinopsTranscript(false)(raw, cursor)
	if len(repeated) != 0 {
		t.Fatal("replayed consumed source")
	}
	child, _ := parseFinopsTranscript(true)(raw, hookflow.FinopsSourceCursor{})
	if len(child) != 1 || child[0].NativeID != "msg_child" {
		t.Fatal("child partition lost")
	}
	baseline, anchored := parseFinopsTranscript(false)(raw, hookflow.FinopsSourceCursor{Anchor: true})
	if len(baseline) != 0 || anchored.Offset != int64(len(raw)) {
		t.Fatal("anchor imported history")
	}
}

func TestFinopsTranscriptBoundsAndMissingIdentity(t *testing.T) {
	line := `{"message":{"usage":{"input_tokens":1,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}` + "\n"
	raw := []byte(strings.Repeat(line, hookflow.FinopsSourceBatch+1))
	units, cursor := parseFinopsTranscript(false)(raw, hookflow.FinopsSourceCursor{})
	if len(units) != hookflow.FinopsSourceBatch || cursor.Offset != int64(len(line)*hookflow.FinopsSourceBatch) {
		t.Fatal("batch advanced beyond consumed units")
	}
	if units[0].Overlap != "native_identity_unavailable" {
		t.Fatal("invented native identity")
	}
	if got := units[0].Raw.Output; got == nil || *got != 0 {
		t.Fatal("explicit zero lost")
	}
	if _, err := finops.Normalize(units[0]); err != nil {
		t.Fatal(err)
	}
}

func TestFinopsTranscriptCollectorReplayReplacementAndCoreKeyOff(t *testing.T) {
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
	path := filepath.Join(t.TempDir(), "native.jsonl")
	line := func(id string, output int) string {
		return fmt.Sprintf(`{"timestamp":%q,"message":{"id":%q,"model":"claude-sonnet-4-5","usage":{"input_tokens":2,"output_tokens":%d,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), id, output)
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	raw := line("old", 99)
	write(raw)
	ev := &HookEvent{SessionID: "native-session", Cwd: t.TempDir(), TranscriptPath: path, PromptID: "prompt-one"}
	collectFinopsHook(HookUserPromptSubmit, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	if _, err := os.Stat(devconfig.StorePath(home)); !os.IsNotExist(err) {
		t.Fatal("hook opened projection")
	}
	summary := func(want int64) {
		t.Helper()
		got, err := store.Summary(finops.Query{})
		if err != nil {
			t.Fatal(err)
		}
		if got.Coding.Tokens.Total == nil || *got.Coding.Tokens.Total != want {
			t.Fatalf("total want %d got %+v", want, got)
		}
	}
	raw += line("msg-one", 5)
	write(raw)
	collectFinopsHook(HookStop, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	summary(7)
	collectFinopsHook(HookStop, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	summary(7)
	raw += line("msg-one", 7)
	write(raw)
	collectFinopsHook(HookStop, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	summary(9)
	// Same inode, same-size rewritten prefix cannot be mistaken for append.
	raw = strings.Replace(raw, "old", "OLD", 1)
	write(raw)
	collectFinopsHook(HookStop, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	summary(9)
	got, err := store.Summary(finops.Query{})
	if err != nil || got.Uncertain.Units == 0 {
		t.Fatalf("rewrite gap absent: %+v %v", got, err)
	}
	// The per-tool finops key gates only the core turn event; usage written
	// while it is off is still captured locally.
	t.Setenv(devconfig.EnvFinops, "0")
	collectFinopsHook(HookStop, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	raw += line("core-off", 50)
	write(raw)
	t.Setenv(devconfig.EnvFinops, "1")
	collectFinopsHook(HookStop, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	summary(61)
	ev.PromptID = "prompt-two"
	collectFinopsHook(HookUserPromptSubmit, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	raw += line("msg-two", 1)
	write(raw)
	collectFinopsHook(HookStop, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	summary(64)
	receipt, err := store.Receipt(finops.Query{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, unit := range receipt.Units {
		if unit.NativeID == "msg-two" && unit.TurnID != "prompt-two" {
			t.Fatal("new prompt boundary not retained")
		}
	}
	if _, err = os.Stat(devconfig.StorePath(home)); err != nil {
		t.Fatal(err)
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

func TestFinopsNewSessionTranscriptAppearsAfterFirstTurn(t *testing.T) {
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
	path := filepath.Join(t.TempDir(), "not-created-yet.jsonl")
	ev := &HookEvent{SessionID: "new-session", Source: "startup", Cwd: t.TempDir(), TranscriptPath: path, PromptID: "first-prompt"}
	collectFinopsHook(HookSessionStart, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	collectFinopsHook(HookUserPromptSubmit, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	line := fmt.Sprintf(`{"timestamp":%q,"message":{"id":"first-call","model":"claude-sonnet-4-5","usage":{"input_tokens":10,"output_tokens":4,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano))
	if err = os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	collectFinopsHook(HookStop, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	summary, err := store.Summary(finops.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Coding.Tokens.Total == nil || *summary.Coding.Tokens.Total != 19 {
		t.Fatalf("first new-session call lost: %+v", summary.Coding)
	}
	collectFinopsHook(HookStop, ev, ev.Cwd, "")
	drainFinopsTestCollections(t, store)
	summary, err = store.Summary(finops.Query{})
	if err != nil || summary.Coding.Tokens.Total == nil || *summary.Coding.Tokens.Total != 19 {
		t.Fatal("first call replay changed totals")
	}
}

func TestFinopsMissingNewSourceDoesNotImportResumedOrOlderUsage(t *testing.T) {
	for _, scenario := range []string{"resume", "different-path", "old-records", "partial-old-record"} {
		t.Run(scenario, func(t *testing.T) {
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
			status, err = store.Configure(finops.SettingsRequest{OperationID: "enable", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &on})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "later.jsonl")
			beforeOrigin := time.Now().UTC()
			ev := &HookEvent{SessionID: "new-session", Source: "startup", Cwd: t.TempDir(), TranscriptPath: path, PromptID: "first-prompt"}
			if scenario == "resume" {
				ev.Source = "resume"
			}
			collectFinopsHook(HookSessionStart, ev, ev.Cwd, "")
			drainFinopsTestCollections(t, store)
			if scenario == "different-path" {
				ev.TranscriptPath = filepath.Join(t.TempDir(), "other.jsonl")
			}
			at := time.Now().UTC()
			count := 1
			if scenario == "old-records" || scenario == "partial-old-record" {
				at = beforeOrigin
				count = hookflow.FinopsSourceBatch + 1
			}
			var raw strings.Builder
			for n := 0; n < count; n++ {
				fmt.Fprintf(&raw, `{"timestamp":%q,"message":{"id":%q,"usage":{"input_tokens":10,"output_tokens":4,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}}`+"\n", at.Format(time.RFC3339Nano), fmt.Sprintf("old-%d", n))
			}
			if scenario == "partial-old-record" {
				if err = os.WriteFile(ev.TranscriptPath, []byte(raw.String()[:20]), 0600); err != nil {
					t.Fatal(err)
				}
				collectFinopsHook(HookStop, ev, ev.Cwd, "")
				drainFinopsTestCollections(t, store)
			}
			if err = os.WriteFile(ev.TranscriptPath, []byte(raw.String()), 0600); err != nil {
				t.Fatal(err)
			}
			collectFinopsHook(HookStop, ev, ev.Cwd, "")
			drainFinopsTestCollections(t, store)
			summary, err := store.Summary(finops.Query{})
			if err != nil || summary.Coding.Units != 0 {
				t.Fatalf("imported excluded usage: %+v %v", summary.Coding, err)
			}
		})
	}
}
