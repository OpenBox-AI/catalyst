package finops

import (
	"errors"
	"testing"
)

func TestItemsSortByCostPutsTheMostExpensiveWorkFirst(t *testing.T) {
	s, status := enabledStore(t)
	for id, output := range map[string]int64{"cheap": 10, "dear": 10000} {
		o := observation(status.Epoch, id)
		o.Model = "claude-opus-5-5"
		o.Raw = Tokens{Input: Ptr(10), Output: Ptr(output), CacheRead: Ptr(0), CacheWrite: Ptr(0)}
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"dear", "cheap"} {
		current, _ := s.Status()
		if _, err := s.Mutate(Mutation{OperationID: id, Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "create", Project: "project", Title: title(id), ObservationIDs: []string{id}}); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.Items(Query{Sort: "cost"})
	if err != nil {
		t.Fatal(err)
	}
	if items.Total != 2 || items.Items[0].Title != "dear" || items.Items[0].Totals.PricedUnits != 1 {
		t.Fatalf("order %+v", items.Items)
	}
	if _, err := s.Items(Query{Sort: "name"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown sort accepted: %v", err)
	}
}
