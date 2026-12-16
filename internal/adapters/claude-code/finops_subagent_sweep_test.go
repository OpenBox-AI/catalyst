package claudecode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

// sweepFixture is a ledger and a session transcript with a subagents folder.
type sweepFixture struct {
	store   *finops.Store
	project string
	parent  string
	agents  string
}

func newSweepFixture(t *testing.T) sweepFixture {
	t.Helper()
	t.Setenv(devconfig.EnvHome, t.TempDir())
	t.Setenv(devconfig.EnvFinops, "1")
	home, _ := devconfig.Home()
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = store.Ensure(); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(t.TempDir(), "parent-session.jsonl")
	f := sweepFixture{store: store, project: t.TempDir(), parent: parent, agents: filepath.Join(parent[:len(parent)-len(".jsonl")], "subagents")}
	f.write(t, parent, "")
	return f
}

func sweepLine(id string, at time.Time) string {
	return fmt.Sprintf(`{"timestamp":%q,"sessionId":"parent-session","isSidechain":true,"message":{"id":%q,"model":"claude-sonnet-4-5","usage":{"input_tokens":10,"output_tokens":4,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}}`+"\n", at.UTC().Format(time.RFC3339Nano), id)
}

func (f sweepFixture) write(t *testing.T, path, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f sweepFixture) hook(t *testing.T, hook HookName, agentID, agentPath string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"session_id": "parent-session", "agent_id": agentID, "cwd": f.project, "transcript_path": f.parent, "agent_transcript_path": agentPath})
	var ev HookEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		t.Fatal(err)
	}
	collectFinopsHook(hook, &ev, f.project, "")
	drainFinopsTestCollections(t, f.store)
}

// counted maps each counted call's native id to its agent and how often it counts.
func (f sweepFixture) counted(t *testing.T) map[string]int {
	t.Helper()
	receipt, err := f.store.Receipt(finops.Query{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, u := range receipt.Units {
		if u.Accounting == "additive" && u.Tokens.Total != nil {
			out[u.ParentID+"/"+u.NativeID]++
		}
	}
	return out
}

// Workflow agents and subagents whose own stop hook never ran are counted when
// the session's turn ends, each call once, whatever else collects them.
func TestFinopsStopCountsSubagentTranscriptsNoStopHookCollected(t *testing.T) {
	f := newSweepFixture(t)
	now := time.Now()
	workflow := filepath.Join(f.agents, "workflows", "wf_run-1", "agent-wfagent.jsonl")
	plain := filepath.Join(f.agents, "agent-plain.jsonl")
	stopped := filepath.Join(f.agents, "agent-stopped.jsonl")
	f.write(t, workflow, sweepLine("wf-call", now))
	f.write(t, filepath.Join(filepath.Dir(workflow), "agent-wfagent.meta.json"), "{}")
	f.write(t, filepath.Join(f.agents, "agent-bad.id.jsonl"), sweepLine("bad-call", now))
	f.write(t, plain, sweepLine("plain-call", now))
	f.hook(t, HookSubagentStart, "stopped", "")
	f.write(t, stopped, sweepLine("stopped-call", time.Now()))
	f.hook(t, HookSubagentStop, "stopped", stopped)

	f.hook(t, HookStop, "", "")
	f.hook(t, HookStop, "", "")
	f.hook(t, HookSessionEnd, "", "")

	got := f.counted(t)
	want := map[string]int{"wfagent/wf-call": 1, "plain/plain-call": 1, "stopped/stopped-call": 1}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("counted %v, want %v", got, want)
	}
}

// A subagent call older than collection or retention is left out, and the
// ledger is not marked partial for it.
func TestFinopsStopSweepLeavesOutOldSubagentCalls(t *testing.T) {
	f := newSweepFixture(t)
	f.write(t, filepath.Join(f.agents, "agent-old.jsonl"), sweepLine("ancient-call", time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))+sweepLine("recent-call", time.Now()))

	f.hook(t, HookStop, "", "")

	if got := f.counted(t); fmt.Sprint(got) != fmt.Sprint(map[string]int{"old/recent-call": 1}) {
		t.Fatalf("counted %v, want only the recent call", got)
	}
	status, err := f.store.Status()
	if err != nil || status.Partial {
		t.Fatalf("an old subagent call marked the ledger partial (%v)", err)
	}
}

