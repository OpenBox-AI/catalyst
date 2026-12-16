package finops

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// This opt-in scenario writes real journal records, then exercises the public
// APIs. It avoids making ordinary correctness runs allocate 100k observations.
func TestPerformance100k(t *testing.T) {
	if os.Getenv("FINOPS_PERFORMANCE") != "1" {
		t.Skip("set FINOPS_PERFORMANCE=1 for measured 100k scenario")
	}
	s, status := enabledStore(t)
	var h head
	err := s.withLock(func() error { var e error; h, e = s.loadHead(); return e })
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(s.dir, "journal.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	for batch := 0; batch < 4000; batch++ {
		obs := make([]Observation, 25)
		for i := range obs {
			o := observation(status.Epoch, fmt.Sprintf("unit-%06d", batch*25+i))
			o.ObservedAt = o.SourceTime
			o.SessionID = fmt.Sprintf("session-%d", i%5)
			o, _ = Normalize(o)
			obs[i] = o
		}
		tx := transaction{Kind: "observations", Observations: obs}
		data, _ := json.Marshal(tx)
		r := record{Version: Version, Sequence: h.Sequence + 1, Previous: h.Hash, Data: data}
		r.Hash = recordHash(r)
		line, _ := json.Marshal(r)
		line = append(line, '\n')
		if len(line) > MaxRecordBytes {
			t.Fatal("fixture exceeds production record bound")
		}
		if _, err = f.Write(line); err != nil {
			t.Fatal(err)
		}
		h.Sequence = r.Sequence
		h.Hash = r.Hash
	}
	if err = f.Sync(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	start := time.Now()
	if err = s.Rebuild(); err != nil {
		t.Fatal(err)
	}
	cold := time.Since(start)
	if cold >= 30*time.Second {
		t.Errorf("cold rebuild %s >=30s", cold)
	}
	var summaries, receipts, appends, enqueues, collections []time.Duration
	for i := 0; i < 10; i++ {
		start = time.Now()
		got, err := s.Summary(Query{GroupBy: "day"})
		summaries = append(summaries, time.Since(start))
		if err != nil || got.Coding.Units != 100000 {
			t.Fatalf("summary %d %v", got.Coding.Units, err)
		}
		start = time.Now()
		r, err := s.Receipt(Query{Limit: 100})
		receipts = append(receipts, time.Since(start))
		if err != nil || len(r.Units) != 100 {
			t.Fatal(err)
		}
	}
	for i := 0; i < 20; i++ {
		o := observation(status.Epoch, fmt.Sprintf("append-%d", i))
		start = time.Now()
		if err = s.Record(o); err != nil {
			t.Fatal(err)
		}
		appends = append(appends, time.Since(start))
		start = time.Now()
		if err = s.Enqueue(Job{ID: fmt.Sprintf("job-%d", i), Epoch: status.Epoch, Provider: "claude-code", Project: "project", SessionID: "session-0", CorrectionRevision: status.Revision}); err != nil {
			t.Fatal(err)
		}
		enqueues = append(enqueues, time.Since(start))
		// Measure the actual hook boundary with the maximum permitted prompt size.
		request := CollectionRequest{ID: fmt.Sprintf("collection-%d", i), Kind: "prompt", Epoch: status.Epoch, Provider: "claude-code", SessionID: "session-0", Checkout: filepath.Dir(s.dir), Context: strings.Repeat("x", 8192), EvidencePolicy: "capture_permitted_nonprivate", ObservedAt: s.now()}
		start = time.Now()
		if err = s.EnqueueCollection(request); err != nil {
			t.Fatal(err)
		}
		collections = append(collections, time.Since(start))
	}
	p95 := func(values []time.Duration) time.Duration {
		sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
		return values[(len(values)*95-1)/100]
	}
	t.Logf("100k cold=%s warm_summary_p95=%s receipt_p95=%s append_p95=%s enqueue_p95=%s collection_8k_p95=%s", cold, p95(summaries), p95(receipts), p95(appends), p95(enqueues), p95(collections))
	if p95(summaries) >= time.Second || p95(receipts) >= time.Second {
		t.Error("warm query target exceeded")
	}
	if p95(appends) >= 25*time.Millisecond || p95(enqueues) >= 25*time.Millisecond || p95(collections) >= 25*time.Millisecond {
		t.Error("hook append/enqueue target exceeded")
	}
}
