package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

// splitHome is a ledger with the downloaded price list in use, a Claude Code
// config directory for transcripts, and a count of transcript reads.
type splitHome struct {
	home   string
	config string
	store  *finops.Store
	epoch  uint64
	reads  *int
}

func newSplitHome(t *testing.T, withList bool) splitHome {
	t.Helper()
	home, store := pricesHome(t)
	if withList {
		addFixtureList(t, store)
	}
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	return splitHome{home: home, config: t.TempDir(), store: store, epoch: status.Epoch, reads: &reads}
}

func addFixtureList(t *testing.T, store *finops.Store) {
	t.Helper()
	rates, _, err := finops.ParseLLMPrices(priceFixture(t), time.Now().UTC().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = store.AddPriceList(rates); err != nil {
		t.Fatal(err)
	}
}

func splitLine(id string, sidechain bool, oneHour int64) string {
	return fmt.Sprintf(`{"timestamp":"2026-11-16T10:00:00Z","isSidechain":%t,"message":{"id":%q,"model":"claude-opus-5-5","usage":{"input_tokens":2,"output_tokens":5,"cache_read_input_tokens":7,"cache_creation_input_tokens":300,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d}}}}`+"\n", sidechain, id, 300-oneHour, oneHour)
}

// transcript writes a session's (or a subagent's) transcript in Claude Code's
// projects layout and returns its path.
func (h splitHome) transcript(t *testing.T, session, agent string, lines ...string) string {
	t.Helper()
	path := filepath.Join(h.config, "projects", "-Users-dev-repo", session+".jsonl")
	if agent != "" {
		path = filepath.Join(h.config, "projects", "-Users-dev-repo", session, "subagents", "agent-"+agent+".jsonl")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// record stores a call as the collector did before the split was kept.
func (h splitHome) record(t *testing.T, id, session, agent, native string) {
	t.Helper()
	o := finops.Observation{ID: id, CanonicalID: id, Epoch: h.epoch, Provider: "claude-code", Tool: "claude-code", Project: "project", SessionID: session, ParentID: agent,
		SourceID: "native", NativeID: native, Lane: "hook", Granularity: "call", Model: "claude-opus-5-5", Purpose: "coding", SourceTime: time.Now().UTC(),
		Raw: finops.Tokens{Input: finops.Ptr(2), Output: finops.Ptr(5), CacheRead: finops.Ptr(7), CacheWrite: finops.Ptr(300)}, CacheSemantics: "separate", Evidence: "metadata_only"}
	if err := h.store.Record(o); err != nil {
		t.Fatal(err)
	}
}

func (h splitHome) run(at time.Time) {
	runCacheSplitRecovery(h.store, h.home, countedTranscripts{providers.NewFinopsTranscripts("claude-code", h.config), h.reads}, at)
}

// countedTranscripts counts transcript reads.
type countedTranscripts struct {
	providers.FinopsTranscripts
	reads *int
}

func (c countedTranscripts) ReadCalls(path string, sidechain bool) ([]finops.Observation, error) {
	*c.reads++
	return c.FinopsTranscripts.ReadCalls(path, sidechain)
}

func (h splitHome) priced(t *testing.T) (priced, unpriced int) {
	t.Helper()
	s, err := h.store.Summary(finops.Query{})
	if err != nil {
		t.Fatal(err)
	}
	return s.Inclusive.PricedUnits, s.Inclusive.UnpricedUnits
}

func (h splitHome) sequence(t *testing.T) uint64 {
	t.Helper()
	s, err := h.store.Status()
	if err != nil {
		t.Fatal(err)
	}
	return s.Sequence
}

const (
	splitSession = "071e4d3d-80a4-4def-85f4-f460029325d8"
	splitAgent   = "a420482ad7f42f7ae"
)

func TestCacheSplitRecoveryPricesOldClaudeCalls(t *testing.T) {
	h := newSplitHome(t, true)
	h.transcript(t, splitSession, "", splitLine("msg_parent", false, 200))
	h.transcript(t, splitSession, splitAgent, splitLine("msg_child", true, 0))
	h.record(t, "parent", splitSession, "", "msg_parent")
	h.record(t, "child", splitSession, splitAgent, "msg_child")
	if priced, unpriced := h.priced(t); priced != 0 || unpriced != 2 {
		t.Fatalf("fixture: priced %d unpriced %d", priced, unpriced)
	}
	now := time.Now().UTC()
	h.run(now)
	if priced, unpriced := h.priced(t); priced != 2 || unpriced != 0 {
		t.Fatalf("after recovery: priced %d unpriced %d", priced, unpriced)
	}
	if *h.reads != 2 {
		t.Fatalf("read %d transcripts, want 2", *h.reads)
	}
	if cacheSplitSpawnDue(h.home) {
		t.Fatal("a finished pass still asks for a worker")
	}
	// A later call in the same, unchanged transcript is not read again.
	f, err := os.OpenFile(filepath.Join(h.config, "projects", "-Users-dev-repo", splitSession+".jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(splitLine("msg_later", false, 100)); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	h.record(t, "later", splitSession, "", "msg_later")
	seq := h.sequence(t)
	h.run(now.Add(2 * time.Hour))
	if *h.reads != 2 {
		t.Fatalf("an unchanged transcript was read again: %d reads", *h.reads)
	}
	if h.sequence(t) != seq {
		t.Fatal("a pass with nothing new appended to the ledger")
	}
}

func TestCacheSplitRecoveryRunsAtMostHourly(t *testing.T) {
	h := newSplitHome(t, true)
	h.record(t, "parent", splitSession, "", "msg_parent")
	now := time.Now().UTC()
	h.run(now)
	h.transcript(t, splitSession, "", splitLine("msg_parent", false, 200))
	h.run(now.Add(10 * time.Minute))
	if *h.reads != 0 {
		t.Fatal("a pass ran again within the hour")
	}
	h.run(now.Add(2 * time.Hour))
	if priced, _ := h.priced(t); *h.reads != 1 || priced != 1 {
		t.Fatalf("a transcript that appeared later was not read: %d reads, %d priced", *h.reads, priced)
	}
}

func TestCacheSplitRecoveryLeavesMissingTranscriptsUnpriced(t *testing.T) {
	h := newSplitHome(t, true)
	h.record(t, "gone", splitSession, "", "msg_gone")
	h.record(t, "child", splitSession, splitAgent, "msg_child")
	h.transcript(t, splitSession, "", splitLine("msg_other", false, 200))
	h.run(time.Now().UTC())
	if priced, unpriced := h.priced(t); priced != 0 || unpriced != 2 {
		t.Fatalf("priced %d unpriced %d", priced, unpriced)
	}
	// The subagent's file is absent: its parent's file is never read for it.
	if *h.reads != 1 {
		t.Fatalf("read %d transcripts, want only the parent's", *h.reads)
	}
	if cacheSplitSpawnDue(h.home) {
		t.Fatal("an unrecoverable call keeps asking for a worker")
	}
}

func TestCacheSplitRecoveryWaitsForAPriceList(t *testing.T) {
	h := newSplitHome(t, false)
	h.transcript(t, splitSession, "", splitLine("msg_parent", false, 200))
	h.record(t, "parent", splitSession, "", "msg_parent")
	seq := h.sequence(t)
	now := time.Now().UTC()
	h.run(now)
	if *h.reads != 0 || h.sequence(t) != seq {
		t.Fatalf("without a stored list: %d reads, sequence %d -> %d", *h.reads, seq, h.sequence(t))
	}
	if cacheSplitSpawnDue(h.home) {
		t.Fatal("a missing price list keeps asking for a worker")
	}
	addFixtureList(t, h.store)
	h.run(now.Add(2 * time.Hour))
	if priced, _ := h.priced(t); priced != 1 {
		t.Fatalf("priced %d once a list was stored", priced)
	}
}

func TestCacheSplitRecoveryIsBoundedPerPass(t *testing.T) {
	h := newSplitHome(t, true)
	for i := range cacheSplitMaxFiles + 2 {
		session := fmt.Sprintf("071e4d3d-80a4-4def-85f4-%012d", i)
		native := fmt.Sprintf("msg_%d", i)
		h.transcript(t, session, "", splitLine(native, false, 200))
		h.record(t, "call-"+native, session, "", native)
	}
	if !cacheSplitSpawnDue(h.home) {
		t.Fatal("a ledger never checked does not ask for a worker")
	}
	now := time.Now().UTC()
	h.run(now)
	if *h.reads != cacheSplitMaxFiles || !cacheSplitSpawnDue(h.home) {
		t.Fatalf("first pass read %d, spawn due %v", *h.reads, cacheSplitSpawnDue(h.home))
	}
	h.run(now.Add(time.Minute))
	if priced, _ := h.priced(t); *h.reads != cacheSplitMaxFiles+2 || priced != cacheSplitMaxFiles+2 || cacheSplitSpawnDue(h.home) {
		t.Fatalf("second pass: %d reads, %d priced, spawn due %v", *h.reads, priced, cacheSplitSpawnDue(h.home))
	}
}

// A transcript read while the list in use could not price its call is read
// again once a list with different prices is stored.
func TestCacheSplitRecoveryRereadsAfterAPriceChange(t *testing.T) {
	h := newSplitHome(t, false)
	without := strings.Replace(string(priceFixture(t)), `"id": "claude-opus-5-5"`, `"id": "claude-opus-5-5-unlisted"`, 1)
	rates, _, err := finops.ParseLLMPrices([]byte(without), time.Now().UTC().Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.store.AddPriceList(rates); err != nil {
		t.Fatal(err)
	}
	h.transcript(t, splitSession, "", splitLine("msg_parent", false, 200))
	h.record(t, "parent", splitSession, "", "msg_parent")
	now := time.Now().UTC()
	h.run(now)
	if priced, _ := h.priced(t); *h.reads != 1 || priced != 0 {
		t.Fatalf("fixture: %d reads, %d priced", *h.reads, priced)
	}
	h.run(now.Add(2 * time.Hour))
	if *h.reads != 1 {
		t.Fatal("re-read with the same prices")
	}
	addFixtureList(t, h.store)
	h.run(now.Add(4 * time.Hour))
	if priced, _ := h.priced(t); *h.reads != 2 || priced != 1 {
		t.Fatalf("after a price change: %d reads, %d priced", *h.reads, priced)
	}
}

func TestCacheSplitRecoveryRunsAfterTheClockGoesBack(t *testing.T) {
	h := newSplitHome(t, true)
	h.record(t, "parent", splitSession, "", "msg_parent")
	now := time.Now().UTC()
	h.run(now)
	h.transcript(t, splitSession, "", splitLine("msg_parent", false, 200))
	h.run(now.Add(-time.Hour))
	if priced, _ := h.priced(t); priced != 1 {
		t.Fatal("a check stamped in the future held recovery back")
	}
}
