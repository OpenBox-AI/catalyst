package finops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The packaged prices are the bundled llm-prices snapshot read by the same
// parser as a download, so they can never disagree with llm-prices.
func TestPackagedRatesAreTheLLMPricesSnapshot(t *testing.T) {
	parsed, _, err := ParseLLMPrices(packagedSnapshot, packagedSnapshotFetched)
	if err != nil {
		t.Fatal(err)
	}
	packaged := PackagedRates()
	for i := range parsed {
		parsed[i].PublishedAt = packaged[i].PublishedAt
	}
	if !reflect.DeepEqual(parsed, packaged) {
		t.Fatal("PackagedRates differs from the parsed snapshot")
	}
	for _, r := range packaged {
		if !r.PublishedAt.IsZero() || r.Source != LLMPricesSource {
			t.Fatalf("%s/%s: published %v source %s; packaged rows carry no fetch time and name llm-prices", r.Provider, r.Model, r.PublishedAt, r.Source)
		}
		if r.CacheWriteNanosPerToken != nil {
			t.Errorf("%s/%s: a flat cache-write price would price a write of unknown duration", r.Provider, r.Model)
		}
	}
	for _, model := range []string{"claude-opus-5-5", "claude-sonnet-5-5"} {
		r := packagedRow(t, model)
		if val(r.CacheWrite5mNanosPerToken) != r.InputNanosPerToken*5/4 || val(r.CacheWrite1hNanosPerToken) != r.InputNanosPerToken*2 {
			t.Errorf("%s: 5m %d 1h %d from input %d", model, val(r.CacheWrite5mNanosPerToken), val(r.CacheWrite1hNanosPerToken), r.InputNanosPerToken)
		}
	}
	// The ledger journals a swap to these rows as one record.
	if b, err := json.Marshal(transaction{Kind: "packaged_rates", PackagedRates: compactPriceList(packaged)}); err != nil || len(b) > MaxRecordBytes-recordEnvelope {
		t.Fatalf("the packaged swap does not fit one journal record: %d bytes (%v)", len(b), err)
	}
}

func packagedRow(t *testing.T, model string) Rate {
	t.Helper()
	for _, r := range PackagedRates() {
		if r.Model == model {
			return r
		}
	}
	t.Fatalf("the snapshot has no %s row", model)
	return Rate{}
}

// useShippedRates puts the packaged rows the 2026-11-16 binary embedded,
// which had no cache-write prices, in place of the current ones, as in a
// ledger that binary made.
func useShippedRates(t *testing.T, s *Store) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "packaged-rates-2026-11-16.json"))
	if err != nil {
		t.Fatal(err)
	}
	var shipped []Rate
	if err = json.Unmarshal(b, &shipped); err != nil {
		t.Fatal(err)
	}
	err = s.withLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		// An old ledger's control holds exactly these rows.
		c := st.Head.Control
		c.Rates = shipped
		_, err = s.append(st.Head, transaction{Kind: "settings", Control: &c})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// cachedOpusCall is a Claude Code call as the transcript lane records it:
// separate cache semantics, with the 1-hour part of the cache write known.
func cachedOpusCall(epoch uint64, id string, write int64, oneHour *int64) Observation {
	o := observation(epoch, id)
	o.Model, o.Lane = "claude-opus-5-5", "transcript"
	o.Raw = Tokens{Input: Ptr(2), Output: Ptr(1642), CacheRead: Ptr(38893), CacheWrite: Ptr(write)}
	o.CacheWrite1h = oneHour
	return o
}

// Opus 5.5: $4/M input, $20/M output, $0.20/M cache read, so $5/M for the
// 5-minute and $8/M for the 1-hour cache write.
const cachedOpusCallNanos = 2*4000 + 1642*20000 + 38893*200 + 400*5000 + 600*8000

