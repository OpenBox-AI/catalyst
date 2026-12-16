package finops

import (
	"testing"
	"time"
)

func TestSessionReceiptRetainsBothDaysWhileSummaryUsesLocalMidnight(t *testing.T) {
	s, status := enabledStore(t)
	local, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		t.Fatal(err)
	}
	midnight := time.Date(2026, 11, 17, 0, 0, 0, 0, local)
	previous := midnight.AddDate(0, 0, -1)
	next := midnight.AddDate(0, 0, 1)
	ref := sessionToken("a")
	ids := []string{"before-midnight", "at-midnight", "after-midnight"}
	for _, entry := range []struct {
		id, session string
		at          time.Time
		tokens      int64
	}{
		{ids[0], ref, midnight.Add(-time.Second), 100},
		{ids[1], ref, midnight, 20},
		{ids[2], ref, midnight.Add(5 * time.Minute), 30},
		{"other-session", sessionToken("b"), midnight.Add(5 * time.Minute), 900},
		{"next-day", sessionToken("b"), next, 700},
	} {
		o := observation(status.Epoch, entry.id)
		o.SessionRef = entry.session
		o.SourceTime = entry.at
		o.Raw = Tokens{Input: Ptr(entry.tokens), Output: Ptr(0), CacheRead: Ptr(0), CacheWrite: Ptr(0)}
		s.now = func() time.Time { return entry.at }
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	created, err := s.Mutate(Mutation{OperationID: "name-midnight-work", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Provider: "claude-code", SessionRef: ref, Title: title("README summary"), ObservationIDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	assertTotals := func(label string, got Totals, units int, tokens int64) {
		t.Helper()
		if got.Units != units || got.Tokens.Total == nil || *got.Tokens.Total != tokens {
			t.Fatalf("%s: got %+v, want %d units and %d tokens", label, got, units, tokens)
		}
	}
	check := func() {
		t.Helper()
		for _, day := range []struct {
			name       string
			start, end time.Time
			units      int
			tokens     int64
		}{
			{"yesterday", previous, midnight, 1, 100},
			{"today", midnight, next, 3, 950},
		} {
			summary, err := s.Summary(Query{Start: &day.start, End: &day.end})
			if err != nil {
				t.Fatal(err)
			}
			assertTotals(day.name, summary.Coding, day.units, day.tokens)
		}
		receipt, err := s.Receipt(Query{SessionRef: ref})
		if err != nil {
			t.Fatal(err)
		}
		assertTotals("whole-session receipt", receipt.Summary.Coding, 3, 150)
		if receipt.Total != 3 {
			t.Fatalf("receipt has %d units, want all three session units", receipt.Total)
		}
		items, err := s.Items(Query{SessionRef: ref})
		if err != nil || items.Total != 1 || items.Items[0].ID != created.WorkItemID {
			t.Fatalf("session work: %+v, error %v", items, err)
		}
		assertTotals("named session work", items.Items[0].Totals, 3, 150)
	}
	check()
	if err := s.Rebuild(); err != nil {
		t.Fatal(err)
	}
	check()
}
