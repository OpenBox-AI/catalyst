package sink

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

var _ Sink = Local{}

// record is a valid hook finding; i makes its request id and fingerprint
// unique, and pad lengthens the line so interleaved writes would show.
func record(ref string, i int) store.Record {
	fp := fmt.Sprintf("%064x", i+1)
	req := fmt.Sprintf("%016x", i+1)
	rule := "dangerous_commands/curl-pipe-shell"
	return store.Record{
		V: store.RecordVersion, TS: time.Now().UTC(), SessionRef: ref, Provider: "claude-code", RequestID: req,
		DedupeKey: store.DedupeKey(ref, rule, fp),
		Safety: map[string]any{
			"finding_id": store.FindingID(ref, "hook", rule, fp, req), "rule_id": rule, "corpus_version": "builtin-1",
			"category": "excessive-autonomy", "severity": "high", "checkpoint": "tool_call", "mode": "monitor",
			"outcome": "watched", "truncated": false, "source": "hook", "fingerprint": fp, "key_id": "630dcd2966c43366",
			"path": strings.Repeat("p", 120),
		},
	}
}

func TestLocalAppendsRecords(t *testing.T) {
	dir := t.TempDir()
	s := Local{Dir: dir}
	if err := s.Record(context.Background(), "sess-1", []store.Record{record("sess-1", 0), record("sess-1", 1)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(context.Background(), "sess-1", []store.Record{record("sess-1", 2)}); err != nil {
		t.Fatal(err)
	}
	got, err := store.ReadAll(dir, time.Time{})
	if err != nil || len(got) != 3 {
		t.Fatalf("ReadAll = %d records, %v; want 3", len(got), err)
	}
	if err := s.Record(context.Background(), "sess-1", nil); err != nil {
		t.Fatalf("an empty batch = %v, want nil", err)
	}
}

func TestLocalRefusesInvalidInput(t *testing.T) {
	s := Local{Dir: t.TempDir()}
	if err := s.Record(context.Background(), "../x", []store.Record{record("../x", 0)}); err == nil {
		t.Fatal("a non-canonical session ref was written")
	}
	if err := s.Record(context.Background(), "sess-1", []store.Record{record("sess-2", 0)}); err == nil {
		t.Fatal("a record of another session was written")
	}
	if err := (Local{}).Record(context.Background(), "sess-1", []store.Record{record("sess-1", 0)}); err == nil {
		t.Fatal("a sink with no directory wrote")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Record(ctx, "sess-1", []store.Record{record("sess-1", 0)}); err == nil {
		t.Fatal("a cancelled context still wrote")
	}
}

func TestLocalConcurrentWritersDoNotInterleave(t *testing.T) {
	dir := t.TempDir()
	const writers, each = 8, 25
	var wg sync.WaitGroup
	errs := make(chan error, writers*each)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			s := Local{Dir: dir}
			for i := 0; i < each; i++ {
				n := w*each + i
				if err := s.Record(context.Background(), "shared", []store.Record{record("shared", n)}); err != nil {
					errs <- err
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	f, err := os.Open(store.FindingsFile(dir, "shared"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lines := 0
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var rec store.Record
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("line %d is not one record: %v: %q", lines+1, err, sc.Text())
		}
		if err := rec.Validate(); err != nil {
			t.Fatalf("line %d: %v", lines+1, err)
		}
		seen[rec.RequestID] = true
		lines++
	}
	if lines != writers*each || len(seen) != writers*each {
		t.Fatalf("%d lines, %d distinct records; want %d", lines, len(seen), writers*each)
	}
}
