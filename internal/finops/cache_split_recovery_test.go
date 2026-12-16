package finops

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Calls recorded before Claude Code's cache split was kept are unpriced:
// Anthropic prices the 5-minute and the 1-hour cache differently and the
// downloaded list has no flat cache-write price. The transcript still holds
// the split, so it is recovered from there and nothing is assumed.

func legacyCall(epoch uint64, id, native string) Observation {
	o := splitCall(300, nil)
	o.ID, o.CanonicalID, o.Epoch, o.Project, o.SessionID, o.NativeID = id, id, epoch, "project", "session", native
	o.SourceID, o.Lane, o.Granularity, o.Purpose, o.Evidence = "native", "hook", "call", "coding", "metadata_only"
	o.Raw, o.Tokens = o.Tokens, Tokens{}
	return o
}

// transcriptCall is one assistant line as the Claude Code parser reads it.
func transcriptCall(native string, write int64, oneHour *int64) Observation {
	o := splitCall(write, oneHour)
	o.NativeID = native
	o.Raw, o.Tokens = o.Tokens, Tokens{}
	return o
}

func splitStore(t *testing.T) (*Store, Status) {
	t.Helper()
	s, status := enabledStore(t)
	s.now = func() time.Time { return splitAt }
	return s, status
}

func recordAll(t *testing.T, s *Store, obs ...Observation) {
	t.Helper()
	for _, o := range obs {
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
}

func observationOf(t *testing.T, s *Store, id string) Observation {
	t.Helper()
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	o, ok := st.Observations[id]
	if !ok {
		t.Fatalf("no observation %s", id)
	}
	return o
}

func sequenceOf(t *testing.T, s *Store) uint64 {
	t.Helper()
	status, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	return status.Sequence
}

func callsOf(t *testing.T, s *Store, epoch uint64) []CacheSplitCall {
	t.Helper()
	sources, err := s.CacheSplitCandidates(epoch, "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	var calls []CacheSplitCall
	for _, src := range sources {
		calls = append(calls, src.Calls...)
	}
	return calls
}

func TestRecoveredCacheSplitPricesAnOldCall(t *testing.T) {
	s, status := splitStore(t)
	recordAll(t, s, legacyCall(status.Epoch, "old", "msg_old"))
	rates := downloadedList(t, splitAt)
	if _, priced, err := s.AddPriceList(rates); err != nil || priced != 0 {
		t.Fatalf("backfill priced %d (%v) a call with no split", priced, err)
	}
	sources, err := s.CacheSplitCandidates(status.Epoch, "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 || sources[0].SessionID != "session" || sources[0].AgentID != "" || len(sources[0].Calls) != 1 {
		t.Fatalf("candidates %+v", sources)
	}
	splits := MatchCacheSplits(sources[0].Calls, []Observation{transcriptCall("msg_old", 300, Ptr(200))})
	if len(splits) != 1 || splits[0].ObservationID != "old" || splits[0].OneHour != 200 {
		t.Fatalf("splits %+v", splits)
	}
	priced, err := s.ApplyCacheSplits(status.Epoch, splits)
	if err != nil || priced != 1 {
		t.Fatalf("priced %d (%v)", priced, err)
	}
	got := observationOf(t, s, "old")
	if got.CacheWrite1h == nil || *got.CacheWrite1h != 200 {
		t.Fatalf("split not stored: %v", got.CacheWrite1h)
	}
	want := got
	want.Estimate = nil
	expected := Estimate(want, replaceRates(PackagedRates(), rates, true))
	if expected == nil || got.Estimate == nil || !reflect.DeepEqual(*got.Estimate, *expected) {
		t.Fatalf("estimate %+v, want %+v", got.Estimate, expected)
	}
	if got.Estimate.RateVersion != rates[0].Version {
		t.Fatalf("priced with %q, not the stored list", got.Estimate.RateVersion)
	}
	if left := callsOf(t, s, status.Epoch); len(left) != 0 {
		t.Fatalf("a recovered call is still a candidate: %+v", left)
	}
}

func TestCacheSplitMatchesOnlyAnIdenticalCall(t *testing.T) {
	call := CacheSplitCall{ObservationID: "old", NativeID: "msg", Model: "claude-opus-5-5", Tokens: transcriptCall("msg", 300, nil).Raw}
	otherModel := transcriptCall("msg", 300, Ptr(200))
	otherModel.Model = "claude-fable-5-2"
	moreOutput := transcriptCall("msg", 300, Ptr(200))
	moreOutput.Raw.Output = Ptr(9999)
	cases := []struct {
		name       string
		transcript []Observation
		want       int64 // -1: skipped
	}{
		{"exact", []Observation{transcriptCall("msg", 300, Ptr(200))}, 200},
		{"split does not sum to the cache write", []Observation{transcriptCall("msg", 300, nil)}, -1},
		{"different tokens", []Observation{transcriptCall("msg", 301, Ptr(200))}, -1},
		{"different model", []Observation{otherModel}, -1},
		{"different message", []Observation{transcriptCall("other", 300, Ptr(200))}, -1},
		{"repeated id, different counts only", []Observation{moreOutput, transcriptCall("msg", 299, Ptr(1))}, -1},
		{"repeated id, same counts, different splits", []Observation{transcriptCall("msg", 300, Ptr(200)), transcriptCall("msg", 300, Ptr(100))}, -1},
		{"repeated id, one copy without a split", []Observation{transcriptCall("msg", 300, Ptr(200)), transcriptCall("msg", 300, nil)}, -1},
		{"repeated id, same counts and split", []Observation{transcriptCall("msg", 300, Ptr(200)), transcriptCall("msg", 300, Ptr(200))}, 200},
		{"repeated id, the other copy has other counts", []Observation{moreOutput, transcriptCall("msg", 300, Ptr(200))}, 200},
	}
	for _, c := range cases {
		splits := MatchCacheSplits([]CacheSplitCall{call}, c.transcript)
		switch {
		case c.want < 0 && len(splits) != 0:
			t.Errorf("%s: matched %+v", c.name, splits)
		case c.want >= 0 && (len(splits) != 1 || splits[0].OneHour != c.want):
			t.Errorf("%s: splits %+v, want %d", c.name, splits, c.want)
		}
	}
	missingID := call
	missingID.NativeID = ""
	if splits := MatchCacheSplits([]CacheSplitCall{missingID}, []Observation{transcriptCall("", 300, Ptr(200))}); len(splits) != 0 {
		t.Fatalf("a call without a message id matched %+v", splits)
	}
}

func TestApplyingCacheSplitsTwiceAppendsNothing(t *testing.T) {
	s, status := splitStore(t)
	recordAll(t, s, legacyCall(status.Epoch, "old", "msg_old"))
	if _, _, err := s.AddPriceList(downloadedList(t, splitAt)); err != nil {
		t.Fatal(err)
	}
	splits := []CacheSplit{{ObservationID: "old", OneHour: 200}}
	if priced, err := s.ApplyCacheSplits(status.Epoch, splits); err != nil || priced != 1 {
		t.Fatalf("priced %d (%v)", priced, err)
	}
	before := sequenceOf(t, s)
	if priced, err := s.ApplyCacheSplits(status.Epoch, splits); err != nil || priced != 0 {
		t.Fatalf("second apply priced %d (%v)", priced, err)
	}
	if after := sequenceOf(t, s); after != before {
		t.Fatalf("second apply appended: sequence %d -> %d", before, after)
	}
}

func TestCacheSplitReplayReproducesState(t *testing.T) {
	s, status := splitStore(t)
	recordAll(t, s, legacyCall(status.Epoch, "a", "msg_a"), legacyCall(status.Epoch, "b", "msg_b"))
	if _, _, err := s.AddPriceList(downloadedList(t, splitAt)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyCacheSplits(status.Epoch, []CacheSplit{{ObservationID: "a", OneHour: 200}, {ObservationID: "b", OneHour: 0}}); err != nil {
		t.Fatal(err)
	}
	first, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	second, err := reopened.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(first.Observations)
	b, _ := json.Marshal(second.Observations)
	if string(a) != string(b) {
		t.Fatalf("replay differs:\n%s\n%s", a, b)
	}
	// Applying the journaled transaction again changes nothing.
	tx := transaction{Kind: "cache_split", CacheSplit: &cacheSplit{RateVersion: "other", Source: "https://example.test", Calls: map[string]splitEntry{"a": {OneHour: 1, Nanos: 1}, "b": {OneHour: 300, Nanos: 1}}}}
	apply(&second, tx)
	if !reflect.DeepEqual(first.Observations, second.Observations) {
		t.Fatal("a replayed cache split rewrote a recovered call")
	}
}

func TestCacheSplitLeavesPricedAndSplitCallsAlone(t *testing.T) {
	s, status := splitStore(t)
	flat := Rate{Version: "flat-test", Provider: "anthropic", Model: "claude-flat-test", EffectiveAt: splitAt.Add(-time.Hour), Source: "https://example.test", Currency: "USD", InputNanosPerToken: 1, OutputNanosPerToken: 1, CacheReadNanosPerToken: Ptr(1)}
	flat.CacheWriteNanosPerToken = Ptr(1)
	if err := s.AddRates([]Rate{flat}); err != nil {
		t.Fatal(err)
	}
	priced := legacyCall(status.Epoch, "priced", "msg_priced")
	priced.Model = "claude-flat-test"
	split := legacyCall(status.Epoch, "split", "msg_split")
	split.CacheWrite1h = Ptr(100)
	split.Model = "claude-unlisted-test"
	recordAll(t, s, priced, split)
	if _, _, err := s.AddPriceList(downloadedList(t, splitAt)); err != nil {
		t.Fatal(err)
	}
	beforePriced, beforeSplit := observationOf(t, s, "priced"), observationOf(t, s, "split")
	if beforePriced.Estimate == nil || beforeSplit.CacheWrite1h == nil {
		t.Fatal("fixture: want one priced call and one call with a split")
	}
	if calls := callsOf(t, s, status.Epoch); len(calls) != 0 {
		t.Fatalf("candidates %+v", calls)
	}
	seq := sequenceOf(t, s)
	if n, err := s.ApplyCacheSplits(status.Epoch, []CacheSplit{{ObservationID: "priced", OneHour: 300}, {ObservationID: "split", OneHour: 0}, {ObservationID: "absent", OneHour: 0}}); err != nil || n != 0 {
		t.Fatalf("priced %d (%v)", n, err)
	}
	if sequenceOf(t, s) != seq {
		t.Fatal("journaled a split for calls that needed none")
	}
	if !reflect.DeepEqual(observationOf(t, s, "priced"), beforePriced) || !reflect.DeepEqual(observationOf(t, s, "split"), beforeSplit) {
		t.Fatal("an existing estimate or split changed")
	}
}

func TestCacheSplitNeedsAStoredPriceList(t *testing.T) {
	s, status := splitStore(t)
	recordAll(t, s, legacyCall(status.Epoch, "old", "msg_old"))
	seq := sequenceOf(t, s)
	if n, err := s.ApplyCacheSplits(status.Epoch, []CacheSplit{{ObservationID: "old", OneHour: 200}}); err != nil || n != 0 {
		t.Fatalf("priced %d (%v) with only the packaged prices", n, err)
	}
	if sequenceOf(t, s) != seq {
		t.Fatal("journaled a split without a stored price list")
	}
	if o := observationOf(t, s, "old"); o.CacheWrite1h != nil || o.Estimate != nil {
		t.Fatalf("observation changed: %+v", o)
	}
}

func TestCacheSplitRefusesAnImpossibleSplit(t *testing.T) {
	s, status := splitStore(t)
	recordAll(t, s, legacyCall(status.Epoch, "old", "msg_old"))
	if _, _, err := s.AddPriceList(downloadedList(t, splitAt)); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ApplyCacheSplits(status.Epoch, []CacheSplit{{ObservationID: "old", OneHour: 301}, {ObservationID: "old", OneHour: -1}}); err != nil || n != 0 {
		t.Fatalf("priced %d (%v)", n, err)
	}
	if _, err := s.ApplyCacheSplits(status.Epoch+1, nil); err == nil {
		t.Fatal("a stale epoch was accepted")
	}
}

func TestCacheSplitCandidatesSkipRetiredAndOtherCalls(t *testing.T) {
	s, status := splitStore(t)
	child := legacyCall(status.Epoch, "child", "msg_child")
	child.ParentID = "agent1"
	codex := legacyCall(status.Epoch, "codex", "msg_codex")
	codex.Provider = "codex"
	none := legacyCall(status.Epoch, "nowrite", "msg_none")
	none.Raw.CacheWrite = Ptr(0)
	recordAll(t, s, legacyCall(status.Epoch, "parent", "msg_parent"), child, codex, none)
	s.now = func() time.Time { return splitAt.AddDate(0, 0, 3) }
	sources, err := s.CacheSplitCandidates(status.Epoch, "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 2 || sources[0].AgentID != "" || sources[1].AgentID != "agent1" || sources[0].Calls[0].ObservationID != "parent" || sources[1].Calls[0].ObservationID != "child" {
		t.Fatalf("candidates %+v", sources)
	}
	s.now = func() time.Time { return splitAt.AddDate(0, 0, DefaultRetentionDays+1) }
	if sources, err = s.CacheSplitCandidates(status.Epoch, "claude-code"); err != nil || len(sources) != 0 {
		t.Fatalf("calls past retention are candidates: %+v (%v)", sources, err)
	}
}

func TestCacheSplitRecordsStayInsideTheJournalBound(t *testing.T) {
	calls := map[string]splitEntry{}
	for i := range 10000 {
		calls[fmt.Sprintf("%064d", i)] = splitEntry{OneHour: MaxSafeInteger, Nanos: MaxSafeInteger, CacheRead: Ptr(MaxSafeInteger)}
	}
	total := 0
	for _, c := range splitChunks(calls) {
		total += len(c)
		b, _ := json.Marshal(transaction{Kind: "cache_split", CacheSplit: &cacheSplit{RateVersion: strings.Repeat("v", 64), Source: LLMPricesSource, Calls: c}})
		if len(b) > MaxRecordBytes*3/4 {
			t.Fatalf("a cache split chunk encodes to %d bytes", len(b))
		}
	}
	if total != len(calls) {
		t.Fatalf("chunks hold %d of %d ids", total, len(calls))
	}
}

// A recovered split, a zero one included, survives the checkpoint that folds
// expired usage, and a later price list's backfill leaves its estimate alone.
func TestCacheSplitSurvivesMaintenanceAndBackfill(t *testing.T) {
	s, status := splitStore(t)
	stale := legacyCall(status.Epoch, "stale", "msg_stale")
	stale.SourceTime = time.Date(2026, 11, 16, 1, 0, 0, 0, time.UTC)
	recordAll(t, s, stale, legacyCall(status.Epoch, "old", "msg_old"))
	if _, _, err := s.AddPriceList(downloadedList(t, splitAt)); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ApplyCacheSplits(status.Epoch, []CacheSplit{{ObservationID: "old", OneHour: 0}}); err != nil || n != 1 {
		t.Fatalf("priced %d (%v)", n, err)
	}
	before := observationOf(t, s, "old")
	later := time.Date(2026, 11, 23, 6, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return later }
	if err := s.Maintain(later); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	reopened.now = s.now
	st, err := reopened.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, kept := st.Observations["stale"]; kept {
		t.Fatal("fixture: maintenance folded nothing")
	}
	if got := st.Observations["old"]; !reflect.DeepEqual(got, before) || got.CacheWrite1h == nil || *got.CacheWrite1h != 0 {
		t.Fatalf("after maintenance %+v, want %+v", got, before)
	}
	if _, _, err := reopened.AddPriceList(downloadedList(t, later, `"input": 4,`, `"input": 5,`)); err != nil {
		t.Fatal(err)
	}
	if got := observationOf(t, reopened, "old"); !reflect.DeepEqual(got.Estimate, before.Estimate) {
		t.Fatalf("a later backfill changed the estimate: %+v", got.Estimate)
	}
}
