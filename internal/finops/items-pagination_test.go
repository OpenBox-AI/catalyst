package finops

import (
	"errors"
	"testing"
	"time"
)

func TestItemsEnrichesOnlyEligiblePage(t *testing.T) {
	s, status := enabledStore(t)
	// Two individually exact units have an unrepresentable aggregate. This
	// off-page item must not break a different page's receipt list.
	for _, id := range []string{"large-a", "large-b"} {
		o := observation(status.Epoch, id)
		o.Raw = Tokens{Input: Ptr(MaxSafeInteger/2 + 1), Output: Ptr(0), CacheRead: Ptr(0), CacheWrite: Ptr(0)}
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.Mutate(Mutation{OperationID: "large", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Title: title("Large work"), ObservationIDs: []string{"large-a", "large-b"}})
	if err != nil {
		t.Fatal(err)
	}
	now := s.now().Add(time.Second)
	s.now = func() time.Time { return now }
	o := observation(status.Epoch, "small")
	if err = s.Record(o); err != nil {
		t.Fatal(err)
	}
	second, err := s.Mutate(Mutation{OperationID: "small", Epoch: status.Epoch, ExpectedRevision: first.Revision, Action: "create", Project: "project", Title: title("Recent work"), ObservationIDs: []string{"small"}})
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.Items(Query{Provider: "claude-code", Limit: 1})
	if err != nil || page.Total != 2 || len(page.Items) != 1 || page.Items[0].ID != second.WorkItemID {
		t.Fatalf("page %+v %v", page, err)
	}
	if _, err = s.Items(Query{Provider: "claude-code", Limit: 1, Offset: 1}); !errors.Is(err, ErrNumericRange) {
		t.Fatalf("selected overflowing page must be explicit: %v", err)
	}
	empty, err := s.Items(Query{Provider: "codex", Limit: 1})
	if err != nil || empty.Total != 0 || len(empty.Items) != 0 {
		t.Fatalf("filter %+v %v", empty, err)
	}
}
