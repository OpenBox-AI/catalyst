package finops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

var (
	ledgerNow  = time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	twoDaysAgo = time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	yesterday  = time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
)

// downloadedList parses the fixture after applying edits, as fetched at the given time.
func downloadedList(t *testing.T, at time.Time, edits ...string) []Rate {
	t.Helper()
	body := fixturePrices(t)
	for i := 0; i+1 < len(edits); i += 2 {
		if !bytes.Contains(body, []byte(edits[i])) {
			t.Fatalf("fixture has no %q", edits[i])
		}
		body = bytes.Replace(body, []byte(edits[i]), []byte(edits[i+1]), 1)
	}
	rates, _, err := ParseLLMPrices(body, at)
	if err != nil {
		t.Fatal(err)
	}
	return rates
}

// unpackaged renames Haiku 5.5 in the downloaded fixture to a model the
// packaged snapshot does not list, for tests about usage only a download can
// price; unpackagedModel is its id in a recorded call.
var unpackaged = []string{`"claude-haiku-5.5"`, `"claude-haiku-9.9"`, `"claude-haiku-5.5-100k"`, `"claude-haiku-9.9-100k"`}

const unpackagedModel = "claude-haiku-9-9"

func withUnpackaged(edits ...string) []string {
	return append(append([]string{}, unpackaged...), edits...)
}

func call(epoch uint64, id, model string, at time.Time) Observation {
	o := observation(epoch, id)
	o.Model, o.SourceTime = model, at
	o.Raw = Tokens{Input: Ptr(10), Output: Ptr(2), CacheRead: Ptr(0), CacheWrite: Ptr(0)}
	return o
}