// A subagent hook never sweeps, and a subagent's own folder is not read as
// the session's.
func TestFinopsOnlyTheSessionsOwnStopSweeps(t *testing.T) {
	f := newSweepFixture(t)
	f.write(t, filepath.Join(f.agents, "agent-plain.jsonl"), sweepLine("plain-call", time.Now()))
	f.hook(t, HookSubagentStop, "other", filepath.Join(f.agents, "agent-other.jsonl"))
	f.hook(t, HookUserPromptSubmit, "", "")
	if got := f.counted(t); len(got) != 0 {
		t.Fatalf("counted %v before the session's turn ended", got)
	}
}

func stopSession(t *testing.T, f sweepFixture, session, parent string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"session_id": session, "cwd": f.project, "transcript_path": parent})
	var ev HookEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		t.Fatal(err)
	}
	collectFinopsHook(HookStop, &ev, f.project, "")
	drainFinopsTestCollections(t, f.store)
}

// Claude Code copies a session's subagent transcripts into a forked or
// continued session's folder; a copied call still names its own session and
// counts once, under that session.
func TestFinopsSweepCountsACopiedChildCallOnce(t *testing.T) {
	f := newSweepFixture(t)
	base := filepath.Dir(f.parent)
	a, b := filepath.Join(base, "sessA.jsonl"), filepath.Join(base, "sessB.jsonl")
	f.write(t, a, "")
	f.write(t, b, "")
	line := strings.Replace(sweepLine("x-call", time.Now().Add(-time.Hour)), `"sessionId":"parent-session"`, `"sessionId":"sessA"`, 1)
	f.write(t, filepath.Join(base, "sessA", "subagents", "agent-x.jsonl"), line)
	f.write(t, filepath.Join(base, "sessB", "subagents", "agent-x.jsonl"), line)
	stopSession(t, f, "sessA", a)
	stopSession(t, f, "sessB", b)
	if got := f.counted(t); got["x/x-call"] != 1 {
		t.Fatalf("copied child call counted %d times, want once: %v", got["x/x-call"], got)
	}
}

// A sweep interrupted after its first batch keeps its cutoff, so the next one
// leaves old calls out instead of marking the ledger partial.
func TestFinopsInterruptedSweepKeepsItsCutoff(t *testing.T) {
	f := newSweepFixture(t)
	child := filepath.Join(f.agents, "agent-old.jsonl")
	var b strings.Builder
	for i := range 20 {
		b.WriteString(sweepLine(fmt.Sprint("old-", i), time.Date(2000, 1, 1, 0, 0, i, 0, time.UTC)))
	}
	b.WriteString(sweepLine("new-call", time.Now()))
	f.write(t, child, b.String())
	status, _ := f.store.Status()
	info, _ := os.Stat(child)
	identity, err := hookflow.FinopsSourceIdentity(child)
	if err != nil {
		t.Fatal(err)
	}
	req := finops.CollectionRequest{Kind: "source", Epoch: status.Epoch, Provider: provider, SessionID: "parent-session", AgentID: "old", Checkout: f.project, Path: child, Size: info.Size(), FileIdentity: identity, ChildSweep: true, ObservedAt: time.Now().UTC()}
	ctx, cancel := context.WithCancel(context.Background())
	inner := parseFinopsTranscript(true)
	interrupted := func(raw []byte, c hookflow.FinopsSourceCursor) ([]finops.Observation, hookflow.FinopsSourceCursor) {
		obs, next := inner(raw, c)
		cancel()
		return obs, next
	}
	if err := hookflow.ProcessFinopsCollection(ctx, req, interrupted); err == nil {
		t.Fatal("the sweep was not interrupted")
	}
	if err := hookflow.ProcessFinopsCollection(context.Background(), req, parseFinopsTranscript(true)); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.store.Status(); st.Partial {
		t.Fatal("the resumed sweep counted old calls and marked the ledger partial")
	}
	if got := f.counted(t); fmt.Sprint(got) != fmt.Sprint(map[string]int{"old/new-call": 1}) {
		t.Fatalf("counted %v, want only the new call", got)
	}
}

