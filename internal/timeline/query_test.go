package timeline

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func queryActivities(t *testing.T, query string) []Activity {
	t.Helper()
	b, err := NewBuilder(testScope, Options{Query: query})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 60 {
		r := toolRecord("codex", strconv.Itoa(i), strconv.Itoa(i), "result_received")
		r.Correlation.TurnID = "large-turn"
		r.OccurredAt = testTime.Add(time.Duration(i) * time.Second)
		r.TS = r.OccurredAt
		value := "ordinary input"
		if i == 55 {
			value = strings.Repeat("prefix ", 2000) + "needle-at-the-end"
		}
		field := trace.CaptureField(value, true, true)
		r.Activity.Content = map[string]trace.ContentAvailability{"input": field.Availability()}
		r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": field}}
		if err = b.Add("e"+strconv.Itoa(i), r); err != nil {
			t.Fatal(err)
		}
	}
	items, err := b.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestTimelinePaginationWholeActivitiesAndContinuedTurns(t *testing.T) {
	items := queryActivities(t, "")
	ctx := context.Background()
	first, err := Query(ctx, testScope, "snapshot", items, Filters{}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Page.Total != 60 || len(first.Items) != 25 || first.Page.NextCursor == "" || len(first.Groups) != 1 || first.Groups[0].ContinuedBefore || !first.Groups[0].ContinuedAfter {
		t.Fatalf("first page: %+v", first.Page)
	}
	second, err := Query(ctx, testScope, "snapshot", items, Filters{}, first.Page.NextCursor, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Items) != 25 || !second.Groups[0].ContinuedBefore || !second.Groups[0].ContinuedAfter {
		t.Fatal("missing continuation")
	}
	third, err := Query(ctx, testScope, "snapshot", items, Filters{}, second.Page.NextCursor, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(third.Items) != 10 || third.Page.NextCursor != "" || third.Groups[0].ContinuedAfter {
		t.Fatal("bad final page")
	}
	seen := map[string]bool{}
	for _, page := range []Result{first, second, third} {
		for _, item := range page.Items {
			if seen[item.ID] {
				t.Fatal("duplicate activity")
			}
			seen[item.ID] = true
		}
	}
	if !first.Items[0].OccurredAt.Before(second.Items[0].OccurredAt) {
		t.Fatal("turn steps not chronological")
	}
	if _, err = Query(ctx, testScope, "other-snapshot", items, Filters{}, first.Page.NextCursor, false); err == nil {
		t.Fatal("cross-snapshot cursor accepted")
	}
	if _, err = Query(ctx, testScope, "snapshot", items, Filters{Kind: "tool"}, first.Page.NextCursor, false); err == nil {
		t.Fatal("cross-filter cursor accepted")
	}
}

func pageIDs(r Result) []string {
	ids := make([]string, len(r.Items))
	for i, item := range r.Items {
		ids[i] = item.ID
	}
	return ids
}

// Reading back from the newest page visits exactly the lines a forward read
// does, in the same order, and a turn split by a page edge is marked on both
// sides of that edge.
func TestTimelineBackwardPagingFromEnd(t *testing.T) {
	ctx := context.Background()
	for _, n := range []int{0, 1, 25, 26, 51, 60} {
		records := make([]trace.Record, n)
		for i := range records {
			r := toolRecord("codex", strconv.Itoa(i), strconv.Itoa(i), "result_received")
			r.Correlation.TurnID = "turn-" + strconv.Itoa(i/7)
			r.OccurredAt = testTime.Add(time.Duration(i) * time.Second)
			r.TS = r.OccurredAt
			records[i] = r
		}
		items := projectForTest(t, records...)
		var forward []string
		for cursor := ""; ; {
			page, err := Query(ctx, testScope, "snapshot", items, Filters{}, cursor, false)
			if err != nil {
				t.Fatal(err)
			}
			forward = append(forward, pageIDs(page)...)
			if cursor = page.Page.NextCursor; cursor == "" {
				break
			}
		}
		newest, err := Query(ctx, testScope, "snapshot", items, Filters{}, "", true)
		if err != nil {
			t.Fatal(err)
		}
		if len(newest.Items) != min(25, n) || newest.Page.NextCursor != "" || newest.Page.Total != n || (newest.Page.PreviousCursor == "") != (n <= 25) {
			t.Fatalf("n=%d newest page: %d items, %+v", n, len(newest.Items), newest.Page)
		}
		backward := pageIDs(newest)
		for newer := newest; newer.Page.PreviousCursor != ""; {
			older, err := Query(ctx, testScope, "snapshot", items, Filters{}, newer.Page.PreviousCursor, false)
			if err != nil {
				t.Fatal(err)
			}
			last, first := older.Groups[len(older.Groups)-1], newer.Groups[0]
			split := last.TurnID == first.TurnID
			if last.ContinuedAfter != split || first.ContinuedBefore != split {
				t.Fatalf("n=%d: edge between %s and %s marked %v/%v", n, last.TurnID, first.TurnID, last.ContinuedAfter, first.ContinuedBefore)
			}
			backward = append(pageIDs(older), backward...)
			newer = older
		}
		if strings.Join(backward, ",") != strings.Join(forward, ",") {
			t.Fatalf("n=%d: backward read %v differs from forward %v", n, backward, forward)
		}
	}
}

func TestTimelineBackwardCursorIsValidated(t *testing.T) {
	items := queryActivities(t, "")
	ctx := context.Background()
	newest, err := Query(ctx, testScope, "snapshot", items, Filters{}, "", true)
	if err != nil || newest.Page.PreviousCursor == "" {
		t.Fatalf("newest page: %+v %v", newest.Page, err)
	}
	if _, err = Query(ctx, testScope, "snapshot", items, Filters{}, newest.Page.PreviousCursor, true); err == nil {
		t.Fatal("from-end accepted with a cursor")
	}
	if _, err = Query(ctx, testScope, "snapshot", items, Filters{Kind: "tool"}, newest.Page.PreviousCursor, false); err == nil {
		t.Fatal("cross-filter backward cursor accepted")
	}
	raw, _ := base64.RawURLEncoding.DecodeString(newest.Page.PreviousCursor)
	var both pageCursor
	if err = json.Unmarshal(raw, &both); err != nil {
		t.Fatal(err)
	}
	both.Last = both.Before
	if _, err = Query(ctx, testScope, "snapshot", items, Filters{}, both.encode(), false); err == nil {
		t.Fatal("cursor naming both directions accepted")
	}
	// A filter applies before the newest page is cut, exactly as it does forward.
	found, err := Query(ctx, testScope, "snapshot", queryActivities(t, "needle-at-the-end"), Filters{Query: "needle-at-the-end"}, "", true)
	if err != nil || len(found.Items) != 1 || found.Page.PreviousCursor != "" {
		t.Fatalf("filtered newest page: %+v %v", found.Page, err)
	}
}

func TestTimelineSearchBeyondPageAndPreview(t *testing.T) {
	query := "  NEEDLE-at-the-END  "
	items := queryActivities(t, query)
	result, err := Query(context.Background(), testScope, "snapshot", items, Filters{Query: query}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Page.Total != 1 || len(result.Items) != 1 || strings.Contains(result.Items[0].Preview, "needle-at-the-end") || !result.Items[0].PreviewTruncated {
		t.Fatalf("whole-content search missing: %+v", result.Page)
	}
	if _, err = NormalizeQuery(strings.Repeat("界", 86)); err == nil {
		t.Fatal("query UTF8 byte bound ignored")
	}
	if _, err = NormalizeQuery(string([]byte{255})); err == nil {
		t.Fatal("invalid UTF8 accepted")
	}
}

func TestTimelineQueryStableTiesFiltersAndCancellation(t *testing.T) {
	a := toolRecord("codex", "a", "a", "result_received")
	b := toolRecord("claude-code", "b", "b", "failed")
	b.Activity.Governance = &trace.GovernanceEvidence{Verdict: "BLOCK", Applied: "deny", WriteState: "failed", Refused: true}
	items := projectForTest(t, a, b)
	result, err := Query(context.Background(), testScope, "snapshot", items, Filters{Result: "unreported"}, "", false)
	if err != nil || len(result.Items) != 1 || result.Items[0].Execution != "result_received" {
		t.Fatalf("unreported-success result: %+v %v", result, err)
	}
	result, err = Query(context.Background(), testScope, "snapshot", items, Filters{Verdict: "block", Result: "prevented"}, "", false)
	if err != nil || len(result.Items) != 0 {
		t.Fatal("policy verdict claimed prevention")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = Query(ctx, testScope, "snapshot", items, Filters{}, "", false); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	if _, err = Query(context.Background(), testScope, "snapshot", items, Filters{Kind: "invalid"}, "", false); err == nil {
		t.Fatal("invalid filter accepted")
	}
}

func TestTimelineQueryValidatesEachFilterAndPreservesInput(t *testing.T) {
	if _, err := (Filters{Kind: "unknown", Verdict: "unknown"}).Normalize(); err == nil {
		t.Fatal("one filter masked another invalid field")
	}
	items := queryActivities(t, "")
	before := items[0].groupKey
	if _, err := Query(context.Background(), testScope, "snapshot", items, Filters{}, "", false); err != nil {
		t.Fatal(err)
	}
	if items[0].groupKey != before {
		t.Fatal("query mutated shared projected input")
	}
}

// Turns sort oldest first by when their first step occurred; steps keep their
// own occurrence order, independent of when they were recorded.
func TestTimelineQueryTurnsOldestFirstByOccurrence(t *testing.T) {
	a := toolRecord("codex", "a", "a", "not_observed")
	a.Correlation.TurnID = "A"
	a.OccurredAt = testTime.Add(10 * time.Hour)
	a.TS = testTime.Add(12 * time.Hour)
	b := toolRecord("codex", "b", "b", "not_observed")
	b.Correlation.TurnID = "B"
	b.OccurredAt = testTime.Add(11 * time.Hour)
	b.TS = b.OccurredAt
	c := toolRecord("codex", "c", "c", "not_observed")
	c.Correlation.TurnID = "A"
	c.OccurredAt = testTime.Add(9 * time.Hour)
	c.TS = testTime.Add(12 * time.Hour)
	items := projectForTest(t, a, b, c)
	result, err := Query(context.Background(), testScope, "snapshot", items, Filters{}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Groups) != 2 || result.Groups[0].TurnID != "A" || !result.Items[0].OccurredAt.Before(result.Items[1].OccurredAt) {
		t.Fatal("group and step clocks conflated")
	}
}

// A deterministic context cancellation at the boundary after grouping avoids
// depending on machine speed or sleeps to exercise later query stages.
type queryCancelContext struct {
	context.Context
	remaining int
}

func (c *queryCancelContext) Err() error {
	c.remaining--
	if c.remaining < 0 {
		return context.Canceled
	}
	return nil
}

func TestTimelineQueryCancellationAfterGrouping(t *testing.T) {
	items := queryActivities(t, "")
	ctx := &queryCancelContext{Context: context.Background(), remaining: len(items) + 1}
	if _, err := Query(ctx, testScope, "snapshot", items, Filters{}, "", false); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled query returned success: %v", err)
	}
}