func workItem(t *testing.T, s *Store, op string, ids ...string) string {
	t.Helper()
	cur, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Mutate(Mutation{OperationID: op, Epoch: cur.Epoch, ExpectedRevision: cur.Revision, Action: "create", Project: "project", Title: title(op), ObservationIDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	return r.WorkItemID
}

// receiptBytes is the receipt as the desktop app reads it, minus the ledger
// position, which moves on every write by design.
func receiptBytes(t *testing.T, s *Store, item string) []byte {
	t.Helper()
	r, err := s.Receipt(Query{WorkItemID: item})
	if err != nil {
		t.Fatal(err)
	}
	r.Sequence, r.Revision = 0, 0
	r.Summary.Sequence, r.Summary.Revision = 0, 0
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func estimateOf(t *testing.T, s *Store, id string) *Money {
	t.Helper()
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	o, ok := st.Observations[id]
	if !ok {
		t.Fatalf("no observation %s", id)
	}
	return o.Estimate
}

func TestStoredEstimateSurvivesNewSnapshot(t *testing.T) {
	s, status := enabledStore(t)
	s.now = func() time.Time { return ledgerNow }
	if err := s.Record(call(status.Epoch, "earlier-call", "claude-opus-5-5", twoDaysAgo)); err != nil {
		t.Fatal(err)
	}
	earlier := workItem(t, s, "earlier-work", "earlier-call")
	before := receiptBytes(t, s, earlier)
	if !bytes.Contains(before, []byte(`"rate_version":"llm-prices-20261127-`)) {
		t.Fatalf("fixture premise: the earlier call should be priced by the packaged list: %s", before)
	}
	cheaper := downloadedList(t, ledgerNow, `"input": 4, "output": 20`, `"input": 3, "output": 20`)
	stored, priced, err := s.AddPriceList(cheaper)
	if err != nil || !stored || priced != 0 {
		t.Fatalf("stored=%v priced=%d err=%v", stored, priced, err)
	}
	if after := receiptBytes(t, s, earlier); !bytes.Equal(before, after) {
		t.Fatalf("a stored receipt changed after a price update:\nbefore %s\nafter  %s", before, after)
	}
	if err := s.Record(call(status.Epoch, "later-call", "claude-opus-5-5", yesterday)); err != nil {
		t.Fatal(err)
	}
	got := estimateOf(t, s, "later-call")
	if got == nil || got.RateVersion != cheaper[0].Version || got.Nanos != 10*3000+2*20000 {
		t.Fatalf("new usage not priced by the new list: %+v", got)
	}
}

func TestRewrittenHistoryNeverReprices(t *testing.T) {
	s, status := enabledStore(t)
	s.now = func() time.Time { return ledgerNow }
	for _, o := range []Observation{call(status.Epoch, "opus-call", "claude-opus-5-5", twoDaysAgo), call(status.Epoch, "haiku-call", unpackagedModel, twoDaysAgo)} {
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	if estimateOf(t, s, "haiku-call") != nil {
		t.Fatal("fixture premise: the packaged snapshot does not price the renamed Haiku")
	}
	first := downloadedList(t, ledgerNow.Add(-time.Hour), unpackaged...)
	if stored, priced, err := s.AddPriceList(first); err != nil || !stored || priced != 1 {
		t.Fatalf("first list: stored=%v priced=%d err=%v", stored, priced, err)
	}
	opus, haiku := *estimateOf(t, s, "opus-call"), *estimateOf(t, s, "haiku-call")
	if haiku.RateVersion != first[0].Version || haiku.Nanos != 10*100+2*500 {
		t.Fatalf("haiku backfilled wrong: %+v", haiku)
	}
	rewritten := downloadedList(t, ledgerNow, withUnpackaged(`"input": 0.1, "output": 0.5`, `"input": 0.2, "output": 0.5`, `"input": 4, "output": 20`, `"input": 3, "output": 20`)...)
	if stored, priced, err := s.AddPriceList(rewritten); err != nil || !stored || priced != 0 {
		t.Fatalf("rewritten list: stored=%v priced=%d err=%v", stored, priced, err)
	}
	if !reflect.DeepEqual(*estimateOf(t, s, "opus-call"), opus) || !reflect.DeepEqual(*estimateOf(t, s, "haiku-call"), haiku) {
		t.Fatal("a rewritten past price changed a stored estimate")
	}
}

func TestBackfillPricesOnlyUnpricedOnce(t *testing.T) {
	home := t.TempDir()
	s, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC) }
	status, _ := s.Status()
	yes := true
	if status, err = s.Configure(SettingsRequest{OperationID: "enable", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &yes}); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return ledgerNow }
	if err := s.Record(call(status.Epoch, "haiku-call", unpackagedModel, twoDaysAgo)); err != nil {
		t.Fatal(err)
	}
	list := downloadedList(t, ledgerNow, unpackaged...)
	if stored, priced, err := s.AddPriceList(list); err != nil || !stored || priced != 1 {
		t.Fatalf("first: stored=%v priced=%d err=%v", stored, priced, err)
	}
	backfilled := *estimateOf(t, s, "haiku-call")
	again := downloadedList(t, ledgerNow.Add(24*time.Hour), unpackaged...)
	if stored, priced, err := s.AddPriceList(again); err != nil || stored || priced != 0 {
		t.Fatalf("unchanged list stored again: stored=%v priced=%d err=%v", stored, priced, err)
	}
	if err := s.Maintain(ledgerNow); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	reopened.now = s.now
	if got := estimateOf(t, reopened, "haiku-call"); got == nil || !reflect.DeepEqual(*got, backfilled) {
		t.Fatalf("backfilled estimate lost across maintenance and reopen: %+v", got)
	}
}

// Control keeps the newest list plus, for a model whose price changed, the
// earlier prices closed at the fetch that changed them; an unchanged model
// gains no row. Head, replay and the ledger's own copy agree.
func TestControlKeepsPriceHistoryOnlyForChangedModels(t *testing.T) {
	s, status := enabledStore(t)
	s.now = func() time.Time { return ledgerNow }
	var newest []Rate
	for i, price := range []string{"5", "6", "7"} {
		newest = downloadedList(t, ledgerNow.Add(time.Duration(i)*time.Hour), `"input": 4, "output": 20`, `"input": `+price+`, "output": 20`)
		if _, _, err := s.AddPriceList(newest); err != nil {
			t.Fatal(err)
		}
	}
	yes := true
	cur, _ := s.Status()
	if _, err := s.Configure(SettingsRequest{OperationID: "after-lists", Epoch: status.Epoch, ExpectedRevision: cur.Revision, Suggestions: &yes}); err != nil {
		t.Fatal(err)
	}
	h, err := s.loadHead()
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	for name, rates := range map[string][]Rate{"head": h.Control.Rates, "replay": st.Head.Control.Rates, "state": st.Rates} {
		packaged, current, history := 0, 0, 0
		for _, r := range rates {
			switch {
			case r.PublishedAt.IsZero():
				packaged++
			case r.Version == newest[0].Version:
				current++
			case canonicalModel(r.Model) == "claude-opus-5-5" && r.Until != nil:
				history++
			default:
				t.Fatalf("%s kept an earlier list's row for %s, whose price never changed", name, r.Model)
			}
		}
		if packaged != len(PackagedRates()) || current != len(newest) || history != 2 {
			t.Fatalf("%s: %d packaged, %d current, %d closed; want %d, %d and 2", name, packaged, current, history, len(PackagedRates()), len(newest))
		}
	}
}

func TestPriceTransactionsFitRecordCap(t *testing.T) {
	listOf := func(n int) []Rate {
		var rates []Rate
		for i := range n {
			r := Rate{Version: "llm-prices-20261118-0123456789ab", Provider: "claude-code", Model: fmt.Sprintf("claude-model-with-a-long-name-%03d", i),
				EffectiveAt: priceListFloor, Source: LLMPricesSource, Currency: "USD", PublishedAt: ledgerNow, MaxPromptTokens: Ptr(272000)}
			if i%2 == 1 {
				until := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
				r.Until = &until
			}
			r.InputNanosPerToken, r.OutputNanosPerToken = 123456, 1234567
			rates = append(rates, r)
		}
		return rates
	}
	s, _ := enabledStore(t)
	rates := listOf(300)
	if stored, _, err := s.AddPriceList(rates); err != nil || !stored {
		t.Fatalf("a 300-row list did not fit one journal record: stored=%v err=%v", stored, err)
	}
	if _, _, err := s.AddPriceList(listOf(2000)); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "2000 rows") {
		t.Fatalf("an oversized list was not refused by name: %v", err)
	}
	nanos := map[string]*Money{}
	for i := range 10000 {
		nanos[strings.Repeat("f", 56)+fmt.Sprintf("%08d", i)] = &Money{Nanos: MaxSafeInteger, CacheReadNanos: Ptr(MaxSafeInteger)}
	}
	chunks := backfillChunks(nanos)
	total := 0
	for _, c := range chunks {
		total += len(c)
		b, _ := json.Marshal(transaction{Kind: "backfill", Backfill: backfillRecord(rates[0].Version, LLMPricesSource, c)})
		if len(b) > MaxRecordBytes*3/4 {
			t.Fatalf("a backfill chunk encodes to %d bytes", len(b))
		}
	}
	if total != len(nanos) {
		t.Fatalf("chunks hold %d of %d ids", total, len(nanos))
	}
}