// A child whose own request is still queued is left to that request, so it
// keeps its turn and records no false gap.
func TestFinopsSweepLeavesAQueuedChildToItsOwnRequest(t *testing.T) {
	f := newSweepFixture(t)
	enqueue := func(hook HookName, agent string) {
		raw, _ := json.Marshal(map[string]string{"session_id": "parent-session", "agent_id": agent, "cwd": f.project, "transcript_path": f.parent, "prompt_id": "turn-2"})
		var ev HookEvent
		_ = json.Unmarshal(raw, &ev)
		collectFinopsHook(hook, &ev, f.project, "")
	}
	enqueue(HookStop, "")
	enqueue(HookUserPromptSubmit, "")
	enqueue(HookSubagentStart, "late")
	f.write(t, filepath.Join(f.agents, "agent-late.jsonl"), sweepLine("late-call", time.Now()))
	drainFinopsTestCollections(t, f.store)
	receipt, err := f.store.Receipt(finops.Query{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range receipt.Units {
		if u.Overlap == "collection_gap" {
			t.Errorf("false collection gap %v for a child the sweep read early", u.Issues)
		}
	}
}

// A child read to its end is not read again while it is unchanged.
func TestFinopsSweepWritesNothingForAnUnchangedChild(t *testing.T) {
	f := newSweepFixture(t)
	child := filepath.Join(f.agents, "agent-plain.jsonl")
	first := sweepLine("plain-call", time.Now())
	f.write(t, child, first)
	raw, _ := json.Marshal(map[string]string{"session_id": "parent-session", "cwd": f.project, "transcript_path": f.parent})
	var ev HookEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		t.Fatal(err)
	}
	collectFinopsHook(HookStop, &ev, f.project, "")
	status, err := f.store.Status()
	if err != nil {
		t.Fatal(err)
	}
	queued, err := f.store.PendingCollections(status.Epoch, 10)
	if err != nil || len(queued) != 1 {
		t.Fatalf("queued %d (%v)", len(queued), err)
	}
	req := queued[0]
	drainFinopsTestCollections(t, f.store)
	if status, err = f.store.Status(); err != nil {
		t.Fatal(err)
	}
	if err := hookflow.ProcessFinopsChildren(context.Background(), req, []hookflow.FinopsChild{{AgentID: "plain", Path: child}}, parseFinopsSessionTranscript(true, "parent-session")); err != nil {
		t.Fatal(err)
	}
	if after, _ := f.store.Status(); after.Sequence != status.Sequence {
		t.Fatalf("an unchanged child wrote %d records", after.Sequence-status.Sequence)
	}
	f.write(t, child, first+sweepLine("second-call", time.Now()))
	f.hook(t, HookStop, "", "")
	if got := f.counted(t); fmt.Sprint(got) != fmt.Sprint(map[string]int{"plain/plain-call": 1, "plain/second-call": 1}) {
		t.Fatalf("counted %v after the child grew", got)
	}
}

// A resumed sweep applies today's retention, not the one in force when it was
// interrupted, so lowering retention in between never marks the ledger partial.
func TestFinopsResumedSweepAppliesCurrentRetention(t *testing.T) {
	f := newSweepFixture(t)
	child := filepath.Join(f.agents, "agent-aging.jsonl")
	var b strings.Builder
	for i := range 16 {
		b.WriteString(sweepLine(fmt.Sprint("six-days-", i), time.Now().AddDate(0, 0, -6).Add(time.Duration(i)*time.Second)))
	}
	for i := range 4 {
		b.WriteString(sweepLine(fmt.Sprint("five-days-", i), time.Now().AddDate(0, 0, -5).Add(time.Duration(i)*time.Second)))
	}
	f.write(t, child, b.String())
	status, _ := f.store.Status()
	info, _ := os.Stat(child)
	identity, err := hookflow.FinopsSourceIdentity(child)
	if err != nil {
		t.Fatal(err)
	}
	req := finops.CollectionRequest{Kind: "source", Epoch: status.Epoch, Provider: provider, SessionID: "parent-session", AgentID: "aging", Checkout: f.project, Path: child, Size: info.Size(), FileIdentity: identity, ChildSweep: true, ObservedAt: time.Now().UTC()}
	ctx, cancel := context.WithCancel(context.Background())
	inner := parseFinopsTranscript(true)
	interrupted := func(raw []byte, c hookflow.FinopsSourceCursor) ([]finops.Observation, hookflow.FinopsSourceCursor) {
		obs, next := inner(raw, c)
		cancel()
		return obs, next
	}
	if err := hookflow.ProcessFinopsCollection(ctx, req, interrupted); err == nil {
		t.Fatal("the sweep was not interrupted")
	}
	if err := devconfig.SetRetentionDays(3); err != nil {
		t.Fatal(err)
	}
	if err := hookflow.ProcessFinopsCollection(context.Background(), req, parseFinopsTranscript(true)); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.store.Status(); st.Partial {
		t.Fatal("calls older than the current retention were counted and marked the ledger partial")
	}
}
