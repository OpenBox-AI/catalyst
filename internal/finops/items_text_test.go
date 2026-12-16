package finops

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestItemsTextKeepsTitlesContainingItIgnoringCase(t *testing.T) {
	s, status := enabledStore(t)
	revision := status.Revision
	ids := map[string]string{}
	for i, name := range []string{"Fix the Loader", "Write docs", "Loader cache"} {
		s.now = func() time.Time { return time.Date(2026, 11, 20, 9, i, 0, 0, time.UTC) }
		obs := observation(status.Epoch, name)
		if err := s.Record(obs); err != nil {
			t.Fatal(err)
		}
		out, err := s.Mutate(Mutation{OperationID: name, Epoch: status.Epoch, ExpectedRevision: revision, Action: "create", Project: "project", Title: title(name), ObservationIDs: []string{name}})
		if err != nil {
			t.Fatal(err)
		}
		revision, ids[name] = out.Revision, out.WorkItemID
	}

	got, err := s.Items(Query{Text: "  LOADER "})
	if err != nil || got.Total != 2 || len(got.Items) != 2 || got.Items[0].ID != ids["Loader cache"] || got.Items[1].ID != ids["Fix the Loader"] {
		t.Fatalf("matches %+v %v", got, err)
	}
	// The total counts matches, so a page of them pages through matches only.
	page, err := s.Items(Query{Text: "loader", Limit: 1, Offset: 1})
	if err != nil || page.Total != 2 || len(page.Items) != 1 || page.Items[0].ID != ids["Fix the Loader"] {
		t.Fatalf("page %+v %v", page, err)
	}
	none, err := s.Items(Query{Text: "nothing like it"})
	if err != nil || none.Total != 0 || len(none.Items) != 0 {
		t.Fatalf("no match %+v %v", none, err)
	}
	// Totals ignore the text: they stay the period's.
	all, err := s.Summary(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if filtered, err := s.Summary(Query{Text: "loader"}); err != nil || !reflect.DeepEqual(filtered.Coding, all.Coding) {
		t.Fatalf("summary changed with text: %+v %v", filtered, err)
	}
}

func TestItemsTextIsBoundedLikeTheTimelineSearch(t *testing.T) {
	s, _ := enabledStore(t)
	if _, err := s.Items(Query{Text: strings.Repeat("a", maxTextBytes)}); err != nil {
		t.Fatalf("256 bytes must be accepted: %v", err)
	}
	for _, text := range []string{strings.Repeat("a", maxTextBytes+1), "\xff"} {
		if _, err := s.Items(Query{Text: text}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("text %q: %v", text, err)
		}
	}
}
