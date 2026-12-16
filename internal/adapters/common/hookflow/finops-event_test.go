package hookflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func finopsTestStore(t *testing.T) *finops.Store {
	t.Helper()
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvFinops, "1")
	t.Setenv(devconfig.EnvContentCapture, "1")
	s, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Ensure(); err != nil {
		t.Fatal(err)
	}
	return s
}

// The per-tool finops key governs only the turn event sent to core (held by
// the adapters' TestRunHook_StopIsInertWhenFinopsOff); local capture ignores
// it, creating the ledger on first use and recording the call.
func TestFinopsLocalCaptureIgnoresTheCoreFinopsKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	config := filepath.Join(t.TempDir(), "dev.json")
	if err := os.WriteFile(config, []byte(`{"finops": false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvConfigPath, config)
	t.Setenv(devconfig.EnvFinops, "")
	if err := os.Unsetenv(devconfig.EnvFinops); err != nil {
		t.Fatal(err)
	}
	if devconfig.ResolveFinops() {
		t.Fatal("fixture did not switch the core finops key off")
	}
	if finops.Exists(home) {
		t.Fatal("ledger existed before the first capture")
	}
	input, output := 12, 4
	ev := client.DevEvent{EventType: client.EventModelCallFinished, EventID: "call", SessionID: "session", Model: "model", Tool: client.Tool{Name: "muse"}, Tokens: &client.Tokens{Input: &input, Output: &output}}
	r := trace.Record{Provider: "muse", Lane: "otel", RequestID: "request", OccurredAt: time.Now().UTC(), Activity: &trace.ActivityEvidence{Usage: &trace.UsageEvidence{Scope: "call"}}}
	CollectFinopsEvent(context.Background(), ev, r, t.TempDir())
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	drainFinopsEventCollections(t, store)
	got, err := store.Summary(finops.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Coding.Units != 1 || got.Coding.Tokens.Input == nil || *got.Coding.Tokens.Input != 12 {
		t.Fatalf("local capture with finops off recorded %+v; want 1 unit, 12 input tokens", got.Coding)
	}
}

func TestFinopsEventNativeAndSyntheticAccountingScope(t *testing.T) {
	input, output, zero := 12, 4, 0
	for _, tc := range []struct{ provider, lane, identity, overlap string }{{"codex", "otel", "synthetic_observation", "synthetic_observation"}, {"claude-code", "gateway", "", "hook_model_overlap_unresolved"}, {"muse", "otel", "", ""}} {
		ev := client.DevEvent{EventType: client.EventTurnCompleted, EventID: "completed", SessionID: "session", Tool: client.Tool{Name: tc.provider}, Tokens: &client.Tokens{Input: &input, Output: &output, CacheRead: &zero}, Cost: &client.Cost{Amount: 0.012345678, Currency: "USD"}}
		r := trace.Record{Provider: tc.provider, Lane: tc.lane, RequestID: "native-request", Activity: &trace.ActivityEvidence{Usage: &trace.UsageEvidence{Scope: "call"}}, Correlation: &trace.Correlation{RequestIdentity: tc.identity}}
		o := finopsEventObservation(ev, r)
		if o.Overlap != tc.overlap || o.Raw.CacheWrite != nil || o.Raw.CacheRead == nil || *o.Raw.CacheRead != 0 || o.Reported.Nanos != 12345678 {
			t.Fatalf("bad projection: %+v", o)
		}
		raw, _ := json.Marshal(o)
		if strings.Contains(string(raw), "prompt") {
			t.Fatal("unexpected content")
		}
	}
}

func TestFinopsPromptPrivacyBoundAndCoalescing(t *testing.T) {
	store := finopsTestStore(t)
	checkout := t.TempDir()
	scope := sessionstate.Scope{Provider: "claude-code", AgentID: "agent", Checkout: checkout, SessionID: "session"}
	origin := NewTraceActivity("claude-code", "UserPromptSubmit").WithScope(scope)
	origin.FinopsPromptEligible = true
	origin.Correlation.TurnID = "native-prompt"
	ev := client.DevEvent{EventID: "prompt-event", SessionID: "session", EventType: client.EventPromptSubmitted, Tool: client.Tool{Name: "claude-code"}, Content: &client.Content{Prompt: strings.Repeat("document API details ", 1000), Output: "PRIVATE_OUTPUT_CANARY"}}
	ctx := WithTraceActivity(context.Background(), origin)
	for _, capture := range []bool{false, true, true} {
		r := EventActivity(ctx, ev, "hook", capture)
		CollectFinopsEvent(ctx, ev, r, checkout)
		drainFinopsEventCollections(t, store)
		status, err := store.Status()
		if err != nil {
			t.Fatal(err)
		}
		want := 1
		if !capture {
			want = 0
		}
		if status.PendingJobs != want {
			t.Fatalf("capture=%v jobs=%d", capture, status.PendingJobs)
		}
	}
	home, _ := devconfig.Home()
	files, err := os.ReadDir(filepath.Join(home, "finops"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range files {
		if entry.IsDir() {
			continue
		}
		b, _ := os.ReadFile(filepath.Join(home, "finops", entry.Name()))
		if strings.Contains(string(b), "PRIVATE_OUTPUT_CANARY") {
			t.Fatal("nonprompt content retained")
		}
	}
	origin.ContentPrivate = true
	origin.Correlation.TurnID = "private-prompt"
	ctx = WithTraceActivity(context.Background(), origin)
	CollectFinopsEvent(ctx, ev, EventActivity(ctx, ev, "hook", true), checkout)
	origin.ContentPrivate = false
	origin.FinopsPromptEligible = false
	ctx = WithTraceActivity(context.Background(), origin)
	CollectFinopsEvent(ctx, ev, EventActivity(ctx, ev, "hook", true), checkout)
	status, _ := store.Status()
	if status.PendingJobs != 1 {
		t.Fatal("private/helper prompt queued")
	}
}

func TestFinopsSourceRejectsSymlinkAndNonregular(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "source.jsonl")
	if err := os.WriteFile(file, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, root} {
		if _, _, err := readFinopsSource(path); err == nil {
			t.Fatal("unsafe source accepted")
		}
	}
	raw, id, err := readFinopsSource(file)
	if err != nil || string(raw) != "{}\n" || id == "" {
		t.Fatalf("source: %s %s %v", raw, id, err)
	}
}

func TestFinopsSourceUnavailabilityRemainsBestEffort(t *testing.T) {
	store := finopsTestStore(t)
	source := FinopsSource{Provider: "claude-code", SessionID: "native", Checkout: t.TempDir(), Path: filepath.Join(t.TempDir(), "missing.jsonl")}
	CollectFinopsSource(source, func([]byte, FinopsSourceCursor) ([]finops.Observation, FinopsSourceCursor) {
		t.Fatal("missing source parsed")
		return nil, FinopsSourceCursor{}
	})
	drainFinopsEventCollections(t, store)
	status, err := store.Status()
	if err != nil || status.Observations != 1 {
		t.Fatalf("gap not disclosed: %+v %v", status, err)
	}
	// The core finops key does not switch local capture off: the second
	// missing source discloses its own gap.
	t.Setenv(devconfig.EnvFinops, "0")
	source.SessionID = "core-finops-off"
	CollectFinopsSource(source, nil)
	drainFinopsEventCollections(t, store)
	status, _ = store.Status()
	if status.Observations != 2 {
		t.Fatalf("local capture followed the core finops key: %d observations", status.Observations)
	}
}

// Local capture is always on: the first collector creates the ledger under a
// fresh random epoch and queues its request without any enable step.
func TestFinopsFirstCollectorCreatesTheLedger(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	CollectFinopsSource(FinopsSource{Provider: "claude-code", SessionID: "first", Checkout: t.TempDir(), Path: filepath.Join(t.TempDir(), "missing.jsonl")}, nil)
	if !finops.Exists(home) {
		t.Fatal("first collector did not create the ledger")
	}
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	status, err := store.Status()
	if err != nil || status.PendingCollections != 1 || status.Epoch < 2 {
		t.Fatalf("status after first capture = %+v %v; want one queued request at a random epoch", status, err)
	}
}

func TestFinopsReportedMoneyDoesNotRoundEvidence(t *testing.T) {
	if got := FinopsReportedMoney("0.012345678", "USD"); got == nil || got.Nanos != 12345678 {
		t.Fatal("exact decimal changed")
	}
	for _, value := range []string{"0.0000000001", "-1", "not-money", "9999999999999999999999999"} {
		if FinopsReportedMoney(value, "USD") != nil {
			t.Fatal("unrepresentable source accepted")
		}
	}
	if FinopsReportedMoney("1", "") != nil {
		t.Fatal("unknown currency guessed")
	}
}

func drainFinopsEventCollections(t *testing.T, store *finops.Store) {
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
		parser := func([]byte, FinopsSourceCursor) ([]finops.Observation, FinopsSourceCursor) {
			t.Fatal("missing source parsed")
			return nil, FinopsSourceCursor{}
		}
		if err = ProcessFinopsCollection(context.Background(), req, parser); err != nil {
			t.Fatal(err)
		}
		if err = store.CompleteCollection(status.Epoch, req.ID); err != nil {
			t.Fatal(err)
		}
	}
}