// A crash after the backfill but before the list leaves the list new, so the
// retry stores it; the already-filled estimate is kept, not priced twice.
func TestRetryAfterPartialWriteFinishesTheBackfill(t *testing.T) {
	s, status := enabledStore(t)
	s.now = func() time.Time { return ledgerNow }
	for _, id := range []string{"haiku-a", "haiku-b"} {
		if err := s.Record(call(status.Epoch, id, unpackagedModel, twoDaysAgo)); err != nil {
			t.Fatal(err)
		}
	}
	list := downloadedList(t, ledgerNow, unpackaged...)
	err := s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		_, err = s.append(h, transaction{Kind: "backfill", Backfill: &backfill{RateVersion: list[0].Version, Source: LLMPricesSource, Nanos: map[string]int64{"haiku-a": 1}}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, priced, err := s.AddPriceList(list)
	if err != nil || !stored || priced != 1 {
		t.Fatalf("retry: stored=%v priced=%d err=%v", stored, priced, err)
	}
	if a, b := estimateOf(t, s, "haiku-a"), estimateOf(t, s, "haiku-b"); a == nil || a.Nanos != 1 || b == nil || b.Nanos != 10*100+2*500 {
		t.Fatalf("backfill not finished exactly once: %+v %+v", a, b)
	}
}