func TestPackagedRatesPriceACallWithAKnownCacheSplit(t *testing.T) {
	o, err := Normalize(cachedOpusCall(1, "split", 1000, Ptr(600)))
	if err != nil {
		t.Fatal(err)
	}
	got := Estimate(o, PackagedRates())
	if got == nil || got.Nanos != cachedOpusCallNanos || got.RateVersion != packagedRow(t, "claude-opus-5-5").Version {
		t.Fatalf("got %+v, want %d nanos", got, cachedOpusCallNanos)
	}
	unknown, err := Normalize(cachedOpusCall(1, "unknown", 1000, nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := Estimate(unknown, PackagedRates()); got != nil {
		t.Fatalf("a cache write of unknown duration was priced: %+v", got)
	}
}

func headSequence(t *testing.T, s *Store) uint64 {
	t.Helper()
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	return st.Head.Sequence
}

// A ledger with no checkpoint journals no packaged rows: on replay it takes
// them from the binary reading it, so they already look current. A call the
// older binary journaled unpriced must still be priced by maintenance, once.
// This is the shape of a real ledger created and used by the 2026-11-16 binary.
func TestMaintenancePricesCallsAnOlderBinaryLeftUnpriced(t *testing.T) {
	s, status := enabledStore(t)
	o, err := Normalize(cachedOpusCall(status.Epoch, "older", 1000, Ptr(600)))
	if err != nil {
		t.Fatal(err)
	}
	err = s.withLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		if !packagedCurrent(st.Head.Control.Rates) {
			t.Fatal("fixture premise: a ledger with no checkpoint takes the reading binary's packaged rows")
		}
		_, err = s.append(st.Head, transaction{Kind: "observations", Observations: []Observation{o}}) // as the older binary recorded it: no estimate
		return err
	})
	if err != nil || estimateOf(t, s, "older") != nil {
		t.Fatalf("fixture premise: the call starts unpriced (%v)", err)
	}
	if err := s.Maintain(s.now()); err != nil {
		t.Fatal(err)
	}
	got := estimateOf(t, s, "older")
	if got == nil || got.Nanos != cachedOpusCallNanos || got.RateVersion != packagedRow(t, "claude-opus-5-5").Version {
		t.Fatalf("after maintenance: %+v", got)
	}
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	seq := st.Head.Sequence
	if err := s.Maintain(s.now()); err != nil {
		t.Fatal(err)
	}
	if again := headSequence(t, s); again != seq {
		t.Fatalf("a second pass appended %d records", again-seq)
	}
}

// A ledger made before the packaged rows carried cache-write prices is
// repriced by the next maintenance pass, once, without changing any estimate
// it already holds.
func TestMaintenanceRepricesALedgerWithShippedRates(t *testing.T) {
	s, status := enabledStore(t)
	useShippedRates(t, s)
	plain := cachedOpusCall(status.Epoch, "plain", 0, nil)
	for _, o := range []Observation{plain, cachedOpusCall(status.Epoch, "split", 1000, Ptr(600)), cachedOpusCall(status.Epoch, "unknown", 1000, nil)} {
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	kept := estimateOf(t, s, "plain")
	if kept == nil || kept.RateVersion != "official-2026-11-16-standard-global-short-api-equivalent" || estimateOf(t, s, "split") != nil {
		t.Fatalf("fixture premise: plain %+v, split %+v", kept, estimateOf(t, s, "split"))
	}
	keptBytes, _ := json.Marshal(kept)

	if err := s.Maintain(s.now()); err != nil {
		t.Fatal(err)
	}
	got := estimateOf(t, s, "split")
	if got == nil || got.Nanos != cachedOpusCallNanos || got.RateVersion != packagedRow(t, "claude-opus-5-5").Version {
		t.Fatalf("split call after maintenance: %+v", got)
	}
	if e := estimateOf(t, s, "unknown"); e != nil {
		t.Fatalf("a cache write of unknown duration was priced: %+v", e)
	}
	if after, _ := json.Marshal(estimateOf(t, s, "plain")); string(after) != string(keptBytes) {
		t.Fatalf("an existing estimate changed:\nbefore %s\nafter  %s", keptBytes, after)
	}
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	if !packagedCurrent(st.Head.Control.Rates) || !packagedCurrent(st.Rates) {
		t.Fatalf("packaged rows not swapped: %+v", st.Head.Control.Rates)
	}
	seq := headSequence(t, s)
	if err := s.Maintain(s.now()); err != nil {
		t.Fatal(err)
	}
	if again := headSequence(t, s); again != seq {
		t.Fatalf("a second pass appended %d records", again-seq)
	}
	replayed, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	if e := estimateOf(t, replayed, "split"); e == nil || e.Nanos != got.Nanos {
		t.Fatalf("replay changed the estimate: %+v vs %+v", e, got)
	}
}

// The swap replaces only the packaged rows: the downloaded list in use stays,
// and still takes precedence for the models it prices.
func TestPackagedSwapKeepsTheDownloadedList(t *testing.T) {
	s, status := enabledStore(t)
	useShippedRates(t, s)
	if _, _, err := s.AddPriceList(downloadedList(t, s.now())); err != nil {
		t.Fatal(err)
	}
	before, err := s.PriceListInUse()
	if err != nil || before.Version == "" {
		t.Fatalf("no list stored: %+v %v", before, err)
	}
	if err := s.Maintain(s.now()); err != nil {
		t.Fatal(err)
	}
	after, err := s.PriceListInUse()
	// Maintenance may prune its rows that closed before retention; the list stays.
	if err != nil || after.Version != before.Version || after.Rows == 0 {
		t.Fatalf("downloaded list changed: %+v -> %+v (%v)", before, after, err)
	}
	if err := s.Record(cachedOpusCall(status.Epoch, "later", 1000, Ptr(600))); err != nil {
		t.Fatal(err)
	}
	if e := estimateOf(t, s, "later"); e == nil || e.Source != LLMPricesSource {
		t.Fatalf("the downloaded list lost precedence: %+v", e)
	}
}
